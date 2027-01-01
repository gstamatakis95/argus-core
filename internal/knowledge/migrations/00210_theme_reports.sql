-- additive: older versions do not read this table
-- The report that a language model wrote about a theme, by the id of the theme. read are the ids of all facts that it was
-- given, so that the text goes when one of them is purged, and basis tells whether they are still the same. findings is a
-- list of texts, each with the ids of its facts.
CREATE TABLE theme_reports (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  id        text NOT NULL,
  title     text NOT NULL,
  summary   text NOT NULL,
  rating    double precision NOT NULL,
  why       text NOT NULL,
  findings  jsonb NOT NULL,
  read      jsonb NOT NULL,
  basis     text NOT NULL,
  model     text NOT NULL,
  made_at   timestamptz NOT NULL,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('theme_reports');
