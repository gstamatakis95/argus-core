-- The newest end of a version is read at every write, to keep the transaction clock ahead of all processes, and by
-- readers that follow the log. versions_tx already serves the newest start.

-- +goose Up
CREATE INDEX versions_tx_to ON versions (tenant, namespace, tx_to) WHERE tx_to IS NOT NULL;

-- +goose Down
DROP INDEX versions_tx_to;
