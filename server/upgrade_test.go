// The way of a whole database from every release to the tables of today, on a real server. testdata/ has the database
// of each release, and `make keep-database VERSION=v0.4.0` adds one.

package server_test

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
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
	UNION ALL SELECT format('%s %s %s', oid::regprocedure, proconfig, prosrc) FROM pg_proc
		WHERE pronamespace = ANY($1::text[]::regnamespace[])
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

// keep writes the database that this version makes to testdata, for the versions after it.
var keep = flag.String("keep", "", "write the database of this version to testdata, such as v0.4.0")

// released finds the versions of the changelog, the newest first.
var released = regexp.MustCompile(`(?m)^## (v\d+\.\d+)\.(\d+)( .*)?$`)

// releases lists them, each as its line, such as v0.4, and the number behind it.
func releases(t *testing.T) [][]string {
	t.Helper()
	b, err := os.ReadFile("../CHANGELOG.md")
	if err != nil {
		t.Fatal(err)
	}
	var out [][]string
	for _, m := range released.FindAllStringSubmatch(string(b), -1) {
		out = append(out, m[1:3])
	}
	if len(out) == 0 {
		t.Fatal("the changelog has no release")
	}
	return out
}

// kept is the file with the database of a release.
func kept(version string) string {
	return "testdata/" + version + ".sql.gz"
}

// TestEveryReleaseIsKept looks for the database of every release of the changelog.
func TestEveryReleaseIsKept(t *testing.T) {
	for _, r := range releases(t) {
		v := r[0] + "." + r[1]
		if _, err := os.Stat(kept(v)); err != nil {
			t.Errorf("the next versions have to upgrade from %s. Run make keep-database VERSION=%s", v, v)
		}
	}
}

// restore makes a database out of a dump.
func restore(t *testing.T, packed []byte) string {
	t.Helper()
	z, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		t.Fatal(err)
	}
	sql, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	url := dbtest.Database(t)
	execute(t, url, string(sql))
	return url
}

// execute runs statements.
func execute(t *testing.T, url, sql string) {
	t.Helper()
	d, err := pg.Open(t.Context(), url, "public")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Pool.Exec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
}

// dump packs a database as testdata has it, without the commands that only psql reads.
func dump(t *testing.T, url string) []byte {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "pg_dump", "--inserts", "--no-owner", "--no-privileges",
		"--no-comments", url)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("pg_dump: %v", err)
	}
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	for line := range strings.Lines(string(out)) {
		if strings.HasPrefix(line, `\`) || strings.HasPrefix(line, "--") || line == "\n" ||
			strings.HasPrefix(line, "CREATE SCHEMA public") {
			continue
		}
		if _, err := io.WriteString(z, line); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// fill puts into a new database what holds looks for: one document with one fact, three changes of the ontology, a
// setting, and the name of its documents in the search engine.
func fill(t *testing.T, version string) string {
	t.Helper()
	url := dbtest.Database(t)
	if err := server.Migrate(t.Context(), url, version); err != nil {
		t.Fatal(err)
	}
	execute(t, url, `INSERT INTO search.kv VALUES ('default', 'default', 'index.name', '"argus-keptname"')`)
	s := open(t, url, server.Options{Token: "root"})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	feed(t, ts.URL)
	ts.Close()
	s.Close()
	return url
}

// feed writes an ontology, a document, a fact and a setting through a running argus.
func feed(t *testing.T, base string) {
	t.Helper()
	a := connect(t, base, headers{"Authorization": "Bearer root"})
	a.does(changes, "edit_ontology", "default", map[string]any{"ops": []any{
		map[string]any{"op": "add_class", "id": "cls_company", "label": "Company", "definition": "A firm."},
		map[string]any{"op": "add_class", "id": "cls_person", "label": "Person", "definition": "Somebody."},
		map[string]any{"op": "add_property", "id": "prp_runs", "label": "runs", "definition": "Leads.",
			"kind": "object", "domain": "cls_person", "range": "cls_company"}}})
	auth := map[string]string{"Authorization": "Bearer root"}
	doc := a.does(changes, "add_document", "default", map[string]any{"format": "text", "ref": "note-1",
		"title": "Harbor", "content": "Ada Lane runs Harbor Foods."})
	id, _ := doc.(map[string]any)["id"].(string)
	out, bad := a.call("add_facts", map[string]any{"agent": "Hermes", "facts": []any{map[string]any{
		"subject": "Ada Lane", "subject_class": "cls_person", "property": "prp_runs", "object": "Harbor Foods",
		"object_class": "cls_company", "quote": "Ada Lane runs Harbor Foods.", "doc_id": id}}})
	if bad || !strings.Contains(fmt.Sprint(out), "status:added") {
		t.Fatalf("%v of %v: %v", id, doc, out)
	}
	for path, body := range map[string]string{
		"/argus.settings.v1.SettingsService/Put": `{"settings": {"search": {"limit": 7}}}`,
	} {
		if code, b := send(t, base+path, body, auth); code/100 != 2 {
			t.Fatalf("%s gave %d %s", path, code, b)
		}
	}
}

// holds opens a database with this version, and finds in it what fill put there.
func holds(t *testing.T, url string) {
	t.Helper()
	if name := lines(t, url, "SELECT value #>> '{}' FROM search.kv WHERE key = 'index.name'"); !slices.Equal(name,
		[]string{"argus-keptname"}) {
		t.Errorf("the name in the search engine is %v", name)
	}
	ts := httptest.NewServer(open(t, url, server.Options{Token: "root"}).Handler())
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

// wayBack checks that a newest version that differs from an older one only in the last number can go back to it.
func wayBack(t *testing.T, newest, older []string, st server.Database) {
	t.Helper()
	if st.OneWay && older[0] == newest[0] && older[1] != newest[1] {
		t.Errorf("%s.%s has no way back to %s.%s, so it needs a higher number than that: %v", newest[0], newest[1],
			older[0], older[1], st.Pending)
	}
}

// TestUpgradeFromEveryRelease brings the database of each release to this version. It then has the same tables as a new
// one, and everything that was in it. Between two releases that differ only in the last number there is a way back.
func TestUpgradeFromEveryRelease(t *testing.T) {
	dbtest.Server(t)
	fresh := dbtest.Database(t)
	if err := server.Migrate(t.Context(), fresh, "test"); err != nil {
		t.Fatal(err)
	}
	want := lines(t, fresh, catalog, server.Schemas())
	all := releases(t)
	for _, r := range all {
		t.Run(r[0]+"."+r[1], func(t *testing.T) {
			packed, err := os.ReadFile(kept(r[0] + "." + r[1]))
			if err != nil {
				t.Fatal(err)
			}
			old := restore(t, packed)
			st, err := server.Look(t.Context(), old)
			if err != nil || st.New || st.Version != r[0]+"."+r[1] {
				t.Errorf("before the upgrade it is %+v %v", st, err)
			}
			wayBack(t, all[0], r, st)
			for range 2 {
				if err := server.Migrate(t.Context(), old, "test"); err != nil {
					t.Fatal(err)
				}
			}
			if got := lines(t, old, catalog, server.Schemas()); len(want) < 1000 || !slices.Equal(got, want) {
				t.Errorf("it has other tables than a new one, %d lines and %d", len(got), len(want))
			}
			left := lines(t, old, "SELECT nspname FROM pg_namespace WHERE nspname LIKE '%\\_before'")
			if len(left) > 0 {
				t.Errorf("left behind: %v", left)
			}
			holds(t, old)
		})
	}
}

// TestKeepDatabase makes the database that the next versions are tested with, and reads it back.
func TestKeepDatabase(t *testing.T) {
	dbtest.Server(t)
	version := cmp.Or(*keep, "v9.9.9")
	packed := dump(t, fill(t, version))
	url := restore(t, packed)
	if st, err := server.Look(t.Context(), url); err != nil || st.Version != version || len(st.Pending) > 0 {
		t.Errorf("it is %+v %v", st, err)
	}
	holds(t, url)
	if *keep == "" || t.Failed() {
		return
	}
	if err := os.WriteFile(kept(*keep), packed, 0o600); err != nil {
		t.Fatal(err)
	}
}

// later is this version with one more file per schema, which adds a column to each table.
func later(t *testing.T, url string) []db.Part {
	t.Helper()
	parts := core.Parts()
	for i, p := range parts {
		sql := lines(t, url, `SELECT format('ALTER TABLE %I ADD COLUMN of_later text', tablename) FROM pg_tables
			WHERE schemaname = $1 AND tablename <> 'migrations'`, p.Schema)
		parts[i].Files = append(slices.Clip(p.Files), fstest.MapFS{"90000_later.sql": {
			Data: []byte("-- additive: a test\n" + strings.Join(sql, ";\n") + ";\n")}})
	}
	return parts
}

// reader starts an argus with its worker. It gives the address, and a function that drops a file and waits until the
// worker has read it.
func reader(t *testing.T, url string) (string, func(name string)) {
	t.Helper()
	s := open(t, url, server.Options{Token: "root"})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	go func() { _ = s.Work(t.Context()) }()
	return ts.URL, func(name string) {
		t.Helper()
		_, b := send(t, ts.URL+"/ui/uploads?name="+name, "Ada Lane runs "+name+".",
			map[string]string{"Authorization": "Bearer root"})
		var run struct{ ID string }
		if err := json.Unmarshal([]byte(b), &run); err != nil || run.ID == "" {
			t.Fatalf("%s gave %s", name, b)
		}
		soon(t, name+" is read", func() bool {
			_, b := look(t, ts.URL+"/ui/uploads/"+run.ID, "root", "default")
			return strings.Contains(b, `"status":"done"`)
		})
	}
}

// TestAnAdditionUnderARunningArgus gives every table one more column while an argus runs, as a later version may. The
// running one then does everything that it did before, with the statements that it prepared before too. So does one of
// the same version that starts afterwards.
func TestAnAdditionUnderARunningArgus(t *testing.T) {
	dbtest.Server(t)
	url := dbtest.Database(t)
	base, drop := reader(t, url)
	drop("before.txt")
	if err := db.Upgrade(t.Context(), url, "later", later(t, url)); err != nil {
		t.Fatal(err)
	}
	drop("after.txt")
	feed(t, base)
	_, drop = reader(t, url)
	drop("again.txt")
	execute(t, url, `INSERT INTO search.kv VALUES ('default', 'default', 'index.name', '"argus-keptname"')
		ON CONFLICT (tenant, namespace, key) DO UPDATE SET value = excluded.value`)
	holds(t, url)
}

// TestANewerDatabase checks what an argus says that runs while a newer one changes the database.
func TestANewerDatabase(t *testing.T) {
	dbtest.Server(t)
	url := dbtest.Database(t)
	ts := httptest.NewServer(open(t, url, server.Options{Version: "v1.0.0"}).Handler())
	defer ts.Close()
	if code, b := look(t, ts.URL+"/readyz", "", "default"); code != http.StatusOK {
		t.Fatalf("before: %d %s", code, b)
	}
	execute(t, url, `INSERT INTO knowledge.migrations (version, name, program, one_way)
		VALUES (900, '00900_new.sql', 'v2.0.0', true);
		SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = current_database()
			AND pid <> pg_backend_pid()`)
	soon(t, "the reason", func() bool {
		code, b := look(t, ts.URL+"/readyz", "", "default")
		return code == http.StatusServiceUnavailable && strings.Contains(b, "Start v2.0.0 or a later one")
	})
	if _, err := server.Open(t.Context(), server.Options{DatabaseURL: url}); !errors.Is(err, server.ErrNewer) {
		t.Errorf("another start gave %v", err)
	}
}
