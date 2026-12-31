-- additive: a new table that older programs do not know, with the providers that a workspace registers itself.

-- The model providers that a workspace has registered, in the namespace _all. info is the registration as
-- argus.llmgateway.v1.ProviderInfo in JSON: its kind and address, its limits and the models it may use. The key is not
-- here. It is with the other secrets, under the name llm/<name>.
CREATE TABLE provider (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  name      text NOT NULL,
  info      jsonb NOT NULL,
  set_by    text NOT NULL DEFAULT '',
  set_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant, namespace, name)
);
SELECT scope_wall('provider');
