-- Folded copies of the ontology, so that a read does not replay the op log. Every change writes the whole new
-- ontology; of the older copies only the anchors stay, for reads of old versions and past beliefs. All of it is
-- derived from oplog: rows may be deleted at any time and are never copied with a namespace.

-- +goose Up
CREATE TABLE ontology_snapshots (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  seq        bigint NOT NULL,   -- the last op the copy covers
  format     bigint NOT NULL,   -- how the body was folded and written; other formats are ignored
  version    text NOT NULL,     -- the ontology version of that op
  stamp      text NOT NULL,     -- identifies that op, so a copy of a log since replaced is recognised
  anchor     boolean NOT NULL,  -- kept when a newer copy is written
  since      bigint NOT NULL,   -- ops since the last anchor
  skipped    boolean NOT NULL,  -- some op had not happened yet in the world
  holds_from text NOT NULL,     -- the copy is right for days from here ...
  holds_to   text NOT NULL,     -- ... to before here (empty: for good)
  body       text NOT NULL,     -- classes and properties as JSON, in the order they were added
  PRIMARY KEY (tenant, namespace, seq)
);
SELECT scope_wall('ontology_snapshots');

CREATE INDEX oplog_version ON oplog (tenant, namespace, layer, version, seq);
CREATE INDEX oplog_created ON oplog (tenant, namespace, layer, created_at, seq);

-- +goose Down
DROP INDEX oplog_created;
DROP INDEX oplog_version;
DROP TABLE ontology_snapshots;
