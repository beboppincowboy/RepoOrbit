package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/repoorbit/repoorbit/backend/internal/db"
	"github.com/repoorbit/repoorbit/backend/internal/platform"
)

const maxAttempts = 5

var (
	errTimeout       = errors.New("jobs: execution time limit exceeded")
	errRenewalFailed = errors.New("jobs: claim renewal failed")
)

func (w *Worker) now() time.Time {
	if w.Clock == nil {
		return time.Now()
	}
	return w.Clock.Now()
}

func orDefault(v, d time.Duration) time.Duration {
	if v <= 0 {
		return d
	}
	return v
}

func (w *Worker) lease() time.Duration          { return orDefault(w.Lease, 60*time.Second) }
func (w *Worker) heartbeatEvery() time.Duration { return orDefault(w.Heartbeat, 20*time.Second) }
func (w *Worker) maxExecution() time.Duration   { return orDefault(w.MaxExecution, 5*time.Minute) }

// renewalBound is how long one renewal may take: a lease renewed a tick ago expires lease-heartbeat from now,
// after which the renewal could not keep the claim anyway.
func (w *Worker) renewalBound() time.Duration {
	if d := w.lease() - w.heartbeatEvery(); d > 0 {
		return d
	}
	return w.lease()
}

// backoff is 30s doubling per spent attempt (capped at 1h) plus up to 20% jitter.
func (w *Worker) backoff(attempt int) time.Duration {
	d := min(30*time.Second<<(attempt-1), time.Hour)
	j := rand.Float64()
	if w.Jitter != nil {
		j = w.Jitter()
	}
	return d + time.Duration(float64(d)*0.2*j)
}

// Register binds a handler to a kind. Call before Run; the worker only claims registered kinds.
// Registering a kind twice replaces the earlier handler.
func (w *Worker) Register(kind Kind, h Handler) {
	if w.handlers == nil {
		w.handlers = map[Kind]Handler{}
	}
	w.handlers[kind] = h
}

// claim atomically takes the next due job (or a job whose lease expired) and commits the claim before any I/O.
func (w *Worker) claim(ctx context.Context) (Job, bool, error) {
	if len(w.handlers) == 0 {
		return Job{}, false, nil
	}
	kinds := make([]string, 0, len(w.handlers))
	for k := range w.handlers {
		kinds = append(kinds, string(k))
	}
	now := w.now()
	q := db.New(w.Pool)
	// A job that keeps killing its worker must not be reclaimed forever.
	if err := q.KillExhaustedJobs(ctx, db.KillExhaustedJobsParams{Now: ts(now), MaxAttempts: maxAttempts}); err != nil {
		return Job{}, false, err
	}
	r, err := q.ClaimJob(ctx, db.ClaimJobParams{LeaseUntil: ts(now.Add(w.lease())), Now: ts(now), Kinds: kinds})
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, err
	}
	w.Metrics.claim(Kind(r.Kind))
	return Job{ID: r.ID, Kind: Kind(r.Kind), Key: r.Key, Generation: r.Generation, Attempt: int(r.Attempts) + 1}, true, nil
}

// heartbeat extends the lease. held is false when the claim was lost (expired or taken over);
// err means the renewal itself failed, so whether the claim is still held is unknown.
func (w *Worker) heartbeat(ctx context.Context, j Job) (held bool, err error) {
	now := w.now()
	n, err := db.New(w.Pool).HeartbeatJob(ctx, db.HeartbeatJobParams{ID: j.ID, Generation: j.Generation, LeaseUntil: ts(now.Add(w.lease())), Now: ts(now)})
	return err == nil && n == 1, err
}

type fence struct {
	w   *Worker
	job Job
}

func (f fence) Commit(ctx context.Context, fn func(tx pgx.Tx) error) error {
	err := f.commit(ctx, fn)
	if err != nil && errors.Is(context.Cause(ctx), ErrLostClaim) {
		return ErrLostClaim // the heartbeat already saw the takeover and cancelled this attempt
	}
	return err
}

func (f fence) commit(ctx context.Context, fn func(tx pgx.Tx) error) error {
	return db.InTx(ctx, f.w.Pool, func(tx pgx.Tx) error {
		// FOR SHARE keeps a reclaiming worker from taking the row until this transaction ends.
		_, err := db.New(tx).CheckClaim(ctx, db.CheckClaimParams{ID: f.job.ID, Generation: f.job.Generation, Now: ts(f.w.now())})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrLostClaim
		}
		if err != nil {
			return err
		}
		return fn(tx)
	})
}

// runOnce claims and runs a single job to completion; false means nothing was due.
func (w *Worker) runOnce(ctx context.Context) (bool, error) {
	j, found, err := w.claim(ctx)
	if err != nil || !found {
		return false, err
	}
	w.execute(ctx, j)
	return true, nil
}

// execute runs the handler under a heartbeat and records the outcome. Every write is guarded by the claim
// generation and lease, so a worker that lost its claim changes nothing. hard is cancelled to force shutdown.
func (w *Worker) execute(hard context.Context, j Job) {
	started := w.now()
	withTimeout := w.withTimeout
	if withTimeout == nil {
		withTimeout = context.WithTimeoutCause
	}
	deadline, expire := withTimeout(platform.WithJobKind(hard, metricKind(j.Kind)), w.maxExecution(), errTimeout)
	defer expire()
	jctx, cancel := context.WithCancelCause(deadline)
	defer cancel(nil)
	var hb sync.WaitGroup
	hb.Add(1)
	go func() {
		defer hb.Done()
		t := time.NewTicker(w.heartbeatEvery())
		defer t.Stop()
		for {
			select {
			case <-jctx.Done():
				return
			case <-t.C:
				renewal, end := context.WithTimeout(jctx, w.renewalBound())
				held, err := w.heartbeat(renewal, j)
				end()
				switch {
				case jctx.Err() != nil:
					return // the attempt already ended
				case err != nil:
					// The claim may still be ours, so finish schedules a backed-off retry instead of waiting out the lease.
					slog.Error("job renewal failed", "kind", metricKind(j.Kind), "error_class", platform.ErrorClass(err))
					cancel(errRenewalFailed)
					return
				case !held:
					slog.Warn("job claim not renewed", "kind", metricKind(j.Kind))
					cancel(ErrLostClaim)
					return
				}
			}
		}
	}()
	err := w.call(jctx, j)
	cancel(nil) // Interrupt any in-flight renewal before joining it.
	hb.Wait()

	fctx, fcancel := context.WithTimeout(context.WithoutCancel(hard), 10*time.Second)
	defer fcancel()
	outcome, ferr := w.finish(fctx, j, err, context.Cause(jctx), hard.Err())
	if ferr != nil {
		slog.Error("job outcome not recorded", "kind", metricKind(j.Kind), "error_class", platform.ErrorClass(ferr))
	}
	duration := w.now().Sub(started)
	w.Metrics.finish(j.Kind, outcome, duration)
	fields := []any{"kind", metricKind(j.Kind), "attempt", j.Attempt, "duration_seconds", duration.Seconds(), "outcome", outcome}
	var d *Defer
	if outcome == "defer" && errors.As(err, &d) {
		why, delay := deferReason(d.Reason), max(0, d.RetryAt.Sub(w.now()))
		w.Metrics.deferred(j.Kind, why, delay)
		fields = append(fields, "reason", why, "delay_seconds", delay.Seconds())
	}
	slog.Info("job executed", fields...)
}

// metricKind bounds a job kind for log fields and metric labels.
func metricKind(kind Kind) string {
	switch kind {
	case KindRepoMetadataRefresh, KindActivityIssues, KindActivityPullRequests, KindActivityReviews, KindActivityComments,
		KindActivityReleases, KindActivityIssueEvents, KindActivityActions, KindActivityDeployments, KindActivityCleanup,
		KindStarReconcile, KindStatusLabelCleanup:
		return string(kind)
	default:
		return "other"
	}
}

// deferReason bounds a handler's defer reason for log fields and metric labels.
func deferReason(reason string) string {
	switch reason {
	case "continue", "rate_limited", "access_changed", "access_unverified", "upstream_error", "visibility_changed":
		return reason
	case "rate limited": // the star reconciliation spells it with a space
		return "rate_limited"
	default:
		return "other"
	}
}

func (w *Worker) call(ctx context.Context, j Job) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("handler panic: %v", r)
		}
	}()
	h, ok := w.handlers[j.Kind]
	if !ok {
		return Permanent(fmt.Errorf("no handler for kind %q", j.Kind))
	}
	return h(ctx, j, fence{w: w, job: j})
}

func reason(err error) string {
	var d *Defer
	var p *Pause
	switch {
	case errors.Is(err, errTimeout):
		return "timeout"
	case errors.Is(err, errRenewalFailed):
		return "renewal_failed"
	case errors.As(err, &d):
		return deferReason(d.Reason)
	case errors.As(err, &p):
		switch p.Reason {
		case "no_credential", "no credential", "no usable credential":
			return "no_credential"
		case "not_found":
			return "not_found"
		}
		return "other"
	default:
		return platform.ErrorClass(err)
	}
}

// finish records the transition for an ended attempt and returns the outcome it recorded, so logs and metrics match it.
func (w *Worker) finish(ctx context.Context, j Job, err, cause, shutdown error) (string, error) {
	q := db.New(w.Pool)
	now := w.now()
	var d *Defer
	var p *Pause
	var perm permanent
	var n int64
	var e error
	var outcome string
	switch {
	case err == nil:
		outcome = "succeeded"
		if n, e = q.DeleteFinishedJob(ctx, db.DeleteFinishedJobParams{ID: j.ID, Generation: j.Generation, Now: ts(now)}); e == nil && n == 0 {
			// Intent arrived during execution (pending), or the claim is lost; the guarded follow-up tells them apart.
			n, e = q.FollowUpJob(ctx, db.FollowUpJobParams{ID: j.ID, Generation: j.Generation, Now: ts(now)})
		}
	case errors.Is(err, ErrLostClaim) || errors.Is(cause, ErrLostClaim):
		return "lease_lost", nil // someone else owns the job now
	case shutdown != nil:
		outcome = "release"
		// Forced shutdown: hand the job back without spending an attempt.
		n, e = q.ReleaseJob(ctx, db.ReleaseJobParams{ID: j.ID, Generation: j.Generation, Now: ts(now)})
	case errors.As(err, &d):
		outcome = "defer"
		n, e = q.DeferJob(ctx, db.DeferJobParams{ID: j.ID, Generation: j.Generation, RunAt: ts(d.RetryAt), Reason: reason(err), Now: ts(now)})
	case errors.As(err, &p):
		outcome = "pause"
		n, e = q.PauseJob(ctx, db.PauseJobParams{ID: j.ID, Generation: j.Generation, Reason: reason(err), Now: ts(now)})
	case errors.As(err, &perm):
		outcome = "dead"
		n, e = q.KillJob(ctx, db.KillJobParams{ID: j.ID, Generation: j.Generation, Reason: reason(err), Now: ts(now)})
	default:
		outcome = "retry"
		if j.Attempt >= maxAttempts {
			outcome = "dead" // RetryJob kills a job with no attempts left
		}
		// Label the retry by why the attempt was cut short, not by the handler's cancellation error.
		switch {
		case errors.Is(cause, errTimeout):
			err = errTimeout
		case errors.Is(cause, errRenewalFailed):
			err = errRenewalFailed
		}
		n, e = q.RetryJob(ctx, db.RetryJobParams{ID: j.ID, Generation: j.Generation, MaxAttempts: maxAttempts, RunAt: ts(now.Add(w.backoff(j.Attempt))), Reason: reason(err), Now: ts(now)})
	}
	switch {
	case e != nil:
		return "record_failed", e
	case n == 0:
		return "lease_lost", nil // the guarded write matched nothing
	}
	return outcome, nil
}

// Run claims and runs jobs until ctx is cancelled, then waits up to ShutdownGrace (default 30s) for in-flight
// jobs to finish; stragglers are cancelled and released without spending an attempt.
func (w *Worker) Run(ctx context.Context) error {
	hard, hardCancel := context.WithCancel(context.Background())
	defer hardCancel()
	conc := w.Concurrency
	if conc <= 0 {
		conc = 2
	}
	slots := make(chan struct{}, conc)
	finished := make(chan struct{}, 1)
	var wg sync.WaitGroup
	poll := time.NewTicker(orDefault(w.Poll, time.Second))
	defer poll.Stop()
	for ctx.Err() == nil {
		for ctx.Err() == nil && w.startOne(ctx, hard, slots, finished, &wg) {
		}
		select {
		case <-ctx.Done():
		case <-poll.C:
		case <-finished:
		}
	}
	grace := time.AfterFunc(orDefault(w.ShutdownGrace, 30*time.Second), hardCancel)
	defer grace.Stop()
	wg.Wait()
	return nil
}

// startOne claims one job into a free slot and runs it in the background; false when full or nothing is due.
func (w *Worker) startOne(ctx, hard context.Context, slots, finished chan struct{}, wg *sync.WaitGroup) bool {
	select {
	case slots <- struct{}{}:
	default:
		return false
	}
	j, found, err := w.claim(ctx)
	if err != nil || !found {
		<-slots
		if err != nil && ctx.Err() == nil {
			slog.Error("job claim failed", "error_class", platform.ErrorClass(err))
		}
		return false
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		if ctx.Err() != nil {
			// Cancellation raced a successful claim. Release it without invoking the handler.
			release, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			if _, err := w.finish(release, j, ctx.Err(), nil, ctx.Err()); err != nil {
				slog.Error("job release failed", "error_class", platform.ErrorClass(err))
			}
		} else {
			w.execute(hard, j)
		}
		<-slots
		select {
		case finished <- struct{}{}:
		default:
		}
	}()
	return true
}
