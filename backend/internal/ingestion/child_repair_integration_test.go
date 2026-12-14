//go:build integration

package ingestion_test

import (
	"context"
	"crypto/rsa"
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/repoorbit/repoorbit/backend/internal/githubapp"
	"github.com/repoorbit/repoorbit/backend/internal/githubapp/fake"
	"github.com/repoorbit/repoorbit/backend/internal/ingestion"
	"github.com/repoorbit/repoorbit/backend/internal/jobs"
	"github.com/repoorbit/repoorbit/backend/internal/testutil"
)

type requestCounter struct {
	mu     sync.Mutex
	counts map[string]int
}

func (c *requestCounter) RoundTrip(req *http.Request) (*http.Response, error) {
	if path := req.URL.Path; strings.HasPrefix(path, "/repos/") {
		c.mu.Lock()
		c.counts[path[strings.LastIndex(path, "/")+1:]]++
		c.counts["total"]++
		c.mu.Unlock()
	}
	return http.DefaultTransport.RoundTrip(req)
}

func (c *requestCounter) take() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.counts
	c.counts = map[string]int{}
	return out
}

type childRepo struct {
	*env
	id       int64
	name     string
	job      jobs.Job
	requests *requestCounter
}

func newChildRepo(t *testing.T, name string) *childRepo {
	t.Helper()
	e := setup(t)
	uid := e.signIn("alice")
	id := e.gh.AddRepo("alice", name, false)
	e.store(uid, id, false)
	signalActivity(t, e, id, true)
	requests := &requestCounter{counts: map[string]int{}}
	e.ghc.HTTP.Transport = requests
	return &childRepo{env: e, id: id, name: name, job: jobs.Job{Key: fmt.Sprintf("repo:%d", id)}, requests: requests}
}

func (r *childRepo) poll() {
	r.t.Helper()
	ctx := context.Background()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := ingestion.PollActivity(ctx, tx, r.id, time.Now()); err != nil {
		r.t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		r.t.Fatal(err)
	}
}

func (r *childRepo) syncActions() {
	r.t.Helper()
	drain(r.t, func() error { return r.deps.SyncActions(context.Background(), r.job, r.fence()) })
}

func (r *childRepo) syncDeployments() {
	r.t.Helper()
	drain(r.t, func() error { return r.deps.SyncDeployments(context.Background(), r.job, r.fence()) })
}

func (r *childRepo) syncIssues() {
	r.t.Helper()
	drain(r.t, func() error { return r.deps.SyncIssues(context.Background(), r.job, r.fence()) })
}

func (r *childRepo) scalar(query string, args ...any) (n int64) {
	r.t.Helper()
	if err := r.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func (r *childRepo) exec(query string, args ...any) {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(), query, args...); err != nil {
		r.t.Fatal(err)
	}
}

func crossReference(repo string, pr int64, at time.Time) fake.TimelineEventFixture {
	link := fake.TimelineEventFixture{Event: "cross-referenced", CreatedAt: at}
	link.Source.Issue.Number = pr
	link.Source.Issue.URL = fmt.Sprintf("https://api.github.com/repos/alice/%s/issues/%d", repo, pr)
	link.Source.Issue.PullRequest = &struct{}{}
	return link
}

func TestRoutineCatchUpRefetchesNoUnchangedChildren(t *testing.T) {
	r := newChildRepo(t, "warm")
	now := time.Now().UTC().Truncate(time.Second)
	actor := fake.IssueActor{ID: 1, Login: "alice", Type: "User"}
	issues := make([]fake.IssueFixture, 101)
	runs := make([]githubapp.WorkflowRun, 101)
	for i := range issues {
		n := int64(i + 1)
		issues[i] = fake.IssueFixture{ID: n, Number: n, Title: "i", State: "open", CreatedAt: now, UpdatedAt: now, User: actor}
		runs[i] = githubapp.WorkflowRun{ID: n, WorkflowID: 1, Status: "completed", Conclusion: "success", CreatedAt: now, UpdatedAt: now}
	}
	r.gh.SetIssues(r.id, issues...)
	r.gh.SetWorkflows(r.id, githubapp.Workflow{ID: 1, Name: "ci", UpdatedAt: now})
	r.gh.SetWorkflowRuns(r.id, runs...)
	for _, run := range runs {
		r.gh.SetWorkflowJobs(r.id, run.ID, githubapp.WorkflowJob{ID: 1000 + run.ID, RunID: run.ID, Name: "test", Status: "completed", CreatedAt: now})
	}
	r.gh.SetDeployments(r.id, githubapp.Deployment{ID: 4, Environment: "production", CreatedAt: now, UpdatedAt: now})
	r.gh.SetDeploymentStatuses(r.id, 4, githubapp.DeploymentStatus{ID: 5, State: "success", CreatedAt: now, UpdatedAt: now})

	r.syncActions()
	r.syncDeployments()
	r.syncIssues()
	cold := r.requests.take()
	if cold["jobs"] != 101 || cold["statuses"] != 1 || cold["timeline"] != 101 {
		t.Fatalf("cold requests = %v", cold)
	}

	r.poll()
	r.syncActions()
	r.syncDeployments()
	r.syncIssues()
	warm := r.requests.take()
	if warm["jobs"] != 0 || warm["statuses"] != 0 || warm["timeline"] != 0 {
		t.Fatalf("warm child requests = %v", warm)
	}
	if warm["runs"] != 4 {
		t.Fatalf("run pages = %d, want two passes of two pages", warm["runs"])
	}
	if warm["total"]*5 > cold["total"] {
		t.Fatalf("warm requests %d are not 80%% below cold %d", warm["total"], cold["total"])
	}
	if jobsStored := r.scalar(`SELECT count(*) FROM workflow_jobs WHERE repository_id=$1`, r.id); jobsStored != 101 {
		t.Fatalf("jobs stored = %d", jobsStored)
	}
	if n := r.scalar(`SELECT count(*) FROM deployments WHERE repository_id=$1 AND state='success'`, r.id); n != 1 {
		t.Fatalf("deployment state lost: %d", n)
	}
	if n := r.scalar(`SELECT count(*) FROM activity_resources WHERE repository_id=$1 AND resource IN ('actions','deployments','issues') AND phase='current'`, r.id); n != 3 {
		t.Fatalf("converged streams = %d", n)
	}
}

func TestRunAttemptAndRepairWindowReplaceJobs(t *testing.T) {
	r := newChildRepo(t, "attempts")
	now := time.Now().UTC().Truncate(time.Second)
	run := githubapp.WorkflowRun{ID: 2, WorkflowID: 1, RunAttempt: 1, Status: "completed", Conclusion: "failure", CreatedAt: now, UpdatedAt: now}
	job := func(id int64) githubapp.WorkflowJob {
		return githubapp.WorkflowJob{ID: id, RunID: 2, Name: "test", Status: "completed", CreatedAt: now}
	}
	r.gh.SetWorkflows(r.id, githubapp.Workflow{ID: 1, Name: "ci", UpdatedAt: now})
	r.gh.SetWorkflowRuns(r.id, run)
	r.gh.SetWorkflowJobs(r.id, 2, job(3))
	r.syncActions()
	r.requests.take()
	stored := func() (ids string) {
		t.Helper()
		if err := r.pool.QueryRow(context.Background(), `SELECT coalesce(string_agg(source_id::text, ',' ORDER BY source_id), '') FROM workflow_jobs WHERE repository_id=$1`, r.id).Scan(&ids); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	catchUp := func(wantRequests int, wantJobs string) {
		t.Helper()
		r.poll()
		r.syncActions()
		if got := r.requests.take()["jobs"]; got != wantRequests || stored() != wantJobs {
			t.Fatalf("job requests=%d stored=%q, want %d %q", got, stored(), wantRequests, wantJobs)
		}
	}

	run.RunAttempt = 2
	r.gh.SetWorkflowRuns(r.id, run)
	r.gh.SetWorkflowJobs(r.id, 2, job(4))
	catchUp(1, "4")
	if n := r.scalar(`SELECT run_attempt FROM workflow_runs WHERE repository_id=$1 AND source_id=2`, r.id); n != 2 {
		t.Fatalf("run_attempt = %d", n)
	}

	r.gh.SetWorkflowJobs(r.id, 2)
	catchUp(0, "4")
	r.exec(`UPDATE activity_children SET repair_due_at=now()-interval '1 second' WHERE repository_id=$1 AND resource='actions_jobs'`, r.id)
	catchUp(1, "")
}

func TestIssueSweepRepairsTimelinesCatchUpNoLongerLists(t *testing.T) {
	r := newChildRepo(t, "sweep")
	now := time.Now().UTC().Truncate(time.Second)
	actor := fake.IssueActor{ID: 1, Login: "alice", Type: "User"}
	issues := make([]fake.IssueFixture, 150)
	for i := range issues {
		n := int64(i + 1)
		issues[i] = fake.IssueFixture{ID: n, Number: n, Title: "i", State: "open", HTMLURL: "url", CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour), User: actor}
	}
	issues[0].UpdatedAt = now
	issues[1].CreatedAt, issues[1].UpdatedAt = now.Add(-120*24*time.Hour), now.Add(-120*24*time.Hour)
	r.gh.SetIssues(r.id, issues...)
	r.syncIssues()
	if got := r.requests.take(); got["issues"] != 4 || got["timeline"] != 150 {
		t.Fatalf("backfill requests = %v", got)
	}
	links := func(issue int64) int64 {
		t.Helper()
		return r.scalar(`SELECT count(*) FROM issue_pull_request_links WHERE repository_id=$1 AND issue_number=$2`, r.id, issue)
	}

	r.gh.SetIssueTimeline(r.id, 2, crossReference(r.name, 7, now))
	r.poll()
	r.syncIssues()
	if got := r.requests.take(); got["issues"] != 1 || got["timeline"] != 0 || links(2) != 0 {
		t.Fatalf("warm requests = %v links=%d", got, links(2))
	}
	if n := r.scalar(`SELECT count(*) FROM activity_issues WHERE repository_id=$1`, r.id); n != 150 {
		t.Fatalf("stored issues = %d", n)
	}

	r.exec(`DELETE FROM activity_children WHERE repository_id=$1 AND resource='issue_timelines' AND parent_id=3`, r.id)
	r.poll()
	r.syncIssues()
	if got := r.requests.take()["timeline"]; got != 1 {
		t.Fatalf("missing child repairs = %d, want 1", got)
	}

	r.exec(`UPDATE activity_children SET repair_due_at=now()-interval '1 second' WHERE repository_id=$1 AND resource='issue_timelines' AND parent_id=2`, r.id)
	r.poll()
	r.syncIssues()
	if got := r.requests.take(); got["timeline"] != 1 || links(2) != 1 {
		t.Fatalf("due repair requests = %v links=%d", got, links(2))
	}

	r.gh.SetIssueTimeline(r.id, 150, crossReference(r.name, 8, now))
	signalActivity(t, r.env, r.id, false)
	r.syncIssues()
	if got := r.requests.take(); got["timeline"] != 150 || links(150) != 1 || links(2) != 1 {
		t.Fatalf("forced repair requests = %v links=%d,%d", got, links(150), links(2))
	}
	if n := r.scalar(`SELECT count(*) FROM activity_resources WHERE repository_id=$1 AND resource='issues' AND phase='current' AND cursor=''`, r.id); n != 1 {
		t.Fatal("sweep did not finish")
	}
}

func TestDeploymentStatusWebhookRepairsTargetAndSiblings(t *testing.T) {
	r := newChildRepo(t, "deploys")
	now := time.Now().UTC().Truncate(time.Second)
	dep := func(id int64, environment string) githubapp.Deployment {
		return githubapp.Deployment{ID: id, Environment: environment, CreatedAt: now, UpdatedAt: now}
	}
	status := func(id int64, state string) githubapp.DeploymentStatus {
		return githubapp.DeploymentStatus{ID: id, State: state, CreatedAt: now, UpdatedAt: now}
	}
	r.gh.SetDeployments(r.id, dep(4, "production"), dep(6, "staging"))
	r.gh.SetDeploymentStatuses(r.id, 4, status(40, "success"))
	r.gh.SetDeploymentStatuses(r.id, 6, status(60, "success"))
	r.syncDeployments()
	r.requests.take()

	r.gh.SetDeployments(r.id, dep(7, "production"), dep(4, "production"), dep(6, "staging"))
	r.gh.SetDeploymentStatuses(r.id, 7, status(70, "success"))
	r.gh.SetDeploymentStatuses(r.id, 4, status(40, "success"), status(41, "inactive"))
	secret := []byte("test-secret")
	handler := ingestion.WebhookHandler(ingestion.WebhookDeps{Pool: r.pool, Secret: secret})
	body := fmt.Sprintf(`{"action":"created","repository":{"id":%d},"deployment":{"id":7,"environment":"production"}}`, r.id)
	postDuringScan(t, handler, secret, "deployment_status", 1, body)
	dirty := func(id int64) int64 {
		t.Helper()
		return r.scalar(`SELECT coalesce((SELECT dirty_generation-processed_generation FROM activity_children WHERE repository_id=$1 AND resource='deployment_statuses' AND parent_id=$2), 0)`, r.id, id)
	}
	if dirty(7) != 1 || dirty(4) != 1 || dirty(6) != 0 {
		t.Fatalf("dirty target=%d sibling=%d other environment=%d", dirty(7), dirty(4), dirty(6))
	}
	r.syncDeployments()
	if got := r.requests.take()["statuses"]; got != 2 {
		t.Fatalf("status requests = %d, want the target and its sibling", got)
	}
	if n := r.scalar(`SELECT count(*) FROM deployments WHERE repository_id=$1 AND ((source_id=4 AND state='inactive') OR (source_id IN (6,7) AND state='success'))`, r.id); n != 3 {
		t.Fatalf("states matched = %d", n)
	}

	r.exec(`UPDATE activity_children SET dirty_generation=12 WHERE repository_id=$1 AND resource='deployment_statuses' AND parent_id=4`, r.id)
	r.poll()
	var once sync.Once
	fence := txFence{pool: r.pool, before: func() {
		once.Do(func() {
			postDuringScan(t, handler, secret, "deployment_status", 2, fmt.Sprintf(`{"repository":{"id":%d},"deployment":{"id":4}}`, r.id))
		})
	}}
	if d, ok := r.deps.SyncDeployments(context.Background(), r.job, fence).(*jobs.Defer); !ok || d.Reason != "continue" {
		t.Fatal("deployment page did not commit")
	}
	generations := func() (dirtyGen, processed int64) {
		t.Helper()
		if err := r.pool.QueryRow(context.Background(), `SELECT dirty_generation,processed_generation FROM activity_children WHERE repository_id=$1 AND resource='deployment_statuses' AND parent_id=4`, r.id).Scan(&dirtyGen, &processed); err != nil {
			t.Fatal(err)
		}
		return
	}
	if dirtyGen, processed := generations(); dirtyGen != 13 || processed != 12 {
		t.Fatalf("dirty=%d processed=%d, want 13 and 12", dirtyGen, processed)
	}
	r.syncDeployments()
	if dirtyGen, processed := generations(); dirtyGen != 13 || processed != 13 {
		t.Fatalf("replay left dirty=%d processed=%d", dirtyGen, processed)
	}
}

func TestCleanupPurgesChildRepairRows(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `INSERT INTO repositories(id,name,description,is_private) VALUES(70,'a/b','',true);
INSERT INTO activity_children(repository_id,resource,parent_id,parent_number) VALUES(70,'actions_jobs',1,1),(70,'deployment_statuses',2,2),(70,'issue_timelines',3,3);
INSERT INTO activity_cleanup(repository_id) VALUES(70)`); err != nil {
		t.Fatal(err)
	}
	e.deps.Inventory = &inventories{results: []map[int64][]int64{{}, {}}}
	e.deps.AppKey = &rsa.PrivateKey{}
	if err := e.deps.CleanupPrivate(ctx, jobs.Job{Key: "repo:70"}, e.fence()); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM activity_children WHERE repository_id=70`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("child rows left=%d err=%v", left, err)
	}
}

func TestChildRepairMigrationBackfillsIssueTimelines(t *testing.T) {
	ctx := context.Background()
	dbURL, pool := testutil.Database(t)
	db, err := sql.Open("pgx", dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = pool.Exec(ctx, `INSERT INTO repositories(id,name,description) VALUES(71,'a/c','');
INSERT INTO activity_resources(repository_id,resource,boundary,phase,cursor) VALUES(71,'issues',now(),'catchup','t:700')`); err != nil {
		t.Fatal(err)
	}
	if err = goose.DownToContext(ctx, db, "migrations", 22); err != nil {
		t.Fatal(err)
	}
	var cursor string
	if err = pool.QueryRow(ctx, `SELECT cursor FROM activity_resources WHERE repository_id=71 AND resource='issues'`).Scan(&cursor); err != nil || cursor != "" {
		t.Fatalf("rollback cursor=%q err=%v", cursor, err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO repositories(id,name,description) VALUES(70,'a/b','');
INSERT INTO activity_issues(source_id,repository_id,number,title,state,html_url,created_at,updated_at) VALUES(700,70,1,'i','open','u',now(),now())`); err != nil {
		t.Fatal(err)
	}
	if err = goose.UpContext(ctx, db, "migrations"); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM activity_children WHERE repository_id=70 AND resource='issue_timelines' AND parent_id=700 AND parent_number=1 AND NOT complete`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("timeline rows=%d err=%v", rows, err)
	}
}

func TestChangingJobPagesNeedAnotherPass(t *testing.T) {
	r := newChildRepo(t, "changing-jobs")
	now := time.Now().UTC().Truncate(time.Second)
	r.gh.SetWorkflows(r.id, githubapp.Workflow{ID: 1, Name: "ci", UpdatedAt: now})
	r.gh.SetWorkflowRuns(r.id, githubapp.WorkflowRun{ID: 2, WorkflowID: 1, Status: "completed", CreatedAt: now, UpdatedAt: now})
	list := make([]githubapp.WorkflowJob, 102)
	for i := range list {
		list[i] = githubapp.WorkflowJob{ID: int64(i + 1), RunID: 2, Name: "test", Status: "completed", CreatedAt: now}
	}
	r.gh.SetWorkflowJobs(r.id, 2, list...)
	drain(t, func() error {
		err := r.deps.SyncActions(context.Background(), r.job, r.fence())
		if r.requests.take()["jobs"] > 0 {
			r.gh.SetWorkflowJobs(r.id, 2, list[:101]...)
		}
		return err
	})
	if n := r.scalar("SELECT count(*) FROM workflow_jobs WHERE repository_id=$1", r.id); n != 101 {
		t.Fatalf("stored %d jobs after convergence, want 101", n)
	}
}

func TestRefreshDuringDeploymentFetch(t *testing.T) {
	r := newChildRepo(t, "refresh-deploy")
	now := time.Now().UTC().Truncate(time.Second)
	r.gh.SetDeployments(r.id, githubapp.Deployment{ID: 4, Environment: "prod", CreatedAt: now, UpdatedAt: now})
	r.gh.SetDeploymentStatuses(r.id, 4, githubapp.DeploymentStatus{ID: 5, State: "success", CreatedAt: now, UpdatedAt: now})
	r.syncDeployments()
	r.requests.take()
	r.poll()
	var once sync.Once
	fence := txFence{pool: r.pool, before: func() { once.Do(func() { signalActivity(t, r.env, r.id, false) }) }}
	drain(t, func() error { return r.deps.SyncDeployments(context.Background(), r.job, fence) })
	if n := r.requests.take()["statuses"]; n != 1 {
		t.Fatalf("refresh made %d status requests, want 1", n)
	}
}

func TestRepeatedRefreshCoalescesWithoutAbortingInFlightScan(t *testing.T) {
	r := newChildRepo(t, "coalesce-refresh")
	now := time.Now().UTC().Truncate(time.Second)
	r.gh.SetDeployments(r.id, githubapp.Deployment{ID: 4, Environment: "prod", CreatedAt: now, UpdatedAt: now})
	r.gh.SetDeploymentStatuses(r.id, 4, githubapp.DeploymentStatus{ID: 5, State: "success", CreatedAt: now, UpdatedAt: now})
	r.syncDeployments()
	r.requests.take()

	signalActivity(t, r.env, r.id, false)
	var once sync.Once
	fence := txFence{pool: r.pool, before: func() { once.Do(func() { signalActivity(t, r.env, r.id, false) }) }}
	if err := r.deps.SyncDeployments(context.Background(), r.job, fence); func() bool {
		d, ok := err.(*jobs.Defer)
		return !ok || d.Reason != "continue"
	}() {
		t.Fatalf("SyncDeployments = %v, want continue defer", err)
	}
	if n := r.requests.take()["statuses"]; n != 1 {
		t.Fatalf("coalesced refresh made %d status requests, want 1", n)
	}
	var phase string
	var epoch int64
	var pending bool
	if err := r.pool.QueryRow(context.Background(), `SELECT phase, repair_epoch, repair_pending FROM activity_resources WHERE repository_id=$1 AND resource='deployments'`, r.id).Scan(&phase, &epoch, &pending); err != nil {
		t.Fatal(err)
	}
	if phase != "current" || epoch != 1 || pending {
		t.Fatalf("deployments state = (%q, epoch=%d, pending=%v), want ('current', epoch=1, pending=false)", phase, epoch, pending)
	}
}

func TestActiveDeploymentRefetchesStatusWithoutUpdatedAtChange(t *testing.T) {
	r := newChildRepo(t, "active-deploy")
	now := time.Now().UTC().Truncate(time.Second)
	r.gh.SetDeployments(r.id, githubapp.Deployment{ID: 4, Environment: "prod", CreatedAt: now, UpdatedAt: now})
	r.gh.SetDeploymentStatuses(r.id, 4, githubapp.DeploymentStatus{ID: 5, State: "in_progress", CreatedAt: now, UpdatedAt: now})
	r.syncDeployments()
	r.requests.take()

	var initialState string
	if err := r.pool.QueryRow(context.Background(), `SELECT state FROM deployments WHERE repository_id=$1 AND source_id=4`, r.id).Scan(&initialState); err != nil || initialState != "in_progress" {
		t.Fatalf("initial state = %q err=%v, want in_progress", initialState, err)
	}

	r.gh.SetDeploymentStatuses(r.id, 4,
		githubapp.DeploymentStatus{ID: 5, State: "in_progress", CreatedAt: now, UpdatedAt: now},
		githubapp.DeploymentStatus{ID: 6, State: "success", CreatedAt: now.Add(time.Minute), UpdatedAt: now.Add(time.Minute)},
	)
	r.poll()
	r.syncDeployments()
	if n := r.requests.take()["statuses"]; n != 1 {
		t.Fatalf("active deployment poll made %d status requests, want 1", n)
	}
	var finalState string
	if err := r.pool.QueryRow(context.Background(), `SELECT state FROM deployments WHERE repository_id=$1 AND source_id=4`, r.id).Scan(&finalState); err != nil || finalState != "success" {
		t.Fatalf("final state = %q err=%v, want success", finalState, err)
	}
}
