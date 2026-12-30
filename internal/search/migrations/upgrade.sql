-- Two tables of one row each are entries of kv now. Without its name a database would leave its documents behind in
-- OpenSearch and build all of them again.

INSERT INTO kv (tenant, namespace, key, value)
  SELECT tenant, namespace, 'index.name', to_jsonb(name) FROM {old}.index_name;
