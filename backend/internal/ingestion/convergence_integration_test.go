//go:build integration

package ingestion_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/repoorbit/repoorbit/backend/internal/githubapp"
	"github.com/repoorbit/repoorbit/backend/internal/githubapp/fake"
	"github.com/repoorbit/repoorbit/backend/internal/ingestion"
	"github.com/repoorbit/repoorbit/backend/internal/jobs"
)

func TestSinglePageBackfillUsesOneRequestPerStage(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	uid := e.signIn("alice")
	id := e.gh.AddRepo("alice", "single", false)
	e.store(uid, id, false)
	signalActivity(t, e, id, true)
	job := jobs.Job{Key: fmt.Sprintf("repo:%d", id)}
	for _, tc := range []struct {
		endpoint string
		sync     func() error
	}{
		{"/issues", func() error { return e.deps.SyncIssues(ctx, job, e.fence()) }},
		{"/pulls", func() error { return e.deps.SyncPullRequests(ctx, job, e.fence()) }},
		{"/releases", func() error { return e.deps.SyncReleases(ctx, job, e.fence()) }},
		{"/issues/comments", func() error { return e.deps.SyncComments(ctx, job, e.fence()) }},
		{"/issues/events", func() error { return e.deps.SyncIssueEvents(ctx, job, e.fence()) }},
		{"/deployments", func() error { return e.deps.SyncDeployments(ctx, job, e.fence()) }},
		{"/actions/workflows", func() error { return e.deps.SyncActions(ctx, job, e.fence()) }},
	} {
		drain(t, tc.sync)
		path := "/repos/alice/single" + tc.endpoint
		if got := e.gh.Hits(path); got != 1 {
			t.Errorf("%s: got %d requests, want 1", path, got)
		}
	}
	if got := e.gh.Hits("/repos/alice/single/actions/runs"); got != 1 {
		t.Errorf("runs: got %d requests, want 1", got)
	}
	var notCurrent int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM activity_resources WHERE repository_id=$1 AND (phase <> 'current' OR watermark IS NULL)`, id).Scan(&notCurrent); err != nil || notCurrent != 0 {
		t.Fatalf("unsettled=%d error=%v", notCurrent, err)
	}
}

func TestShiftedNestedJobsRequireConfirmation(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	uid := e.signIn("alice")
	id := e.gh.AddRepo("alice", "nested", false)
	e.store(uid, id, false)
	signalActivity(t, e, id, true)
	now := time.Now().UTC().Truncate(time.Second)
	e.gh.SetWorkflows(id, githubapp.Workflow{ID: 1, Name: "ci", UpdatedAt: now})
	e.gh.SetWorkflowRuns(id, githubapp.WorkflowRun{ID: 1, WorkflowID: 1, CreatedAt: now, UpdatedAt: now})
	fixtures := make([]githubapp.WorkflowJob, 101)
	for i := range fixtures {
		fixtures[i] = githubapp.WorkflowJob{ID: int64(i + 1), RunID: 1, Name: "job", CreatedAt: now}
	}
	e.gh.SetWorkflowJobs(id, 1, fixtures...)
	if _, err := e.pool.Exec(ctx, `INSERT INTO workflow_jobs(repository_id,source_id,run_id,name,status,conclusion,html_url,created_at) VALUES($1,101,1,'existing','','','',$2)`, id, now); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	e.ghc.HTTP.Transport = shiftJobPage{after: func() {
		once.Do(func() {
			e.gh.SetWorkflowJobs(id, 1, append([]githubapp.WorkflowJob{{ID: 102, RunID: 1, Name: "new", CreatedAt: now}}, fixtures...)...)
		})
	}}
	job := jobs.Job{Key: fmt.Sprintf("repo:%d", id)}
	if _, ok := e.deps.SyncActions(ctx, job, e.fence()).(*jobs.Defer); !ok {
		t.Fatal("workflow scan did not advance")
	}
	if _, ok := e.deps.SyncActions(ctx, job, e.fence()).(*jobs.Defer); !ok {
		t.Fatal("run scan did not defer for confirmation")
	}
	var count int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM workflow_jobs WHERE repository_id=$1 AND source_id=101`, id).Scan(&count); err != nil || count != 1 {
		t.Fatalf("shifted job deleted: count=%d err=%v", count, err)
	}
	drain(t, func() error { return e.deps.SyncActions(ctx, job, e.fence()) })
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM workflow_jobs WHERE repository_id=$1`, id).Scan(&count); err != nil || count != 102 {
		t.Fatalf("settled jobs=%d err=%v", count, err)
	}
}

type shiftJobPage struct{ after func() }

func (s shiftJobPage) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err == nil && strings.HasSuffix(req.URL.Path, "/actions/runs/1/jobs") && req.URL.Query().Get("page") == "" {
		s.after()
	}
	return resp, err
}

func TestConfirmationReopensReviewFirstSeenAfterShift(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	uid := e.signIn("alice")
	id := e.gh.AddRepo("alice", "shift", false)
	e.store(uid, id, false)
	signalActivity(t, e, id, true)
	now := time.Now().UTC().Truncate(time.Second)
	e.gh.SetPullRequests(id, fake.PullRequestFixture{ID: 5, Number: 5, Title: "p", HTMLURL: "https://example.com/5", State: "open", CreatedAt: now, UpdatedAt: now, User: fake.IssueActor{ID: 1, Login: "alice", Type: "User"}})
	if _, err := e.pool.Exec(ctx, `UPDATE activity_resources SET phase='catchup',previous_scan=ARRAY[999]::bigint[] WHERE repository_id=$1 AND resource='pull_requests'`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `INSERT INTO activity_children(repository_id,resource,parent_id,parent_number,complete,watermark) VALUES($1,'reviews',5,5,true,$2)`, id, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	job := jobs.Job{Key: fmt.Sprintf("repo:%d", id)}
	if _, ok := e.deps.SyncPullRequests(ctx, job, e.fence()).(*jobs.Defer); !ok {
		t.Fatal("pull request scan did not advance")
	}
	var complete bool
	if err := e.pool.QueryRow(ctx, `SELECT complete FROM activity_children WHERE repository_id=$1 AND resource='reviews' AND parent_id=5`, id).Scan(&complete); err != nil || complete {
		t.Fatalf("review remained complete=%t err=%v", complete, err)
	}
}

func TestMultiPageBackfillSettlesAfterTwoScans(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	uid := e.signIn("alice")
	id := e.gh.AddRepo("alice", "multi", false)
	e.store(uid, id, false)
	signalActivity(t, e, id, true)
	now := time.Now().UTC().Truncate(time.Second)
	actor := fake.IssueActor{ID: 1, Login: "alice", Type: "User"}
	issues := make([]fake.IssueFixture, 101)
	pulls := make([]fake.PullRequestFixture, 101)
	runs := make([]githubapp.WorkflowRun, 101)
	workflows := make([]githubapp.Workflow, 101)
	for i := range issues {
		issues[i] = fake.IssueFixture{ID: int64(i + 1), Number: int64(i + 1), Title: "i", State: "open", CreatedAt: now, UpdatedAt: now, User: actor}
		pulls[i] = fake.PullRequestFixture{ID: int64(i + 1001), Number: int64(i + 1001), Title: "p", HTMLURL: "https://example.com/p", State: "open", CreatedAt: now, UpdatedAt: now, User: actor}
		runs[i] = githubapp.WorkflowRun{ID: int64(i + 1), WorkflowID: 1, CreatedAt: now, UpdatedAt: now}
		workflows[i] = githubapp.Workflow{ID: int64(i + 1), Name: "ci", UpdatedAt: now}
	}
	e.gh.SetIssues(id, issues...)
	e.gh.SetPullRequests(id, pulls...)
	e.gh.SetWorkflows(id, workflows...)
	e.gh.SetWorkflowRuns(id, runs...)
	job := jobs.Job{Key: fmt.Sprintf("repo:%d", id)}
	drain(t, func() error { return e.deps.SyncIssues(ctx, job, e.fence()) })
	drain(t, func() error { return e.deps.SyncPullRequests(ctx, job, e.fence()) })
	drain(t, func() error { return e.deps.SyncActions(ctx, job, e.fence()) })
	for path, want := range map[string]int{"/issues": 4, "/pulls": 4, "/actions/workflows": 2, "/actions/runs": 4} {
		if got := e.gh.Hits("/repos/alice/multi" + path); got != want {
			t.Errorf("%s: got %d requests, want %d", path, got, want)
		}
	}
	// The confirming scan reads no unchanged issue's timeline again. Runs without a completed status are still active, so
	// each scan reads their jobs. The pre-#59 baseline on this fixture made 303 timeline and 404 jobs requests.
	for i := 1; i <= len(issues); i++ {
		for path, want := range map[string]int{
			fmt.Sprintf("/repos/alice/multi/issues/%d/timeline", i):   1,
			fmt.Sprintf("/repos/alice/multi/actions/runs/%d/jobs", i): 2,
		} {
			if got := e.gh.Hits(path); got != want {
				t.Errorf("%s: got %d requests, want %d", path, got, want)
			}
		}
	}
}

func TestDeliveryRescanDefersDestructiveReconciliation(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	uid := e.signIn("alice")
	id := e.gh.AddRepo("alice", "replay", false)
	e.store(uid, id, false)
	signalActivity(t, e, id, true)
	job := jobs.Job{Key: fmt.Sprintf("repo:%d", id)}
	run := func() error { return e.deps.SyncActions(ctx, job, e.fence()) }
	kept := githubapp.Workflow{ID: 1, Name: "kept", UpdatedAt: time.Now()}
	removed := githubapp.Workflow{ID: 2, Name: "removed", UpdatedAt: time.Now()}
	e.gh.SetWorkflows(id, kept, removed)
	drain(t, run)
	signalActivity(t, e, id, false)
	e.gh.SetWorkflows(id)
	secret := []byte("test-secret")
	handler := ingestion.WebhookHandler(ingestion.WebhookDeps{Pool: e.pool, Secret: secret})
	fence := txFence{pool: e.pool, before: func() {
		e.gh.SetWorkflows(id, kept)
		postDuringScan(t, handler, secret, "workflow_run", 1, fmt.Sprintf(`{"action":"completed","repository":{"id":%d}}`, id))
	}}
	if d, ok := e.deps.SyncActions(ctx, job, fence).(*jobs.Defer); !ok || d.Reason != "continue" {
		t.Fatal("workflow stage did not advance")
	}
	count := func(want int) {
		t.Helper()
		var got int
		if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM workflows WHERE repository_id=$1`, id).Scan(&got); err != nil || got != want {
			t.Fatalf("stored workflows=%d, want %d: %v", got, want, err)
		}
	}
	count(2)
	drain(t, run)
	count(1)
	var name string
	if err := e.pool.QueryRow(ctx, `SELECT name FROM workflows WHERE repository_id=$1`, id).Scan(&name); err != nil || name != "kept" {
		t.Fatalf("remaining workflow=%q: %v", name, err)
	}
}

func TestNextActivityPollRepairsWorkflowShiftDuringFirstBackfill(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	uid := e.signIn("alice")
	id := e.gh.AddRepo("alice", "shifted-workflow", false)
	e.store(uid, id, false)
	signalActivity(t, e, id, true)
	workflows := make([]githubapp.Workflow, 102)
	now := time.Now()
	for i := range workflows {
		workflows[i] = githubapp.Workflow{ID: int64(i + 1), Name: "ci", UpdatedAt: now}
	}
	e.gh.SetWorkflows(id, workflows...)
	job := jobs.Job{Key: fmt.Sprintf("repo:%d", id)}
	run := func() error { return e.deps.SyncActions(ctx, job, e.fence()) }
	if d, ok := run().(*jobs.Defer); !ok || d.Reason != "continue" {
		t.Fatal("first workflow page did not advance")
	}
	// Removing the first workflow moves ID 101 onto the page already fetched.
	e.gh.SetWorkflows(id, workflows[1:]...)
	drain(t, run)
	signalActivity(t, e, id, false)
	drain(t, run)
	var ids []int64
	if err := e.pool.QueryRow(ctx, `SELECT array_agg(source_id ORDER BY source_id) FROM workflows WHERE repository_id=$1`, id).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	if len(ids) != len(workflows)-1 {
		t.Fatalf("repaired listing has %d workflows, want %d", len(ids), len(workflows)-1)
	}
	for i, id := range ids {
		if id != workflows[i+1].ID {
			t.Fatalf("repaired listing at %d has workflow %d, want %d", i, id, workflows[i+1].ID)
		}
	}
}

func TestIssueEventCatchupStopsAtOverlapAndRepairsShift(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	uid := e.signIn("alice")
	id := e.gh.AddRepo("alice", "events", false)
	e.store(uid, id, false)
	signalActivity(t, e, id, true)
	job := jobs.Job{Key: fmt.Sprintf("repo:%d", id)}
	step := func() error { return e.deps.SyncIssueEvents(ctx, job, e.fence()) }
	now := time.Now().UTC()
	issue := &fake.EventIssueFixture{ID: 42, Number: 4}
	old := make([]fake.IssueEventFixture, 300)
	for i := range old {
		old[i] = fake.IssueEventFixture{ID: int64(i + 1), URL: "url", Issue: issue, Event: "renamed", CreatedAt: now.Add(-100 * 24 * time.Hour)}
	}
	const path = "/repos/alice/events/issues/events"
	checkOnePage := func(events []fake.IssueEventFixture) {
		t.Helper()
		e.gh.SetIssueEvents(id, events...)
		before := e.gh.Hits(path)
		drain(t, step)
		if got := e.gh.Hits(path) - before; got != 1 {
			t.Fatalf("took %d requests, want 1", got)
		}
	}
	checkOnePage(old) // Backfill stops at the fixed 90-day boundary.
	for i := range old {
		old[i].CreatedAt = now.Add(-time.Hour)
	}

	// GitHub returns 100 events per page. IDs deliberately run opposite to timestamps.
	recent := make([]fake.IssueEventFixture, 101)
	for i := range recent {
		recent[i] = fake.IssueEventFixture{ID: int64(500 - i), URL: "url", Event: "closed", CreatedAt: now.Add(time.Duration(i-101) * time.Second), Issue: issue}
	}
	signalActivity(t, e, id, false)
	checkOnePage(slices.Concat(old, recent[1:2]))

	e.gh.SetIssueEvents(id, slices.Concat(old, recent)...)
	signalActivity(t, e, id, false)
	if _, ok := step().(*jobs.Defer); !ok {
		t.Fatal("expected page two")
	}
	// Removing the newest event moves ID 500 from page two onto the already-read page.
	e.gh.SetIssueEvents(id, slices.Concat(old, recent[:100])...)
	if _, ok := step().(*jobs.Defer); !ok {
		t.Fatal("expected confirmation")
	}
	// Inspect fixture IDs directly because the production reads do not expose intermediate scan state.
	checkEvents := func(want int) {
		t.Helper()
		var got int
		if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM activity_issue_events WHERE repository_id=$1 AND source_id IN (500,600)`, id).Scan(&got); err != nil || got != want {
			t.Fatalf("shifted and new events=%d, want %d, err=%v", got, want, err)
		}
	}
	checkEvents(0)
	recent[100].ID = 600
	e.gh.SetIssueEvents(id, slices.Concat(old, recent)...)
	drain(t, step)
	checkEvents(2)
}
