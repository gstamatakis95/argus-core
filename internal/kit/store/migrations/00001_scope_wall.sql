-- scope_wall() puts row-level security on a table, so that a transaction sees the rows of its own scope only, whatever
-- the statement says. It holds for the owner of the table too. Every migration calls it for each table it makes.

CREATE FUNCTION scope_wall(t regclass) RETURNS void LANGUAGE plpgsql AS $$
BEGIN
  EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', t);
  EXECUTE format('ALTER TABLE %s FORCE ROW LEVEL SECURITY', t);
  EXECUTE format('CREATE POLICY scope_wall ON %s USING (tenant = current_setting(''argus.tenant'', true) '
    'AND namespace = current_setting(''argus.namespace'', true)) WITH CHECK (tenant = '
    'current_setting(''argus.tenant'', true) AND namespace = current_setting(''argus.namespace'', true))', t);
END $$;
