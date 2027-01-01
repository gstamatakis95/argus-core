// Deleting a workspace: everything in its namespaces goes, and nothing of another.

package core

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"connectrpc.com/connect"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	"github.com/gstamatakis95/argus-knowledge-base/docs"
	accessv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1"
	testsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/ask"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/search"
	"github.com/gstamatakis95/argus-knowledge-base/internal/automation/rules"
	"github.com/gstamatakis95/argus-knowledge-base/internal/automation/rules/rulestest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/pg"
	kitdocs "github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/namespaces"
	"github.com/gstamatakis95/argus-knowledge-base/internal/people/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/blob"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/stream"
	"github.com/gstamatakis95/argus-knowledge-base/ports/stream/kafka"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// furnish makes a workspace with two namespaces that each hold a thing people did, and a file that waits.
func furnish(ctx context.Context, d *Domains, files blob.Store, tenant string) error {
	if _, err := d.Access.CreateWorkspace(ctx, connect.NewRequest(&accessv1.CreateWorkspaceRequest{Id: tenant,
		Name: tenant})); err != nil {
		return err
	}
	if _, err := d.Access.CreateNamespace(ctx, connect.NewRequest(&accessv1.CreateNamespaceRequest{Tenant: tenant,
		Name: "side"})); err != nil {
		return err
	}
	for _, ns := range []string{scope.DefaultNamespace, "side"} {
		s := scope.Scope{Tenant: tenant, Namespace: ns}
		rv, err := d.Review.For(ctx, s)
		if err != nil {
			return err
		}
		if _, err := rv.SaveView(scope.With(ctx, s), "Mine", "queue", map[string]any{}, false, "Ann"); err != nil {
			return err
		}
		if _, err := d.Jobs.Enqueue(ctx, s, jobs.Job{Kind: "other"}); err != nil {
			return err
		}
	}
	_, err := files.Put(ctx, tenant+"/default/file", strings.NewReader("text"), "text/plain")
	return err
}

// stillThere checks that all of a workspace is kept, or none of it.
func stillThere(ctx context.Context, t *testing.T, d *Domains, files blob.Store, tenant string, kept bool) {
	t.Helper()
	left, err := files.List(ctx, tenant+"/")
	if err != nil || len(left) > 0 != kept {
		t.Errorf("%s has %d files, %v", tenant, len(left), err)
	}
	for _, ns := range []string{scope.DefaultNamespace, "side"} {
		st, err := d.Review.Store().For(ctx, scope.Scope{Tenant: tenant, Namespace: ns})
		if err != nil {
			t.Fatal(err)
		}
		if first, err := st.FirstKnown(ctx); err != nil || (first != "") != kept {
			t.Errorf("%s/%s was first written at %q, %v", tenant, ns, first, err)
		}
	}
	me, err := d.Access.Me(ctx, connect.NewRequest(&accessv1.MeRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(me.Msg.GetWorkspaces(), func(w *accessv1.Workspace) bool {
		return w.GetId() == tenant
	}) != kept {
		t.Errorf("%s is listed: %v", tenant, !kept)
	}
}

// TestADeletedWorkspaceIsErased deletes one of two workspaces that hold the same. The jobs of the other one stay: the
// two that furnish files, and the one that loads its sample.
func TestADeletedWorkspaceIsErased(t *testing.T) {
	ctx, files := context.Background(), blob.NewMemory()
	d, err := Open(ctx, Options{URL: dbtest.Database(t), Blobs: files})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	d.Access.Operator = func(http.Header) bool { return true }
	for _, tenant := range []string{"acme", "globex"} {
		if err := furnish(ctx, d, files, tenant); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Access.DeleteWorkspace(ctx, connect.NewRequest(&accessv1.DeleteWorkspaceRequest{Tenant: "acme",
		Confirm: "acme"})); err != nil {
		t.Fatal(err)
	}
	w := &jobs.Worker{Store: d.Jobs, Kinds: []string{EraseKind}, Handler: d.Run}
	if _, err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	for tenant, kept := range map[string]bool{"acme": false, "globex": true} {
		stillThere(ctx, t, d, files, tenant, kept)
	}
	if stats, err := d.Jobs.Stats(ctx); err != nil || stats[jobs.Ready].Depth != 3 {
		t.Errorf("%+v jobs are left, %v", stats, err)
	}
}

// TestNothingOfADeletedWorkspaceStays deletes a workspace that has the sample, and looks through every table of the
// database that says whose its rows are. The queue keeps the job that erased it.
func TestNothingOfADeletedWorkspaceStays(t *testing.T) {
	dbtest.Server(t)
	ctx, url := context.Background(), dbtest.Database(t)
	d, err := Open(ctx, Options{URL: url, Blobs: blob.NewMemory()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	d.Access.Operator = func(http.Header) bool { return true }
	if _, err := d.Access.CreateWorkspace(ctx, connect.NewRequest(&accessv1.CreateWorkspaceRequest{Id: "acme",
		Name: "Acme"})); err != nil {
		t.Fatal(err)
	}
	work(t, d)
	before := holding(t, url, "acme", ofWorkspaces)
	for _, table := range []string{"registry.ontology_snapshots", "knowledge.rule_sets", "answertests.versions",
		"search.kv"} {
		if !slices.Contains(before, table) {
			t.Errorf("the workspace has nothing in %s, so this test does not see it erased", table)
		}
	}
	if _, err := d.Access.DeleteWorkspace(ctx, connect.NewRequest(&accessv1.DeleteWorkspaceRequest{Tenant: "acme",
		Confirm: "acme"})); err != nil {
		t.Fatal(err)
	}
	work(t, d)
	if left := holding(t, url, "acme", ofWorkspaces); !slices.Equal(left, []string{"argus_ops.jobs"}) {
		t.Errorf("rows are left in %v", left)
	}
}

// TestARestartKeepsAutomations starts Argus again on a database whose automations are in another scope than the
// standard one. Each is checked against the ontology of its own scope, so it stays live.
func TestARestartKeepsAutomations(t *testing.T) {
	ctx, o := context.Background(), Options{URL: dbtest.Database(t), Blobs: blob.NewMemory()}
	o.Config.SecretsKeyFile = filepath.Join(t.TempDir(), "key")
	d, err := Open(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	d.Access.Operator = func(http.Header) bool { return true }
	_, err = d.Access.CreateWorkspace(ctx, connect.NewRequest(&accessv1.CreateWorkspaceRequest{Id: "acme",
		Name: "Acme"}))
	if err != nil {
		d.Close()
		t.Fatal(err)
	}
	work(t, d)
	before := automations(t, d)
	d.Close()
	if !slices.ContainsFunc(before, func(s string) bool { return strings.HasSuffix(s, " "+rules.Live+" ") }) {
		t.Fatalf("no automation is live, so this test sees none paused: %q", before)
	}
	if d, err = Open(ctx, o); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	if err := d.ResumeRules(ctx); err != nil {
		t.Fatal(err)
	}
	if after := automations(t, d); !slices.Equal(before, after) {
		t.Errorf("the automations were\n%q and are\n%q", before, after)
	}
}

// automations lists the automations outside the standard scope, each with its state and why it is paused.
func automations(t *testing.T, d *Domains) []string {
	t.Helper()
	scopes, err := d.Search.Scopes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, s := range scopes[1:] {
		r, err := d.Rules.For(t.Context(), s)
		if err != nil {
			t.Fatal(err)
		}
		list, err := r.List(scope.With(t.Context(), s))
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range list {
			out = append(out, fmt.Sprintf("%s/%s %s %s %s", s.Tenant, s.Namespace, x.ID, x.State, x.Note))
		}
	}
	return out
}

// TestNothingOfADeletedNamespaceStays deletes a namespace that has the sample, a run of an answer test, a file and
// a job that wait. Then it looks through every table of the database that says in which namespace its rows are. The
// namespace beside it keeps its own.
func TestNothingOfADeletedNamespaceStays(t *testing.T) {
	dbtest.Server(t)
	ctx, url, files := context.Background(), dbtest.Database(t), blob.NewMemory()
	d, err := Open(ctx, Options{URL: url, Blobs: files})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	d.Access.Operator = func(http.Header) bool { return true }
	if err := furnish(ctx, d, files, "acme"); err != nil {
		t.Fatal(err)
	}
	work(t, d)
	name := filled(ctx, t, d, files, "acme")
	before := holding(t, url, name, ofNamespaces)
	for _, table := range []string{"access.grants", "alerts.versions", "answertests.runs", "argus_ops.jobs",
		"clusters.pins", "ingest.documents", "knowledge.assertions", "livedocs.documents", "records.records",
		"registry.ontology_snapshots", "rules.rules", "search.kv", "taxonomies.taxonomies"} {
		if !slices.Contains(before, table) {
			t.Errorf("the namespace has nothing in %s, so this test does not see it erased", table)
		}
	}
	side := holding(t, url, "side", ofNamespaces)
	if err := d.Namespaces.Delete(ctx, "acme", name, name, "Ann"); err != nil {
		t.Fatal(err)
	}
	work(t, d)
	if left := holding(t, url, name, ofNamespaces); len(left) > 0 {
		t.Errorf("rows are left in %v", left)
	}
	if left, err := files.List(ctx, "acme/"+name+"/"); err != nil || len(left) > 0 {
		t.Errorf("the files %v are left, %v", left, err)
	}
	if kept := holding(t, url, "side", ofNamespaces); len(side) == 0 || !slices.Equal(kept, side) {
		t.Errorf("the namespace beside it has rows in %v, and had them in %v", kept, side)
	}
}

// filled gives the sample of a workspace a run of its answer test, a file that waits and a job that waits. It says
// what its namespace is called.
func filled(ctx context.Context, t *testing.T, d *Domains, files blob.Store, tenant string) string {
	t.Helper()
	list, err := d.Namespaces.List(ctx, tenant)
	at := slices.IndexFunc(list, func(n namespaces.Namespace) bool { return n.Sample != "" })
	if err != nil || at < 0 {
		t.Fatalf("no sample is in %v, %v", list, err)
	}
	s := scope.Scope{Tenant: tenant, Namespace: list[at].Name}
	sets, err := d.Tests.Datasets(ctx, s)
	if err != nil || len(sets) == 0 {
		t.Fatalf("the datasets are %v, %v", sets, err)
	}
	if _, err := d.Tests.StartRun(ctx, s, &testsv1.StartRunRequest{DatasetId: sets[0].GetId()}); err != nil {
		t.Fatal(err)
	}
	work(t, d)
	if _, err := files.Put(ctx, s.Key()+"/file", strings.NewReader("text"), "text/plain"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Jobs.Enqueue(ctx, s, jobs.Job{Kind: "other"}); err != nil {
		t.Fatal(err)
	}
	return s.Namespace
}

// work does all the jobs that are due.
func work(t *testing.T, d *Domains) {
	t.Helper()
	w := &jobs.Worker{Store: d.Jobs, Handler: d.Run, Kinds: slices.Collect(maps.Keys(d.JobHandlers()))}
	for did := 1; did > 0; {
		var err error
		if did, err = w.RunOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

// column is a column of a table that says whose a row is.
type column struct{ Table, Name string }

// The names of the columns that say of which workspace a row is, and of which namespace.
var (
	ofWorkspaces = []string{"tenant", "tenant_id", "workspace"}
	ofNamespaces = []string{"namespace", "target", "only_in"}
)

// holding lists the tables of a database that hold rows of a workspace or a namespace, which one of some columns names.
func holding(t *testing.T, url, name string, in []string) []string {
	t.Helper()
	d, err := pg.Open(t.Context(), url, "public")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	rows, err := d.Pool.Query(t.Context(), `SELECT table_schema || '.' || table_name, column_name
		FROM information_schema.columns JOIN information_schema.tables USING (table_schema, table_name)
		WHERE column_name = ANY($1) AND table_type = 'BASE TABLE'
		AND table_schema NOT IN ('pg_catalog', 'information_schema') ORDER BY 1`, in)
	if err != nil {
		t.Fatal(err)
	}
	var columns []column
	for rows.Next() {
		var c column
		if err := rows.Scan(&c.Table, &c.Name); err != nil {
			t.Fatal(err)
		}
		columns = append(columns, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range columns {
		var has bool
		look := fmt.Sprintf("SELECT EXISTS (SELECT FROM %s WHERE %s = $1)", c.Table, c.Name)
		if err := d.Pool.QueryRow(t.Context(), look, name).Scan(&has); err != nil {
			t.Fatal(err)
		}
		if has {
			out = append(out, c.Table)
		}
	}
	return out
}

// Tests that the guides name every stage, algorithm and parameter with its default, and every step that may ask a
// model. All the domains are linked into this package, so the registry is complete here.

// TestAlgorithmsAreDocumented compares docs/pages/algorithms.html with the registry.
func TestAlgorithmsAreDocumented(t *testing.T) {
	b, err := os.ReadFile("../../docs/pages/algorithms.html")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	for _, a := range algo.List() {
		row := fmt.Sprintf("<tr><td><code>%s</code></td><td><code>%s</code></td>", a.Stage, a.Name)
		i := strings.Index(doc, row)
		if i < 0 {
			t.Errorf("docs/pages/algorithms.html has no row %s", row)
			continue
		}
		line, _, _ := strings.Cut(doc[i:], "\n")
		for name, v := range a.Params {
			val, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			want := fmt.Sprintf("<code>%s=%s</code>", name, strings.Trim(string(val), `"`))
			if !strings.Contains(line, want) {
				t.Errorf("the row of %s=%s lacks %s", a.Stage, a.Name, want)
			}
		}
	}
}

// TestModelStepsAreDocumented compares docs/pages/llm-gateway.html with the steps that have a standard model.
func TestModelStepsAreDocumented(t *testing.T) {
	b, err := os.ReadFile("../../docs/pages/llm-gateway.html")
	if err != nil {
		t.Fatal(err)
	}
	for step := range llmgateway.Defaults {
		if !strings.Contains(string(b), "<code>"+step+"</code>") {
			t.Errorf("docs/pages/llm-gateway.html does not name the step %s", step)
		}
	}
}

// The options of a run of answer tests, as they reach Ask.

// Tests of the followers: one at a time, a wait that doubles after each failure, and silence after the end.

// TestFollowersTryAgain fails twice and then works.
func TestFollowersTryAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var at []time.Duration
		begin := time.Now()
		f := newFollowers("test", "a test", func(context.Context, scope.Scope) error {
			if at = append(at, time.Since(begin)); len(at) < 3 {
				return errors.New("the queue is away")
			}
			return nil
		})
		f.follow(scope.Default)
		time.Sleep(time.Hour)
		synctest.Wait()
		if len(at) != 3 || at[0] != 0 || at[1] != firstRetry || at[2] != 3*firstRetry {
			t.Errorf("tried after %v", at)
		}
		f.stop()
		f.follow(scope.Default)
		synctest.Wait()
		if len(at) != 3 || len(f.of) != 0 {
			t.Errorf("worked after the end: %v", at)
		}
	})
}

// Tests of the way from a document to its facts.

// TestEveryPartOfALongTableIsReadWithItsHeader reads a Confluence table that is stored in several passages by rules.
func TestEveryPartOfALongTableIsReadWithItsHeader(t *testing.T) {
	const rows = 200
	ctx := scope.With(context.Background(), scope.Default)
	d, err := Open(ctx, Options{URL: dbtest.Database(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	g, err := d.IngestIn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var page strings.Builder
	page.WriteString("<h1>Tickets</h1><table><tbody><tr><th>Ticket</th><th>Account</th><th>Priority</th></tr>")
	for i := range rows {
		fmt.Fprintf(&page, "<tr><td>TCK-%d</td><td>Juniper Retail Holdings</td><td>low</td></tr>", 1000+i)
	}
	page.WriteString("</tbody></table>")
	id, err := g.Content(ctx, page.String(), "confluence_storage", "tickets", "Tickets", nil)
	if err != nil {
		t.Fatal(err)
	}
	stored := extraction.StoredDocs{R: kitdocs.Reader{Store: g.Library()}, Marks: extraction.NewMemMarks()}
	if parts, err := stored.Chunks(ctx, id); err != nil || len(parts) < 2 {
		t.Fatalf("the table is not cut: %d parts, %v", len(parts), err)
	}
	dx, err := extraction.ExtractDocument(ctx, stored, extraction.NewHeuristic(), id, &extraction.SchemaView{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, f := range dx.Facts {
		got[f.SubjectType+" "+f.Predicate]++
	}
	if want := map[string]int{"ticket account": rows, "ticket priority": rows}; !maps.Equal(got, want) {
		t.Errorf("read %v, want %v", got, want)
	}
	showsColumns(ctx, t, d, fmt.Sprintf("TCK-%d", 1000+rows-1))
}

// showsColumns finds a word of the last part of a table, with a search and with a question, and wants the names of the
// columns beside it.
func showsColumns(ctx context.Context, t *testing.T, d *Domains, word string) {
	t.Helper()
	const head = "| Ticket | Account | Priority |"
	b, err := d.Search.For(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found, err := b.Search(ctx, search.Request{Q: word, Kinds: []string{"chunks"}})
	if err != nil {
		t.Fatal(err)
	}
	if rs, _ := found["results"].([]map[string]any); len(rs) == 0 || rs[0]["table_header"] != head {
		t.Errorf("searching %s finds %v", word, rs)
	}
	asker, err := d.Asker(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a, err := asker.Ask(ctx, ask.Request{Question: "What is the priority of " + word + "?", Mode: "rules"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(a.Citations, func(c ask.Citation) bool {
		return strings.Contains(c.Evidence[0].Quote, word) && string(c.Evidence[0].Context) == head
	}) {
		t.Errorf("asking about %s cites %+v", word, a.Citations)
	}
}

// Tests of the files that make the tables: every one is used, and none changes once it is on main.

// addFiles adds the files that are not in the list yet: go test ./internal/core -run TestFilesStay -args -add
var addFiles = flag.Bool("add", false, "add new migrations to testdata/migrations.sum")

// migrationFiles finds the files in the source tree, without those that only a database of v0.3.0 needs.
func migrationFiles(t *testing.T) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir("..", func(path string, _ fs.DirEntry, err error) error {
		if filepath.Base(filepath.Dir(path)) == "migrations" && filepath.Ext(path) == ".sql" &&
			filepath.Base(path) != "upgrade.sql" {
			out = append(out, filepath.ToSlash(path))
		}
		return err
	})
	if err != nil || len(out) < 20 {
		t.Fatalf("found %d files: %v", len(out), err)
	}
	return out
}

// TestEveryFileIsUsed looks for each file in the parts.
func TestEveryFileIsUsed(t *testing.T) {
	used := map[string]bool{}
	for _, p := range Parts() {
		for _, f := range p.Files {
			names, err := fs.Glob(f, "*.sql")
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range names {
				used[n] = true
			}
		}
	}
	for _, f := range migrationFiles(t) {
		if !used[filepath.Base(f)] {
			t.Errorf("Parts() leaves out %s", f)
		}
	}
}

// TestFilesStay compares every file with what it was when it was added. A database notes that a file ran and never runs
// it again, so a change of the file would reach new databases only.
func TestFilesStay(t *testing.T) {
	const list = "testdata/migrations.sum"
	b, err := os.ReadFile(list)
	if err != nil && !*addFiles {
		t.Fatal(err)
	}
	was := map[string]string{}
	for line := range strings.Lines(string(b)) {
		sum, path, _ := strings.Cut(strings.TrimSpace(line), "  ")
		was[path] = sum
	}
	for _, file := range migrationFiles(t) {
		text, err := os.ReadFile(file) //nolint:gosec // a file of this repository
		if err != nil {
			t.Fatal(err)
		}
		path := strings.TrimPrefix(file, "../")
		sum := fmt.Sprintf("%x", sha256.Sum256(text))
		switch old := was[path]; {
		case old == "" && *addFiles:
			b = fmt.Appendf(b, "%s  %s\n", sum, path)
		case old == "":
			t.Errorf("%s is new. Add it with: go test ./internal/core -run TestFilesStay -args -add", path)
		case old != sum:
			t.Errorf("%s was changed. Databases have run it already, so put the change into a new file", path)
		}
		delete(was, path)
	}
	for path := range was {
		t.Errorf("%s is gone, and databases of earlier versions need it", path)
	}
	if *addFiles && !t.Failed() {
		lines := slices.Sorted(strings.Lines(string(b)))
		slices.SortStableFunc(lines, func(a, b string) int { return strings.Compare(a[66:], b[66:]) })
		if err := os.WriteFile(list, []byte(strings.Join(lines, "")), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// A test of publishing a rule beside saves of the graph, with the rules service and the knowledge domain in schemas of
// one database, as they are when Argus runs: publishing holds a transaction of the rules while it waits for the graph.

// Tests that the knowledge domain keeps the contract of rules.Graph.

// owners drives the knowledge domain for the contract. Each owner starts a day after the one before.
type owners struct {
	k   *knowledge.Knowledge
	day int
}

// Add adds a thing.
func (o *owners) Add(ctx context.Context, class, name string) (string, error) {
	id, _, err := o.k.ResolveEntity(ctx, knowledge.NewEntity{ClassID: "cls_" + strings.ToLower(class), Name: name})
	return id, err
}

// Own writes that a service has an owner.
func (o *owners) Own(ctx context.Context, service, person string) error {
	o.day++
	_, err := o.k.WriteFact(ctx, knowledge.FactIn{SubjectID: service, PropertyID: "prp_owner", ObjectID: person,
		ValidFrom: "2026-01-0" + string(rune('0'+o.day)), Confidence: 0.9}, knowledge.WriteStats{})
	return err
}

// TestRulesGraph runs the contract on the knowledge domain.
func TestRulesGraph(t *testing.T) {
	rulestest.Contract(t, func(t *testing.T) (rules.Graph, rulestest.Driver) {
		o := knowledge.NewMemOntology().AddClass(knowledge.Class{ID: "cls_service", Label: "service"}).
			AddClass(knowledge.Class{ID: "cls_person", Label: "person"}).AddProperty(knowledge.Property{ID: "prp_owner",
			Kind: "object", Domain: "cls_service", Range: "cls_person", Label: "owned by", Cardinality: "one"})
		k, err := knowledge.Open(context.Background(), dbtest.Schema(t, knowledge.Migrations()...),
			scope.Default, knowledge.Options{Registry: o, Matched: func(context.Context, scope.Scope) {},
				Modes: &knowledge.Modes{Resolution: "off", Contradiction: "rules", Summaries: "off"}})
		if err != nil {
			t.Fatal(err)
		}
		return rulesGraph{k}, &owners{k: k}
	})
}

// Tests of what the services take.

// Tests of what the samples say: every fact is in the words of its document, and in the terms of the ontology.

// heading and row match what the guide to every feature lists: a heading, and a feature under it.
var (
	heading = regexp.MustCompile(`<h2 id="[^"]*">([^<]+)</h2>`)
	row     = regexp.MustCompile(`<tr><td>(.+?)</td>`)
	tag     = regexp.MustCompile(`<[^>]+>`)
)

// features are the features of the guide by the heading that each is under.
func features(t *testing.T) map[string]string {
	t.Helper()
	page, err := fs.ReadFile(docs.Files, "pages/features.html")
	if err != nil {
		t.Fatal(err)
	}
	text, _, _ := strings.Cut(string(page), `<h2 id="not-in-argus"`)
	out, under := map[string]string{}, ""
	for line := range strings.SplitSeq(text, "\n") {
		if m := heading.FindStringSubmatch(line); m != nil {
			under = html.UnescapeString(m[1])
		}
		if m := row.FindStringSubmatch(line); m != nil && !strings.HasPrefix(m[1], "<code>") {
			out[html.UnescapeString(tag.ReplaceAllString(m[1], ""))] = under
		}
	}
	return out
}

// TestToursOfSamples wants a short tour that is short, and a title of its own for each stop, since the workbench keeps
// by title what a visitor has seen.
func TestToursOfSamples(t *testing.T) {
	for _, s := range Samples() {
		titles, short := map[string]bool{}, 0
		for _, step := range s.Tour {
			if titles[step.Title] {
				t.Errorf("two stops of %s are called %q", s.ID, step.Title)
			}
			titles[step.Title] = true
			if step.Highlight {
				short++
			}
		}
		if short < 5 || short > 12 {
			t.Errorf("the short tour of %s has %d stops", s.ID, short)
		}
	}
}

// TestEveryFeatureHasDemoData keeps the first sample complete: a feature of the guide is shown by a stop of its tour,
// or the sample says why it cannot be. So whoever adds a feature adds something to try it on.
func TestEveryFeatureHasDemoData(t *testing.T) {
	s, all := Samples()[0], features(t)
	if len(all) < 45 {
		t.Fatalf("only %d features were found in the guide", len(all))
	}
	shown, headings := map[string]bool{}, slices.Collect(maps.Values(all))
	for _, step := range s.Tour {
		if !slices.Contains(headings, step.Part) || len(step.Shows) == 0 {
			t.Errorf("the stop %q is under no heading of the guide, or shows nothing", step.Title)
		}
		for _, f := range step.Shows {
			shown[f] = true
		}
	}
	for f := range all {
		if shown[f] == (s.Elsewhere[f] != "") {
			t.Errorf("give %q data and a stop in the tour of %s, or a reason under elsewhere, and not both", f, s.ID)
		}
		delete(shown, f)
	}
	for f := range s.Elsewhere {
		if all[f] == "" {
			t.Errorf("the guide has no feature %q", f)
		}
	}
	for f := range shown {
		t.Errorf("the guide has no feature %q", f)
	}
}

// Tests of listening to a queue: what a message becomes, what is refused, and that a failure loses and doubles nothing.

// apart from the default one, so that a test also sees that the scope is kept.
var team = scope.Scope{Tenant: "acme", Namespace: "team"}

// place opens an empty argus that reads facts from which new documents.
func place(t *testing.T, readNew string) *Domains {
	t.Helper()
	s := &settingsv1.Settings{Extraction: &settingsv1.Extraction{ReadNew: proto.String(readNew)}}
	d, err := Open(t.Context(), Options{URL: dbtest.Database(t),
		Config: config.Config{Settings: config.Settings{Settings: s}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	if err := d.Access.DB.Tx(t.Context(), store.Bind{Tenant: team.Tenant}, func(tx store.Tx) error {
		return tx.CreateWorkspace(t.Context(), team.Tenant, "Acme", "tester")
	}); err != nil {
		t.Fatal(err)
	}
	return d
}

// listening runs a listener until the test ends.
func listening(t *testing.T, d *Domains, src stream.Source, mapping string) {
	t.Helper()
	l, err := NewListener(d, stream.Subscription{Source: src, Map: mapping, Scope: team})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	over := make(chan struct{})
	go func() {
		defer close(over)
		l.Run(ctx)
	}()
	t.Cleanup(func() {
		stop()
		<-over
	})
}

// drained waits until a queue has only some messages left that are not done.
func drained(t *testing.T, m *stream.Memory, left int) {
	t.Helper()
	for range 600 {
		if m.Left() == left {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%d messages are left, want %d", m.Left(), left)
}

// stored maps the references of the current documents to them.
func stored(t *testing.T, d *Domains) map[string]documents.Document {
	t.Helper()
	docs, err := d.Docs.List(scope.With(t.Context(), team), documents.Query{Current: true, Body: true})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]documents.Document{}
	for _, x := range docs {
		out[x.SourceRef] = x
	}
	return out
}

// TestMappedMessages makes entries of messages in another shape. Several entries of one message each need an id.
func TestMappedMessages(t *testing.T) {
	d, m := place(t, "uploads"), stream.NewMemory("orders")
	m.Send("k", `{"lines":[{"no":1,"what":"tea"},{"no":2,"what":"milk"},{"what":"nothing"}]}`)
	listening(t, d, m, `.lines[] | {id: (.no // "" | tostring), text: .what}`)
	drained(t, m, 0)
	if got := stored(t, d); len(got) != 2 || got["orders/2"].Body != "milk\n" {
		t.Errorf("stored %v", got)
	}
	if _, err := NewListener(d, stream.Subscription{Source: m, Map: "{"}); err == nil {
		t.Error("a broken mapping was accepted")
	}
}

// flaky is a queue that cannot be opened at first and forgets once what was done.
type flaky struct {
	*stream.Memory
	opened, done int
}

// Open fails the first time.
func (f *flaky) Open(ctx context.Context) (stream.Reader, error) {
	if f.opened++; f.opened == 1 {
		return nil, errors.New("nobody is there")
	}
	r, err := f.Memory.Open(ctx)
	return flakyReader{r, f}, err
}

// flakyReader reads from a flaky queue.
type flakyReader struct {
	stream.Reader
	f *flaky
}

// Done fails the first time.
func (r flakyReader) Done(ctx context.Context) error {
	if r.f.done++; r.f.done == 1 {
		return errors.New("the line went dead")
	}
	return r.Reader.Done(ctx)
}

// TestTheSameAgain has messages come twice, since the queue did not hear that they were stored.
func TestTheSameAgain(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	t.Cleanup(func() { telemetry.Use(telemetry.Null{}) })
	d, f := place(t, "all"), &flaky{Memory: stream.NewMemory("events")}
	f.Send("a", `{"text":"Maria owns billing."}`)
	f.Send("a", `{"text":"Jonas owns billing."}`)
	f.Send("b", `{"text":"Eva owns search."}`)
	listening(t, d, f, "")
	drained(t, f.Memory, 0)
	got := stored(t, d)
	if len(got) != 2 || got["events/a"].Body != "Jonas owns billing.\n" || got["events/b"].Revision != 1 {
		t.Errorf("stored %+v", got)
	}
	n, err := d.Extraction.Waiting(scope.With(t.Context(), team))
	if err != nil || n != 2 {
		t.Errorf("%d documents wait to be read, %v", n, err)
	}
	if n := mem.Total("argus.stream.interruptions", map[string]string{"stream": "events"}); n != 2 {
		t.Errorf("%v interruptions were reported, want 2", n)
	}
}

// TestPause leaves messages in the queue while too many documents wait to be read, which nobody does here.
func TestPause(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	t.Cleanup(func() { telemetry.Use(telemetry.Null{}) })
	d, m := place(t, "all"), stream.NewMemory("events")
	for n := range mostWaiting {
		m.Send(fmt.Sprint(n), `{"text":"Something happened."}`)
	}
	listening(t, d, m, "")
	drained(t, m, 0)
	m.Send("late", `{"text":"One more."}`)
	time.Sleep(200 * time.Millisecond)
	if m.Left() != 1 {
		t.Error("the stream went on")
	}
	if mem.Total("argus.stream.paused", nil) == 0 {
		t.Error("the pause was not reported")
	}
}

// TestAStreamBringsNoNamespaceBack deletes the namespace of a stream. What comes after stays in the queue, until
// somebody makes the namespace again, and a load from the command line is refused as long.
func TestAStreamBringsNoNamespaceBack(t *testing.T) {
	d, m := place(t, "uploads"), stream.NewMemory("events")
	m.Send("a", `{"text":"Maria owns billing."}`)
	listening(t, d, m, "")
	drained(t, m, 0)
	if err := d.Namespaces.Delete(t.Context(), team.Tenant, team.Namespace, team.Namespace, "Ann"); err != nil {
		t.Fatal(err)
	}
	work(t, d)
	m.Send("b", `{"text":"Eva owns search."}`)
	time.Sleep(300 * time.Millisecond)
	list, err := d.Namespaces.List(t.Context(), team.Tenant)
	if got := stored(t, d); m.Left() != 1 || len(got) > 0 || len(list) != 1 || err != nil {
		t.Errorf("%d messages are left, and %v is stored in one of %v, %v", m.Left(), got, list, err)
	}
	_, err = LoadEntries(scope.With(t.Context(), team), d, nil, LoadOptions{})
	if !errors.Is(err, namespaces.ErrGone) {
		t.Errorf("a load into it gave %v", err)
	}
	if _, err := d.Namespaces.Create(t.Context(), team.Tenant, team.Namespace, "", "Ann"); err != nil {
		t.Fatal(err)
	}
	drained(t, m, 0)
	if got := stored(t, d); len(got) != 1 || got["events/b"].Body == "" {
		t.Errorf("stored %v once it was made again", got)
	}
}

// Two processes that read the same topic of a Kafka in the process, one of which Kafka takes for dead while it still
// works on its messages.

// wire is the network of one process, which can be cut.
type wire struct {
	cut   atomic.Bool
	mu    sync.Mutex
	conns []net.Conn
}

// dial connects unless the network is cut.
func (w *wire) dial(ctx context.Context, network, host string) (net.Conn, error) {
	if w.cut.Load() {
		return nil, errors.New("the network is cut")
	}
	c, err := (&net.Dialer{}).DialContext(ctx, network, host)
	if err == nil {
		w.mu.Lock()
		w.conns = append(w.conns, c)
		w.mu.Unlock()
	}
	return c, err
}

// drop cuts the network.
func (w *wire) drop() {
	w.cut.Store(true)
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range w.conns {
		_ = c.Close()
	}
}

// member opens the topic as one process of the group.
func member(t *testing.T, at []string, w *wire) (kafka.Topic, stream.Reader) {
	t.Helper()
	x, err := kafka.New(kafka.Options{Name: "events", Brokers: at, Topic: "events", Group: "g",
		Client: []kgo.Opt{kgo.Dialer(w.dial), kgo.SessionTimeout(time.Second),
			kgo.HeartbeatInterval(100 * time.Millisecond)}})
	if err != nil {
		t.Fatal(err)
	}
	r, err := x.Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	return x, r
}

// TestALostMemberOverwritesNothing has a process take the first version of an entry and lose Kafka. Another one gets
// all versions and stores them. Then the first process stores what it still has.
func TestALostMemberOverwritesNothing(t *testing.T) {
	c, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, "events"),
		kfake.GroupMinSessionTimeout(100*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	cl, err := kgo.NewClient(kgo.SeedBrokers(c.ListenAddrs()...), kgo.DefaultProduceTopic("events"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.Close)
	send := func(value string) {
		if err := cl.ProduceSync(t.Context(), &kgo.Record{Value: []byte(value)}).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}
	d, net := place(t, "uploads"), &wire{}
	send(`{"id":"a","text":"The first text."}`)
	src, lost := member(t, c.ListenAddrs(), net)
	old, err := lost.Next(t.Context())
	if err != nil || len(old) != 1 {
		t.Fatal(old, err)
	}
	net.drop()
	send(`{"id":"a","text":"The second text."}`)
	send(`{"id":"a","text":"The third text."}`)
	_, other := member(t, c.ListenAddrs(), &wire{})
	l, err := NewListener(d, stream.Subscription{Source: src, Scope: team})
	if err != nil {
		t.Fatal(err)
	}
	for n := 0; n < 3; {
		some, err := other.Next(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		n += len(some)
		if err := errors.Join(l.take(t.Context(), some), other.Done(t.Context())); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.take(t.Context(), old); err != nil {
		t.Fatal(err)
	}
	if a := stored(t, d)["events/a"]; a.Body != "The third text.\n" || a.Revision != 3 {
		t.Errorf("the entry says %q in revision %d", a.Body, a.Revision)
	}
}
