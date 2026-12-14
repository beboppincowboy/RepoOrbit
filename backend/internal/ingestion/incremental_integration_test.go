//go:build integration

package ingestion_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/repoorbit/repoorbit/backend/internal/githubapp"
	"github.com/repoorbit/repoorbit/backend/internal/githubapp/fake"
	"github.com/repoorbit/repoorbit/backend/internal/ingestion"
	"github.com/repoorbit/repoorbit/backend/internal/jobs"
)

func TestPullRequestCatchupStopsAtWatermark(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	uid := e.signIn("alice")
	id := e.gh.AddRepo("alice", "pulls", false)
	e.store(uid, id, false)
	signalActivity(t, e, id, true)
	now := time.Now().UTC().Truncate(time.Second)
	long := now.Add(-200 * 24 * time.Hour)
	pr := func(n int64, state string, updated time.Time) fake.PullRequestFixture {
		return fake.PullRequestFixture{ID: n, Number: n, Title: "p", State: state, HTMLURL: "https://example.com/p", CreatedAt: long, UpdatedAt: updated, User: fake.IssueActor{ID: 1, Login: "alice", Type: "User"}}
	}
	// 1 is open and untouched for 120 days; 2 closed before the boundary; the rest changed an hour ago.
	pulls := []fake.PullRequestFixture{pr(1, "open", now.Add(-120*24*time.Hour)), pr(2, "closed", long)}
	for n := int64(3); n <= 250; n++ {
		pulls = append(pulls, pr(n, "open", now.Add(-time.Hour)))
	}
	e.gh.SetPullRequests(id, pulls...)
	job := jobs.Job{Key: fmt.Sprintf("repo:%d", id)}
	sync := func() error { return e.deps.SyncPullRequests(ctx, job, e.fence()) }
	hits := func() int { return e.gh.Hits("/repos/alice/pulls/pulls") }
	stored := func(want int) {
		t.Helper()
		var got int
		if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM activity_pull_requests WHERE repository_id=$1`, id).Scan(&got); err != nil || got != want {
			t.Fatalf("stored=%d, want %d: %v", got, want, err)
		}
	}
	drain(t, sync)
	if hits() != 6 {
		t.Fatalf("backfill requests=%d, want two full-history passes", hits())
	}
	stored(249)

	// Two finished review histories on pull requests the catch-up will not list; only the day-old one reopens.
	if _, err := e.pool.Exec(ctx, `UPDATE activity_children SET complete=true, watermark=CASE WHEN parent_id=1 THEN now()-interval '25 hours' ELSE now() END WHERE repository_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	merged := pr(2, "closed", now)
	merged.MergedAt = &now
	pulls[1] = merged
	e.gh.SetPullRequests(id, pulls...)
	if _, err := e.pool.Exec(ctx, `DELETE FROM jobs WHERE kind=$1`, jobs.KindActivityReviews); err != nil {
		t.Fatal(err)
	}
	signalActivity(t, e, id, false)
	before := hits()
	drain(t, sync)
	// The first page still holds the merged pull request, so a second, wholly older page ends the scan.
	if got := hits() - before; got != 2 {
		t.Fatalf("catch-up requests=%d, want 2 of 3 pages", got)
	}
	stored(250)
	var reopened []int64
	if err := e.pool.QueryRow(ctx, `SELECT array_agg(parent_id ORDER BY parent_id) FROM activity_children WHERE repository_id=$1 AND NOT complete`, id).Scan(&reopened); err != nil || fmt.Sprint(reopened) != "[1 2]" {
		t.Fatalf("reopened reviews=%v, want stale 1 and newly merged 2: %v", reopened, err)
	}

	var queued []string
	if err := e.pool.QueryRow(ctx, `SELECT array_agg(key ORDER BY key) FROM jobs WHERE kind=$1`, jobs.KindActivityReviews).Scan(&queued); err != nil || fmt.Sprint(queued) != fmt.Sprintf("[repo:%[1]d:parent:1 repo:%[1]d:parent:2]", id) {
		t.Fatalf("queued review jobs=%v: %v", queued, err)
	}

	// More equal update times than fit on one page: the overlap carries the scan onto the next.
	for n := int64(1001); n <= 1101; n++ {
		pulls = append(pulls, pr(n, "open", now))
	}
	e.gh.SetPullRequests(id, pulls...)
	signalActivity(t, e, id, false)
	before = hits()
	drain(t, sync)
	// A newest-first scan only ever repeats items when updates land mid-scan, so one pass settles it.
	if got := hits() - before; got != 3 {
		t.Fatalf("multi-page catch-up requests=%d, want one pass of three pages", got)
	}
	stored(351)

	// A cursor saved under GitHub's default order has no newest-first guarantee: it reads to its end.
	signalActivity(t, e, id, false)
	if _, err := e.pool.Exec(ctx, `UPDATE activity_resources SET cursor='state=all&per_page=100&page=1' WHERE repository_id=$1 AND resource='pull_requests'`, id); err != nil {
		t.Fatal(err)
	}
	before = hits()
	drain(t, sync)
	if got := hits() - before; got != 4 {
		t.Fatalf("resumed requests=%d, want all four saved-order pages", got)
	}
}

// GitHub's sort=updated listing is not strictly ordered by updated_at. A catch-up reads on until a whole page is older
// than the watermark, and a daily full-history scan picks up anything listed further down than that.
func TestPullRequestCatchupToleratesMisorderedListing(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	uid := e.signIn("alice")
	id := e.gh.AddRepo("alice", "pulls", false)
	e.store(uid, id, false)
	signalActivity(t, e, id, true)
	now := time.Now().UTC().Truncate(time.Second)
	old := now.Add(-time.Hour)
	// Listed position follows the number: 1 first, 250 last, over three pages.
	pulls := make([]fake.PullRequestFixture, 250)
	for i := range pulls {
		n := int64(i + 1)
		pulls[i] = fake.PullRequestFixture{ID: n, Number: n, Title: "before", State: "open", HTMLURL: "https://example.com/p", CreatedAt: old, UpdatedAt: old, ListedAt: old.Add(-time.Duration(n) * time.Second), User: fake.IssueActor{ID: 1, Login: "alice", Type: "User"}}
	}
	e.gh.SetPullRequests(id, pulls...)
	job := jobs.Job{Key: fmt.Sprintf("repo:%d", id)}
	catchUp := func(want int) {
		t.Helper()
		e.gh.SetPullRequests(id, pulls...)
		signalActivity(t, e, id, false)
		before := e.gh.Hits("/repos/alice/pulls/pulls")
		drain(t, func() error { return e.deps.SyncPullRequests(ctx, job, e.fence()) })
		if got := e.gh.Hits("/repos/alice/pulls/pulls") - before; got != want {
			t.Fatalf("requests=%d, want %d", got, want)
		}
	}
	change := func(n int, at time.Time) { pulls[n-1].Title, pulls[n-1].UpdatedAt = "after", at }
	changed := func(want ...int64) {
		t.Helper()
		var got []int64
		if err := e.pool.QueryRow(ctx, `SELECT array_agg(number ORDER BY number) FROM activity_pull_requests WHERE repository_id=$1 AND title='after'`, id).Scan(&got); err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("updated pull requests=%v, want %v: %v", got, want, err)
		}
	}
	drain(t, func() error { return e.deps.SyncPullRequests(ctx, job, e.fence()) })

	// 10 is newer than the older pull requests listed after it, and 150 sits on the second page.
	change(10, time.Now().UTC().Truncate(time.Second))
	change(150, time.Now().UTC().Truncate(time.Second))
	catchUp(3)
	changed(10, 150)

	// 220 sits past a wholly older page: the catch-up stops short of it until the full scan is due.
	pulls[9].UpdatedAt, pulls[149].UpdatedAt = old, old
	change(220, time.Now().UTC().Truncate(time.Second))
	fullScanAt := func() (at time.Time) {
		t.Helper()
		if err := e.pool.QueryRow(ctx, `SELECT full_scan_at FROM activity_resources WHERE repository_id=$1 AND resource='pull_requests'`, id).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	lastFull := fullScanAt()
	catchUp(1)
	changed(10, 150)
	// An early-stopped scan must not count as a full one, or frequent catch-ups would keep the full scan from coming due.
	if got := fullScanAt(); !got.Equal(lastFull) {
		t.Fatalf("early-stopped scan moved full_scan_at from %v to %v", lastFull, got)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE activity_resources SET full_scan_at=now()-interval '25 hours' WHERE repository_id=$1 AND resource='pull_requests'`, id); err != nil {
		t.Fatal(err)
	}
	catchUp(3)
	changed(10, 150, 220)
	catchUp(1)
}

type credentialRecorder struct {
	*githubapp.Client
	seen *[]string
}

func (r credentialRecorder) FetchPullRequestsCursor(ctx context.Context, token, fullName, cursor string) ([]githubapp.PullRequest, string, error) {
	kind, id := ingestion.ChildCredentialOf(ctx)
	*r.seen = append(*r.seen, fmt.Sprintf("%s:%d", kind, id))
	return r.Client.FetchPullRequestsCursor(ctx, token, fullName, cursor)
}

// The per-credential child limit only separates users if each fetch context names the credential it spends.
func TestEvidenceFetchContextNamesChildCredential(t *testing.T) {
	e := setup(t)
	uid := e.signIn("alice")
	id := e.gh.AddRepo("alice", "pulls", false)
	e.store(uid, id, false)
	signalActivity(t, e, id, true)
	var seen []string
	e.deps.PullRequests = credentialRecorder{e.ghc, &seen}
	drain(t, func() error {
		return e.deps.SyncPullRequests(context.Background(), jobs.Job{Key: fmt.Sprintf("repo:%d", id)}, e.fence())
	})
	if len(seen) == 0 || seen[0] != fmt.Sprintf("user:%d", uid) {
		t.Fatalf("child credentials=%v, want user:%d", seen, uid)
	}
}
