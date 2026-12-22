-- The documents that wait to be read are looked up by their state each time the document store is followed.

-- +goose Up
CREATE INDEX doc_reads_state ON doc_reads (tenant, namespace, state);

-- +goose Down
DROP INDEX doc_reads_state;
