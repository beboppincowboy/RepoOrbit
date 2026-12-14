//go:build integration

package ingestion_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/repoorbit/repoorbit/backend/internal/auth"
	"github.com/repoorbit/repoorbit/backend/internal/githubapp"
	"github.com/repoorbit/repoorbit/backend/internal/githubapp/fake"
	"github.com/repoorbit/repoorbit/backend/internal/ingestion"
	"github.com/repoorbit/repoorbit/backend/internal/jobs"
)

type accessDouble struct {
	fetchErrs     []error
	installations []int64
	fetches       int
	lookups       int
	pages         int
}

func (a *accessDouble) FetchRepo(context.Context, string, int64) (githubapp.Repo, error) {
	a.fetches++
	if n := a.fetches - 1; n < len(a.fetchErrs) && a.fetchErrs[n] != nil {
		return githubapp.Repo{}, a.fetchErrs[n]
	}
	return githubapp.Repo{ID: 70, FullName: "a/b"}, nil
}

func (a *accessDouble) RepositoryInstallation(context.Context, *rsa.PrivateKey, string) (int64, error) {
	a.lookups++
	if len(a.installations) == 0 {
		return 0, nil
	}
	return a.installations[min(a.lookups, len(a.installations))-1], nil
}

func (a *accessDouble) FetchIssuesCursor(context.Context, string, string, string, time.Time) ([]githubapp.Issue, string, error) {
	a.pages++
	now := time.Now().UTC()
	return []githubapp.Issue{{ID: 11, Number: 1, Title: "t", State: "open", CreatedAt: now, UpdatedAt: now}}, "", nil
}

func requestIssues(t *testing.T, e *env) int64 {
	t.Helper()
	uid := e.signIn("alice")
	e.store(uid, 70, false)
	signalActivity(t, e, 70, true)
	return uid
}

func TestEvidenceAccessCollaboratorOutcomes(t *testing.T) {
	retry := time.Now().Add(time.Hour).Truncate(time.Second)
	for _, tc := range []struct {
		name          string
		fetchErrs     []error
		installations []int64
		want          error
		private       bool
		revoked       bool
		throttled     bool
		fetches       int
		pages         int
	}{
		{name: "allowed", want: &jobs.Defer{Reason: "continue"}, fetches: 2, pages: 1},
		{name: "401 revokes the credential", fetchErrs: []error{&githubapp.APIError{Status: 401}}, want: &jobs.Pause{Reason: ingestion.CodeNoCredential}, revoked: true, fetches: 1},
		{name: "403 is unverified", fetchErrs: []error{&githubapp.APIError{Status: 403}}, want: &jobs.Defer{Reason: ingestion.CodeUnverified}, private: true, fetches: 1},
		{name: "404 denies", fetchErrs: []error{&githubapp.APIError{Status: 404}}, want: &jobs.Pause{Reason: ingestion.CodeNoCredential}, fetches: 1},
		{name: "429 throttles", fetchErrs: []error{&githubapp.APIError{Status: 429, RetryAt: retry}}, want: &jobs.Defer{Reason: ingestion.CodeRateLimited, RetryAt: retry}, private: true, throttled: true, fetches: 1},
		{name: "5xx is unverified", fetchErrs: []error{&githubapp.APIError{Status: 502}}, want: &jobs.Defer{Reason: ingestion.CodeUnverified}, private: true, fetches: 1},
		{name: "404 after the fetch", fetchErrs: []error{nil, &githubapp.APIError{Status: 404}}, want: &jobs.Defer{Reason: ingestion.CodeAccessMoved}, private: true, fetches: 2, pages: 1},
		{name: "installation removed during the fetch", installations: []int64{9, 0}, want: &jobs.Defer{Reason: ingestion.CodeAccessMoved}, fetches: 2, pages: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			ctx := context.Background()
			uid := requestIssues(t, e)
			double := &accessDouble{fetchErrs: tc.fetchErrs, installations: tc.installations}
			e.deps.RepoAccess, e.deps.Issues, e.deps.IssueTimelines = double, double, nil
			if tc.installations != nil {
				e.deps.AppKey = &rsa.PrivateKey{}
			}
			err := e.deps.SyncIssues(ctx, jobs.Job{Key: "repo:70"}, e.fence())
			switch want := tc.want.(type) {
			case *jobs.Defer:
				var got *jobs.Defer
				if !errors.As(err, &got) || got.Reason != want.Reason || !want.RetryAt.IsZero() && !got.RetryAt.Equal(want.RetryAt) {
					t.Fatalf("err = %v, want defer %q", err, want.Reason)
				}
			case *jobs.Pause:
				var got *jobs.Pause
				if !errors.As(err, &got) || got.Reason != want.Reason {
					t.Fatalf("err = %v, want pause %q", err, want.Reason)
				}
			}
			var count int
			var private bool
			if err := e.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM activity_issues WHERE repository_id=70), is_private FROM repositories WHERE id=70`).Scan(&count, &private); err != nil {
				t.Fatal(err)
			}
			if committed := tc.name == "allowed"; (count == 1) != committed || private != tc.private {
				t.Fatalf("issues=%d private=%v, want committed=%v private=%v", count, private, committed, tc.private)
			}
			if double.fetches != tc.fetches || double.pages != tc.pages {
				t.Fatalf("repository reads=%d pages=%d, want %d and %d", double.fetches, double.pages, tc.fetches, tc.pages)
			}
			if tc.revoked {
				if _, err := e.auth.AccessToken(ctx, uid); !errors.Is(err, auth.ErrUnauthenticated) {
					t.Fatalf("AccessToken err = %v, want ErrUnauthenticated", err)
				}
			}
			if tc.throttled {
				var gotRetry time.Time
				if err := e.pool.QueryRow(ctx, `SELECT retry_after FROM credential_throttle WHERE user_id=$1`, uid).Scan(&gotRetry); err != nil || !gotRetry.Equal(retry) {
					t.Fatalf("credential_throttle retry_after = %v err=%v, want %v", gotRetry, err, retry)
				}
			}
		})
	}
}

func TestIssuePageWithoutTimelineSourceKeepsStoredLinks(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	uid := e.signIn("alice")
	id := e.gh.AddRepo("alice", "links", false)
	e.store(uid, id, false)
	now := time.Now().UTC()
	e.gh.SetIssues(id, fake.IssueFixture{ID: 1, Number: 2, Title: "linked", State: "open", CreatedAt: now, UpdatedAt: now, User: fake.IssueActor{ID: 9, Login: "bot", Type: "Bot"}})
	e.gh.SetIssueTimeline(id, 2, crossReference("links", 7, now))
	signalActivity(t, e, id, true)
	job := jobs.Job{Key: fmt.Sprintf("repo:%d", id)}
	drain(t, func() error { return e.deps.SyncIssues(ctx, job, e.fence()) })
	links := func() int {
		t.Helper()
		var n int
		if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM issue_pull_request_links WHERE repository_id=$1 AND issue_number=2 AND pull_request_number=7`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if links() != 1 {
		t.Fatal("the timeline link was not stored")
	}
	timelines := e.gh.Hits(fmt.Sprintf("/repos/alice/links/issues/2/timeline"))
	e.deps.IssueTimelines = nil
	e.gh.SetIssueTimeline(id, 2)
	signalActivity(t, e, id, false)
	drain(t, func() error { return e.deps.SyncIssues(ctx, job, e.fence()) })
	var phase string
	if err := e.pool.QueryRow(ctx, `SELECT phase FROM activity_resources WHERE repository_id=$1 AND resource='issues'`, id).Scan(&phase); err != nil || phase != "current" {
		t.Fatalf("phase=%q err=%v", phase, err)
	}
	if links() != 1 {
		t.Fatal("an issue page without a timeline source dropped the stored link")
	}
	if got := e.gh.Hits(fmt.Sprintf("/repos/alice/links/issues/2/timeline")); got != timelines {
		t.Fatalf("timeline reads %d, want %d", got, timelines)
	}
}

const leakedToken = "ghp_0123456789abcdefABCDEF0123456789abcd"

var errUpstreamSentinel = errors.New("upstream sentinel")

type leakyIssues struct {
	mu     sync.Mutex
	tokens []string
}

func (l *leakyIssues) FetchIssuesCursor(_ context.Context, token, fullName, _ string, _ time.Time) ([]githubapp.Issue, string, error) {
	l.mu.Lock()
	l.tokens = append(l.tokens, token)
	l.mu.Unlock()
	return nil, "", fmt.Errorf("GET /repos/%s/issues with %s and %s: %w: %w", fullName, token, leakedToken, errUpstreamSentinel, &githubapp.APIError{Status: 502})
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestIssueFetchFailureWrapsCauseAndPersistsOnlySafeCodes(t *testing.T) {
	for _, private := range []bool{false, true} {
		t.Run(fmt.Sprintf("private=%v", private), func(t *testing.T) {
			logs := &syncBuffer{}
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
			t.Cleanup(func() { slog.SetDefault(previous) })

			e := setup(t)
			ctx := context.Background()
			uid := e.signIn("alice")
			repoID := e.gh.AddRepo("alice", "secret-plans", private)
			e.store(uid, repoID, private)
			if private {
				e.gh.Install("alice", 9, repoID)
				key, err := rsa.GenerateKey(rand.Reader, 2048)
				if err != nil {
					t.Fatal(err)
				}
				e.gh.AppPublicKey = &key.PublicKey
				e.deps.AppKey = key
				e.deps.InstallationCredentials = githubapp.NewInstallationCredentials(e.ghc, key)
			}
			source := &leakyIssues{}
			e.deps.Issues = source
			signalActivity(t, e, repoID, true)
			job := jobs.Job{Kind: jobs.KindActivityIssues, Key: fmt.Sprintf("repo:%d", repoID)}

			err := e.deps.SyncIssues(ctx, job, e.fence())
			var api *githubapp.APIError
			if !errors.As(err, &api) || api.Status != 502 || !errors.Is(err, errUpstreamSentinel) {
				t.Fatalf("upstream cause not inspectable: %v", err)
			}
			if err.Error() != "activity fetch failed" {
				t.Fatal("formatted error exposes upstream details")
			}
			code := func() string {
				t.Helper()
				var c *string
				if err := e.pool.QueryRow(ctx, `SELECT last_error_code FROM activity_resources WHERE repository_id=$1 AND resource='issues'`, repoID).Scan(&c); err != nil || c == nil {
					t.Fatalf("last_error_code: %v %v", c, err)
				}
				return *c
			}
			if got := code(); got != ingestion.CodeUpstream {
				t.Fatalf("last_error_code = %q, want %q", got, ingestion.CodeUpstream)
			}

			if _, err := e.pool.Exec(ctx, `DELETE FROM jobs WHERE NOT (kind=$1 AND key=$2)`, string(jobs.KindActivityIssues), job.Key); err != nil {
				t.Fatal(err)
			}
			worker := &jobs.Worker{Pool: e.pool, Poll: 10 * time.Millisecond}
			e.deps.Register(worker)
			runCtx, cancel := context.WithCancel(ctx)
			exited := make(chan error, 1)
			go func() { exited <- worker.Run(runCtx) }()
			var reason string
			for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
				if err := e.pool.QueryRow(ctx, `SELECT last_error FROM jobs WHERE kind=$1 AND key=$2`, string(jobs.KindActivityIssues), job.Key).Scan(&reason); err == nil && reason != "" {
					break
				}
			}
			cancel()
			<-exited
			if reason != "github_5xx" {
				t.Fatalf("persisted job reason = %q, want the safe class github_5xx", reason)
			}
			if got := code(); got != ingestion.CodeUpstream {
				t.Fatalf("last_error_code after the worker = %q", got)
			}
			out := logs.String()
			if !strings.Contains(out, "job executed") {
				t.Fatalf("worker did not log the attempt: %s", out)
			}
			source.mu.Lock()
			secrets := append([]string{leakedToken, "alice/secret-plans"}, source.tokens...)
			source.mu.Unlock()
			if len(secrets) < 4 {
				t.Fatalf("the source was not called by both runs: %v", secrets)
			}
			for _, secret := range secrets {
				if strings.Contains(reason, secret) || strings.Contains(out, secret) {
					t.Fatalf("%q leaked: reason=%q logs=%s", secret, reason, out)
				}
			}
		})
	}
}
