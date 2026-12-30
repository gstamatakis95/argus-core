// A refused op changes nothing: not what later ops of its call see, not the ontology a dry run returns, not the version
// table and not what the log folds into.

package registry

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	registryv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1/registryv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// splitPlan is a split of c_plan into parts with the ids and labels given in turn.
func splitPlan(keep bool, idsAndLabels ...string) Op {
	var parts []any
	for i := 0; i < len(idsAndLabels); i += 2 {
		parts = append(parts, map[string]any{"id": idsAndLabels[i], "label": idsAndLabels[i+1]})
	}
	return Op{"op": "split", "source": "c_plan", "into": parts, "keep_source": keep}
}

// seeded is a registry with baseOps.
func seeded(t *testing.T) (*Store, context.Context) {
	t.Helper()
	s, ctx := openStore(t)
	must(s.Change(ctx, baseOps(), "seed", "test", ""))
	return s, ctx
}

// TestRefusedOpsChangeNothing applies ops that fail after their first change and compares the ontology.
func TestRefusedOpsChangeNothing(t *testing.T) {
	for _, op := range []Op{splitPlan(false, "x1", "tier", "x2", "bundle"),
		splitPlan(true, "z1", "tier", "z2", "account"), splitPlan(true, "z1", "tier", "c_org", "firm"),
		{"op": "set_domain_range", "target": "p_seats", "domain": "c_org", "range": "bogus"},
		{"op": "_restore", "remove": []any{"c_plan"}, "elements": []any{map[string]any{"id": 7}}}} {
		o := onto(t)
		before := o.Copy()
		_, err := o.Apply(op, "human")
		check(t, err != nil, "refusal of", op)
		check(t, sameOntology(before, o), "changed by a refused op", o.ToDict())
	}
}

// TestOpsAfterARefusedOneSeeNoneOfIt renames a class that a refused split had already retired.
func TestOpsAfterARefusedOneSeeNoneOfIt(t *testing.T) {
	s, ctx := seeded(t)
	res, o, err := s.DryRun(ctx, []Op{splitPlan(false, "x1", "tier", "x2", "bundle"),
		{"op": "rename", "target": "c_plan", "label": "tariff"}}, "seed")
	require(t, err == nil && len(res.Failed) == 1 && res.Failed[0].Index == 0, "failed", res)
	check(t, o.Classes["c_plan"].Label == "tariff" && o.Classes["c_plan"].Status == "accepted" &&
		o.Classes["x1"] == nil, "dry run", o.ToDict())
}

// TestRefusedDomainAndRangeAreBothRefused gives a property a good domain with a bad range.
func TestRefusedDomainAndRangeAreBothRefused(t *testing.T) {
	s, ctx := seeded(t)
	res, o, err := s.DryRun(ctx, []Op{{"op": "set_domain_range", "target": "p_seats", "domain": "c_org",
		"range": "bogus"}}, "seed")
	require(t, err == nil && len(res.Failed) == 1, "failed", res)
	check(t, o.Properties["p_seats"].Domain == "c_acc", "domain", o.Properties["p_seats"].Domain)
}

// TestRefusedSplitWritesNoVersions looks for the first part of a refused split in the version table.
func TestRefusedSplitWritesNoVersions(t *testing.T) {
	s, ctx := seeded(t)
	res := must(s.Change(ctx, []Op{splitPlan(true, "z1", "tier", "z2", "account"),
		{"op": "add_class", "id": "z3", "label": "z3"}}, "seed", "test", ""))
	require(t, len(res.Failed) == 1 && len(res.Applied) == 1, "result", res)
	check(t, len(must(s.St.History(ctx, "class", "z1"))) == 0, "versions of a class that never was", nil)
	check(t, len(must(s.St.History(ctx, "class", "z3"))) == 1, "versions of z3", nil)
}

// TestOpsOnAPhantomAreRefusedAlone adds a class below a part of a refused split: both are refused, the call is not.
func TestOpsOnAPhantomAreRefusedAlone(t *testing.T) {
	s, ctx := seeded(t)
	res, err := s.Change(ctx, []Op{splitPlan(true, "y1", "tier", "y2", "account"),
		{"op": "add_class", "id": "y3", "label": "y3", "parent": "y1"}}, "seed", "test", "")
	require(t, err == nil, "error", err)
	check(t, len(res.Failed) == 2 && res.Failed[1].Code == "missing", "failed", res.Failed)
}

// TestFoldLeavesNoResidue folds a log in which an op no longer applies because of one that names its day.
func TestFoldLeavesNoResidue(t *testing.T) {
	s, ctx := openStore(t)
	var rows []store.Row
	for i, op := range append(baseOps(),
		Op{"op": "rename", "target": "c_org", "label": "firm", "effective": "2026-02-01"},
		splitPlan(true, "x1", "tier", "x2", "firm")) {
		rows = append(rows, store.Row{"op": op, "author_kind": "agent",
			"version": fmt.Sprintf("0.%d.0", i+1)})
	}
	require(t, s.St.InsertMany(ctx, OpLog, rows) == nil, "log", rows)
	for _, day := range []string{"", "2026-03-01"} {
		o := must(s.Ontology(store.WithView(ctx, bitemporal.Point{ValidAt: day}), ""))
		check(t, o.Classes["c_org"].Label == "firm" && o.Classes["x1"] == nil, "fold on day "+day, o.ToDict())
	}
	o := must(s.Ontology(store.WithView(ctx, bitemporal.Point{ValidAt: "2026-01-01"}), ""))
	check(t, o.Classes["x1"] != nil && o.Classes["x2"] != nil, "before the rename", o.ToDict())
}

// Export parity: the OWL and SHACL graphs equal, triple for triple, the ones rdflib made from the same ontology,
// and the JSON Schema, LinkML and JSON exports equal the first version's byte for byte.

// exportOntology folds the ops the first version's exports were made from.
func exportOntology(t *testing.T) *Ontology {
	t.Helper()
	var d struct {
		Ops [][2]any `json:"ops"`
	}
	golden(t, "export_ops.json", &d)
	o := New()
	for _, pair := range d.Ops {
		if _, err := o.Apply(pair[0].(map[string]any), pair[1].(string)); err != nil {
			t.Fatal(err)
		}
	}
	o.Version = [3]int{1, 2, 3}
	return o
}

// readFile reads a testdata file.
func readFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// sameGraph compares a graph with rdflib's N-Triples, blank nodes aside.
func sameGraph(t *testing.T, name string, g *rdf.Graph) {
	t.Helper()
	want, err := rdf.ReadTurtle(readFile(t, name), "")
	if err != nil {
		t.Fatal(err)
	}
	if got, exp := g.Canonical(), want.Canonical(); !reflect.DeepEqual(got, exp) {
		t.Errorf("%s differs\n got:\n%s\nwant:\n%s", name, strings.Join(got, "\n"), strings.Join(exp, "\n"))
	}
	back, err := rdf.ReadTurtle(g.NTriples(), "")
	if err != nil || !reflect.DeepEqual(back.Canonical(), g.Canonical()) {
		t.Errorf("%s: N-Triples output does not read back (%v)", name, err)
	}
}

// TestGraphExportsMatchRDFLib compares the OWL and SHACL graphs with rdflib's.
func TestGraphExportsMatchRDFLib(t *testing.T) {
	o := exportOntology(t)
	sameGraph(t, "export_owl.nt", ToOWL(o, nil))
	sameGraph(t, "export_shacl.nt", ToSHACL(o))
}

// TestTextExportsMatchTheRecording compares JSON Schema, LinkML and JSON byte for byte.
func TestTextExportsMatchTheRecording(t *testing.T) {
	o := exportOntology(t)
	for format, file := range map[string]string{"jsonschema": "export_jsonschema.json",
		"linkml": "export_linkml.yaml", "json": "export_ontology.json"} {
		got, err := Export(context.Background(), o, format, ExportOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if want := readFile(t, file); got != want {
			t.Errorf("%s differs\n got:\n%s\nwant:\n%s", format, got, want)
		}
	}
	if _, err := Export(context.Background(), o, "sssom", ExportOptions{}); err == nil ||
		err.Error() != "format sssom needs the database, not only an ontology version" {
		t.Errorf("sssom without the database: %v", err)
	}
	if _, err := Export(context.Background(), o, "nope", ExportOptions{}); err == nil {
		t.Error("unknown format accepted")
	}
}

// TestExportsOfOddIDsReadBack exports ids that were stored before they were checked, and reads the exports.
func TestExportsOfOddIDsReadBack(t *testing.T) {
	want := map[string]string{"my class": "my%20class",
		"x> a <https://evil.example/I": "x%3E%20a%20%3Chttps://evil.example/I",
		"caf\u2013e":                   "caf\u2013e", "caf\u00e9": "caf\u00e9", "a\\b": "a%5Cb",
		"-a.": "-a.", "\u00b7a": "\u00b7a", "a:b": "a:b", "my%20class": "my%2520class",
		"50%": "50%25"}
	for id, local := range want {
		check(t, rdf.ElementID(local) == id, "the id read back from "+local, rdf.ElementID(local))
		o := New()
		_ = must(o.Apply(Op{"op": "add_class", "id": id, "label": "a"}, "seed"))
		for name, g := range map[string]*rdf.Graph{"owl": ToOWL(o, nil), "shacl": ToSHACL(o)} {
			for syntax, text := range map[string]string{"turtle": g.Turtle(), "ntriples": g.NTriples()} {
				back, err := rdf.ReadTurtle(text, "")
				require(t, err == nil, name+" as "+syntax+" of "+id, err)
				check(t, back.Len() == g.Len() && strings.Contains(back.NTriples(), "<"+rdf.ONT+local+">"),
					name+" as "+syntax+" of "+id, back.NTriples())
			}
		}
	}
}

// Benchmarks of ontology reads and writes over logs of different lengths, on Postgres: one caller at a time, and
// many callers at a fixed rate over HTTP. docs/pages/ontology-versions.html has the numbers and the commands.

// logSizes are the lengths of history the benchmarks run on.
var logSizes = []int{100, 1000, 10000}

// opsPerChange is how many ops the benchmarks put in one change set.
const opsPerChange = 10

// syntheticOps makes a log: of every ten ops, five add classes, two add properties and three edit older elements.
func syntheticOps(n int) []Op {
	ops := make([]Op, n)
	for i := range ops {
		id := fmt.Sprintf("c%d", i)
		switch root := fmt.Sprintf("c%d", i/10*10); i % 10 {
		case 5, 6:
			ops[i] = Op{"op": "add_property", "id": fmt.Sprintf("p%d", i), "kind": "data", "range": "string",
				"label": fmt.Sprintf("property %d", i), "domain": root, "definition": "A value somebody stated."}
		case 7:
			ops[i] = Op{"op": "set_definition", "target": root, "definition": fmt.Sprintf("Definition %d.", i)}
		case 8:
			ops[i] = Op{"op": "add_alias", "target": root, "alias": fmt.Sprintf("alias %d", i)}
		case 9:
			ops[i] = Op{"op": "rename", "target": root, "label": fmt.Sprintf("renamed %d", i)}
		default:
			ops[i] = Op{"op": "add_class", "id": id, "label": fmt.Sprintf("class %d", i),
				"definition": "A thing customers talk about on calls."}
			if i%10 != 0 {
				ops[i]["parent"] = root
			}
		}
	}
	return ops
}

// seedLog writes a synthetic log straight into the table, a minor version for every ten ops, one second apart.
func seedLog(tb testing.TB, s *Store, n int) {
	tb.Helper()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rows := make([]store.Row, n)
	for i, op := range syntheticOps(n) {
		cs := i/opsPerChange + 1
		rows[i] = store.Row{"changeset_id": fmt.Sprintf("cha_%d", cs), "op": op,
			"inverse": Op{"op": "_noop"}, "author_kind": "agent", "author": "bench",
			"version":    fmt.Sprintf("0.%d.0", cs),
			"created_at": bitemporal.Micros(start.Add(time.Duration(cs) * time.Second))}
	}
	if err := s.St.InsertMany(context.Background(), OpLog, rows); err != nil {
		tb.Fatal(err)
	}
}

// benchStore opens a registry over a fresh schema with a log of n ops.
func benchStore(tb testing.TB, n int) *Store {
	tb.Helper()
	d := dbtest.Schema(tb, Migrations()...)
	st, err := store.Open(context.Background(), d, scope.Default, Tables()...)
	if err != nil {
		tb.Fatal(err)
	}
	s := NewStore(st)
	seedLog(tb, s, n)
	return s
}

// BenchmarkOntology reads the latest version, an old version and a past belief, one caller at a time.
func BenchmarkOntology(b *testing.B) {
	for _, n := range logSizes {
		s := benchStore(b, n)
		half := n / opsPerChange / 2
		past := bitemporal.Micros(time.Date(2026, 1, 1, 0, 0, half, 0, time.UTC))
		ctx := context.Background()
		for _, c := range []struct {
			name, version string
			ctx           context.Context
		}{{"latest", "", ctx}, {"version", fmt.Sprintf("0.%d.0", half), ctx},
			{"past", "", store.WithView(ctx, bitemporal.Point{TxAt: past})}} {
			b.Run(fmt.Sprintf("%s/ops=%d", c.name, n), func(b *testing.B) {
				for b.Loop() {
					if _, err := s.Ontology(c.ctx, c.version); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

// BenchmarkApply writes one small change set at a time on top of a log.
func BenchmarkApply(b *testing.B) {
	for _, n := range logSizes {
		s := benchStore(b, n)
		i := 0
		b.Run(fmt.Sprintf("ops=%d", n), func(b *testing.B) {
			for b.Loop() {
				i++
				op := Op{"op": "set_definition", "target": "c0", "definition": fmt.Sprintf("Edit %d.", i)}
				if _, failed, _, err := s.ApplyOps(context.Background(), []Op{op}, "agent", "bench", ""); err != nil ||
					len(failed) > 0 {
					b.Fatal(err, failed)
				}
			}
		})
	}
}

// BenchmarkServe sends reads over HTTP at a fixed rate, whatever the answers take, while one writer changes the
// ontology ten times a second. It reports latency percentiles in milliseconds, counted from when a request was due.
func BenchmarkServe(b *testing.B) {
	for _, n := range logSizes {
		s := benchStore(b, n)
		mux := http.NewServeMux()
		mux.Handle(registryv1connect.NewRegistryServiceHandler(NewService(s.St)))
		srv := httptest.NewServer(mux)
		b.Cleanup(srv.Close)
		srv.Client().Transport.(*http.Transport).MaxIdleConnsPerHost = 256
		c := registryv1connect.NewRegistryServiceClient(srv.Client(), srv.URL)
		for _, rate := range []int{100, 500} {
			b.Run(fmt.Sprintf("ops=%d/rps=%d", n, rate), func(b *testing.B) { serveAt(b, s, c, rate) })
		}
	}
}

// serveAt runs one fixed-rate benchmark: b.N reads of one element, rate of them a second.
func serveAt(b *testing.B, s *Store, c registryv1connect.RegistryServiceClient, rate int) {
	ctx, stop := context.WithCancel(context.Background())
	var writer, readers sync.WaitGroup
	writer.Go(func() {
		for i := 0; ctx.Err() == nil; i++ {
			op := Op{"op": "set_definition", "target": "c0", "definition": fmt.Sprintf("Edit %d.", i)}
			if _, _, _, err := s.ApplyOps(context.Background(), []Op{op}, "agent", "bench", ""); err != nil {
				b.Error(err)
				return
			}
			select {
			case <-ctx.Done():
			case <-time.After(100 * time.Millisecond):
			}
		}
	})
	took := make([]time.Duration, b.N)
	start := time.Now()
	for i := range b.N {
		due := start.Add(time.Duration(i) * time.Second / time.Duration(rate))
		time.Sleep(time.Until(due))
		readers.Go(func() {
			_, err := c.GetElement(context.Background(), connect.NewRequest(&registryv1.GetElementRequest{Id: "c0"}))
			if err != nil {
				b.Error(err)
			}
			took[i] = time.Since(due)
		})
	}
	readers.Wait()
	b.StopTimer()
	stop()
	writer.Wait()
	slices.Sort(took)
	ms := func(q float64) float64 { return float64(took[int(q*float64(len(took)-1))].Microseconds()) / 1000 }
	b.ReportMetric(ms(0.5), "p50-ms")
	b.ReportMetric(ms(0.99), "p99-ms")
	b.ReportMetric(ms(1), "max-ms")
}

// A merge keeps disjointness symmetric and free of contradictions, moves keys, and is undone completely.

// folded applies ops as the seed.
func folded(t *testing.T, ops ...Op) *Ontology {
	t.Helper()
	o := New()
	for _, op := range ops {
		if _, err := o.Apply(op, "seed"); err != nil {
			t.Fatal(op, err)
		}
	}
	return o
}

// class is an op that adds a class labelled like its id.
func class(id, parent string) Op {
	return Op{"op": "add_class", "id": id, "label": "label " + id, "parent": parent}
}

// disjoint is an op that makes two classes disjoint.
func disjoint(a, b string) Op { return Op{"op": "set_disjoint", "a": a, "b": b} }

// mergedAndBack merges a into b, checks the TBox, undoes the merge and checks that all is as before. It returns the
// merged ontology.
func mergedAndBack(t *testing.T, o *Ontology) *Ontology {
	t.Helper()
	before := o.Copy()
	inv, err := o.Apply(Op{"op": "merge", "source": "a", "target": "b"}, "seed")
	require(t, err == nil, "merge", err)
	check(t, len(checkTBox(o)) == 0, "violations", checkTBox(o))
	merged := o.Copy()
	_, err = o.Apply(inv, "seed")
	require(t, err == nil && sameOntology(before, o), "undone merge", o.ToDict())
	return merged
}

// TestMergeKeepsDisjointnessWhole merges a into b with other classes disjoint with a, b or both.
func TestMergeKeepsDisjointnessWhole(t *testing.T) {
	a, b, c := class("a", ""), class("b", ""), class("c", "")
	cases := map[string]struct {
		ops  []Op
		b, c string
	}{
		"both sides":      {[]Op{a, b, c, disjoint("a", "c")}, "[c]", "[b]"},
		"no duplicate":    {[]Op{a, b, c, disjoint("a", "c"), disjoint("b", "c")}, "[c]", "[b]"},
		"c below b":       {[]Op{a, b, class("c", "b"), disjoint("a", "c")}, "[]", "[]"},
		"c above b":       {[]Op{a, c, class("b", "c"), disjoint("a", "c")}, "[]", "[]"},
		"with each other": {[]Op{a, b, c, disjoint("a", "b")}, "[]", "[]"},
		"c far below a":   {[]Op{a, class("m", "a"), class("c", "m"), b, disjoint("b", "c")}, "[]", "[]"},
		"c and b's parent": {[]Op{a, class("c", "a"), class("p", ""), class("b", "p"), disjoint("p", "c")}, "[]",
			"[]"},
	}
	for name, x := range cases {
		o := mergedAndBack(t, folded(t, x.ops...))
		got := fmt.Sprint(o.Classes["b"].DisjointWith, o.Classes["c"].DisjointWith)
		check(t, got == x.b+" "+x.c, name, got)
	}
}

// TestMergeMovesTheKey merges the property that identifies a class into another one.
func TestMergeMovesTheKey(t *testing.T) {
	prop := func(id, kind, rng string) Op {
		return Op{"op": "add_property", "id": id, "label": "label " + id, "kind": kind, "domain": "k", "range": rng}
	}
	for want, target := range map[string]Op{"b": prop("b", "data", "string"), "": prop("b", "object", "k")} {
		o := mergedAndBack(t, folded(t, class("k", ""), prop("a", "data", "string"), target,
			Op{"op": "set_key", "target": "k", "property": "a"}))
		check(t, basic.Deref(o.Classes["k"].Key) == want, "key", basic.Deref(o.Classes["k"].Key))
	}
}

// The structure helpers and the TBox checks against values recorded from the first version, and the ported unit
// tests of tests/test_core.py that need no database.

// baseOps are BASE of tests/test_core.py.
func baseOps() []Op {
	return []Op{
		{"op": "add_class", "id": "c_org", "label": "organization"},
		{"op": "add_class", "id": "c_acc", "label": "account", "parent": "c_org", "aliases": []any{"client"}},
		{"op": "add_class", "id": "c_plan", "label": "plan"},
		{"op": "add_property", "id": "p_sub", "kind": "object", "label": "subscribes to", "domain": "c_acc",
			"range": "c_plan", "cardinality": "one"},
		{"op": "add_property", "id": "p_seats", "kind": "data", "label": "seat count", "domain": "c_acc",
			"range": "integer", "cardinality": "one"},
	}
}

// onto folds baseOps as an agent.
func onto(t *testing.T) *Ontology {
	t.Helper()
	o := New()
	for _, op := range baseOps() {
		if _, err := o.Apply(op, "agent"); err != nil {
			t.Fatal(err)
		}
	}
	return o
}

// stripLocks renders to_dict without seq and locked, as the first version's test compares states.
func stripLocks(t *testing.T, o *Ontology) string {
	t.Helper()
	d := roundJSON(t, o.ToDict()).(map[string]any)
	delete(d, "seq")
	for _, k := range []string{"classes", "properties"} {
		for _, e := range d[k].([]any) {
			delete(e.(map[string]any), "locked")
		}
	}
	b, _ := json.Marshal(d)
	return string(b)
}

// TestEveryOpHasAnInverseThatRestoresTheState ports test_every_op_has_an_inverse_that_restores_the_state.
func TestEveryOpHasAnInverseThatRestoresTheState(t *testing.T) {
	o := onto(t)
	before := stripLocks(t, o)
	for _, op := range []Op{{"op": "rename", "target": "c_acc", "label": "customer"},
		{"op": "set_parent", "target": "c_plan", "parent": "c_org"},
		{"op": "add_alias", "target": "c_plan", "alias": "tier"},
		{"op": "merge", "source": "c_plan", "target": "c_org"}, {"op": "deprecate", "target": "p_seats"},
		{"op": "set_cardinality", "target": "p_sub", "cardinality": "many"}} {
		inv, err := o.Apply(op, "human")
		if err != nil {
			t.Fatal(err)
		}
		if stripLocks(t, o) == before {
			t.Errorf("%v changed nothing", op)
		}
		if _, err := o.Apply(inv, "seed"); err != nil {
			t.Fatal(err)
		}
		if got := stripLocks(t, o); got != before {
			t.Errorf("%v: undo gave %s", op, got)
		}
	}
}

// TestInvalidOpsAreRefused ports test_invalid_ops_are_refused.
func TestInvalidOpsAreRefused(t *testing.T) {
	o := onto(t)
	for _, op := range []Op{{"op": "set_parent", "target": "c_org", "parent": "c_acc"},
		{"op": "add_class", "id": "x", "label": "Account"},
		{"op": "add_property", "id": "p2", "kind": "object", "label": "x", "domain": "nope", "range": "c_plan"}} {
		var oe *OpError
		if _, err := o.Apply(op, "agent"); !errors.As(err, &oe) {
			t.Errorf("%v: %v", op, err)
		}
	}
	_, err := o.Apply(Op{"op": "add_class", "label": "x"}, "agent")
	if err == nil || err.Error() != `incomplete: add_class needs "id"` {
		t.Errorf("missing id: %v", err)
	}
}

// TestHumanEditsLockAndAgentsCannotOverride ports test_human_edits_lock_and_agents_cannot_override.
func TestHumanEditsLockAndAgentsCannotOverride(t *testing.T) {
	o := onto(t)
	if _, err := o.Apply(Op{"op": "rename", "target": "c_acc", "label": "customer"}, "human"); err != nil {
		t.Fatal(err)
	}
	if !o.Classes["c_acc"].Locked {
		t.Fatal("a person's rename did not lock")
	}
	var oe *OpError
	_, err := o.Apply(Op{"op": "rename", "target": "c_acc", "label": "account"}, "agent")
	require(t, errors.As(err, &oe) && oe.Code == "locked", "agent rename", err)
	if _, err := o.Apply(Op{"op": "rename", "target": "c_acc", "label": "buyer"}, "human"); err != nil {
		t.Fatal(err)
	}
}

// TestVersionBumpsFollowTheKindOfChange ports test_version_bumps_follow_the_kind_of_change.
func TestVersionBumpsFollowTheKindOfChange(t *testing.T) {
	for want, ops := range map[string][]Op{"patch": {{"op": "add_alias"}},
		"minor": {{"op": "add_class"}, {"op": "add_alias"}}, "major": {{"op": "add_class"}, {"op": "merge"}}} {
		if got := bumpLevel(ops); got != want {
			t.Errorf("%v: %s, want %s", ops, got, want)
		}
	}
	if got := bump([3]int{1, 2, 3}, "minor"); got != [3]int{1, 3, 0} {
		t.Errorf("bump minor: %v", got)
	}
}

// hierarchyGolden is the shape of testdata/hierarchy.json.
type hierarchyGolden struct {
	Ancestors    map[string][]string `json:"ancestors"`
	Children     map[string][]string `json:"children"`
	Descendants  map[string][]string `json:"descendants"`
	Depth        map[string]int      `json:"depth"`
	LCA          [][2]any            `json:"lca"`
	IsA          [][3]any            `json:"is_a"`
	FindClass    map[string]*string  `json:"find_class"`
	FindProperty map[string]*string  `json:"find_property"`
}

// TestHierarchyMatchesTheRecording compares ancestors, children, descendants, depth, lca, is_a and find_*.
func TestHierarchyMatchesTheRecording(t *testing.T) {
	var want hierarchyGolden
	golden(t, "hierarchy.json", &want)
	o := exportOntology(t)
	_, err := o.Apply(Op{"op": "add_class", "id": "c_sub", "label": "subteam", "parent": "c_team"}, "agent")
	require(t, err == nil, "add subteam", err)
	checkTree(t, o, &want)
	checkLCA(t, o, want.LCA)
	for _, c := range want.IsA {
		check(t, o.IsA(c[0].(string), c[1].(string)) == c[2].(bool), "is_a", c)
	}
	for l, w := range want.FindClass {
		check(t, sameElement(o.FindClass(l), w), "find_class", l)
	}
	for k, w := range want.FindProperty {
		label, kind, _ := strings.Cut(k, "|")
		if kind == "None" {
			kind = ""
		}
		check(t, sameElement(o.FindProperty(label, kind), w), "find_property", k)
	}
}

// checkTree compares ancestors, children, descendants and depth of every class in the golden file.
func checkTree(t *testing.T, o *Ontology, want *hierarchyGolden) {
	t.Helper()
	for id := range want.Ancestors {
		same := reflect.DeepEqual(o.Ancestors(id), want.Ancestors[id]) &&
			reflect.DeepEqual(o.Children(id), want.Children[id]) &&
			reflect.DeepEqual(o.Descendants(id), want.Descendants[id]) && o.Depth(id) == want.Depth[id]
		check(t, same, id, []any{o.Ancestors(id), o.Children(id), o.Descendants(id), o.Depth(id)})
	}
}

// checkLCA compares the lowest common ancestor of each id list in the golden file.
func checkLCA(t *testing.T, o *Ontology, cases [][2]any) {
	t.Helper()
	for _, c := range cases {
		var ids []string
		for _, x := range c[0].([]any) {
			ids = append(ids, x.(string))
		}
		w, _ := c[1].(string)
		check(t, o.LCA(ids) == w, "lca", ids)
	}
}

// sameElement reports whether a found element has the wanted id, or both are absent.
func sameElement[E interface{ *ClassDef | *PropertyDef }](got E, want *string) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	switch g := any(got).(type) {
	case *ClassDef:
		return g.ID == *want
	case *PropertyDef:
		return g.ID == *want
	}
	return false
}

// TestCheckTBoxMatchesTheRecording runs check_tbox over a broken ontology.
func TestCheckTBoxMatchesTheRecording(t *testing.T) {
	var want struct {
		Ontology   json.RawMessage `json:"ontology"`
		Violations []Violation     `json:"violations"`
	}
	golden(t, "tbox.json", &want)
	o, err := FromDict(want.Ontology)
	if err != nil {
		t.Fatal(err)
	}
	if got := checkTBox(o); !reflect.DeepEqual(got, want.Violations) {
		t.Errorf("check_tbox\n got %v\nwant %v", got, want.Violations)
	}
	if got := checkTBox(onto(t)); len(got) != 0 {
		t.Errorf("a clean ontology: %v", got)
	}
}

// check reports a failed expectation.
func check(t *testing.T, ok bool, what string, v any) {
	t.Helper()
	if !ok {
		t.Errorf("%s: %v", what, v)
	}
}

// require stops the test on a failed expectation.
func require(t *testing.T, ok bool, what string, v any) {
	t.Helper()
	if !ok {
		t.Fatalf("%s: %v", what, v)
	}
}

// Parity tests of the ops against traces recorded from the first version (testdata/*, made by running ontology.py).
// The trace departs from the first version where that was wrong: a refused op leaves no change behind (from step
// 64), a merge keeps disjointness on both sides (step 74), and the name of a datatype is not an element that an op
// touches (step 45), and the inverse of a restore brings back what it replaced (step 80). Steps 64 to 82 were
// regenerated from the Go code, so for them the trace is no longer an independent oracle.

// golden reads a JSON file of testdata.
func golden(t *testing.T, name string, v any) {
	t.Helper()
	f, err := os.Open("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var r io.Reader = f
	if strings.HasSuffix(name, ".gz") {
		if r, err = gzip.NewReader(f); err != nil {
			t.Fatal(err)
		}
	}
	if err := json.NewDecoder(r).Decode(v); err != nil {
		t.Fatal(err)
	}
}

// roundJSON turns a value into plain JSON values for comparison.
func roundJSON(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// cloneOp deep-copies an op through JSON.
func cloneOp(op Op) Op {
	b, _ := json.Marshal(op)
	var out Op
	_ = json.Unmarshal(b, &out)
	return out
}

type traceStep struct {
	Op      Op       `json:"op"`
	Author  string   `json:"author"`
	Touched []string `json:"touched"`
	Bump    string   `json:"bump"`
	Inverse Op       `json:"inverse"`
	Undone  any      `json:"undone"`
	Diff    any      `json:"diff"`
	Error   string   `json:"error"`
	Code    string   `json:"code"`
	State   any      `json:"state"`
}

// TestOpsMatchTheRecordedTrace replays every recorded op: error or inverse, the state after, the undo and the diff.
func TestOpsMatchTheRecordedTrace(t *testing.T) {
	var steps []traceStep
	golden(t, "ops_trace.json.gz", &steps)
	o := New()
	for i, s := range steps {
		if got := Touched(s.Op); !reflect.DeepEqual(got, s.Touched) {
			t.Errorf("step %d touched %v, want %v", i, got, s.Touched)
		}
		if got := bumpLevel([]Op{s.Op}); got != s.Bump {
			t.Errorf("step %d bump %s, want %s", i, got, s.Bump)
		}
		if s.Error != "" {
			refusedStep(t, o, i, s)
		} else {
			appliedStep(t, o, i, s)
		}
		if got := roundJSON(t, o.ToDict()); !reflect.DeepEqual(got, s.State) {
			t.Fatalf("step %d %v state\n got %v\nwant %v", i, s.Op, got, s.State)
		}
	}
}

// refusedStep replays a recorded op that was refused, and compares the error.
func refusedStep(t *testing.T, o *Ontology, i int, s traceStep) {
	t.Helper()
	_, err := o.Apply(cloneOp(s.Op), s.Author)
	oe, ok := errors.AsType[*OpError](err)
	if !ok || !strings.HasPrefix(err.Error(), s.Error) || oe.Code != s.Code {
		t.Fatalf("step %d %v: err %v, want %s", i, s.Op, err, s.Error)
	}
}

// appliedStep replays a recorded op that worked, and compares its inverse, its undo and the diff.
func appliedStep(t *testing.T, o *Ontology, i int, s traceStep) {
	t.Helper()
	before := o.Copy()
	inv, err := o.Apply(cloneOp(s.Op), s.Author)
	if err != nil {
		t.Fatalf("step %d %v: %v", i, s.Op, err)
	}
	if got := roundJSON(t, inv); !reflect.DeepEqual(got, roundJSON(t, s.Inverse)) {
		t.Errorf("step %d inverse\n got %v\nwant %v", i, got, s.Inverse)
	}
	again := o.Copy()
	if _, err := again.Apply(cloneOp(inv), "seed"); err != nil {
		t.Fatal(err)
	}
	if got := roundJSON(t, again.ToDict()); !reflect.DeepEqual(got, s.Undone) {
		t.Errorf("step %d undo\n got %v\nwant %v", i, got, s.Undone)
	}
	if got := roundJSON(t, Diff(before, o).JSON()); !reflect.DeepEqual(got, s.Diff) {
		t.Errorf("step %d diff\n got %v\nwant %v", i, got, s.Diff)
	}
}

// A planned change wins over a later one that clashes with it, and an ontology can be read on every day.

// change applies ops one change set each and returns the refusal codes, "" for an op that applied.
func change(ctx context.Context, s *Store, ops ...Op) []string {
	var out []string
	for _, op := range ops {
		dry, _, err := s.DryRun(ctx, []Op{cloneOp(op)}, "agent")
		if err != nil {
			panic(err)
		}
		res := must(s.Change(ctx, []Op{op}, "agent", "test", ""))
		code := ""
		if len(res.Failed) > 0 {
			code = res.Failed[0].Code
		}
		if len(dry.Failed) != len(res.Failed) {
			code += " (the dry run disagrees)"
		}
		out = append(out, code)
	}
	return out
}

// TestPlannedChangeWins refuses what would clash on the day a planned change takes effect, and nothing else.
func TestPlannedChangeWins(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, baseOps(), "seed", "test", ""))
	got := change(ctx, s,
		Op{"op": "rename", "target": "c_org", "label": "firm", "effective": "2098-01-01"},
		Op{"op": "add_class", "id": "c_firm", "label": "firm"},
		Op{"op": "add_class", "id": "c_other", "label": "other"},
		Op{"op": "deprecate", "target": "c_other", "effective": "2097-01-01"},
		Op{"op": "add_class", "id": "c_child", "label": "child", "parent": "c_other"},
		Op{"op": "rename", "target": "c_other", "label": "later", "effective": "2097-06-01"},
		Op{"op": "add_class", "id": "c_child", "label": "child"},
		Op{"op": "rename", "target": "c_child", "label": "firm", "effective": "2097-01-01"})
	want := []string{"", "planned", "", "", "planned", "planned", "", "planned"}
	check(t, fmt.Sprint(got) == fmt.Sprint(want), "refusals", got)
	o := must(s.Ontology(store.WithView(ctx, bitemporal.Point{ValidAt: "2099-01-01"}), ""))
	check(t, o.Classes["c_org"].Label == "firm" && o.Classes["c_firm"] == nil, "2099", o.ToDict())
	_, _, err := s.DryRun(ctx, []Op{{"op": "add_class", "id": "c_firm", "label": "firm"}}, "agent")
	check(t, err == nil, "dry run", err)
	for _, day := range []string{"", "2097-01-01", "2097-07-01", "2099-01-01"} {
		agree(ctx, t, s, "", bitemporal.Point{ValidAt: day})
		agree(ctx, t, reopened(t, s), "", bitemporal.Point{ValidAt: day})
	}
}

// TestOpsMayWaitForAPlannedOne accepts a property on a class that exists only from a later day.
func TestOpsMayWaitForAPlannedOne(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, baseOps(), "seed", "test", ""))
	must(s.Change(ctx, []Op{{"op": "deprecate", "target": "c_plan", "effective": "2097-01-01"}}, "seed", "test", ""))
	res := must(s.Change(ctx, []Op{{"op": "add_class", "id": "c_new", "label": "new", "effective": "2098-01-01"},
		{"op": "add_property", "id": "p_new", "kind": "data", "range": "string", "label": "size", "domain": "c_new"}},
		"agent", "test", ""))
	check(t, len(res.Failed) == 0, "failed", res.Failed)
	at := func(day string) bool {
		o := must(s.Ontology(store.WithView(ctx, bitemporal.Point{ValidAt: day}), ""))
		return o.Properties["p_new"] != nil
	}
	check(t, !at("2097-05-01") && at("2098-05-01"), "days of the property", nil)
}

// TestLogWithAClashStaysReadable reads a log from before clashes were refused.
func TestLogWithAClashStaysReadable(t *testing.T) {
	s, ctx := openStore(t)
	var rows []store.Row
	for i, op := range []Op{{"op": "add_class", "id": "a", "label": "a"},
		{"op": "rename", "target": "a", "label": "b", "effective": "2026-02-01"},
		{"op": "add_class", "id": "b", "label": "b"}, {"op": "add_class", "id": "c", "label": "c"}} {
		rows = append(rows, store.Row{"op": op, "author_kind": "agent",
			"version": fmt.Sprintf("0.%d.0", i+1)})
	}
	if err := s.St.InsertMany(ctx, OpLog, rows); err != nil {
		t.Fatal(err)
	}
	o := must(s.Ontology(ctx, ""))
	check(t, o.Classes["a"].Label == "b" && o.Classes["b"] == nil && o.Classes["c"] != nil, "today", o.ToDict())
	agree(ctx, t, reopened(t, s), "", bitemporal.Point{})
}

// TestMidnightIsItsDate plans a change for a midnight written as an instant, and reads and changes that day by date.
func TestMidnightIsItsDate(t *testing.T) {
	const midnight = "2097-06-01T00:00:00Z"
	s, ctx := openStore(t)
	must(s.Change(ctx, baseOps(), "seed", "test", ""))
	dry, _, err := s.DryRun(ctx, []Op{{"op": "deprecate", "target": "p_seats", "effective": midnight}}, "agent")
	require(t, err == nil && str(dry.Applied[0], "effective") == bitemporal.Micros(time.Date(2097, 6, 1, 0, 0, 0, 0,
		time.UTC)), "dry run", dry)
	got := change(ctx, s, Op{"op": "rename", "target": "c_org", "label": "firm", "effective": midnight},
		Op{"op": "rename", "target": "c_org", "label": "company", "effective": "2097-06-01"},
		Op{"op": "rename", "target": "c_plan", "label": "firm", "effective": "2097-06-02"})
	check(t, strings.Join(got, "") == "", "refusals", got)
	for day, want := range map[string]string{"2097-05-31": "organization", "2097-06-01": "company"} {
		p := bitemporal.Point{ValidAt: day}
		o := must(s.Ontology(store.WithView(ctx, p), ""))
		check(t, o.Classes["c_org"].Label == want, day, o.Classes["c_org"].Label)
		agree(ctx, t, s, "", p)
		agree(ctx, t, reopened(t, s), "", p)
	}
	must(s.Change(ctx, []Op{{"op": "set_validity", "target": "c_plan",
		"valid_from": "2097-06-01T00:00:00.000000+00:00"}}, "seed", "test", ""))
	o := must(s.Ontology(store.WithView(ctx, bitemporal.Point{ValidAt: "2097-06-01"}), ""))
	check(t, o.Classes["c_plan"].Status == "accepted", "c_plan on its first day", o.Classes["c_plan"])
}

// The RegistryService over a real server and client: apply, read, hierarchy, undo, change sets, diff, validate
// and export, and the scope wall between two tenants.

// serve starts the service and returns a client.
func serve(t *testing.T) (registryv1connect.RegistryServiceClient, context.Context) {
	t.Helper()
	s, _ := openStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := rpc.NewServer(nil)
	srv.Mount(NewService(s.St).Mount())
	go func() { _ = srv.ServeListener(ctx, ln) }()
	return registryv1connect.NewRegistryServiceClient(rpc.HTTPClient(), "http://"+ln.Addr().String(),
		rpc.ClientOptions()...), scope.With(ctx, scope.Scope{Tenant: "acme", Namespace: "kb1"})
}

// msg returns a response's message and panics on an error, which fails the test.
func msg[T any](r *connect.Response[T], err error) *T {
	if err != nil {
		panic(err)
	}
	return r.Msg
}

var human = &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN, Id: "dana"}

// seedOps are the messages of a small ontology.
func seedOps() []*registryv1.Op {
	return []*registryv1.Op{
		{Op: &registryv1.Op_AddClass{AddClass: &registryv1.AddClass{Id: "c_org", Label: "organization"}}},
		{Op: &registryv1.Op_AddClass{AddClass: &registryv1.AddClass{Id: "c_acc", Label: "account", Parent: "c_org",
			Aliases: []string{"client"}}}},
		{Op: &registryv1.Op_AddClass{AddClass: &registryv1.AddClass{Id: "c_plan", Label: "plan"}}},
		{Op: &registryv1.Op_AddProperty{AddProperty: &registryv1.AddProperty{Id: "p_sub", Label: "subscribes to",
			Kind: registryv1.PropertyKind_PROPERTY_KIND_OBJECT, Domain: "c_acc", Range: "c_plan",
			Cardinality: registryv1.Cardinality_CARDINALITY_ONE}}},
	}
}

// mergePlan merges plan into organization.
var mergePlan = &registryv1.Op{Op: &registryv1.Op_Merge{Merge: &registryv1.Merge{Source: "c_plan", Target: "c_org"}}}

// TestServiceEndToEnd drives every method once.
func TestServiceEndToEnd(t *testing.T) {
	c, ctx := serve(t)
	a := msg(c.Apply(ctx, connect.NewRequest(&registryv1.ApplyRequest{Ops: seedOps(),
		Author: &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_SEED, Id: "seed"}})))
	require(t, versionOf(a.GetVersion()) == "0.1.0" && len(a.GetChangeSet().GetOps()) == 4, "seed", a)
	dry := msg(c.Apply(ctx, connect.NewRequest(&registryv1.ApplyRequest{DryRun: true, Author: human,
		Ops: []*registryv1.Op{mergePlan, {Op: &registryv1.Op_Rename{Rename: &registryv1.Rename{Target: "nope"}}}}})))
	require(t, versionOf(dry.GetVersion()) == "1.0.0" && len(dry.GetFailures()) == 1 && dry.GetChangeSet() == nil,
		"dry run", dry)
	m := msg(c.Apply(ctx, connect.NewRequest(&registryv1.ApplyRequest{Author: human, Reason: "plans are orgs",
		Ops: []*registryv1.Op{mergePlan}})))
	require(t, versionOf(m.GetVersion()) == "1.0.0" && m.GetChangeSet().GetReason() == "plans are orgs", "merge", m)
	reads(t, c, ctx)
	u := msg(c.Undo(ctx, connect.NewRequest(&registryv1.UndoRequest{ChangeSetId: m.GetChangeSet().GetId(),
		Author: human})))
	check(t, versionOf(u.GetVersion()) == "1.0.1" && u.GetChangeSet().GetKind() == "revert", "undo", u)
	o := msg(c.GetOntology(ctx, connect.NewRequest(&registryv1.GetOntologyRequest{})))
	check(t, len(o.GetOntology().GetClasses()) == 3, "ontology after undo", o)
	old := msg(c.GetOntology(ctx, connect.NewRequest(&registryv1.GetOntologyRequest{Version: versionMsg("1.0.0")})))
	check(t, len(old.GetOntology().GetClasses()) == 2, "ontology 1.0.0", old)
	cs := msg(c.ListChangeSets(ctx, connect.NewRequest(&registryv1.ListChangeSetsRequest{ElementId: "c_plan"})))
	undone := 0
	for _, x := range cs.GetChangeSets() {
		undone += map[bool]int{true: 1}[x.GetUndone()]
	}
	check(t, len(cs.GetChangeSets()) == 3 && undone == 1, "change sets", cs)
	v := msg(c.Validate(ctx, connect.NewRequest(&registryv1.ValidateRequest{Shacl: true})))
	check(t, v.GetConforms(), "validate", v)
	ex := msg(c.Export(ctx, connect.NewRequest(&registryv1.ExportRequest{Format: "owl"})))
	body := string(ex.GetBody())
	check(t, ex.GetFilename() == "ontology.ttl" && strings.Contains(body, "rev:status rev:UNREVIEWED") &&
		strings.Contains(body, "align:confidence a owl:AnnotationProperty"), "export", body)
	refusals(t, c, ctx)
}

// reads checks the read methods after the merge.
func reads(t *testing.T, c registryv1connect.RegistryServiceClient, ctx context.Context) {
	t.Helper()
	el := msg(c.GetElement(ctx, connect.NewRequest(&registryv1.GetElementRequest{Id: "c_plan"})))
	check(t, el.GetResolvedId() == "c_org" && el.GetClassDef().GetLocked(), "get element", el)
	f := msg(c.FindElement(ctx, connect.NewRequest(&registryv1.FindElementRequest{Label: "Clients"})))
	check(t, f.GetClassDef().GetId() == "c_acc", "find", f)
	h := msg(c.Hierarchy(ctx, connect.NewRequest(&registryv1.HierarchyRequest{Id: "c_org"})))
	check(t, len(h.GetChildren()) == 1 && h.GetDepth() == 0, "hierarchy", h)
	isa := msg(c.IsA(ctx, connect.NewRequest(&registryv1.IsARequest{Id: "c_acc", Ancestor: "c_org",
		CommonOf: []string{"c_acc", "c_org"}})))
	check(t, isa.GetHolds() && isa.GetLowestCommonAncestor() == "c_org", "is a", isa)
	d := msg(c.Diff(ctx, connect.NewRequest(&registryv1.DiffRequest{From: versionMsg("0.1.0")})))
	check(t, len(d.GetRemoved()) == 1 && d.GetRemoved()[0].GetId() == "c_plan", "diff", d)
}

// refusals checks the errors: formats without their domain, another tenant, unknown ids, a missing author.
func refusals(t *testing.T, c registryv1connect.RegistryServiceClient, ctx context.Context) {
	t.Helper()
	_, err := c.Export(ctx, connect.NewRequest(&registryv1.ExportRequest{Format: "instances"}))
	check(t, rpc.CodeOf(err) == connect.CodeInvalidArgument, "instances without the knowledge domain", err)
	other := msg(c.GetOntology(scope.With(ctx, scope.Scope{Tenant: "other", Namespace: "kb1"}),
		connect.NewRequest(&registryv1.GetOntologyRequest{})))
	check(t, len(other.GetOntology().GetClasses()) == 0, "another tenant sees", other)
	_, err = c.GetElement(ctx, connect.NewRequest(&registryv1.GetElementRequest{Id: "nope"}))
	check(t, rpc.CodeOf(err) == connect.CodeNotFound, "unknown element", err)
	_, err = c.Diff(ctx, connect.NewRequest(&registryv1.DiffRequest{}))
	check(t, rpc.CodeOf(err) == connect.CodeInvalidArgument, "diff from nothing", err)
	_, err = c.Apply(ctx, connect.NewRequest(&registryv1.ApplyRequest{Ops: seedOps()}))
	check(t, rpc.CodeOf(err) == connect.CodeInvalidArgument, "no author", err)
}

// TestOpsRoundTripThroughProto converts every op of the first version's trace to a message and back.
func TestOpsRoundTripThroughProto(t *testing.T) {
	var steps []traceStep
	golden(t, "ops_trace.json.gz", &steps)
	for _, s := range steps {
		k := Kind(s.Op)
		if k == "frobnicate" {
			continue
		}
		back, err := opFromProto(opToProto(s.Op))
		if err != nil {
			t.Fatal(err)
		}
		if Kind(back) != k {
			t.Errorf("%v came back as %v", s.Op, back)
		}
	}
}

// Tests of the names an export makes from labels.

// TestSlug checks that labels of any alphabet keep a name of their own.
func TestSlug(t *testing.T) {
	for in, want := range map[string]string{"Support ticket (open)": "Support_ticket_open", "Πελάτης": "Πελάτης",
		"Αριθμός τιμολογίου": "Αριθμός_τιμολογίου", "Café-bar": "Café_bar"} {
		if got := slug(in); got != want {
			t.Errorf("slug(%q) = %q, want %q", in, got, want)
		}
	}
}

// Every fast way to read an ontology gives what replaying the log from its start gives, for any version, belief and
// day, and stays right when writers race, a transaction fails or the log is replaced.

// replayed answers Ontology by its definition: it folds the log from the start.
func replayed(ctx context.Context, s *Store, version string, p bitemporal.Point) (*Ontology, error) {
	if version == "0.0.0" {
		return New(), nil
	}
	var where expr.Expr
	if p.TxAt != "" {
		where = expr.Le("created_at", p.TxAt)
	}
	log, err := s.tboxLog(ctx, where)
	if err != nil {
		return nil, err
	}
	day := p.ValidAt
	if day == "" {
		day = bitemporal.Today()
	}
	o, found, err := foldLog(log, version, day)
	if err == nil && !found {
		err = fault.NotFound("unknown ontology version %s", version)
	}
	if err == nil && p.ValidAt != "" {
		retireAt(o, p.ValidAt)
	}
	return o, err
}

// sameOntology compares two ontologies, the order of their elements included.
func sameOntology(a, b *Ontology) bool {
	return a.Version == b.Version && a.Seq == b.Seq && reflect.DeepEqual(a.ClassList(), b.ClassList()) &&
		reflect.DeepEqual(a.PropertyList(), b.PropertyList())
}

// agree fails the test unless a read equals the replay. Both fail for an unknown version and for nothing else.
func agree(ctx context.Context, t *testing.T, s *Store, version string, p bitemporal.Point) {
	t.Helper()
	got, gotErr := s.Ontology(store.WithView(ctx, p), version)
	want, wantErr := replayed(ctx, s, version, p)
	if fmt.Sprint(gotErr) != fmt.Sprint(wantErr) || wantErr != nil && !errors.Is(wantErr, fault.ErrNotFound) {
		t.Fatalf("version %q at %+v: error %v, want %v", version, p, gotErr, wantErr)
	}
	if gotErr == nil && !sameOntology(got, want) {
		t.Fatalf("version %q at %+v differs from the replay\n got %+v\nwant %+v", version, p, got.ToDict(),
			want.ToDict())
	}
}

// reopened is the same registry in another process: nothing in memory is shared.
func reopened(t *testing.T, s *Store) *Store {
	t.Helper()
	return NewStore(must(store.Open(context.Background(), s.St.DB(), s.St.Scope(), Tables()...)))
}

// randomOps makes a change set over a few ids, so that many ops meet, clash, take effect later or are refused.
func randomOps(r *rand.Rand, next *int) []Op {
	pick := func(p string) string { return fmt.Sprintf("%s%d", p, r.IntN(*next+1)) }
	days := []string{"2025-02-01", "2026-03-01T00:00:00Z", "2026-07-15", "2099-01-01"}
	var ops []Op
	for range 1 + r.IntN(4) {
		*next++
		id, label := fmt.Sprint(*next), fmt.Sprintf("label %d", r.IntN(*next+5))
		all := []Op{{"op": "add_class", "id": "c" + id, "label": label},
			{"op": "add_class", "id": "c" + id, "label": label, "parent": pick("c"), "valid_from": days[r.IntN(4)]},
			{"op": "add_property", "id": "p" + id, "kind": "object", "label": label, "domain": pick("c"),
				"range": pick("c")},
			{"op": "rename", "target": pick("c"), "label": label}, {"op": "deprecate", "target": pick("p")},
			{"op": "deprecate", "target": pick("c")}, {"op": "merge", "source": pick("c"), "target": pick("c")},
			{"op": "set_parent", "target": pick("c"), "parent": pick("c")}, {"op": "lock", "target": pick("c")},
			{"op": "split", "source": pick("c"), "keep_source": true, "into": []any{
				map[string]any{"id": "x" + id, "label": "x" + id}, map[string]any{"id": "y" + id, "label": "y" + id}}},
			{"op": "set_validity", "target": pick("c"), "valid_to": days[r.IntN(4)]}}
		op := all[r.IntN(len(all))]
		if r.IntN(5) == 0 {
			op["effective"] = days[r.IntN(4)]
		}
		ops = append(ops, op)
	}
	return ops
}

// refused says whether an undo was refused because it would break the ontology.
func refused(err error) bool {
	oe, ok := errors.AsType[*OpError](err)
	return ok && oe.Code == "conflict"
}

// TestReadsEqualTheReplay makes random histories and compares reads from memory, from stored copies and from
// nothing with the replay, at random versions, beliefs and days.
func TestReadsEqualTheReplay(t *testing.T) {
	for seed := range uint64(6) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			s, ctx := openStore(t)
			r := rand.New(rand.NewPCG(seed, 1))
			next, versions := 0, []string{"", "0.0.0", "9.9.9"}
			times := []string{"", "2020-01-01", "2099-01-01"}
			days := []string{"", "2025-01-01", "2025-02-01", "2026-03-01", "2026-05-01", "2099-06-01"}
			var sets []string
			for i := range 40 {
				res := must(s.Change(ctx, randomOps(r, &next), []string{"agent", "human", "seed"}[r.IntN(3)], "r", ""))
				if len(res.Applied) > 0 {
					sets = append(sets, res.ChangesetID)
				}
				versions, times = append(versions, res.Version), append(times, bitemporal.Today())
				if i%9 == 8 {
					at := r.IntN(len(sets))
					if _, err := s.Revert(ctx, sets[at], "r", true); err != nil && !refused(err) {
						t.Fatal(err)
					}
					sets = slices.Delete(sets, at, at+1)
				}
				cold := reopened(t, s)
				for range 4 {
					p := bitemporal.Point{TxAt: times[r.IntN(len(times))], ValidAt: days[r.IntN(len(days))]}
					v := versions[r.IntN(len(versions))]
					agree(ctx, t, s, v, p)
					agree(ctx, t, cold, v, p)
				}
				agree(ctx, t, s, "", bitemporal.Point{})
				agree(ctx, t, cold, "", bitemporal.Point{})
			}
		})
	}
}

// TestCopiesAreThinned checks that the newest copy always covers the log, that old ones thin out, and that a new
// process reads old and new versions from them.
func TestCopiesAreThinned(t *testing.T) {
	s, ctx := openStore(t)
	all := syntheticOps(1300)
	for i := range 26 {
		ops := all[i*50 : (i+1)*50]
		if _, failed, _, err := s.ApplyOps(ctx, ops, "agent", "test", ""); err != nil || len(failed) > 0 {
			t.Fatal(err, failed)
		}
	}
	rows := must(s.St.Rows(ctx, snapshots, store.Query{Order: []expr.Order{expr.Asc("seq")}}))
	check(t, len(rows) == 4, "copies of 26 changes", len(rows))
	check(t, store.Int(rows[3], "seq") == must(s.MaxSeq(ctx)), "newest copy", store.Int(rows[3], "seq"))
	cold := reopened(t, s)
	agree(ctx, t, cold, "", bitemporal.Point{})
	agree(ctx, t, cold, "0.16.0", bitemporal.Point{})
	must(s.St.Delete(ctx, snapshots, nil))
	agree(ctx, t, reopened(t, s), "0.16.0", bitemporal.Point{})
}

// TestDaysWithOneKeyReadTheSame makes random histories and compares the ontologies of days that have the same key.
func TestDaysWithOneKeyReadTheSame(t *testing.T) {
	days := []string{"", "2024-12-31", "2025-01-01", "2025-02-01", "2025-06-01", "2026-03-01", "2026-05-01",
		"2026-07-15T00:00:00.000001Z", "2027-01-01", "2098-12-31", "2099-01-01", "2100-01-01"}
	shared := 0
	for seed := range uint64(4) {
		s, ctx := openStore(t)
		r, next := rand.New(rand.NewPCG(seed, 2)), 0
		for range 8 {
			must(s.Change(ctx, randomOps(r, &next), "human", "r", ""))
			first := map[string]*Ontology{}
			for i, key := range must(s.keysOf(ctx, days)) {
				o := must(s.Ontology(store.WithView(ctx, bitemporal.Point{ValidAt: days[i]}), ""))
				if first[key] == nil {
					first[key] = o
					continue
				}
				shared++
				if !sameOntology(first[key], o) {
					t.Fatalf("seed %d: %s reads otherwise than another day with the key %q", seed, days[i], key)
				}
			}
		}
	}
	check(t, shared > 30, "days that share a key", shared)
}

// copies lists the seq and format of the stored copies.
func copies(ctx context.Context, s *Store) [][2]int64 {
	var out [][2]int64
	for _, r := range must(s.St.Rows(ctx, snapshots, store.Query{Order: []expr.Order{expr.Asc("seq")}})) {
		out = append(out, [2]int64{store.Int(r, "seq"), store.Int(r, "format")})
	}
	return out
}

// TestAReaderStoresTheCopyItMissed reads a log whose copies all have an earlier format: the first reader leaves a copy
// that the next one reads, a reader of another day leaves none, and a write removes the rest of the old copies.
func TestAReaderStoresTheCopyItMissed(t *testing.T) {
	s, ctx := openStore(t)
	for _, ops := range [][]Op{baseOps(), syntheticOps(700), {{"op": "add_class", "id": "late", "label": "late"}}} {
		_, _, _, err := s.ApplyOps(ctx, ops, "seed", "test", "")
		check(t, err == nil, "error", err)
	}
	must(s.St.Update(ctx, snapshots, nil, "", store.Row{"format": snapshotFormat - 1, "body": "unreadable"}))
	old, head := copies(ctx, s), must(s.MaxSeq(ctx))
	check(t, len(old) == 3, "copies", old)
	agree(ctx, t, reopened(t, s), "0.1.0", bitemporal.Point{})
	check(t, slices.Equal(copies(ctx, s), old), "copies after a read of an old version", copies(ctx, s))
	agree(ctx, t, reopened(t, s), "", bitemporal.Point{})
	old[2] = [2]int64{head, snapshotFormat}
	check(t, slices.Equal(copies(ctx, s), old), "copies after a read", copies(ctx, s))
	st := must(reopened(t, s).stored(ctx, noLimit, bitemporal.Today()))
	check(t, st != nil && st.seq == head, "the next reader's copy", st)
	agree(ctx, t, reopened(t, s), "", bitemporal.Point{})
	must(s.Change(ctx, []Op{{"op": "add_class", "id": "later", "label": "later"}}, "seed", "test", ""))
	want := [][2]int64{{head, snapshotFormat}, {head + 1, snapshotFormat}}
	check(t, slices.Equal(copies(ctx, s), want), "copies after a write", copies(ctx, s))
}

// TestACopyIsRenewedOnTheDayOfAPlannedChange reads after a planned change took effect: the copy from before it is
// replaced by one that is right now.
func TestACopyIsRenewedOnTheDayOfAPlannedChange(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, baseOps(), "seed", "test", ""))
	soon := bitemporal.Micros(time.Now().Add(300 * time.Millisecond))
	must(s.Change(ctx, []Op{{"op": "rename", "target": "c_org", "label": "firm", "effective": soon}}, "human", "g", ""))
	before := copies(ctx, s)
	time.Sleep(350 * time.Millisecond)
	stored := func() *state { return must(reopened(t, s).stored(ctx, noLimit, bitemporal.Today())) }
	head := must(s.MaxSeq(ctx))
	st := stored()
	check(t, st == nil || st.seq < head, "the copy from before the day", st)
	must(s.St.Delete(ctx, snapshots, expr.Lt("seq", head)))
	agree(ctx, t, reopened(t, s), "", bitemporal.Point{})
	st = stored()
	check(t, st != nil && st.seq == head && st.o.Classes["c_org"].Label == "firm", "the copy after the day", st)
	check(t, copies(ctx, s)[0] == before[len(before)-1], "copies", copies(ctx, s))
}

// TestWritersDoNotLoseEachOther runs writers in two processes at once, with readers: every version holds one change
// set, every read follows the replay, and a reader never goes back in time.
func TestWritersDoNotLoseEachOther(t *testing.T) {
	s, ctx := openStore(t)
	procs := []*Store{s, reopened(t, s)}
	const writers, each = 8, 10
	var writing, reading sync.WaitGroup
	stop := make(chan struct{})
	for w := range writers {
		writing.Go(func() {
			for i := range each {
				id := fmt.Sprintf("c%d_%d", w, i)
				ops := []Op{{"op": "add_class", "id": id, "label": id}}
				if _, failed, _, err := procs[w%2].ApplyOps(ctx, ops, "agent", "w", id); err != nil || len(failed) > 0 {
					t.Error(err, failed)
				}
				if o, err := procs[w%2].Ontology(ctx, ""); err != nil || o.Classes[id] == nil {
					t.Errorf("writer does not read its own write %s: %v", id, err)
				}
			}
		})
	}
	for i := range 4 {
		reading.Go(func() {
			last := int64(0)
			for {
				select {
				case <-stop:
					return
				default:
				}
				o, err := procs[i%2].Ontology(ctx, "")
				if err != nil || o.Seq < last {
					t.Errorf("read %v after %d: %v", o, last, err)
					return
				}
				last = o.Seq
			}
		})
	}
	writing.Wait()
	close(stop)
	reading.Wait()
	vs := must(s.Versions(ctx))
	check(t, len(vs) == writers*each, "versions", len(vs))
	for _, p := range procs {
		o := must(p.Ontology(ctx, ""))
		check(t, len(o.Classes) == writers*each, "classes", len(o.Classes))
		agree(ctx, t, p, "", bitemporal.Point{})
	}
}

// TestFailedWritesLeaveNothing fails a transaction after its ops were read back, and replaces the log under a
// process that has read it.
func TestFailedWritesLeaveNothing(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, baseOps(), "seed", "test", ""))
	errBoom := errors.New("boom")
	err := s.exclusive(ctx, func(ctx context.Context) error {
		must(s.Change(ctx, []Op{{"op": "add_class", "id": "ghost", "label": "ghost"}}, "agent", "test", ""))
		check(t, must(s.Ontology(ctx, "")).Classes["ghost"] != nil, "own write", nil)
		return errBoom
	})
	check(t, errors.Is(err, errBoom), "error", err)
	check(t, must(s.Ontology(ctx, "")).Classes["ghost"] == nil, "ghost after the rollback", nil)
	agree(ctx, t, s, "", bitemporal.Point{})
	log := must(s.tboxLog(ctx, nil))
	must(s.St.Delete(ctx, OpLog, nil))
	agree(ctx, t, s, "", bitemporal.Point{})
	for _, r := range log {
		r["changeset_id"] = "cha_other"
	}
	if err := s.St.InsertMany(ctx, OpLog, log[:3]); err != nil {
		t.Fatal(err)
	}
	agree(ctx, t, s, "", bitemporal.Point{})
	agree(ctx, t, reopened(t, s), "", bitemporal.Point{})
	must(s.Change(ctx, []Op{{"op": "add_class", "id": "after", "label": "after"}}, "agent", "test", ""))
	agree(ctx, t, reopened(t, s), "", bitemporal.Point{})
}

// TestClocksThatDisagree reads a past belief when an op with a later time comes before one with an earlier time.
func TestClocksThatDisagree(t *testing.T) {
	s, ctx := openStore(t)
	for i, at := range []string{"2026-01-01", "2026-01-03", "2026-01-02", "2026-01-04"} {
		id := fmt.Sprintf("c%d", i)
		row := store.Row{"op": Op{"op": "add_class", "id": id, "label": id}, "author_kind": "agent",
			"version": fmt.Sprintf("0.%d.0", i+1), "created_at": at + "T00:00:00.000000+00:00"}
		if err := s.St.InsertMany(ctx, OpLog, []store.Row{row}); err != nil {
			t.Fatal(err)
		}
	}
	for _, day := range []string{"2026-01-01", "2026-01-02", "2026-01-03", "2026-01-04", "2026-01-05"} {
		for _, v := range []string{"", "0.2.0", "0.3.0"} {
			agree(ctx, t, s, v, bitemporal.Point{TxAt: day + "T12:00:00.000000+00:00"})
		}
	}
}

// TestChangesTakeEffectWhileServing reads across the moment a planned change takes effect.
func TestChangesTakeEffectWhileServing(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, baseOps(), "seed", "test", ""))
	soon := bitemporal.Micros(time.Now().Add(300 * time.Millisecond))
	must(s.Change(ctx, []Op{{"op": "rename", "target": "c_org", "label": "firm", "effective": soon}}, "human", "g", ""))
	check(t, must(s.Ontology(ctx, "")).Classes["c_org"].Label != "firm", "label before the day", nil)
	time.Sleep(350 * time.Millisecond)
	check(t, must(s.Ontology(ctx, "")).Classes["c_org"].Label == "firm", "label after the day", nil)
	agree(ctx, t, reopened(t, s), "", bitemporal.Point{})
}

// TestSharedOntologyRefusesOps checks that an ontology others read cannot be changed by mistake.
func TestSharedOntologyRefusesOps(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, baseOps(), "seed", "test", ""))
	o, op := must(s.Ontology(ctx, "")), Op{"op": "add_class", "id": "n", "label": "n"}
	_, err := o.Apply(op, "agent")
	check(t, errors.Is(err, errShared), "error", err)
	_, err = o.Copy().Apply(op, "agent")
	check(t, err == nil, "op on a copy", err)
}

// TestCacheStaysWithinItsLimit fills a small cache from many scopes.
func TestCacheStaysWithinItsLimit(t *testing.T) {
	c := newStateCache(10)
	for i := range int64(20) {
		st := emptyState()
		st.seq = i + 1
		c.put(scope.Scope{Tenant: fmt.Sprint(i % 5), Namespace: "n"}, st, "2026-01-01", i%2 == 0)
	}
	check(t, c.size <= 10 && c.order.Len() == c.size, "states kept", c.size)
	total := 0
	for _, els := range c.scopes {
		total += len(els)
	}
	check(t, total == c.order.Len(), "scopes agree with the order", total)
	check(t, c.best(scope.Scope{Tenant: "4", Namespace: "n"}, noLimit, "2026-01-01").seq == 20, "newest", nil)
}

// The persisted registry against Postgres: folding the log, old versions, locks, revert, and the ontology on both
// time axes (ported from tests/test_core.py and tests/test_bitemporal.py).

// openStore makes a registry over a fresh schema.
func openStore(t *testing.T) (*Store, context.Context) {
	t.Helper()
	d := dbtest.Schema(t, Migrations()...)
	ctx := context.Background()
	st, err := store.Open(ctx, d, scope.Default, Tables()...)
	if err != nil {
		t.Fatal(err)
	}
	return NewStore(st), ctx
}

// must panics on an error, which fails the test.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// TestStoreFoldsTheLogAndKeepsOldVersionsReadable ports test_store_folds_the_log_and_keeps_old_versions_readable.
func TestStoreFoldsTheLogAndKeepsOldVersionsReadable(t *testing.T) {
	s, ctx := openStore(t)
	_, failed, v1, err := s.ApplyOps(ctx, baseOps(), "seed", "test", "")
	if err != nil || len(failed) > 0 || v1 != "0.1.0" {
		t.Fatalf("seed: %v %v %s", err, failed, v1)
	}
	res := must(s.Change(ctx, []Op{{"op": "rename", "target": "c_acc", "label": "customer"}}, "human", "george", ""))
	if res.Version != "0.1.1" || len(res.Applied) != 1 {
		t.Fatalf("human change: %+v", res)
	}
	if o := must(s.Ontology(ctx, "")); o.Classes["c_acc"].Label != "customer" {
		t.Error("the rename is not in the latest version")
	}
	if o := must(s.Ontology(ctx, v1)); o.Classes["c_acc"].Label != "account" {
		t.Error("version 0.1.0 is not readable")
	}
	applied, failed, _, err := s.ApplyOps(ctx, []Op{{"op": "rename", "target": "c_acc", "label": "acct"}}, "agent",
		"pipeline", "")
	if err != nil || len(applied) > 0 || len(failed) != 1 || failed[0].Code != "locked" {
		t.Fatalf("agent rename of a locked class: %v %v %v", err, applied, failed)
	}
	checkStoreReads(ctx, t, s, res)
}

// checkStoreReads checks validation, versions, change ops and class history after the folds test's changes.
func checkStoreReads(ctx context.Context, t *testing.T, s *Store, res *Result) {
	t.Helper()
	v := must(s.Validate(ctx, nil, true))
	if v.Total != 0 {
		t.Errorf("validate: %+v", v)
	}
	if _, err := s.Ontology(ctx, "9.9.9"); err == nil || err.Error() != "unknown ontology version 9.9.9" {
		t.Errorf("unknown version: %v", err)
	}
	vs := must(s.Versions(ctx))
	if len(vs) != 2 || vs[0].Ops != 5 || vs[1].ChangesetID != res.ChangesetID {
		t.Errorf("versions: %+v", vs)
	}
	ops := must(s.St.Rows(ctx, ChangeOps, store.Query{Where: expr.Eq("changeset_id", res.ChangesetID)}))
	check(t, len(ops) == 1 && store.Str(ops[0], "status") == "accepted", "change ops", ops)
	hist := must(s.St.History(ctx, "class", "c_acc"))
	if len(hist) != 2 {
		t.Errorf("class versions: %d", len(hist))
	}
}

// TestRevertRestoresThePreviousOntology ports test_revert_restores_the_previous_ontology.
func TestRevertRestoresThePreviousOntology(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, baseOps(), "seed", "test", ""))
	r := must(s.Change(ctx, []Op{{"op": "merge", "source": "c_plan", "target": "c_org"}}, "human", "george", ""))
	if o := must(s.Ontology(ctx, "")); o.Resolve("c_plan") != "c_org" {
		t.Fatal("merge did not redirect")
	}
	later := must(s.Change(ctx, []Op{{"op": "set_definition", "target": "c_org", "definition": "x"}}, "human", "g", ""))
	if c := must(s.Revert(ctx, r.ChangesetID, "george", false)); len(c.Conflicts) != 1 {
		t.Fatalf("conflicts: %+v", c)
	}
	if later.Version != "1.0.1" {
		t.Errorf("later: %+v", later)
	}
	rv := must(s.Revert(ctx, r.ChangesetID, "george", true))
	if o := must(s.Ontology(ctx, "")); o.Resolve("c_plan") != "c_plan" || rv.Version != "1.0.2" {
		t.Fatalf("revert: %s %+v", o.Resolve("c_plan"), rv)
	}
	cs := must(s.St.Get(ctx, ChangeSets, r.ChangesetID))
	if store.Str(cs, "status") != "reverted" {
		t.Errorf("status %v", cs)
	}
	if _, err := s.Revert(ctx, "cha_nope", "george", false); err == nil {
		t.Error("revert of an unknown change set")
	}
}

// TestSchemaHasBothAxes ports the schema part of test_schema_has_both_axes.
func TestSchemaHasBothAxes(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, []Op{{"op": "add_class", "id": "Account", "label": "account"},
		{"op": "add_class", "id": "Plan", "label": "plan"}, {"op": "add_class", "id": "Region", "label": "region"},
		{"op": "add_property", "id": "evaluates", "kind": "object", "label": "evaluates", "domain": "Account",
			"range": "Plan"}}, "seed", "seed", ""))
	time.Sleep(2 * time.Millisecond)
	t0 := bitemporal.Today()
	time.Sleep(2 * time.Millisecond)
	must(s.Change(ctx, []Op{{"op": "rename", "target": "Plan", "label": "tier", "effective": "2026-05-01"},
		{"op": "add_class", "id": "Partner", "label": "partner", "valid_from": "2026-02-01"},
		{"op": "deprecate", "target": "evaluates", "effective": "2026-09-01"}}, "human", "dana", "restructure"))
	at := func(validAt, txAt string) (string, bool, string) {
		o := must(s.Ontology(store.WithView(ctx, bitemporal.Point{ValidAt: validAt, TxAt: txAt}), ""))
		partner := false
		for _, c := range o.ActiveClasses() {
			partner = partner || c.ID == "Partner"
		}
		return o.Classes["Plan"].Label, partner, o.Properties["evaluates"].Status
	}
	axis := func(name, validAt, txAt, label string, partner bool, status string) {
		l, p, st := at(validAt, txAt)
		if l != label || p != partner || st != status {
			t.Errorf("%s: %s %v %s", name, l, p, st)
		}
	}
	axis("now", "", "", "tier", true, "deprecated")
	axis("before the rename", "2026-04-01", "", "plan", true, "accepted")
	axis("before partners", "2026-01-15", "", "plan", false, "accepted")
	axis("before we knew", "", t0, "plan", false, "accepted")
	var open [][3]string
	for _, v := range must(s.St.History(ctx, "class", "Plan")) {
		if store.Str(v, "tx_to") == "" {
			open = append(open, [3]string{store.Str(store.Map(v, "data"), "label"), store.Str(v, "valid_from"),
				store.Str(v, "valid_to")})
		}
	}
	check(t, len(open) == 2 && open[0] == [3]string{"plan", "", "2026-05-01"} &&
		open[1] == [3]string{"tier", "2026-05-01", ""}, "open slices of Plan", open)
	must(s.Change(ctx, []Op{{"op": "set_validity", "target": "Region", "valid_to": "2026-03-01"}}, "human", "dana", ""))
	feb := must(s.Ontology(store.WithView(ctx, bitemporal.Point{ValidAt: "2026-02-01"}), ""))
	check(t, feb.Classes["Region"].Status == "accepted", "Region in February", feb.Classes["Region"].Status)
	apr := must(s.Ontology(store.WithView(ctx, bitemporal.Point{ValidAt: "2026-04-01"}), ""))
	check(t, apr.Classes["Region"].Status == "deprecated", "Region in April", apr.Classes["Region"].Status)
}

// TestSeededIDsMatchTheRecording makes the same two change sets as testdata/ids.json under seed 7 and compares every
// id drawn: new classes, change sets, change ops and the versions of each. The first version's human_ops then tags
// each applied op for review (one version each), which is the review domain's part, the test draws those ids itself.
func TestSeededIDsMatchTheRecording(t *testing.T) {
	var want struct {
		Changesets []string `json:"changesets"`
		ChangeOps  [][]any  `json:"change_ops"`
		Versions   [][]any  `json:"versions"`
		Ontology   any      `json:"ontology"`
	}
	golden(t, "ids.json", &want)
	s, ctx := openStore(t)
	ctx = textutil.WithIDs(ctx, 7)
	r1 := must(s.Change(ctx, []Op{{"op": "add_class", "id": "c_org", "label": "organization"},
		{"op": "add_class", "id": "c_acc", "label": "account", "parent": "c_org", "aliases": []any{"client"}},
		{"op": "add_class", "label": "plan"},
		{"op": "add_property", "id": "p_sub", "kind": "object", "label": "subscribes to", "domain": "c_acc",
			"range": "c_org", "cardinality": "one"}}, "human", "dana", ""))
	for range r1.Applied {
		textutil.NewIDIn(ctx, "v")
	}
	r2 := must(s.Change(ctx, []Op{{"op": "split", "source": "c_acc", "into": []any{map[string]any{"label": "a1"},
		map[string]any{"label": "a2"}}, "keep_source": true}, {"op": "rename", "target": "nope", "label": "x"}},
		"human", "dana", ""))
	if r1.ChangesetID != want.Changesets[0] || r2.ChangesetID != want.Changesets[1] {
		t.Errorf("change sets %s %s, want %v", r1.ChangesetID, r2.ChangesetID, want.Changesets)
	}
	var ops [][]any
	for _, r := range must(s.St.Rows(ctx, ChangeOps, store.Query{})) {
		ops = append(ops, []any{store.Str(r, "changeset_id"), float64(store.Int(r, "idx")), store.Str(r, "id"),
			store.Str(r, "status"), r["note"]})
	}
	sortRows(ops)
	if !reflect.DeepEqual(roundJSON(t, ops), roundJSON(t, want.ChangeOps)) {
		t.Errorf("change ops\n got %v\nwant %v", ops, want.ChangeOps)
	}
	var vs [][]any
	for _, r := range must(s.St.RawRows(ctx, store.Versions, store.Query{})) {
		switch store.Str(r, "kind") {
		case "class", "property", "change_sets", "change_ops":
			vs = append(vs, []any{store.Str(r, "kind"), store.Str(r, "id"), store.Str(r, "vid")})
		}
	}
	sortRows(vs)
	if !reflect.DeepEqual(roundJSON(t, vs), roundJSON(t, want.Versions)) {
		t.Errorf("versions\n got %v\nwant %v", vs, want.Versions)
	}
	if got := roundJSON(t, must(s.Ontology(ctx, "")).ToDict()); !reflect.DeepEqual(got, want.Ontology) {
		t.Errorf("ontology\n got %v\nwant %v", got, want.Ontology)
	}
}

// sortRows sorts rows by their printed form, as the first version's sorted() orders these tuples.
func sortRows(rows [][]any) {
	sort.Slice(rows, func(i, j int) bool { return fmt.Sprint(rows[i]) < fmt.Sprint(rows[j]) })
}

// one applies a single op as the seed and returns its change set.
func one(ctx context.Context, s *Store, op Op) string {
	return must(s.Change(ctx, []Op{op}, "seed", "test", "")).ChangesetID
}

// TestRevertSeesEveryLaterChange reverts without force where a later op changed what only an inverse names, on either
// side, and where the later op is itself a revert.
func TestRevertSeesEveryLaterChange(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, append(baseOps(),
		Op{"op": "add_class", "id": "c_ent", "label": "enterprise", "parent": "c_acc"}), "seed", "test", ""))
	named := one(ctx, s, Op{"op": "set_definition", "target": "c_ent", "definition": "large"})
	merged := one(ctx, s, Op{"op": "merge", "source": "c_acc", "target": "c_org"})
	c := must(s.Revert(ctx, named, "rev", false))
	check(t, len(c.Conflicts) == 1, "the merge moved c_ent", c)
	one(ctx, s, Op{"op": "rename", "target": "c_ent", "label": "big account"})
	c = must(s.Revert(ctx, merged, "rev", false))
	check(t, len(c.Conflicts) == 1, "the rename changed a child of the merged class", c)
	check(t, must(s.Ontology(ctx, "")).Classes["c_ent"].Label == "big account", "label", nil)

	first := one(ctx, s, Op{"op": "rename", "target": "c_plan", "label": "tariff"})
	second := one(ctx, s, Op{"op": "set_definition", "target": "c_plan", "definition": "x"})
	must(s.Revert(ctx, first, "rev", true))
	c = must(s.Revert(ctx, second, "rev", false))
	check(t, len(c.Conflicts) == 1, "the first revert changed c_plan", c)
	check(t, must(s.Ontology(ctx, "")).Classes["c_plan"].Label == "plan", "label", nil)
}

// TestRevertOnlyOnce refuses to revert a change set again, with force too.
func TestRevertOnlyOnce(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, baseOps(), "seed", "test", ""))
	cs := one(ctx, s, Op{"op": "rename", "target": "c_plan", "label": "tariff"})
	must(s.Revert(ctx, cs, "rev", false))
	one(ctx, s, Op{"op": "rename", "target": "c_plan", "label": "offer"})
	for _, force := range []bool{false, true} {
		_, err := s.Revert(ctx, cs, "rev", force)
		var oe *OpError
		check(t, errors.As(err, &oe) && oe.Code == "reverted", "second revert", err)
	}
	check(t, must(s.Ontology(ctx, "")).Classes["c_plan"].Label == "offer", "label", nil)
}

// TestRevertIgnoresASharedDatatype reverts a range while a later op gave another property the same datatype.
func TestRevertIgnoresASharedDatatype(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, append(baseOps(), Op{"op": "add_property", "id": "p_code", "kind": "data", "label": "code",
		"domain": "c_plan", "range": "integer"}), "seed", "test", ""))
	cs := one(ctx, s, Op{"op": "set_domain_range", "target": "p_seats", "range": "string"})
	one(ctx, s, Op{"op": "set_domain_range", "target": "p_code", "range": "string"})
	c := must(s.Revert(ctx, cs, "rev", false))
	check(t, len(c.Conflicts) == 0, "conflicts", c.Conflicts)
}

// TestChangeOpsSayWhatHappened checks the recorded status, note and op of planned, repeated and refused ops.
func TestChangeOpsSayWhatHappened(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, baseOps(), "seed", "test", ""))
	res := must(s.Change(ctx, []Op{{"op": "deprecate", "target": "p_seats", "effective": "2031-05"},
		{"op": "add_class", "id": "d1", "label": "d1"}, {"op": "add_class", "id": "d1", "label": "d1"},
		{"op": "deprecate", "target": "nope", "effective": "2031"}}, "seed", "test", ""))
	require(t, len(res.Applied) == 2 && len(res.Failed) == 2, "result", res)
	rows := must(s.St.Rows(ctx, ChangeOps, store.Query{Where: expr.Eq("changeset_id", res.ChangesetID),
		Order: []expr.Order{expr.Asc("idx")}}))
	var got []string
	for _, r := range rows {
		got = append(got, store.Str(r, "status")+" "+str(store.Map(r, "op"), "effective")+" "+store.Str(r, "note"))
	}
	want := []string{"accepted 2031-05-01 ", "accepted  ", "skipped  duplicate: id d1 exists",
		"skipped 2031-01-01 missing: unknown class or property 'nope'"}
	check(t, reflect.DeepEqual(got, want), "rows", got)
}

// TestNewIDsMustFitAnIRI refuses new ids that an IRI cannot hold or a property has, and still reads and exports one
// that is in the log.
func TestNewIDsMustFitAnIRI(t *testing.T) {
	s, ctx := openStore(t)
	row := store.Row{"op": Op{"op": "add_class", "id": "my class", "label": "old"},
		"author_kind": "seed", "version": "0.1.0"}
	require(t, s.St.InsertMany(ctx, OpLog, []store.Row{row}) == nil, "log", row)
	must(s.Change(ctx, baseOps(), "seed", "test", ""))
	ops := []Op{{"op": "add_class", "id": "a b", "label": "x"}, splitPlan(true, "ok", "x", "x>", "y"),
		splitPlan(true, "ok", "x", "p_sub", "y"), {"op": "add_property", "id": "p\"", "kind": "data", "label": "x",
			"domain": "c_org", "range": "string"}, {"op": "add_class", "id": "caf\u00e9/1", "label": "caf\u00e9"},
		{"op": "add_class", "id": "a%20b", "label": "y"}}
	res := must(s.Change(ctx, ops, "seed", "test", ""))
	check(t, len(res.Failed) == 5 && len(res.Applied) == 1, "result", res)
	o := must(s.Ontology(ctx, ""))
	check(t, o.Classes["my class"] != nil && o.Properties["p_sub"] != nil, "ontology", o.ToDict())
}

// What an undo refuses and brings back, and which ops the store refuses or tidies so the ontology stays whole.

// prop is an op that adds a property of class d.
func prop(id, kind, rng string) Op {
	return Op{"op": "add_property", "id": id, "kind": kind, "label": "label " + id, "domain": "d", "range": rng}
}

// TestUndoThatBreaksTheOntologyIsRefused undoes a change after another one that needs it, without and with force.
func TestUndoThatBreaksTheOntologyIsRefused(t *testing.T) {
	cases := map[string]struct {
		seed         []Op
		first, later Op
	}{
		"cycle": {[]Op{class("b", ""), class("a", "b"), class("c", "a")},
			Op{"op": "set_parent", "target": "a", "parent": ""}, Op{"op": "set_parent", "target": "b", "parent": "c"}},
		"two of one name": {[]Op{class("x", "")},
			Op{"op": "rename", "target": "x", "label": "customer", "keep_alias": false},
			Op{"op": "add_class", "id": "y", "label": "label x"}},
	}
	for name, x := range cases {
		t.Run(name, func(t *testing.T) {
			s, ctx := openStore(t)
			must(s.Change(ctx, x.seed, "seed", "t", ""))
			first := must(s.Change(ctx, []Op{x.first}, "human", "t", ""))
			later := must(s.Change(ctx, []Op{x.later}, "human", "t", ""))
			require(t, len(first.Failed)+len(later.Failed) == 0, "setup", later.Failed)
			for _, force := range []bool{false, true} {
				_, err := s.Revert(ctx, first.ChangesetID, "t", force)
				check(t, refused(err), "undo", err)
			}
			got := must(s.Ontology(ctx, ""))
			check(t, got.VersionString() == later.Version && len(checkTBox(got)) == 0, "after", got.VersionString())
		})
	}
}

// TestUndoOfAnUndoBringsTheChangeBack renames a class, undoes that, and undoes the undo.
func TestUndoOfAnUndoBringsTheChangeBack(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, []Op{class("a", "")}, "seed", "t", ""))
	id := must(s.Change(ctx, []Op{{"op": "rename", "target": "a", "label": "new name"}}, "human", "t", "")).ChangesetID
	for _, want := range []string{"label a", "new name", "label a"} {
		id = must(s.Revert(ctx, id, "t", false)).ChangesetID
		got := must(s.Ontology(ctx, "")).Classes["a"].Label
		check(t, got == want, "label", got)
	}
}

// TestDeprecatedPropertyIsNoKey deprecates the property that identifies a class.
func TestDeprecatedPropertyIsNoKey(t *testing.T) {
	o := folded(t, class("d", ""), prop("p", "data", "string"), Op{"op": "set_key", "target": "d", "property": "p"})
	before := o.Copy()
	inv, err := o.Apply(Op{"op": "deprecate", "target": "p"}, "seed")
	require(t, err == nil && basic.Deref(o.Classes["d"].Key) == "", "key", err)
	_, err = o.Apply(inv, "seed")
	check(t, err == nil && sameOntology(before, o), "undone", o.ToDict())
}

// TestUndoOfAnOldRetirementBringsTheKeyBack undoes the retirement of a key whose log row does not name the class, as an
// older argus wrote it.
func TestUndoOfAnOldRetirementBringsTheKeyBack(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, []Op{class("d", ""), prop("p", "data", "string"),
		{"op": "set_key", "target": "d", "property": "p"}}, "seed", "t", ""))
	cs := must(s.Change(ctx, []Op{{"op": "deprecate", "target": "p"}}, "human", "t", "")).ChangesetID
	rows := must(s.St.Rows(ctx, OpLog, store.Query{Where: expr.Eq("changeset_id", cs)}))
	old := slices.DeleteFunc(store.List(store.Map(rows[0], "inverse"), "elements"), func(e any) bool {
		m, _ := e.(map[string]any)
		return store.Str(m, "id") == "d"
	})
	must(s.St.Update(ctx, OpLog, expr.Eq("seq", rows[0]["seq"]), "",
		store.Row{"inverse": Op{"op": "_restore", "elements": old, "remove": []any{}}}))
	must(s.Revert(ctx, cs, "t", false))
	o := must(s.Ontology(ctx, ""))
	check(t, o.Properties["p"].Status == "accepted" && basic.Deref(o.Classes["d"].Key) == "p", "key", o.ToDict())
}

// TestPropertiesThatCannotBeOneAreNotMerged merges a relation into a value, and a relation into its opposite.
func TestPropertiesThatCannotBeOneAreNotMerged(t *testing.T) {
	s, ctx := openStore(t)
	opposite := prop("o", "object", "d")
	opposite["inverse"] = "p"
	must(s.Change(ctx, []Op{class("d", ""), prop("p", "object", "d"), prop("n", "data", "integer"), opposite}, "seed",
		"t", ""))
	for _, target := range []string{"n", "o"} {
		res := must(s.Change(ctx, []Op{{"op": "merge", "source": "p", "target": target}}, "human", "t", ""))
		check(t, len(res.Applied) == 0 && len(res.Failed) == 1, "merge into "+target, res)
	}
}

// TestLinkMLKeepsPropertiesOfOneLabel exports two classes that each have a property of the same label.
func TestLinkMLKeepsPropertiesOfOneLabel(t *testing.T) {
	o := folded(t, class("a", ""), class("b", ""),
		Op{"op": "add_property", "id": "p", "kind": "data", "label": "start", "domain": "a", "range": "date"},
		Op{"op": "add_property", "id": "q", "kind": "data", "label": "start", "domain": "b", "range": "integer"})
	text := must(Export(t.Context(), o, "linkml", ExportOptions{}))
	missing := slices.ContainsFunc([]string{"label_a_start:", "label_b_start:", "alias: start"}, func(s string) bool {
		return !strings.Contains(text, s)
	})
	check(t, !missing, "slots", text)
}

// The exported shapes on a recorded graph, against pySHACL's report (testdata/shacl_report.json).

// TestExportedShapesAgreeWithPySHACL validates the recorded graph and compares what was found wrong. The wording of
// the messages is our own.
func TestExportedShapesAgreeWithPySHACL(t *testing.T) {
	var want struct {
		Data    string `json:"data"`
		Results []struct {
			Focus, Path, Component string
			Value                  *string
		} `json:"results"`
	}
	golden(t, "shacl_report.json", &want)
	data, err := rdf.ReadTurtle(want.Data, "")
	require(t, err == nil, "the recorded data", err)
	shapes, err := rdf.ParseShapes(ToSHACL(exportOntology(t)))
	require(t, err == nil, "the exported shapes", err)
	rep, err := rdf.ValidateShapes(t.Context(), data, shapes, nil)
	require(t, err == nil, "the validation", err)
	var got, expected []string
	for _, r := range rep.Results {
		value := "None"
		if r.Value != nil {
			value = r.Value.Value
		}
		path := "None"
		if r.Path != nil {
			path = r.Path.IRI.Value
		}
		got = append(got, strings.Join([]string{r.Focus.Value, path, r.Component, value}, " | "))
	}
	for _, r := range want.Results {
		value := "None"
		if r.Value != nil {
			value = *r.Value
		}
		expected = append(expected, strings.Join([]string{r.Focus, r.Path, r.Component, value}, " | "))
	}
	slices.Sort(got)
	slices.Sort(expected)
	check(t, slices.Equal(got, expected), "the report", strings.Join(got, "\n"))
	found, err := checkSHACL(t.Context(), rdf.NewGraph(), exportOntology(t))
	check(t, err == nil && len(found) == 0, "an empty graph conforms", found)
}
