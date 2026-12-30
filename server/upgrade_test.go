// The way of a whole database from v0.3.0 to the tables of today, on a real server.

package server_test

import (
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/pg"
	"github.com/gstamatakis95/argus-knowledge-base/server"
)

// catalog lists the tables of argus with their columns, keys, indexes and walls. The order of the columns in a table
// does not count.
const catalog = `
	SELECT format('%s.%s %s %s %s %s', n.nspname, c.relname, a.attname, format_type(a.atttypid, a.atttypmod),
			a.attnotnull, pg_get_expr(d.adbin, d.adrelid))
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
		LEFT JOIN pg_attrdef d ON d.adrelid = c.oid AND d.adnum = a.attnum
		WHERE c.relkind = 'r' AND n.nspname = ANY($1)
	UNION ALL SELECT indexdef FROM pg_indexes WHERE schemaname = ANY($1)
	UNION ALL SELECT format('%s %s', conrelid::regclass, pg_get_constraintdef(oid)) FROM pg_constraint
		WHERE connamespace = ANY($1::text[]::regnamespace[])
	UNION ALL SELECT format('%s %s %s', schemaname, tablename, qual) FROM pg_policies WHERE schemaname = ANY($1)
	UNION ALL SELECT format('%s %s %s', oid::regclass, relrowsecurity, relforcerowsecurity) FROM pg_class
		WHERE relkind = 'r' AND relnamespace = ANY($1::text[]::regnamespace[])
	ORDER BY 1`

// lines runs a query that gives one text a row.
func lines(t *testing.T, url, sql string, args ...any) []string {
	t.Helper()
	d, err := pg.Open(t.Context(), url, "public")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	rows, err := d.Pool.Query(t.Context(), sql, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// restore makes a database out of the dump of one that argus v0.3.0 made. It holds one document with one fact, three
// changes of the ontology and a setting.
func restore(t *testing.T) string {
	t.Helper()
	f, err := os.Open("testdata/v0.3.0.sql.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	sql, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	url := dbtest.Database(t)
	d, err := pg.Open(t.Context(), url, "public")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Pool.Exec(t.Context(), string(sql)); err != nil {
		t.Fatal(err)
	}
	return url
}

// TestADatabaseOfV030 brings the database of an earlier release over. It then has the same tables as a new one, and
// everything that was in it.
func TestADatabaseOfV030(t *testing.T) {
	dbtest.Server(t)
	old, fresh := restore(t), dbtest.Database(t)
	for _, url := range []string{old, fresh, old} {
		if err := server.Migrate(context.WithoutCancel(t.Context()), url); err != nil {
			t.Fatal(err)
		}
	}
	got, want := lines(t, old, catalog, server.Schemas()), lines(t, fresh, catalog, server.Schemas())
	if len(want) < 1000 || !slices.Equal(got, want) {
		t.Errorf("an upgraded database has other tables than a new one, %d lines and %d", len(got), len(want))
	}
	if left := lines(t, old, "SELECT nspname FROM pg_namespace WHERE nspname LIKE '%\\_before'"); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
	if name := lines(t, old, "SELECT value #>> '{}' FROM search.kv WHERE key = 'index.name'"); !slices.Equal(name,
		[]string{"argus-keptname"}) {
		t.Errorf("the name in the search engine is %v", name)
	}
	ts := httptest.NewServer(open(t, old, server.Options{Token: "root"}).Handler())
	defer ts.Close()
	for path, words := range map[string]string{
		"/ui/documents": "Harbor", "/ui/facts": "Harbor Foods", "/ui/entities": "Ada Lane", "/ontology": "Company",
		"/log": "add_property", "/temporal/check": `"ok":true`, "/ui/history": "tbox",
	} {
		code, b := look(t, ts.URL+path, "root", "default")
		if code != http.StatusOK || !strings.Contains(b, words) {
			t.Errorf("%s gave %d %.200s", path, code, b)
		}
	}
	auth := map[string]string{"Authorization": "Bearer root"}
	if _, b := send(t, ts.URL+"/argus.settings.v1.SettingsService/Get", "{}", auth); !strings.Contains(b, "7") {
		t.Errorf("the settings are %s", b)
	}
	if code, b := send(t, ts.URL+"/documents", `{"format": "text", "ref": "note-2", "title": "New",
		"content": "Ada Lane is back."}`, auth); code/100 != 2 {
		t.Errorf("a new document gave %d %s", code, b)
	}
}
