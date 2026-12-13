package ingestion

import (
	"context"
	"testing"
	"time"

	"github.com/repoorbit/repoorbit/backend/internal/githubapp"
)

func TestChildNeedsFetch(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	fresh := childState{found: true, complete: true, version: "v1", dirty: 2, processed: 2, epoch: 1, due: now.Add(time.Hour)}
	for _, tc := range []struct {
		name    string
		change  func(*childState)
		version string
		active  bool
		epoch   int64
		want    bool
	}{
		{name: "unchanged complete parent"},
		{name: "no row", change: func(c *childState) { *c = childState{} }, want: true},
		{name: "incomplete", change: func(c *childState) { c.complete = false }, want: true},
		{name: "dirty", change: func(c *childState) { c.dirty = 3 }, want: true},
		{name: "version changed", version: "v2", want: true},
		{name: "parent still active", active: true, want: true},
		{name: "repair due now", change: func(c *childState) { c.due = now }, want: true},
		{name: "repair overdue", change: func(c *childState) { c.due = now.Add(-time.Second) }, want: true},
		{name: "forced since the last fetch", epoch: 2, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, version, epoch := fresh, "v1", int64(1)
			if tc.change != nil {
				tc.change(&c)
			}
			if tc.version != "" {
				version = tc.version
			}
			if tc.epoch != 0 {
				epoch = tc.epoch
			}
			if got := childNeedsFetch(c, version, tc.active, epoch, now); got != tc.want {
				t.Fatalf("needs fetch = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRunVersionAndActivity(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	run := githubapp.WorkflowRun{RunAttempt: 1, Status: "completed", Conclusion: "failure", UpdatedAt: at}
	for name, change := range map[string]func(*githubapp.WorkflowRun){
		"attempt":    func(r *githubapp.WorkflowRun) { r.RunAttempt = 2 },
		"status":     func(r *githubapp.WorkflowRun) { r.Status = "in_progress" },
		"conclusion": func(r *githubapp.WorkflowRun) { r.Conclusion = "success" },
		"updated_at": func(r *githubapp.WorkflowRun) { r.UpdatedAt = at.Add(time.Second) },
	} {
		other := run
		change(&other)
		if runVersion(other) == runVersion(run) {
			t.Errorf("a changed %s keeps the run version", name)
		}
	}
	same := run
	same.UpdatedAt = at.In(time.FixedZone("x", 3600))
	if runVersion(same) != runVersion(run) {
		t.Error("the time zone changes the run version")
	}
	for status, want := range map[string]bool{"completed": false, "queued": true, "in_progress": true, "waiting": true, "": true} {
		if runActive(status) != want {
			t.Errorf("runActive(%q) = %v", status, !want)
		}
	}
}

func TestJobsConfirmed(t *testing.T) {
	for _, tc := range []struct {
		name             string
		paginated        bool
		previous, listed []int64
		want             bool
	}{
		{name: "one response", listed: []int64{1}, want: true},
		{name: "one empty response", previous: []int64{1}, listed: []int64{}, want: true},
		{name: "first paginated listing", paginated: true, listed: []int64{1, 2}},
		{name: "repeated paginated listing", paginated: true, previous: []int64{1, 2}, listed: []int64{1, 2}, want: true},
		{name: "shifted paginated listing", paginated: true, previous: []int64{1, 2}, listed: []int64{1, 3}},
	} {
		if got := jobsConfirmed(tc.paginated, tc.previous, tc.listed); got != tc.want {
			t.Errorf("%s: confirmed = %v", tc.name, got)
		}
	}
}

// The commit records what was read before the fetch, never the row's current dirty generation.
func TestChildPlanCommitKeepsSnapshot(t *testing.T) {
	plan := childPlan{epoch: 4, now: time.Now(), due: time.Now().Add(time.Hour), states: map[int64]childState{7: {dirty: 12}}}
	row := plan.commit(1, childRunJobs, 7, 3, "v", true, []int64{})
	if row.ProcessedGeneration != 12 || row.RepairEpoch != 4 || !row.RepairDueAt.Time.Equal(plan.due) || !row.FetchedAt.Time.Equal(plan.now) {
		t.Fatalf("row = %+v", row)
	}
}

type countingDelivery struct {
	DeliverySource
	created time.Time
	calls   *int
}

func (f countingDelivery) FetchWorkflowRuns(context.Context, string, string, string) ([]githubapp.WorkflowRun, string, error) {
	return []githubapp.WorkflowRun{{ID: 1, Status: "completed", CreatedAt: f.created, UpdatedAt: f.created}}, "", nil
}
func (f countingDelivery) FetchWorkflowJobs(context.Context, string, string, int64, string) ([]githubapp.WorkflowJob, string, error) {
	*f.calls++
	return nil, "", nil
}
func (f countingDelivery) FetchDeployments(context.Context, string, string, string) ([]githubapp.Deployment, string, error) {
	return []githubapp.Deployment{{ID: 1, CreatedAt: f.created, UpdatedAt: f.created}}, "", nil
}
func (f countingDelivery) FetchDeploymentStatuses(context.Context, string, string, int64) ([]githubapp.DeploymentStatus, error) {
	*f.calls++
	return nil, nil
}

// A skipped parent has no entry in the page's results, which the commit keeps apart from an empty listing.
func TestDeliveryPageSkipsUnchangedParents(t *testing.T) {
	now := time.Now().UTC()
	calls := 0
	fetcher := countingDelivery{created: now, calls: &calls}
	versions := map[string]string{
		childRunJobs:            runVersion(githubapp.WorkflowRun{Status: "completed", UpdatedAt: now}),
		childDeploymentStatuses: timeVersion(now),
	}
	for _, stillActive := range []bool{false, true} {
		plan := func(_ context.Context, resource string, ids []int64) (childPlan, error) {
			p := childPlan{now: now, states: map[int64]childState{1: {found: true, complete: true, version: versions[resource], due: now.Add(time.Hour)}}}
			if resource == childDeploymentStatuses {
				p.stillActive = map[int64]bool{1: stillActive}
			}
			return p, nil
		}
		for _, stage := range []string{"runs", "deployments"} {
			calls = 0
			page, err := fetchDeliveryPage(context.Background(), NewChildPool(2, 8), fetcher, plan, "", "a/b", stage, "", now.Add(-time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			want := 0
			if stillActive && stage == "deployments" {
				want = 1
			}
			if got := len(page.jobs) + len(page.statuses); calls != want || got != want {
				t.Fatalf("%s active=%v: calls=%d entries=%d, want %d", stage, stillActive, calls, got, want)
			}
		}
	}
}
