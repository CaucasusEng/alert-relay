-- +goose Up
-- Webhook tags. endpoints.tags holds the endpoint's default tags and
-- requests.tags the effective tags of one request, both as a JSON object of
-- string values. NULL means "no tags" (existing rows stay untouched).
ALTER TABLE endpoints ADD COLUMN tags JSONB;
ALTER TABLE requests  ADD COLUMN tags JSONB;

-- +goose Down
ALTER TABLE requests  DROP COLUMN tags;
ALTER TABLE endpoints DROP COLUMN tags;
