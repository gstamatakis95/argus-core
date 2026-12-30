-- Small things that a domain remembers under a name, such as how far it followed a feed. It keeps versions where the
-- domain keeps any.

CREATE TABLE kv (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  key       text NOT NULL,
  value     jsonb,
  PRIMARY KEY (tenant, namespace, key)
);
SELECT scope_wall('kv');
