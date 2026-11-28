-- name: ListMetadataStatuses :many
-- Shared metadata status for repositories the user selected. No credential identity and no raw error text leave the database:
-- last_error_code is a safe code written by the refresh handler.
SELECT s.repository_id, s.follow_suspended_at, j.state AS job_state, j.run_at AS job_run_at, rs.last_success_at, rs.last_error_code
FROM selections s
LEFT JOIN jobs j ON j.kind = 'repo_metadata_refresh' AND j.key = 'repo:' || s.repository_id::text
LEFT JOIN repository_sync rs ON rs.repository_id = s.repository_id
WHERE s.user_id = $1 AND s.deselected_at IS NULL AND s.repository_id = ANY(sqlc.arg(repository_ids)::bigint[]);

-- name: ListFollowedRepositoryIDs :many
-- Repositories some user actively selects and is still follow-eligible for: the poll set.
SELECT DISTINCT s.repository_id FROM selections s JOIN repositories r ON r.id = s.repository_id
WHERE is_eligible_selection(s.deselected_at, s.follow_suspended_at, r.is_demo) ORDER BY s.repository_id;

-- name: ListEligibleRepositoryIDsForUser :many
SELECT s.repository_id FROM selections s JOIN repositories r ON r.id = s.repository_id
WHERE s.user_id = $1 AND is_eligible_selection(s.deselected_at, s.follow_suspended_at, r.is_demo) ORDER BY s.repository_id;

-- name: ListStarFollowerIDs :many
-- Users whose followed repositories depend on a star snapshot (suspended ones included: they may star again).
SELECT DISTINCT user_id FROM selections WHERE source = 'starred' AND deselected_at IS NULL ORDER BY user_id;

-- name: SuspendUnstarredFollows :exec
-- Run only after a COMPLETE star replacement. Owned selections never depend on stars.
UPDATE selections s SET follow_suspended_at = sqlc.arg(now)::timestamptz
WHERE s.user_id = $1 AND s.source = 'starred' AND s.deselected_at IS NULL AND s.follow_suspended_at IS NULL
AND NOT EXISTS (SELECT 1 FROM stars st WHERE st.user_id = s.user_id AND st.repository_id = s.repository_id);

-- name: RestoreStarredFollows :exec
UPDATE selections s SET follow_suspended_at = NULL
WHERE s.user_id = $1 AND s.follow_suspended_at IS NOT NULL
AND (s.source = 'owned' OR EXISTS (SELECT 1 FROM stars st WHERE st.user_id = s.user_id AND st.repository_id = s.repository_id));

-- name: SyncStreamMetrics :many
-- Activity streams of repositories still being synchronized, grouped for one metrics scrape.
SELECT a.resource,
       (CASE WHEN a.resource = 'pull_requests' AND a.last_error_code = 'pull_requests_disabled' THEN 'disabled' ELSE a.phase END)::text AS state,
       COALESCE(a.last_error_code, '')::text AS error_code,
       count(*)::bigint AS streams,
       count(*) FILTER (WHERE a.last_success_at IS NULL)::bigint AS never_succeeded,
       COALESCE(EXTRACT(EPOCH FROM (now() - min(a.last_success_at))), 0)::double precision AS oldest_success_age_seconds
FROM activity_resources a
WHERE EXISTS (SELECT 1 FROM selections s JOIN repositories r ON r.id = s.repository_id
  WHERE s.repository_id = a.repository_id AND is_eligible_selection(s.deselected_at, s.follow_suspended_at, r.is_demo))
GROUP BY 1, 2, 3;

-- name: SyncPendingChildMetrics :many
-- Child scans (per pull request or issue) not yet complete, for repositories still being synchronized.
SELECT c.resource, count(*)::bigint AS pending
FROM activity_children c
WHERE NOT c.complete AND EXISTS (SELECT 1 FROM selections s JOIN repositories r ON r.id = s.repository_id
  WHERE s.repository_id = c.repository_id AND is_eligible_selection(s.deselected_at, s.follow_suspended_at, r.is_demo))
GROUP BY 1;
