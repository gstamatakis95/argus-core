-- Settings that no version reads any more go, also from the older versions of a namespace's settings, so that those can
-- be read and brought back: alignment to standards, the Profile discovery, and class trees in blocks. Row-level security
-- holds for the owner of the table too, so it is lifted for the owner meanwhile.

ALTER TABLE namespace_settings NO FORCE ROW LEVEL SECURITY;
UPDATE namespace_settings SET body = (body - 'align') #- '{algorithms,reader,params,tree_block}'
  WHERE body ? 'align' OR body #> '{algorithms,reader,params}' ? 'tree_block';
UPDATE namespace_settings SET body = body #- '{algorithms,discovery}'
  WHERE body #>> '{algorithms,discovery,name}' = 'profile';
ALTER TABLE namespace_settings FORCE ROW LEVEL SECURITY;
