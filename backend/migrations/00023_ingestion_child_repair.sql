-- +goose Up
ALTER TABLE workflow_runs ADD COLUMN run_attempt bigint NOT NULL DEFAULT 0;
-- The forced-repair flag of a manual refresh. It only grows: a child fetched under an older value is fetched again, so
-- a force that arrives in the middle of a scan is never cleared by that scan.
ALTER TABLE activity_resources ADD COLUMN repair_epoch bigint NOT NULL DEFAULT 0;
ALTER TABLE activity_children DROP CONSTRAINT activity_children_resource_check;
ALTER TABLE activity_children ADD CONSTRAINT activity_children_resource_check
 CHECK (resource IN ('reviews', 'comments', 'actions_jobs', 'deployment_statuses', 'issue_timelines'));
ALTER TABLE activity_children
 ADD COLUMN parent_version text NOT NULL DEFAULT '',
 ADD COLUMN dirty_generation bigint NOT NULL DEFAULT 0,
 ADD COLUMN processed_generation bigint NOT NULL DEFAULT 0,
 ADD COLUMN repair_epoch bigint NOT NULL DEFAULT 0,
 ADD COLUMN repair_due_at timestamptz;
-- Issue catch-up stops listing unchanged issues, so the timeline sweep needs a row for every issue already stored.
INSERT INTO activity_children (repository_id, resource, parent_id, parent_number)
SELECT i.repository_id, 'issue_timelines', i.source_id, i.number
FROM activity_issues i JOIN repositories r ON r.id = i.repository_id
WHERE NOT r.is_demo
ON CONFLICT DO NOTHING;

-- +goose Down
UPDATE activity_resources SET cursor='' WHERE resource='issues' AND cursor LIKE 't:%';
DELETE FROM activity_children WHERE resource IN ('actions_jobs', 'deployment_statuses', 'issue_timelines');
ALTER TABLE activity_children
 DROP COLUMN repair_due_at,
 DROP COLUMN repair_epoch,
 DROP COLUMN processed_generation,
 DROP COLUMN dirty_generation,
 DROP COLUMN parent_version;
ALTER TABLE activity_children DROP CONSTRAINT activity_children_resource_check;
ALTER TABLE activity_children ADD CONSTRAINT activity_children_resource_check CHECK (resource IN ('reviews', 'comments'));
ALTER TABLE activity_resources DROP COLUMN repair_epoch;
ALTER TABLE workflow_runs DROP COLUMN run_attempt;
