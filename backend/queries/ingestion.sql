-- name: HasEligibleSelection :one
SELECT EXISTS (
 SELECT 1 FROM selections s JOIN repositories r ON r.id = s.repository_id
 WHERE s.repository_id = $1 AND is_eligible_selection(s.deselected_at, s.follow_suspended_at, r.is_demo)
);

-- name: ListEligibleSelectors :many
SELECT s.user_id FROM selections s JOIN repositories r ON r.id = s.repository_id
WHERE s.repository_id = $1 AND is_eligible_selection(s.deselected_at, s.follow_suspended_at, r.is_demo)
ORDER BY s.selected_at, s.user_id;

-- name: LockEligibleSelection :one
-- Commit-time recheck: share-locks the credential owner's eligible selection so a deselection or suspension cannot
-- commit between this check and the metadata write. NOWAIT: a conflicting writer means "changed", never "wait" (lock
-- order is job row, then selection row; the writers resume repo jobs after touching selections).
SELECT s.user_id FROM selections s JOIN repositories r ON r.id = s.repository_id
WHERE s.repository_id = $1 AND s.user_id = $2 AND is_eligible_selection(s.deselected_at, s.follow_suspended_at, r.is_demo)
FOR SHARE OF s NOWAIT;

-- name: GetSyncRepository :one
SELECT is_private, is_demo FROM repositories WHERE id = $1;

-- name: UpdateRepositoryMetadata :exec
UPDATE repositories SET name = $2, description = $3, is_private = $4 WHERE id = $1 AND is_demo = false;

-- name: MarkRepositoryPrivate :exec
UPDATE repositories SET is_private = true WHERE id = $1 AND is_demo = false;

-- name: RecordSyncSuccess :exec
INSERT INTO repository_sync (repository_id, last_success_at, last_error_code) VALUES ($1, $2, NULL)
ON CONFLICT (repository_id) DO UPDATE SET last_success_at = EXCLUDED.last_success_at, last_error_code = NULL;

-- name: RecordSyncError :exec
INSERT INTO repository_sync (repository_id, last_error_code) VALUES ($1, $2)
ON CONFLICT (repository_id) DO UPDATE SET last_error_code = EXCLUDED.last_error_code;

-- name: GetCredentialThrottle :one
SELECT retry_after FROM credential_throttle WHERE user_id = $1;

-- name: SetCredentialThrottle :exec
-- Keeps the later time: an earlier retry-after never shortens a pause another job kind recorded.
INSERT INTO credential_throttle (user_id, retry_after) VALUES ($1, $2)
ON CONFLICT (user_id) DO UPDATE SET retry_after = GREATEST(credential_throttle.retry_after, EXCLUDED.retry_after);

-- name: LockActivityResources :many
SELECT resource FROM activity_resources
WHERE repository_id = sqlc.arg(repository_id) AND resource = ANY(sqlc.arg(resources)::text[])
ORDER BY resource FOR UPDATE;

-- name: EnsureActivityResource :execrows
INSERT INTO activity_resources (repository_id, resource, boundary)
VALUES (sqlc.arg(repository_id), sqlc.arg(resource), COALESCE((SELECT boundary FROM activity_resources WHERE repository_id=sqlc.arg(repository_id) AND resource='issues'), sqlc.arg(boundary)::timestamptz))
ON CONFLICT DO NOTHING;

-- name: ReopenActivityResource :exec
UPDATE activity_resources SET
 phase=CASE WHEN phase='current' THEN 'catchup' ELSE phase END,
 previous_scan=CASE WHEN phase='current' THEN NULL ELSE previous_scan END,
 generation=generation+CASE WHEN phase='current' THEN 1 ELSE 0 END,
 rescan_requested=(phase <> 'current')
WHERE repository_id=sqlc.arg(repository_id) AND resource=sqlc.arg(resource) AND (phase='current' OR sqlc.arg(signal_active)::boolean)
AND NOT EXISTS (SELECT 1 FROM jobs WHERE key=sqlc.arg(job_key) AND kind=sqlc.arg(job_kind) AND state='dead');

-- name: ReviewChildNeedsRegistration :one
SELECT NOT EXISTS (
 SELECT 1 FROM activity_children WHERE repository_id=sqlc.arg(repository_id) AND resource='reviews' AND parent_id=sqlc.arg(parent_id)
 AND parent_number=sqlc.arg(parent_number)
 AND NOT (sqlc.arg(refresh_completed)::boolean AND COALESCE(CASE WHEN complete THEN watermark ELSE scan_started_at END, '-infinity'::timestamptz)
   < GREATEST(sqlc.arg(updated_at)::timestamptz, sqlc.arg(rescan_before)::timestamptz))
);

-- name: RegisterReviewChild :exec
INSERT INTO activity_children(repository_id,resource,parent_id,parent_number) VALUES(sqlc.arg(repository_id),'reviews',sqlc.arg(parent_id),sqlc.arg(parent_number))
ON CONFLICT(repository_id,resource,parent_id) DO UPDATE SET
 parent_number=EXCLUDED.parent_number,
 cursor=CASE WHEN activity_children.complete OR activity_children.parent_number <> EXCLUDED.parent_number THEN '' ELSE activity_children.cursor END,
 rescan_requested=CASE WHEN activity_children.complete OR activity_children.parent_number <> EXCLUDED.parent_number THEN false ELSE true END,
 generation=activity_children.generation+CASE WHEN activity_children.complete OR activity_children.parent_number <> EXCLUDED.parent_number THEN 1 ELSE 0 END,
 scan_started_at=CASE WHEN activity_children.complete OR activity_children.parent_number <> EXCLUDED.parent_number THEN NULL ELSE activity_children.scan_started_at END,
 previous_scan=CASE WHEN activity_children.complete OR activity_children.parent_number <> EXCLUDED.parent_number THEN NULL ELSE activity_children.previous_scan END,
 current_scan=CASE WHEN activity_children.complete OR activity_children.parent_number <> EXCLUDED.parent_number THEN '{}' ELSE activity_children.current_scan END,
 complete=false
WHERE (sqlc.arg(refresh_completed)::boolean AND COALESCE(CASE WHEN activity_children.complete THEN activity_children.watermark ELSE activity_children.scan_started_at END, '-infinity'::timestamptz)
   < GREATEST(sqlc.arg(updated_at)::timestamptz, sqlc.arg(rescan_before)::timestamptz)) OR activity_children.parent_number <> EXCLUDED.parent_number;

-- name: HasReviewChild :one
SELECT EXISTS(SELECT 1 FROM activity_children WHERE repository_id=sqlc.arg(repository_id) AND resource='reviews' AND parent_id=sqlc.arg(parent_id));

-- name: ReopenReviewChild :execrows
UPDATE activity_children SET complete=false, rescan_requested=NOT complete,
 previous_scan=CASE WHEN complete THEN NULL ELSE previous_scan END,
 generation=generation+CASE WHEN complete THEN 1 ELSE 0 END
WHERE repository_id=sqlc.arg(repository_id) AND resource='reviews' AND parent_id=sqlc.arg(parent_id);

-- name: BeginActivityConfirmation :exec
UPDATE activity_resources SET phase='catchup',rescan_requested=false,page=1,cursor='',scan_started_at=NULL,previous_scan=CASE WHEN rescan_requested THEN NULL ELSE current_scan END,current_scan='{}'
WHERE repository_id=sqlc.arg(repository_id) AND resource=sqlc.arg(resource);

-- name: FinishActivityScan :exec
UPDATE activity_resources SET
 phase=CASE WHEN NOT rescan_requested AND (sqlc.arg(single_page)::boolean OR previous_scan=current_scan) THEN 'current' ELSE 'catchup' END,
 watermark=CASE WHEN sqlc.arg(single_page)::boolean OR previous_scan=current_scan THEN scan_started_at ELSE watermark END,
 last_success_at=CASE WHEN sqlc.arg(single_page)::boolean OR previous_scan=current_scan THEN sqlc.arg(finished_at)::timestamptz ELSE last_success_at END,
 rescan_requested=false,previous_scan=CASE WHEN rescan_requested THEN NULL ELSE current_scan END,current_scan='{}',scan_started_at=NULL,page=1,cursor=''
WHERE repository_id=sqlc.arg(repository_id) AND resource=sqlc.arg(resource);

-- name: GetPullRequestScan :one
SELECT phase,cursor,generation,boundary,watermark,full_scan_at FROM activity_resources
WHERE repository_id=sqlc.arg(repository_id) AND resource='pull_requests';

-- name: LockPullRequestScan :one
SELECT phase,cursor,generation,previous_scan,watermark FROM activity_resources
WHERE repository_id=sqlc.arg(repository_id) AND resource='pull_requests' FOR UPDATE;

-- name: MarkPullRequestFullScan :exec
UPDATE activity_resources SET full_scan_at=scan_started_at
WHERE repository_id=sqlc.arg(repository_id) AND resource='pull_requests';

-- name: ListStaleReviewChildren :many
SELECT parent_id,parent_number FROM activity_children
WHERE repository_id=sqlc.arg(repository_id) AND resource='reviews' AND complete AND watermark < sqlc.arg(rescan_before)::timestamptz
ORDER BY parent_id;

-- name: IsActivityScanStable :one
SELECT (COALESCE(sqlc.arg(single_page)::boolean OR previous_scan=current_scan
 OR (sqlc.arg(workflows)::boolean AND NOT EXISTS (
   SELECT 1 FROM workflows w WHERE w.repository_id=activity_resources.repository_id AND NOT (w.source_id=ANY(activity_resources.current_scan))
 )), false) AND (activity_resources.resource <> 'actions' OR sqlc.arg(workflows)::boolean OR NOT EXISTS (
   SELECT 1 FROM activity_children c WHERE c.repository_id=activity_resources.repository_id
    AND c.resource='actions_jobs' AND NOT c.complete AND c.parent_id=ANY(activity_resources.current_scan)
 )))::boolean AS stable FROM activity_resources
WHERE activity_resources.repository_id=sqlc.arg(repository_id) AND activity_resources.resource=sqlc.arg(resource);

-- name: DeleteTemporaryActivityResources :exec
DELETE FROM activity_resources WHERE repository_id=sqlc.arg(repository_id) AND resource=ANY(sqlc.arg(resources)::text[]);

-- name: GetRepairEpoch :one
-- The forced-repair flag of a stream; read before its children are fetched.
SELECT repair_epoch FROM activity_resources WHERE repository_id=sqlc.arg(repository_id) AND resource=sqlc.arg(resource);

-- name: RequestChildRepair :exec
-- A manual refresh: every stored child of these streams is fetched again. A traversal already under way replays, since
-- it may be past the parents whose children are now stale. The caller holds the checkpoint locks.
-- Invalidate even a first page still in flight, before it has a cursor or start time.
UPDATE activity_resources SET repair_epoch=repair_epoch+1,
 generation=generation+CASE WHEN phase='current' THEN 0 ELSE 1 END,
 rescan_requested=rescan_requested OR (phase <> 'current' AND (scan_started_at IS NOT NULL OR cursor <> ''))
WHERE repository_id=sqlc.arg(repository_id) AND resource IN ('actions','deployments','issues');

-- name: ListChildRepairStates :many
SELECT parent_id,parent_version,complete,dirty_generation,processed_generation,repair_epoch,repair_due_at,previous_scan
FROM activity_children
WHERE repository_id=sqlc.arg(repository_id) AND resource=sqlc.arg(resource) AND parent_id=ANY(sqlc.arg(parent_ids)::bigint[]);

-- name: CommitRepairedChild :exec
-- One fetch of a parent's children. processed_generation and repair_epoch are the values read before the fetch, so a
-- bump that arrived during it stays pending. dirty_generation is never written here.
INSERT INTO activity_children(repository_id,resource,parent_id,parent_number,parent_version,complete,processed_generation,repair_epoch,repair_due_at,previous_scan,watermark,last_success_at)
VALUES(sqlc.arg(repository_id),sqlc.arg(resource),sqlc.arg(parent_id),sqlc.arg(parent_number),sqlc.arg(parent_version),sqlc.arg(complete),sqlc.arg(processed_generation),sqlc.arg(repair_epoch),sqlc.arg(repair_due_at),sqlc.arg(listed)::bigint[],sqlc.arg(fetched_at),sqlc.arg(fetched_at))
ON CONFLICT(repository_id,resource,parent_id) DO UPDATE SET
 parent_number=EXCLUDED.parent_number,parent_version=EXCLUDED.parent_version,complete=EXCLUDED.complete,
 processed_generation=GREATEST(activity_children.processed_generation,EXCLUDED.processed_generation),
 repair_epoch=GREATEST(activity_children.repair_epoch,EXCLUDED.repair_epoch),
 repair_due_at=EXCLUDED.repair_due_at,previous_scan=EXCLUDED.previous_scan,watermark=EXCLUDED.watermark,
 last_success_at=EXCLUDED.last_success_at;

-- name: MarkChildIncomplete :exec
-- A skipped child fetch: keep what is stored and try again.
INSERT INTO activity_children(repository_id,resource,parent_id,parent_number)
VALUES(sqlc.arg(repository_id),sqlc.arg(resource),sqlc.arg(parent_id),sqlc.arg(parent_number))
ON CONFLICT(repository_id,resource,parent_id) DO UPDATE SET complete=false;

-- name: ListActiveDeployments :many
-- Deployments GitHub can still move to another state without the deployment itself changing.
SELECT source_id FROM deployments
WHERE repository_id=sqlc.arg(repository_id) AND source_id=ANY(sqlc.arg(ids)::bigint[])
 AND state IN ('', 'queued', 'pending', 'in_progress', 'waiting');

-- name: MarkDeploymentStatusesDirty :exec
-- A deployment status changes its deployment and can turn earlier successful deployments of the environment inactive.
INSERT INTO activity_children(repository_id,resource,parent_id,parent_number,dirty_generation)
SELECT a.repository_id,'deployment_statuses',t.id,t.id,1
FROM activity_resources a
CROSS JOIN LATERAL (
 SELECT sqlc.arg(deployment_id)::bigint AS id
 UNION
 SELECT d.source_id FROM deployments d
 WHERE d.repository_id=a.repository_id AND d.state='success'
  AND d.environment=COALESCE(NULLIF(sqlc.arg(environment)::text,''),
   (SELECT e.environment FROM deployments e WHERE e.repository_id=a.repository_id AND e.source_id=sqlc.arg(deployment_id)::bigint))
) t
WHERE a.repository_id=sqlc.arg(repository_id) AND a.resource='deployments'
ON CONFLICT(repository_id,resource,parent_id) DO UPDATE SET dirty_generation=activity_children.dirty_generation+1;

-- name: ListDueIssueTimelines :many
-- Stored open or in-boundary issues whose timeline needs a read, whether or not an issue page still lists them.
SELECT i.source_id AS parent_id,i.number AS parent_number,COALESCE(c.dirty_generation,0)::bigint AS dirty_generation,i.updated_at
FROM activity_issues i
LEFT JOIN activity_children c ON c.repository_id=i.repository_id AND c.parent_id=i.source_id AND c.resource='issue_timelines'
WHERE i.repository_id=sqlc.arg(repository_id) AND i.source_id > sqlc.arg(after_id)::bigint
 AND (i.state='open' OR i.created_at >= sqlc.arg(boundary)::timestamptz OR i.updated_at >= sqlc.arg(boundary)::timestamptz
   OR i.closed_at >= sqlc.arg(boundary)::timestamptz)
 AND (NOT c.complete OR c.dirty_generation > c.processed_generation OR c.repair_epoch < sqlc.arg(repair_epoch)::bigint
   OR c.repair_due_at IS NULL OR c.repair_due_at <= sqlc.arg(now)::timestamptz)
ORDER BY i.source_id
LIMIT sqlc.arg(row_limit)::int;

-- name: ListSurvivingIssues :many
SELECT source_id FROM activity_issues WHERE repository_id=sqlc.arg(repository_id) AND source_id=ANY(sqlc.arg(ids)::bigint[]);

-- name: LockIssueScan :one
SELECT phase,cursor,generation FROM activity_resources
WHERE repository_id=sqlc.arg(repository_id) AND resource='issues' FOR UPDATE;

-- name: StartIssueTimelineSweep :exec
-- Only a converged stream sweeps; one that still owes a listing pass sweeps when that pass converges.
UPDATE activity_resources SET phase='catchup',page=1,cursor=sqlc.arg(cursor),previous_scan=NULL
WHERE repository_id=sqlc.arg(repository_id) AND resource='issues' AND phase='current';

-- name: AdvanceIssueTimelineSweep :exec
UPDATE activity_resources SET cursor=sqlc.arg(cursor),last_error_code=NULL
WHERE repository_id=sqlc.arg(repository_id) AND resource='issues';

-- name: FinishIssueTimelineSweep :exec
UPDATE activity_resources SET phase=CASE WHEN rescan_requested THEN 'catchup' ELSE 'current' END,
 rescan_requested=false,cursor='',last_error_code=NULL
WHERE repository_id=sqlc.arg(repository_id) AND resource='issues';

-- name: DeleteIssueTimelineChild :exec
DELETE FROM activity_children WHERE repository_id=sqlc.arg(repository_id) AND resource='issue_timelines' AND parent_id=sqlc.arg(parent_id);

-- name: DeleteUnlistedRunJobs :exec
DELETE FROM workflow_jobs
WHERE repository_id=sqlc.arg(repository_id) AND run_id=sqlc.arg(run_id) AND NOT (source_id=ANY(sqlc.arg(listed)::bigint[]));

-- name: DeleteOrphanedRunJobs :exec
DELETE FROM workflow_jobs j
WHERE j.repository_id=sqlc.arg(repository_id)
 AND NOT EXISTS (SELECT 1 FROM workflow_runs r WHERE r.repository_id=j.repository_id AND r.source_id=j.run_id);

-- name: DeleteOrphanedRunChildren :exec
DELETE FROM activity_children c
WHERE c.repository_id=sqlc.arg(repository_id) AND c.resource='actions_jobs'
 AND NOT EXISTS (SELECT 1 FROM workflow_runs r WHERE r.repository_id=c.repository_id AND r.source_id=c.parent_id);

-- name: DeleteOrphanedDeploymentChildren :exec
DELETE FROM activity_children c
WHERE c.repository_id=sqlc.arg(repository_id) AND c.resource='deployment_statuses'
 AND NOT EXISTS (SELECT 1 FROM deployments d WHERE d.repository_id=c.repository_id AND d.source_id=c.parent_id);
