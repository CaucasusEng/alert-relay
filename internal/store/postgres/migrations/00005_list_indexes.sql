-- +goose Up
-- The home page counts and lists messages across every endpoint by time; the per-endpoint
-- index cannot serve that (it leads with endpoint_id).
CREATE INDEX idx_deliveries_created ON deliveries (created_at DESC, id DESC);

-- +goose Down
DROP INDEX idx_deliveries_created;
