-- Counting the documents of a tree without reading each.

-- +goose Up
-- several says that the document has more than one place in the taxonomy. All others are counted by subject and day.
ALTER TABLE filings ADD COLUMN several boolean NOT NULL DEFAULT false;
-- The wall between namespaces is down for the time of the update, because it is about all of them.
ALTER TABLE filings NO FORCE ROW LEVEL SECURITY;
UPDATE filings f SET several = true FROM (SELECT tenant, namespace, taxonomy_id, doc_id FROM filings
  GROUP BY tenant, namespace, taxonomy_id, doc_id HAVING count(*) > 1) d
  WHERE f.tenant = d.tenant AND f.namespace = d.namespace AND f.taxonomy_id = d.taxonomy_id AND f.doc_id = d.doc_id;
ALTER TABLE filings FORCE ROW LEVEL SECURITY;
CREATE INDEX filings_several ON filings (tenant, namespace, taxonomy_id) WHERE several;

-- +goose Down
DROP INDEX filings_several;
ALTER TABLE filings DROP COLUMN several;
