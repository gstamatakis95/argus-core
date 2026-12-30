-- Long texts of versions, under their hash, so that versions with the same text share one copy.

CREATE TABLE blobs (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  sha       text NOT NULL,
  text      text,
  PRIMARY KEY (tenant, namespace, sha)
);
SELECT scope_wall('blobs');
