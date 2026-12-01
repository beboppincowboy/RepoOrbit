-- +goose Up
-- When the last finished full-history pull request scan began. NULL makes the next scan a full one.
ALTER TABLE activity_resources ADD COLUMN full_scan_at timestamptz;

-- +goose Down
ALTER TABLE activity_resources DROP COLUMN full_scan_at;
