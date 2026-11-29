-- +goose Up
ALTER TABLE activity_resources ADD COLUMN rescan_requested boolean NOT NULL DEFAULT false;
ALTER TABLE activity_children ADD COLUMN rescan_requested boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE activity_children DROP COLUMN rescan_requested;
ALTER TABLE activity_resources DROP COLUMN rescan_requested;
