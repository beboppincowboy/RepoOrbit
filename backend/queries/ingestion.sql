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
SELECT COALESCE(sqlc.arg(single_page)::boolean OR previous_scan=current_scan
 OR (sqlc.arg(workflows)::boolean AND NOT EXISTS (
   SELECT 1 FROM workflows w WHERE w.repository_id=activity_resources.repository_id AND NOT (w.source_id=ANY(activity_resources.current_scan))
 )), false)::boolean AS stable FROM activity_resources
WHERE activity_resources.repository_id=sqlc.arg(repository_id) AND resource=sqlc.arg(resource);

-- name: DeleteTemporaryActivityResources :exec
DELETE FROM activity_resources WHERE repository_id=sqlc.arg(repository_id) AND resource=ANY(sqlc.arg(resources)::text[]);
