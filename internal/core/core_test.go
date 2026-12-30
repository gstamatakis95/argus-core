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
	"log/slog"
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
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	askv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ask/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/ask"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/search"
	"github.com/gstamatakis95/argus-knowledge-base/internal/automation/rules"
	"github.com/gstamatakis95/argus-knowledge-base/internal/automation/rules/rulestest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	kitdocs "github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/people/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/blob"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/secrets"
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

// TestAskOptionsReachAsk reads Reflect, a limit and a source out of the options of a run, and nothing out of none.
func TestAskOptionsReachAsk(t *testing.T) {
	o := &pb.AskOptions{Mode: askv1.AnswerMode_ANSWER_MODE_REFLECT, Limits: &askv1.Limits{Tokens: 9000},
		Include: &askv1.Include{Summaries: proto.Bool(false)}}
	got := optionsOf(o)
	if err := (testAnswerer{}).Check(o); err != nil || !got.Reflect || got.Summaries == nil || *got.Summaries {
		t.Errorf("%+v (%v)", got, err)
	}
	if err := (testAnswerer{}).Check(nil); err != nil || optionsOf(nil).Reflect {
		t.Errorf("a run without options: %v", err)
	}
}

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

// TestFollowersOneAtATime is told three times during one look, and looks once more.
func TestFollowersOneAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, busy := 0, false
		f := newFollowers("test", "a test", func(context.Context, scope.Scope) error {
			if busy {
				t.Error("two at a time")
			}
			busy = true
			time.Sleep(time.Second)
			n, busy = n+1, false
			return nil
		})
		for range 3 {
			f.follow(scope.Default)
			time.Sleep(100 * time.Millisecond)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if f.stop(); n != 2 {
			t.Errorf("looked %d times", n)
		}
	})
}

// TestFollowersRest is told all the time, and looks at once and then after each rest. The end does not wait for one.
func TestFollowersRest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var at []time.Duration
		begin := time.Now()
		f := newFollowers("test", "a test", func(context.Context, scope.Scope) error {
			at = append(at, time.Since(begin))
			time.Sleep(time.Millisecond)
			return nil
		})
		f.rest = time.Minute
		for range 100 {
			f.follow(scope.Default)
			time.Sleep(time.Second)
		}
		synctest.Wait()
		if len(at) != 2 || at[0] != 0 || at[1] != time.Minute+time.Millisecond {
			t.Errorf("looked after %v", at)
		}
		end := time.Now()
		if f.stop(); time.Since(end) > time.Second {
			t.Errorf("the end came after %v", time.Since(end))
		}
	})
}

// Tests of the way from a document to its facts.

// TestLearnFromTwice queues the reading of one document twice.
func TestLearnFromTwice(t *testing.T) {
	all := config.Settings{Settings: &settingsv1.Settings{Extraction: &settingsv1.Extraction{
		ReadNew: proto.String("all")}}}
	ctx := scope.With(context.Background(), scope.Default)
	d, err := Open(ctx, Options{URL: dbtest.Database(t), Config: config.Config{Settings: all}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	g, err := d.IngestIn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id, err := g.Content(ctx, "Dana: Acme is on the Pro plan.", "transcript_text", "call-1", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if ps, err := d.Extraction.Progress(ctx, []string{id}); err != nil || !ps[id].Unread() {
			t.Errorf("the document is %v %v", ps[id], err)
		}
		if err := d.learnFrom(ctx, id, ""); err != nil {
			t.Error(err)
		}
	}
}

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

// owned is a rule on a new owner of a service.
const owned = `document: { dsl: '1.1.0', namespace: demo, name: owned, version: '1.0.0' }
schedule: { on: { one: { with: { type: argus.fact.added, property: ownedBy } } } }
input: { from: '${ .[0] }' }
do:
  - note: { call: 'log:1.0.0@default', with: { text: '${ .subject.name }' } }
`

// late is a graph where something happens between the publishing of a rule and its start for what holds.
type late struct {
	rulesGraph
	happens func()
}

// StartNow lets it happen first.
func (g late) StartNow(ctx context.Context, defs []flow.Def, limit int) (int, error) {
	g.happens()
	return g.rulesGraph.StartNow(ctx, defs, limit)
}

// TestPublishingBesideSaves publishes a rule that also starts for what holds while one save is under way, and has
// another save come before the start. The rule starts once for each owner, the one that was there before included.
func TestPublishingBesideSaves(t *testing.T) {
	ctx, url := context.Background(), dbtest.Database(t)
	schema := func(name string, own []fs.FS) db.DB {
		d, err := db.Open(ctx, url, name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(d.Close)
		if err := d.Migrate(ctx, own...); err != nil {
			t.Fatal(err)
		}
		return d
	}
	o := knowledge.NewMemOntology().AddClass(knowledge.Class{ID: "cls_service", Label: "service"}).
		AddClass(knowledge.Class{ID: "cls_person", Label: "person"}).AddProperty(knowledge.Property{ID: "prp_owner",
		Kind: "object", Domain: "cls_service", Range: "cls_person", Label: "owned by", Cardinality: "one"})
	k, err := knowledge.Open(ctx, schema("knowledge", knowledge.Migrations()), scope.Default,
		knowledge.Options{Registry: o, Matched: func(context.Context, scope.Scope) {},
			Modes: &knowledge.Modes{Resolution: "off", Contradiction: "rules", Summaries: "off"}})
	if err != nil {
		t.Fatal(err)
	}
	own := func(ctx context.Context, service string) error {
		by := &owners{k: k}
		id, err := by.Add(ctx, "Service", service)
		if err != nil {
			return err
		}
		ann, err := by.Add(ctx, "Person", "Ann")
		if err != nil {
			return err
		}
		return by.Own(ctx, id, ann)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	r, err := rules.Open(ctx, schema(rules.Schema, rules.Migrations()), scope.Default, rules.Options{
		Jobs: dbtest.Jobs(t), Secrets: &secrets.Memory{},
		Actions: func(rules.Connections) rules.Source { return rules.Log(slog.Default()) },
		Graphs: func(context.Context, scope.Scope) (rules.Graph, error) {
			return late{rulesGraph{k}, func() { must(own(ctx, "Late")) }}, nil
		}})
	must(err)
	must(own(ctx, "Before"))
	_, err = r.Save(ctx, "ana", "", owned, time.Time{})
	must(err)

	wrote, finish, saved := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		saved <- k.Store().InTx(ctx, func(ctx context.Context) error {
			err := own(ctx, "Slow")
			close(wrote)
			<-finish
			return err
		})
	}()
	<-wrote
	time.AfterFunc(200*time.Millisecond, func() { close(finish) })
	limited, stop := context.WithTimeout(ctx, 20*time.Second)
	defer stop()
	_, started, err := r.Publish(limited, "ana", "owned", rules.Publishing{Now: true})
	must(err)
	must(<-saved)
	_, err = r.Follow(ctx)
	must(err)
	runs, err := r.Runs(ctx, rules.RunFilter{})
	if err != nil || len(runs) != 3 || started != 2 {
		t.Errorf("%d runs, %d for what held, want 3 and 2 (%v)", len(runs), started, err)
	}
}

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

// TestMaxDocument compares the largest message with a small and a large limit for files.
func TestMaxDocument(t *testing.T) {
	prev := kset.Current()
	defer kset.Install(prev)
	for mb, want := range map[int32]int{1: rpc.MaxMessage, 100: 204 << 20} {
		kset.Install(&kset.Resolver{Deployment: &settingsv1.Settings{Uploads: &settingsv1.Uploads{MaxMb: &mb}}})
		if got := maxDocument(); got != want {
			t.Errorf("a limit of %d MB for files gives %d for a call, want %d", mb, got, want)
		}
	}
}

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

// TestFactsAreInTheirDocuments holds every quote to its text, and what it says to the quote.
func TestFactsAreInTheirDocuments(t *testing.T) {
	for _, s := range Samples() {
		for _, x := range s.Sources {
			for _, f := range x.Facts {
				if !strings.Contains(x.Text, f.Quote) {
					t.Errorf("%s does not say %q", x.ID, f.Quote)
				}
				if !strings.Contains(f.Quote, f.What) {
					t.Errorf("%s: %q is not in %q", x.ID, f.What, f.Quote)
				}
				for _, day := range []string{f.From, f.To} {
					if _, err := time.Parse(time.DateOnly, day); day != "" && err != nil {
						t.Errorf("%s: %q is not a day", x.ID, day)
					}
				}
			}
		}
	}
}

// TestFactsFitTheOntology checks that every fact is about a known thing and uses a property that takes what it says.
func TestFactsFitTheOntology(t *testing.T) {
	for _, s := range Samples() {
		class := map[string]string{}
		for id, names := range s.Things {
			if !slices.ContainsFunc(s.Ontology.Classes, func(c SampleClass) bool { return c.ID == id }) {
				t.Errorf("there is no class %s", id)
			}
			for _, n := range names {
				class[n] = id
			}
		}
		for _, x := range s.Sources {
			for _, f := range x.Facts {
				link := slices.ContainsFunc(s.Ontology.Relations, func(p SampleProperty) bool { return p.ID == f.Says })
				value := slices.ContainsFunc(s.Ontology.Attributes,
					func(p SampleProperty) bool { return p.ID == f.Says })
				if class[f.About] == "" || link != (class[f.What] != "") || link == value {
					t.Errorf("%s: %s %s %s does not fit", x.ID, f.About, f.Says, f.What)
				}
			}
		}
	}
}

// TestSourcesArePublished checks that every document names where it is from and is not from the future.
func TestSourcesArePublished(t *testing.T) {
	for _, s := range Samples() {
		for _, x := range s.Sources {
			if !strings.HasPrefix(x.URL, "https://") || x.Known.Before(x.Day) || x.Known.After(time.Now()) {
				t.Errorf("%s: %s, %s, %s", x.ID, x.URL, x.Day, x.Known)
			}
			if first, _, _ := strings.Cut(x.Text, "\n"); first != "# "+x.Title {
				t.Errorf("%s is headed %q", x.ID, first)
			}
		}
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

// TestMessages sends every kind of message in one batch.
func TestMessages(t *testing.T) {
	d, m := place(t, "uploads"), stream.NewMemory("events")
	m.Send("", `{"id":"a","text":"Maria owns billing.","happened_at":"2026-03-01"}`)
	m.Send("b", `{"text":"The first text."}`)
	m.Send("b", `{"text":"The second text."}`)
	m.Send("", `{"text":"Nobody named this one."}`)
	m.Send("gone", "")
	m.Send("", "{broken")
	m.Send("", `{"id":"empty"}`)
	m.Send("", `{"id":"when","text":"x","happened_at":"soon"}`)
	m.Send("", `{"id":"last","data":{"status":"down"}}`)
	listening(t, d, m, "")
	drained(t, m, 0)
	got := stored(t, d)
	if len(got) != 4 || got["events/a"].Meta["date"] != "2026-03-01" || got["events/last"].ID == "" {
		t.Errorf("stored %v", got)
	}
	if b := got["events/b"]; b.Body != "The second text.\n" || b.Revision != 2 || b.Meta["date"] == nil {
		t.Errorf("the later message did not win: %+v", b)
	}
	if got["events/3"].Body == "" {
		t.Error("a message without an id and a key was left out")
	}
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

// TestLongNumbersOfAMessageKeepTheirDigits sends an id of 19 digits, as it is and through a mapping.
func TestLongNumbersOfAMessageKeepTheirDigits(t *testing.T) {
	d, m := place(t, "uploads"), stream.NewMemory("events")
	m.Send("", `{"id":"plain","data":{"account":1234567890123456789,"status":"open"}}`)
	m.Send("", `{"ticket":{"key":"mapped","account":1234567890123456789}}`)
	listening(t, d, m, `if .ticket then {id: .ticket.key, data: .ticket} else . end`)
	drained(t, m, 0)
	for ref, x := range stored(t, d) {
		if !strings.Contains(x.Body, "1234567890123456789") {
			t.Errorf("%s was sent with account 1234567890123456789 and is stored as %q", ref, x.Body)
		}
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
