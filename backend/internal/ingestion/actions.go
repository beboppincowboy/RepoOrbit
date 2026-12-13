package ingestion

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/repoorbit/repoorbit/backend/internal/db"
	"github.com/repoorbit/repoorbit/backend/internal/githubapp"
	"github.com/repoorbit/repoorbit/backend/internal/jobs"
)

// runJobs is one run's job listing; paginated says it took more than one response.
type runJobs struct {
	jobs      []githubapp.WorkflowJob
	paginated bool
}

type deliveryPage struct {
	workflows        []githubapp.Workflow
	runs             []githubapp.WorkflowRun
	jobs             map[int64]runJobs // only the runs whose jobs were fetched
	deployments      []githubapp.Deployment
	statuses         map[int64][]githubapp.DeploymentStatus // only the deployments whose statuses were fetched
	plan             childPlan
	next             string
	permissionDenied bool
	jobsPaginated    bool
}

func (d *Deps) SyncActions(ctx context.Context, job jobs.Job, fence jobs.ClaimFence) error {
	return d.syncDelivery(ctx, job, fence, "actions")
}
func (d *Deps) SyncDeployments(ctx context.Context, job jobs.Job, fence jobs.ClaimFence) error {
	return d.syncDelivery(ctx, job, fence, "deployments")
}

func (d *Deps) syncDelivery(ctx context.Context, job jobs.Job, fence jobs.ClaimFence, resource string) (result error) {
	defer func() {
		code, ok := activityFailureCode(result)
		if !ok {
			return
		}
		repoID, err := parseRepoKey(job.Key)
		if err != nil {
			return
		}
		recordFailureCode(ctx, fence, `UPDATE activity_resources SET last_error_code=$3 WHERE repository_id=$1 AND resource=$2`, repoID, resource, code)
	}()
	repoID, err := parseRepoKey(job.Key)
	if err != nil {
		return jobs.Permanent(err)
	}
	var phase, cursor string
	var generation int64
	var boundary time.Time
	err = d.Pool.QueryRow(ctx, `SELECT phase,cursor,generation,boundary FROM activity_resources WHERE repository_id=$1 AND resource=$2`, repoID, resource).Scan(&phase, &cursor, &generation, &boundary)
	if errors.Is(err, pgx.ErrNoRows) || phase == "current" {
		return nil
	}
	if err != nil {
		return err
	}
	stage, query := "deployments", cursor
	if resource == "actions" {
		stage = "workflows"
		if strings.HasPrefix(cursor, "r:") {
			stage = "runs"
			query = strings.TrimPrefix(cursor, "r:")
		} else {
			query = strings.TrimPrefix(cursor, "w:")
		}
	}
	started := d.Clock.Now()
	committed, denied := false, false
	err = withEvidencePage(ctx, d, job, fence, repoID, func(ctx context.Context, token string, repo githubapp.Repo) (deliveryPage, error) {
		p, fetchErr := fetchDeliveryPage(ctx, d.childPool(), d.Delivery, d.childPlanner(repoID), token, repo.FullName, stage, query, boundary)
		if fetchErr == nil && p.next != "" && p.next == query {
			fetchErr = errors.New("cyclic delivery pagination")
		}
		if errors.Is(fetchErr, githubapp.ErrPermissionDenied) {
			return deliveryPage{permissionDenied: true}, nil
		}
		return p, fetchErr
	}, func(tx pgx.Tx, p deliveryPage) error {
		var storedPhase, storedCursor string
		var storedGeneration int64
		var replayRequested bool
		err := tx.QueryRow(ctx, `SELECT phase,cursor,generation,rescan_requested FROM activity_resources WHERE repository_id=$1 AND resource=$2 FOR UPDATE`, repoID, resource).Scan(&storedPhase, &storedCursor, &storedGeneration, &replayRequested)
		if errors.Is(err, pgx.ErrNoRows) {
			return errRace
		}
		if err != nil {
			return err
		}
		if storedPhase != phase || storedCursor != cursor || storedGeneration != generation {
			return errRace
		}
		committed = true
		if p.permissionDenied {
			denied = true
			_, err = tx.Exec(ctx, `UPDATE activity_resources SET phase='current',rescan_requested=false,page=1,cursor='',scan_started_at=NULL,previous_scan=NULL,current_scan='{}',watermark=NULL,last_error_code=$3 WHERE repository_id=$1 AND resource=$2`, repoID, resource, CodePermissionDenied)
			return err
		}
		ids, err := commitDeliveryStage(ctx, tx, repoID, stage, boundary, p)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE activity_resources SET scan_started_at=COALESCE(scan_started_at,$3),current_scan=ARRAY(SELECT DISTINCT x FROM unnest(current_scan || $4::bigint[]) x ORDER BY x),last_error_code=NULL WHERE repository_id=$1 AND resource=$2`, repoID, resource, started, ids)
		if err != nil {
			return err
		}
		if p.next != "" {
			next := p.next
			if resource == "actions" {
				if stage == "workflows" {
					next = "w:" + next
				} else {
					next = "r:" + next
				}
			}
			_, err = tx.Exec(ctx, `UPDATE activity_resources SET page=page+1,cursor=$3 WHERE repository_id=$1 AND resource=$2`, repoID, resource, next)
			return err
		}
		stable, err := db.New(tx).IsActivityScanStable(ctx, db.IsActivityScanStableParams{Workflows: stage == "workflows", RepositoryID: repoID, Resource: resource, SinglePage: (stage != "runs" && cursor == "") || (stage == "runs" && query == "" && !p.jobsPaginated)})
		if err != nil {
			return err
		}
		if !stable {
			next := ""
			if resource == "actions" && stage == "runs" {
				next = "r:"
			}
			_, err = tx.Exec(ctx, `UPDATE activity_resources SET previous_scan=current_scan,current_scan='{}',page=1,cursor=$3 WHERE repository_id=$1 AND resource=$2`, repoID, resource, next)
			return err
		}
		// A webhook during this traversal makes absence provisional until the replay.
		if !replayRequested {
			if err := reconcileDeliveryStage(ctx, tx, repoID, stage, boundary); err != nil {
				return err
			}
		}
		if stage == "workflows" {
			_, err = tx.Exec(ctx, `UPDATE activity_resources SET cursor='r:',page=1,previous_scan=NULL,current_scan='{}' WHERE repository_id=$1 AND resource=$2`, repoID, resource)
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE activity_resources SET phase=CASE WHEN rescan_requested THEN 'catchup' ELSE 'current' END,rescan_requested=false,watermark=scan_started_at,last_success_at=$3,cursor='',page=1,previous_scan=NULL,current_scan='{}',scan_started_at=NULL WHERE repository_id=$1 AND resource=$2`, repoID, resource, d.Clock.Now())
		return err
	})
	if err != nil || !committed || denied {
		return err
	}
	return &jobs.Defer{RetryAt: d.Clock.Now(), Reason: "continue"}
}

func fetchDeliveryPage(ctx context.Context, pool *ChildPool, fetcher DeliverySource, plan childPlanner, token, fullName, stage, query string, boundary time.Time) (deliveryPage, error) {
	var p deliveryPage
	var err error
	switch stage {
	case "workflows":
		p.workflows, p.next, err = fetcher.FetchWorkflows(ctx, token, fullName, query)
		return p, err
	case "runs":
		p.runs, p.next, err = fetcher.FetchWorkflowRuns(ctx, token, fullName, query)
		if err != nil {
			return p, err
		}
		// Newest first: once a page reaches past the boundary, later pages hold nothing to keep.
		if n := len(p.runs); n > 0 && p.runs[n-1].CreatedAt.Before(boundary) {
			p.next = ""
		}
		var ids []int64
		for _, run := range p.runs {
			if !run.CreatedAt.Before(boundary) {
				ids = append(ids, run.ID)
			}
		}
		if p.plan, err = plan(ctx, childRunJobs, ids); err != nil {
			return p, err
		}
		var due []githubapp.WorkflowRun
		for _, run := range p.runs {
			if !run.CreatedAt.Before(boundary) && p.plan.needs(run.ID, runVersion(run), runActive(run.Status)) {
				due = append(due, run)
			}
		}
		p.jobs, p.jobsPaginated, err = fetchWorkflowJobsForRuns(ctx, pool, fetcher, token, fullName, due)
		return p, err
	default:
		p.deployments, p.next, err = fetcher.FetchDeployments(ctx, token, fullName, query)
		if err != nil {
			return p, err
		}
		if n := len(p.deployments); n > 0 && p.deployments[n-1].CreatedAt.Before(boundary) {
			p.next = ""
		}
		var ids []int64
		for _, dep := range p.deployments {
			if !dep.CreatedAt.Before(boundary) {
				ids = append(ids, dep.ID)
			}
		}
		if p.plan, err = plan(ctx, childDeploymentStatuses, ids); err != nil {
			return p, err
		}
		var due []githubapp.Deployment
		for _, dep := range p.deployments {
			if !dep.CreatedAt.Before(boundary) && p.plan.needs(dep.ID, timeVersion(dep.UpdatedAt), false) {
				due = append(due, dep)
			}
		}
		p.statuses, err = fetchDeploymentStatusesForPage(ctx, pool, fetcher, token, fullName, due)
		return p, err
	}
}

func fetchWorkflowJobsForRuns(ctx context.Context, pool *ChildPool, fetcher DeliverySource, token, fullName string, runs []githubapp.WorkflowRun) (map[int64]runJobs, bool, error) {
	results, err := mapChildren(ctx, pool, runs, func(ctx context.Context, run githubapp.WorkflowRun) (runJobs, error) {
		var out runJobs
		cursor := ""
		seen := map[string]bool{}
		for {
			items, next, err := fetcher.FetchWorkflowJobs(ctx, token, fullName, run.ID, cursor)
			if err != nil {
				return runJobs{}, err
			}
			out.jobs = append(out.jobs, items...)
			if next == "" {
				return out, nil
			}
			out.paginated = true
			if seen[next] {
				return runJobs{}, errors.New("cyclic job pagination")
			}
			seen[next] = true
			cursor = next
		}
	})
	if err != nil {
		return nil, false, err
	}
	jobsByRun := make(map[int64]runJobs, len(runs))
	paginated := false
	for i, result := range results {
		jobsByRun[runs[i].ID] = result
		paginated = paginated || result.paginated
	}
	return jobsByRun, paginated, nil
}

func fetchDeploymentStatusesForPage(ctx context.Context, pool *ChildPool, fetcher DeliverySource, token, fullName string, deployments []githubapp.Deployment) (map[int64][]githubapp.DeploymentStatus, error) {
	results, err := mapChildren(ctx, pool, deployments, func(ctx context.Context, dep githubapp.Deployment) ([]githubapp.DeploymentStatus, error) {
		return fetcher.FetchDeploymentStatuses(ctx, token, fullName, dep.ID)
	})
	if err != nil {
		return nil, err
	}
	statuses := make(map[int64][]githubapp.DeploymentStatus, len(deployments))
	for i, dep := range deployments {
		statuses[dep.ID] = results[i]
	}
	return statuses, nil
}

func commitDeliveryStage(ctx context.Context, tx pgx.Tx, repoID int64, stage string, boundary time.Time, p deliveryPage) ([]int64, error) {
	switch stage {
	case "workflows":
		return commitWorkflows(ctx, tx, repoID, p.workflows)
	case "runs":
		return commitWorkflowRuns(ctx, tx, repoID, boundary, p.runs, p.jobs, p.plan)
	default:
		return commitDeployments(ctx, tx, repoID, boundary, p.deployments, p.statuses, p.plan)
	}
}

func commitWorkflows(ctx context.Context, tx pgx.Tx, repoID int64, workflows []githubapp.Workflow) ([]int64, error) {
	ids := make([]int64, 0, len(workflows))
	for _, v := range workflows {
		if v.ID <= 0 || v.UpdatedAt.IsZero() {
			return nil, errors.New("invalid workflow")
		}
		ids = append(ids, v.ID)
		_, err := tx.Exec(ctx, `INSERT INTO workflows(repository_id,source_id,name,path,state,html_url,updated_at) VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(repository_id,source_id) DO UPDATE SET name=excluded.name,path=excluded.path,state=excluded.state,html_url=excluded.html_url,updated_at=excluded.updated_at WHERE workflows.updated_at<=excluded.updated_at`, repoID, v.ID, v.Name, v.Path, v.State, v.HTMLURL, v.UpdatedAt)
		if err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// commitWorkflowRuns stores a run page and returns its run IDs. A run whose jobs were fetched has its stored jobs
// replaced here; a run without an entry keeps them.
func commitWorkflowRuns(ctx context.Context, tx pgx.Tx, repoID int64, boundary time.Time, runs []githubapp.WorkflowRun, jobsByRun map[int64]runJobs, plan childPlan) ([]int64, error) {
	q := db.New(tx)
	ids := make([]int64, 0, len(runs))
	for _, v := range runs {
		if v.ID <= 0 || v.WorkflowID <= 0 || v.CreatedAt.IsZero() || v.UpdatedAt.IsZero() {
			return nil, errors.New("invalid workflow run")
		}
		if v.CreatedAt.Before(boundary) {
			continue
		}
		ids = append(ids, v.ID)
		for _, pr := range v.PullRequests {
			if pr.Number <= 0 {
				return nil, errors.New("invalid run pull request")
			}
		}
		numbers := v.PullRequestNumbers(repoID)
		fetched, read := jobsByRun[v.ID]
		confirmed := false
		listed := make([]int64, 0, len(fetched.jobs)) // never NULL: an empty listing deletes every job
		if read {
			for _, j := range fetched.jobs {
				if j.ID <= 0 || j.RunID != v.ID || j.CreatedAt.IsZero() {
					return nil, errors.New("invalid workflow job")
				}
				listed = append(listed, j.ID)
			}
			slices.Sort(listed)
			listed = slices.Compact(listed)
			confirmed = jobsConfirmed(fetched.paginated, plan.states[v.ID].listed, listed)
			if err := q.CommitRepairedChild(ctx, plan.commit(repoID, childRunJobs, v.ID, v.RunNumber, runVersion(v), confirmed, listed)); err != nil {
				return nil, err
			}
		}
		_, err := tx.Exec(ctx, `INSERT INTO workflow_runs(repository_id,source_id,workflow_id,workflow_name,run_number,event,status,conclusion,head_branch,head_sha,html_url,created_at,run_started_at,updated_at,pull_request_numbers,run_attempt) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16) ON CONFLICT(repository_id,source_id) DO UPDATE SET workflow_id=excluded.workflow_id,workflow_name=excluded.workflow_name,run_number=excluded.run_number,event=excluded.event,status=excluded.status,conclusion=excluded.conclusion,head_branch=excluded.head_branch,head_sha=excluded.head_sha,html_url=excluded.html_url,run_started_at=excluded.run_started_at,updated_at=excluded.updated_at,pull_request_numbers=excluded.pull_request_numbers,run_attempt=excluded.run_attempt WHERE workflow_runs.updated_at<=excluded.updated_at`, repoID, v.ID, v.WorkflowID, v.Name, v.RunNumber, v.Event, v.Status, v.Conclusion, v.HeadBranch, v.HeadSHA, v.HTMLURL, v.CreatedAt, v.RunStartedAt, v.UpdatedAt, numbers, v.RunAttempt)
		if err != nil {
			return nil, err
		}
		if confirmed {
			if err := q.DeleteUnlistedRunJobs(ctx, db.DeleteUnlistedRunJobsParams{RepositoryID: repoID, RunID: v.ID, Listed: listed}); err != nil {
				return nil, err
			}
		}
		for _, j := range fetched.jobs {
			_, err := tx.Exec(ctx, `INSERT INTO workflow_jobs(repository_id,source_id,run_id,name,status,conclusion,html_url,created_at,started_at,completed_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT(repository_id,source_id) DO UPDATE SET run_id=excluded.run_id,name=excluded.name,status=excluded.status,conclusion=excluded.conclusion,html_url=excluded.html_url,started_at=excluded.started_at,completed_at=excluded.completed_at`, repoID, j.ID, j.RunID, j.Name, j.Status, j.Conclusion, j.HTMLURL, j.CreatedAt, j.StartedAt, j.CompletedAt)
			if err != nil {
				return nil, err
			}
		}
	}
	return ids, nil
}

// commitDeployments stores a deployment page and returns its IDs. A deployment whose statuses were not fetched is left
// as stored: its state comes from them.
func commitDeployments(ctx context.Context, tx pgx.Tx, repoID int64, boundary time.Time, deployments []githubapp.Deployment, statusesByDeployment map[int64][]githubapp.DeploymentStatus, plan childPlan) ([]int64, error) {
	ids := make([]int64, 0, len(deployments))
	for _, v := range deployments {
		if v.ID <= 0 || v.CreatedAt.IsZero() || v.UpdatedAt.IsZero() {
			return nil, errors.New("invalid deployment")
		}
		if v.CreatedAt.Before(boundary) {
			continue
		}
		ids = append(ids, v.ID)
		statuses, read := statusesByDeployment[v.ID]
		if !read {
			continue
		}
		state, description, url, updated, err := resolveDeploymentState(v.UpdatedAt, statuses)
		if err != nil {
			return nil, err
		}
		if err := db.New(tx).CommitRepairedChild(ctx, plan.commit(repoID, childDeploymentStatuses, v.ID, v.ID, timeVersion(v.UpdatedAt), true, nil)); err != nil {
			return nil, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO deployments(repository_id,source_id,environment,sha,ref,state,description,html_url,created_at,updated_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT(repository_id,source_id) DO UPDATE SET environment=excluded.environment,sha=excluded.sha,ref=excluded.ref,state=excluded.state,description=excluded.description,html_url=excluded.html_url,updated_at=excluded.updated_at WHERE deployments.updated_at<=excluded.updated_at`, repoID, v.ID, v.Environment, v.SHA, v.Ref, state, description, url, v.CreatedAt, updated)
		if err != nil {
			return nil, err
		}
	}
	return ids, nil
}

func resolveDeploymentState(updated time.Time, statuses []githubapp.DeploymentStatus) (state, description, htmlURL string, latestUpdated time.Time, err error) {
	var latest *githubapp.DeploymentStatus
	for i := range statuses {
		s := &statuses[i]
		if s.ID <= 0 || s.State == "" || s.UpdatedAt.IsZero() {
			return "", "", "", time.Time{}, errors.New("invalid deployment status")
		}
		if latest == nil || s.CreatedAt.After(latest.CreatedAt) || (s.CreatedAt.Equal(latest.CreatedAt) && s.ID > latest.ID) {
			latest = s
		}
	}
	if latest == nil {
		return "", "", "", updated, nil
	}
	htmlURL = latest.EnvironmentURL
	if htmlURL == "" {
		htmlURL = latest.TargetURL
	}
	if latest.UpdatedAt.After(updated) {
		updated = latest.UpdatedAt
	}
	return latest.State, latest.Description, htmlURL, updated, nil
}

func reconcileDeliveryStage(ctx context.Context, tx pgx.Tx, repoID int64, stage string, boundary time.Time) error {
	switch stage {
	case "workflows":
		_, err := tx.Exec(ctx, `DELETE FROM workflows WHERE repository_id=$1 AND source_id NOT IN (SELECT unnest(current_scan) FROM activity_resources WHERE repository_id=$1 AND resource='actions')`, repoID)
		return err
	case "runs":
		if _, err := tx.Exec(ctx, `DELETE FROM workflow_runs WHERE repository_id=$1 AND created_at >= $2 AND source_id NOT IN (SELECT unnest(current_scan) FROM activity_resources WHERE repository_id=$1 AND resource='actions')`, repoID, boundary); err != nil {
			return err
		}
		// Jobs of a surviving run are replaced when they are fetched; only those left without a run go here.
		q := db.New(tx)
		if err := q.DeleteOrphanedRunJobs(ctx, repoID); err != nil {
			return err
		}
		return q.DeleteOrphanedRunChildren(ctx, repoID)
	default:
		if _, err := tx.Exec(ctx, `DELETE FROM deployments WHERE repository_id=$1 AND created_at >= $2 AND source_id NOT IN (SELECT unnest(current_scan) FROM activity_resources WHERE repository_id=$1 AND resource='deployments')`, repoID, boundary); err != nil {
			return err
		}
		return db.New(tx).DeleteOrphanedDeploymentChildren(ctx, repoID)
	}
}
