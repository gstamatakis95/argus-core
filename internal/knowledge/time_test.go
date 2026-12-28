// The knowledge side of tests/test_bitemporal.py: facts written as population writes them land on their timelines
// on both axes, a correction differs from a change in the world, a person's interval is locked against agents,
// deleting a source cascades and keeps history, near-duplicate facts merge with all their sources, and the time
// expressions resolve exactly as the first version's resolver does.

package knowledge

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

const acc, other = "Brightwater Energy", "Juniper Labs"

// timeOntology is the part of the gold ontology the time tests use.
func timeOntology() *MemOntology {
	o := NewMemOntology()
	for _, c := range []string{"Account", "Plan", "Feature"} {
		o.AddClass(Class{ID: c, Label: strings.ToLower(c)})
	}
	o.AddProperty(Property{ID: "subscribesTo", Kind: "object", Label: "subscribes to", Domain: "Account",
		Range: "Plan", Cardinality: "one"})
	o.AddProperty(Property{ID: "seatCount", Kind: "data", Label: "seat count", Domain: "Account", Range: "integer",
		Cardinality: "one"})
	o.AddProperty(Property{ID: "uses", Kind: "object", Label: "uses", Domain: "Account", Range: "Feature"})
	return o
}

// line is one statement of a call: subject, property, object or value, negated, the date it states.
type line struct {
	s, p, o string
	neg     bool
	stated  string
}

// timeEnv makes the time scenario's entities.
func timeEnv(t *testing.T) *env {
	e := newEnv(t, timeOntology())
	for _, n := range [][2]string{{acc, "Account"}, {other, "Account"}, {"Launch", "Plan"}, {"Scale", "Plan"},
		{"Summit", "Plan"}, {"Smart Routing", "Feature"}, {"Audit Log", "Feature"}} {
		e.entity(n[0], n[1])
	}
	return e
}

// read writes a call of a day as population would: each line a fact valid from the date it states, else the
// call's date, with its quote as evidence.
func (e *env) read(ref, day string, lines ...line) string {
	e.t.Helper()
	doc := "doc_" + ref
	e.docs.Put(Document{ID: doc, Title: ref, SourceRef: ref, Date: day})
	for i, l := range lines {
		o := must(e.k.onto(e.ctx))
		p, _ := o.Property(l.p)
		f := FactIn{SubjectID: e.ids[l.s], PropertyID: l.p, AssertionStatus: "asserted", ValidFrom: day,
			Confidence: 0.9, Features: map[string]any{}, Evidence: []Span{{DocID: doc, Start: i * 100,
				End: i*100 + 10, Quote: fmt.Sprintf("%s %s %s", l.s, l.p, l.o)}}}
		if p.Kind == "object" {
			f.ObjectID = e.ids[l.o]
		} else {
			f.Value = l.o
		}
		if l.neg {
			f.AssertionStatus = "negated"
		}
		if l.stated != "" {
			f.ValidFrom = l.stated
			f.Features["temporal"] = map[string]any{"rule": "since", "phrase": l.stated}
		}
		must(e.k.WriteFact(e.ctx, f, WriteStats{}))
	}
	return doc
}

// facts lists the asserted committed or superseded facts at a point as (subject, property, object, from, to).
func (e *env) facts(p bitemporal.Point) []string {
	e.t.Helper()
	ctx := store.WithView(e.ctx, p)
	names := map[string]string{}
	for _, en := range must(e.k.rows(ctx, Entities, nil)) {
		names[store.Str(en, "id")] = store.Str(en, "name")
	}
	var out []string
	for _, a := range must(e.k.rows(ctx, Assertions, nil)) {
		st := store.Str(a, "status")
		if (st != "committed" && st != "superseded") || store.Str(a, "assertion_status") != "asserted" {
			continue
		}
		if p.ValidAt != "" && !store.Holds(ctx, a, "") {
			continue
		}
		obj := cmp.Or(names[store.Str(a, "object_id")], store.Str(a, "value_norm"))
		out = append(out, fmt.Sprintf("%s|%s|%s|%s|%s", names[store.Str(a, "subject_id")], a["property_id"], obj,
			store.Str(a, "valid_from"), store.Str(a, "valid_to")))
	}
	sort.Strings(out)
	return out
}

// only keeps the facts of one property, as (object, from, to).
func only(facts []string, prop string) []string {
	var out []string
	for _, f := range facts {
		parts := strings.Split(f, "|")
		if parts[1] == prop {
			out = append(out, strings.Join(parts[2:], "|"))
		}
	}
	return out
}

// txNow is the current transaction time, a moment after the last write.
func txNow() string {
	time.Sleep(2 * time.Millisecond)
	return bitemporal.Today()
}

// equal fails unless two lists are the same.
func equal(t *testing.T, what string, got, want []string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("%s:\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestValidTimeFromWordingAndTimeline places values on their timelines on both axes.
func TestValidTimeFromWordingAndTimeline(t *testing.T) {
	e := timeEnv(t)
	e.read("c1", "2026-03-03", line{s: acc, p: "subscribesTo", o: "Launch"}, line{s: acc, p: "seatCount", o: "40"},
		line{s: acc, p: "uses", o: "Smart Routing"})
	t1 := txNow()
	e.read("c2", "2026-06-09", line{s: acc, p: "subscribesTo", o: "Scale", stated: "2026-04-12"},
		line{s: acc, p: "seatCount", o: "80"}, line{s: acc, p: "uses", o: "Smart Routing", neg: true,
			stated: "2026-05-01"})
	equal(t, "now", e.facts(bitemporal.Point{}), []string{
		acc + "|seatCount|40|2026-03-03|2026-06-09", acc + "|seatCount|80|2026-06-09|",
		acc + "|subscribesTo|Launch|2026-03-03|2026-04-12", acc + "|subscribesTo|Scale|2026-04-12|",
		acc + "|uses|Smart Routing|2026-03-03|2026-05-01"})
	equal(t, "valid 04-01", only(e.facts(bitemporal.Point{ValidAt: "2026-04-01"}), "subscribesTo"),
		[]string{"Launch|2026-03-03|2026-04-12"})
	equal(t, "valid 04-20", only(e.facts(bitemporal.Point{ValidAt: "2026-04-20"}), "subscribesTo"),
		[]string{"Scale|2026-04-12|"})
	equal(t, "valid 05-02", only(e.facts(bitemporal.Point{ValidAt: "2026-05-02"}), "uses"), nil)
	equal(t, "tx t1", only(e.facts(bitemporal.Point{TxAt: t1}), "subscribesTo"), []string{"Launch|2026-03-03|"})
	equal(t, "valid 04-20 tx t1", only(e.facts(bitemporal.Point{ValidAt: "2026-04-20", TxAt: t1}), "subscribesTo"),
		[]string{"Launch|2026-03-03|"})
	e.read("c0", "2026-01-15", line{s: acc, p: "subscribesTo", o: "Summit"})
	equal(t, "late source", only(e.facts(bitemporal.Point{}), "subscribesTo"), []string{
		"Launch|2026-03-03|2026-04-12", "Scale|2026-04-12|", "Summit|2026-01-15|2026-03-03"})
}

// TestWritesAreRefusedInThePastAndSnapshotsAreStable checks a view is read-only and does not move.
func TestWritesAreRefusedInThePastAndSnapshotsAreStable(t *testing.T) {
	e := timeEnv(t)
	e.read("c1", "2026-03-03", line{s: acc, p: "subscribesTo", o: "Launch"})
	t1 := txNow()
	past := store.WithView(e.ctx, bitemporal.Point{TxAt: t1})
	n := len(must(e.k.rows(past, Assertions, nil)))
	if _, err := e.k.AddEntity(past, NewEntity{ClassID: "Plan", Name: "X"}); err == nil {
		t.Fatal("a write in the past was accepted")
	}
	e.read("c2", "2026-06-09", line{s: acc, p: "seatCount", o: "80"})
	if got := len(must(e.k.rows(past, Assertions, nil))); got != n {
		t.Fatalf("snapshot moved: %d, want %d", got, n)
	}
	if got := len(e.all(Assertions)); got != n+1 {
		t.Fatalf("now %d, want %d", got, n+1)
	}
}

// TestCorrectionVersusChangeInTheWorld checks a correction rewrites the past and a change splits the timeline.
func TestCorrectionVersusChangeInTheWorld(t *testing.T) {
	e := timeEnv(t)
	eid := must(e.k.AddEntity(e.ctx, NewEntity{ClassID: "Account", Name: "Acme", Origin: "human"}))
	must(e.k.st.Update(e.k.acting(e.ctx, "human", "dana", "typo", false), Entities, expr.Eq("id", eid), "",
		store.Row{"name": "Acme Ltd"}))
	must(e.k.st.Update(e.k.acting(e.ctx, "human", "dana", "rebrand", false), Entities, expr.Eq("id", eid),
		"2026-05-01", store.Row{"name": "Acme Group"}))
	var open []string
	for _, v := range must(e.k.st.History(e.ctx, Entities.Name, eid)) {
		if store.Str(v, "tx_to") == "" {
			open = append(open, fmt.Sprintf("%s|%s|%s", store.Map(v, "data")["name"], store.Str(v, "valid_from"),
				store.Str(v, "valid_to")))
		}
	}
	sort.Strings(open)
	equal(t, "open versions", open, []string{"Acme Group|2026-05-01|", "Acme Ltd||2026-05-01"})
	for at, want := range map[string]string{"2026-04-01": "Acme Ltd", "2026-06-01": "Acme Group", "": "Acme Group"} {
		got := must(e.k.get(store.WithView(e.ctx, bitemporal.Point{ValidAt: at}), Entities, eid))
		if store.Str(got, "name") != want {
			t.Errorf("at %q: %v, want %s", at, got["name"], want)
		}
	}
	bad := must(e.k.st.Invariants(e.ctx, Entities))
	for k, v := range bad {
		if len(v) > 0 {
			t.Errorf("invariant %s: %v", k, v)
		}
	}
	if _, err := e.k.st.Update(e.ctx, Entities, expr.Eq("id", eid), "2999-01-01",
		store.Row{"name": "Future"}); err == nil {
		t.Fatal("a change in the future was accepted")
	}
}

// TestHumanIntervalIsLockedAgainstAgents checks a person's interval holds against a newer agent value.
func TestHumanIntervalIsLockedAgainstAgents(t *testing.T) {
	e := timeEnv(t)
	e.read("c1", "2026-03-03", line{s: acc, p: "subscribesTo", o: "Launch"})
	fid := store.Str(e.all(Assertions)[0], "id")
	must(e.k.SetValidity(e.ctx, fid, "2026-01-01", "", "dana", ""))
	e.read("c2", "2026-06-09", line{s: acc, p: "subscribesTo", o: "Scale"}, line{s: acc, p: "subscribesTo",
		o: "Launch"})
	a := e.row(Assertions, fid)
	if store.Str(a, "valid_from") != "2026-01-01" || store.Str(a, "valid_to") != "" ||
		store.Str(a, "status") != "committed" || !store.Bool(a, "locked") {
		t.Fatalf("person's fact moved: %v", a)
	}
	for _, x := range e.all(Assertions) {
		if store.Str(x, "id") != fid && store.Str(x, "status") != "pending" {
			t.Fatalf("the agent's newer value is %s, want pending", x["status"])
		}
	}
	var by []string
	for _, v := range must(e.k.st.History(e.ctx, Assertions.Name, fid)) {
		if _, ok := store.Map(v, "changed")["valid"]; ok {
			by = append(by, store.Str(v, "author"))
		}
	}
	equal(t, "who moved the interval", by, []string{"dana"})
}

// TestSourceDeletionCascadesAndHistoryStays deletes sources and checks the facts, the timelines and the purge.
func TestSourceDeletionCascadesAndHistoryStays(t *testing.T) {
	e := timeEnv(t)
	d1 := e.read("c1", "2026-03-03", line{s: acc, p: "subscribesTo", o: "Launch"},
		line{s: acc, p: "seatCount", o: "40"})
	d2 := e.read("c2", "2026-06-09", line{s: acc, p: "subscribesTo", o: "Scale"},
		line{s: acc, p: "seatCount", o: "40"}, line{s: other, p: "subscribesTo", o: "Summit"})
	d3 := e.read("c3", "2026-07-01", line{s: other, p: "uses", o: "Audit Log"})
	tx := txNow()
	before := e.facts(bitemporal.Point{})
	out := must(e.k.SourcesRemoved(e.ctx, []string{d1}, "c1", "human", "dana", false))
	if out.FactsRetracted != 1 || out.FactsKept != 1 || out.TimelinesRejoined != 0 {
		t.Fatalf("removal %+v", out)
	}
	equal(t, "after c1", e.facts(bitemporal.Point{}), []string{acc + "|seatCount|40|2026-06-09|",
		acc + "|subscribesTo|Scale|2026-06-09|", other + "|subscribesTo|Summit|2026-06-09|",
		other + "|uses|Audit Log|2026-07-01|"})
	if n := len(must(e.k.rows(e.ctx, Evidence, expr.Eq("doc_id", d1)))); n != 0 {
		t.Fatalf("%d evidence rows of the deleted source", n)
	}
	equal(t, "before, as believed then", e.facts(bitemporal.Point{TxAt: tx}), before)
	e.read("c4", "2026-02-01", line{s: acc, p: "subscribesTo", o: "Launch"})
	equal(t, "c4", only(e.facts(bitemporal.Point{}), "subscribesTo")[:2], []string{"Launch|2026-02-01|2026-06-09",
		"Scale|2026-06-09|"})
	out = must(e.k.SourcesRemoved(e.ctx, []string{d2}, "c2", "human", "dana", false))
	if out.TimelinesRejoined != 1 {
		t.Fatalf("removal %+v", out)
	}
	var plans []string
	for _, f := range e.facts(bitemporal.Point{}) {
		if strings.HasPrefix(f, acc+"|subscribesTo|") {
			plans = append(plans, f)
		}
	}
	equal(t, "rejoined", plans, []string{acc + "|subscribesTo|Launch|2026-02-01|"})
	out = must(e.k.SourcesRemoved(e.ctx, []string{d3}, "c3", "human", "dana", true))
	if out.PurgedVersions == 0 {
		t.Fatalf("nothing purged: %+v", out)
	}
	for _, kind := range []string{"evidence", "mentions"} {
		for _, v := range must(e.k.st.Range(e.ctx, store.Window{Kind: kind})) {
			if strings.Contains(fmt.Sprint(v["data"]), "Audit Log") {
				t.Fatalf("purged words still in the log: %v", v["data"])
			}
		}
	}
}

// liveAndMerged are the facts that hold or held, by their ids, and those that were merged into another.
func (e *env) liveAndMerged() (map[string]store.Row, []store.Row) {
	live, merged := map[string]store.Row{}, []store.Row{}
	for _, a := range e.all(Assertions) {
		switch store.Str(a, "status") {
		case "committed", "superseded":
			live[store.Str(a, "id")] = a
		case "merged":
			merged = append(merged, a)
		}
	}
	return live, merged
}

// TestNearDuplicateFactsMergeWithAllSources merges two entities and checks their facts merged with every source.
func TestNearDuplicateFactsMergeWithAllSources(t *testing.T) {
	e := timeEnv(t)
	e.read("c1", "2026-03-03", line{s: acc, p: "uses", o: "Audit Log"}, line{s: other, p: "uses", o: "Audit Log"},
		line{s: acc, p: "seatCount", o: "40"})
	e.read("c2", "2026-04-03", line{s: other, p: "uses", o: "Audit Log"}, line{s: other, p: "seatCount", o: "40"})
	ev := len(e.all(Evidence))
	must(e.k.MergeByPerson(e.ctx, e.ids[other], []string{e.ids[acc]}, "dana"))
	live, merged := e.liveAndMerged()
	if len(merged) != 2 {
		t.Fatalf("%d merged facts, want 2", len(merged))
	}
	for _, m := range merged {
		if live[store.Str(m, "merged_into")] == nil {
			t.Fatalf("merged into %v, not a live fact", m["merged_into"])
		}
	}
	if d := must(e.k.FindDuplicates(e.ctx, nil)); len(d) != 0 {
		t.Fatalf("duplicates left: %d", len(d))
	}
	for _, a := range live {
		if store.Str(a, "property_id") != "uses" {
			continue
		}
		n := len(must(e.k.EvidenceFor(e.ctx, store.Str(a, "id"))))
		support := store.Float(store.Map(a, "features"), "support")
		if n != 3 || support != 3 || store.Str(a, "valid_from") != "2026-03-03" {
			t.Fatalf("uses: %d evidence, features %v, from %v", n, a["features"], a["valid_from"])
		}
	}
	if len(e.all(Evidence)) != ev {
		t.Fatal("evidence was lost or copied")
	}
	if n, _ := must2(e.k.MergeDuplicates(e.ctx, nil, "")); n != 0 {
		t.Fatalf("second pass merged %d", n)
	}
}

// TestTimeExpressions compares every expression with what the first version's resolver gives
// (testdata/temporal.json).
func TestTimeExpressions(t *testing.T) {
	b, err := os.ReadFile("testdata/temporal.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases [][]any
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	str := func(v any) string { s, _ := v.(string); return s }
	for _, c := range cases {
		var ex []string
		for _, x := range c[2].([]any) {
			ex = append(ex, x.(string))
		}
		h := Resolve(str(c[0]), str(c[1]), ex...)
		ended, _ := c[7].(bool)
		got := []any{h.ValidFrom, h.ValidTo, h.Rule, h.Phrase, h.Ended}
		want := []any{str(c[3]), str(c[4]), str(c[5]), str(c[6]), ended}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("Resolve(%q, %q, %v) = %v, want %v", c[0], c[1], ex, got, want)
		}
	}
	if Resolve("The renewal date is 3 March 2027.", "2026-06-09").Found() {
		t.Error("a future renewal date was read as valid time")
	}
	h := Resolve("renewal on 3 March 2027, on Scale since 2026-04-12", "2026-06-09", "3 March 2027")
	if h.ValidFrom != "2026-04-12" {
		t.Errorf("excluded phrase: %+v", h)
	}
}

// TestValues compares value detection and normalisation with what the first version's module gives
// (testdata/values.json).
func TestValues(t *testing.T) {
	f, err := os.Open("testdata/values.json")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	dec := json.NewDecoder(f)
	dec.UseNumber()
	var data map[string][][]any
	if err := dec.Decode(&data); err != nil {
		t.Fatal(err)
	}
	str := func(v any) string { s, _ := v.(string); return s }
	for _, c := range data["normalize"] {
		raw := c[0]
		if n, ok := raw.(json.Number); ok {
			raw = numberOf(n)
		}
		if dt, norm := Normalize(raw, str(c[1])); dt != str(c[2]) || norm != str(c[3]) {
			t.Errorf("Normalize(%v, %q) = %s %s, want %s %s", raw, c[1], dt, norm, c[2], c[3])
		}
	}
	for _, c := range data["find"] {
		got := fmt.Sprint(FindValues(str(c[0])))
		var want []Literal
		for _, x := range c[1].([]any) {
			l := x.([]any)
			want = append(want, Literal{int(numberOf(l[0].(json.Number)).(int64)),
				int(numberOf(l[1].(json.Number)).(int64)), str(l[2]), str(l[3])})
		}
		if got != fmt.Sprint(want) {
			t.Errorf("FindValues(%q) = %s, want %v", c[0], got, want)
		}
	}
	for _, c := range data["tolerant"] {
		if TolerantEqual(str(c[0]), str(c[1]), str(c[2])) != c[3].(bool) {
			t.Errorf("TolerantEqual%v", c)
		}
	}
	for _, c := range data["compatible"] {
		if Compatible(str(c[0]), str(c[1])) != c[2].(bool) {
			t.Errorf("Compatible%v", c)
		}
	}
}

// numberOf reads a JSON number as the first version would: an int without a point, else a float.
func numberOf(n json.Number) any {
	if strings.ContainsAny(n.String(), ".eE") {
		f, _ := n.Float64()
		return f
	}
	i, _ := n.Int64()
	return i
}

// TestReplacedAtOnce reads while facts are written: at every moment a single-valued property that has a value shows
// exactly one current value, never the gap between ending the old one and writing the new one.
func TestReplacedAtOnce(t *testing.T) {
	e := newEnv(t, nil)
	acme := e.entity("Acme", "c_acc")
	plans := []string{e.entity("Launch", "c_plan"), e.entity("Scale", "c_plan")}
	write := func(day int) error {
		_, err := e.k.WriteFact(e.ctx, FactIn{SubjectID: acme, PropertyID: "p_sub", ObjectID: plans[day%2],
			ValidFrom: fmt.Sprintf("2025-01-%02d", day), Confidence: 0.9}, WriteStats{})
		return err
	}
	if err := write(1); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		for day := 2; day <= 28; day++ {
			if err := write(day); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for {
		rows := must(e.k.rows(e.ctx, Assertions, expr.And(expr.Eq("subject_id", acme), expr.Eq("status", "committed"))))
		if len(rows) != 1 {
			t.Errorf("%d current plans, want 1", len(rows))
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			return
		default:
		}
	}
}
