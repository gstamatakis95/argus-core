// Tests of what people read and keep over several domains: folding, SPARQL, history, clones, samples, live documents,
// answer tests and automations.

package rest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	askv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ask/v1"
	clustersv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	recordsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/records/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/answertests"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/livedocs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/automation/alerts"
	"github.com/gstamatakis95/argus-knowledge-base/internal/automation/rules"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/demo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/clusters"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/records"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/taxonomies"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/guidance"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/tool"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/namespaces"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/people"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

// folded serves incidents 1 to n that affect Checkout, incident 1 also Search, and one incident with a name.
func folded(t *testing.T, n int) (client, map[string]string) {
	t.Helper()
	l, _ := seats(t)
	l.ops(map[string]any{"op": "add_class", "id": "cls_incident", "label": "incident"},
		map[string]any{"op": "add_property", "id": "prp_affects", "label": "affects", "domain": "cls_incident",
			"range": "cls_account", "kind": "object", "cardinality": "many"})
	ids := map[string]string{"Checkout": l.entity("Checkout"), "Search": l.entity("Search")}
	affects := func(name, what string) {
		l.do(200, "KnowledgeService/AddFact",
			map[string]any{"subject_id": ids[name], "property_id": "prp_affects", "object_id": ids[what]})
	}
	for i := range n {
		name := fmt.Sprintf("#incident-%d", 100+i)
		ids[name] = l.typed(name, "cls_incident")
		affects(name, "Checkout")
	}
	affects("#incident-100", "Search")
	ids["The big outage"] = l.typed("The big outage", "cls_incident")
	affects("The big outage", "Checkout")
	return l, ids
}

// typed adds an entity of a class.
func (l client) typed(name, class string) string {
	l.t.Helper()
	raw := l.do(200, "KnowledgeService/AddEntity", map[string]any{"name": name, "class_id": class})
	return idRe.FindString(string(raw))
}

// drawn are the names of the nodes of a graph.
func (l client) drawn(params map[string]any) map[string]map[string]any {
	l.t.Helper()
	out := map[string]map[string]any{}
	for _, n := range l.obj("KnowledgeService/GetGraph", params)["nodes"].([]any) {
		m := n.(map[string]any)
		out[m["name"].(string)] = m
	}
	return out
}

// TestManyNumberedThingsAreOneRow folds the list, opens a class, and finds one by its number.
func TestManyNumberedThingsAreOneRow(t *testing.T) {
	l, _ := folded(t, foldFrom)
	list := func(params map[string]any) map[string]any { return l.obj("KnowledgeService/ListEntities", params) }
	l.want(list(nil)["total"] == 16.0 && list(nil)["folded"] == nil, "without fold the list is whole: %v", list(nil))
	page := list(map[string]any{"fold": true})
	l.want(page["total"] == 4.0, "only names are left: %v", page["total"])
	l.want(fmt.Sprint(page["folded"]) == "[map[class:incident class_id:cls_incident n:12]]", "folded: %v",
		page["folded"])
	open := list(map[string]any{"fold": true, "class_id": "cls_incident"})
	l.want(open["total"] == 13.0, "an opened class is whole: %v", open["total"])
	common := open["common"].([]any)
	l.want(len(common) == 1 && common[0].(map[string]any)["name"] == "Checkout" &&
		common[0].(map[string]any)["n"] == 12.0, "what they share: %v", common)
	one := list(map[string]any{"fold": true, "q": "incident-100"})["items"].([]any)
	l.want(len(one) == 1 && one[0].(map[string]any)["about"] == "affects Checkout, affects Search", "found: %v", one)
}

// TestAFewNumberedThingsStay leaves a short series as it is.
func TestAFewNumberedThingsStay(t *testing.T) {
	l, _ := folded(t, foldFrom-1)
	page := l.obj("KnowledgeService/ListEntities", map[string]any{"fold": true})
	l.want(page["total"] == 15.0 && page["folded"] == nil, "a short series stays: %v", page)
}

// TestManyNumberedThingsAreOneNode folds the graph, opens a class, hides it, and walks from a focus.
func TestManyNumberedThingsAreOneNode(t *testing.T) {
	l, ids := folded(t, foldFrom)
	l.want(len(l.drawn(nil)) == 15, "without fold every thing is drawn")
	got := l.drawn(map[string]any{"fold": true})
	l.want(len(got) == 4 && got["incident (12)"]["folded"] == 12.0 && got["The big outage"]["folded"] == 0.0,
		"one node stands for the numbered: %v", got)
	got = l.drawn(map[string]any{"fold": true, "unfold": []string{"cls_incident"}})
	l.want(len(got) == 15, "an opened class is drawn whole: %d", len(got))
	got = l.drawn(map[string]any{"fold": true, "hide": []string{"fold:cls_incident"}})
	l.want(len(got) == 2, "the node can be hidden: %v", got)
	got = l.drawn(map[string]any{"fold": true, "focus": []string{ids["Checkout"]}})
	l.want(len(got) == 3 && got["incident (12)"] != nil, "around a hub they are one: %v", got)
	got = l.drawn(map[string]any{"fold": true, "focus": []string{ids["Search"]}})
	l.want(len(got) == 2 && got["#incident-100"] != nil, "a single neighbour is itself: %v", got)
	got = l.drawn(map[string]any{"fold": true, "focus": []string{ids["#incident-100"]}})
	l.want(len(got) == 3 && got["#incident-100"]["focus"] == true, "the focus is never folded: %v", got)
}

// Tests of SPARQL over the knowledge base and the agent tools that read across domains.

// prologue declares the prefixes the questions use.
const prologue = `PREFIX rdf: <http://www.w3.org/1999/02/22-rdf-syntax-ns#>
PREFIX rdfs: <http://www.w3.org/2000/01/rdf-schema#> PREFIX xsd: <http://www.w3.org/2001/XMLSchema#>
PREFIX ont: <https://argus.example/ont/> PREFIX bt: <https://argus.example/bitemporal#> `

// named completes a question: the prefixes, and ont:<label> with spaces as _ becomes the element with that label, since
// the agents make the ids.
func (l client) named(text string) string {
	l.t.Helper()
	o := l.obj("OntologyService/GetDocument", nil)
	for _, k := range []string{"classes", "properties"} {
		for _, e := range o[k].([]any) {
			m := e.(map[string]any)
			label := strings.ReplaceAll(m["label"].(string), " ", "_")
			text = strings.ReplaceAll(text, "ont:"+label+" ", "ont:"+m["id"].(string)+" ")
		}
	}
	return prologue + text
}

// sparql asks a question and returns the rows as text.
func (l client) sparql(known, text string, history bool) []string {
	l.t.Helper()
	code, res := l.at(known, "HistoryService/RunSparql", map[string]any{"query": l.named(text), "history": history})
	l.want(code == 200, "status %d: %v", code, res)
	var out []string
	for _, r := range res["rows"].([]any) {
		var cells []string
		for _, v := range r.([]any) {
			cells = append(cells, basic.String(v))
		}
		out = append(out, strings.Join(cells, " | "))
	}
	slices.Sort(out)
	return out
}

// TestSparql covers questions now, at a past point and over the whole history, and what is refused.
func TestSparql(t *testing.T) {
	l := loaded(t)
	const plans = "SELECT ?a ?p WHERE { ?s ont:subscribes_to ?o . ?s rdfs:label ?a . ?o rdfs:label ?p }"
	want := []string{"Acme Corp | Summit", "Borealis Ltd | Launch", "Cobalt Inc | Summit", "Dune GmbH | Apex"}
	got := l.sparql("", plans, false)
	l.want(slices.Equal(got, want), "plans %q", got)
	past := l.sparql("2020-01-01", plans, false)
	l.want(len(past) == 0, "nothing was known in 2020: %q", past)
	const versions = "SELECT ?f WHERE { ?v a bt:FactVersion ; bt:versionOf ?f ; rdf:predicate ont:subscribes_to ; " +
		"bt:txFrom ?t FILTER NOT EXISTS { ?v bt:txTo ?x } FILTER(?t > '2020-01-01T00:00:00Z'^^xsd:dateTime) }"
	l.want(len(l.sparql("", versions, true)) == 4, "open versions of the four facts")
	l.want(len(l.sparql("", versions, false)) == 0, "versions only with history")
	yes := l.obj("HistoryService/RunSparql", map[string]any{"query": l.named("ASK { ?s a ont:account }")})
	l.want(yes["ask"] == true, "ask %v", yes)
	for _, bad := range []string{"DELETE WHERE { ?s ?p ?o }", "CONSTRUCT { ?s ?p ?o } WHERE { ?s ?p ?o }",
		"SELECT nope"} {
		l.do(400, "HistoryService/RunSparql", map[string]any{"query": bad})
	}
	l.do(400, "HistoryService/RunSparql", nil)
}

// tool runs an agent tool and reads its JSON.
func (l client) tool(name, args string) map[string]any {
	l.t.Helper()
	out, err := l.d.Tool(l.t.Context(), name, []byte(args))
	if err != nil {
		l.t.Fatalf("%s: %v", name, err)
	}
	return basic.Object(map[string]any{"out": out})
}

// TestGraphTools calls the agent tools that read across domains.
func TestGraphTools(t *testing.T) {
	l := loaded(t)
	o := l.tool("get_ontology", `{}`)["out"].(map[string]any)
	i := slices.IndexFunc(o["classes"].([]any), func(c any) bool { return c.(map[string]any)["label"] == "account" })
	l.want(i >= 0 && o["classes"].([]any)[i].(map[string]any)["definition"] != "", "ontology %v", o)
	j := slices.IndexFunc(o["properties"].([]any), func(p any) bool {
		return p.(map[string]any)["label"] == "subscribes to"
	})
	p := o["properties"].([]any)[max(j, 0)].(map[string]any)
	l.want(p["domain"] == "account" && p["range"] == "plan", "labels for ids %v", p)
	l.want(o["version"] != nil, "version")
	id := l.items("KnowledgeService/ListEntities", map[string]any{"q": "Acme"})[0]["id"].(string)
	e := l.tool("get_entity", `{"entity_id": "`+id+`"}`)["out"].(map[string]any)
	facts := e["facts"].([]any)
	l.want(e["name"] == "Acme Corp" && e["class"] == "account" && len(facts) >= 2, "entity %v", e)
	f := facts[0].(map[string]any)
	l.want(f["subject"] == "Acme Corp" && f["object"] != nil && len(f["evidence"].([]any)) > 0, "fact %v", f)
	none := l.tool("get_entity", `{"entity_id": "ent_nope"}`)["out"].(map[string]any)
	l.want(strings.HasPrefix(none["error"].(string), `Unknown entity "ent_nope"`), "none %v", none)
	l.want(len(l.tool("review_queue", `{"limit": 2}`)["out"].([]any)) <= 2, "queue")
	m := l.tool("service_metrics", ``)["out"].(map[string]any)
	l.want(m["counts"].(map[string]any)["entities"].(float64) >= 8, "metrics %v", m)
	rows := l.tool("sparql", `{"query": "SELECT ?s WHERE { ?s ?p ?o } LIMIT 3"}`)["out"].(map[string]any)["rows"]
	l.want(len(rows.([]any)) == 3, "sparql %v", rows)
	for _, args := range []string{`{"query": "DROP ALL"}`, `{"query": "ASK {}", "tx_at": "soon"}`, `[]`} {
		l.want(l.tool("sparql", args)["out"].(map[string]any)["error"] != nil, "%s has no error", args)
	}
	if _, err := l.d.Tool(t.Context(), "propose_edit", nil); !errors.Is(err, tool.ErrNoTool) {
		t.Errorf("a tool that does not exist: %v", err)
	}
}

// Tests of the plane of one property, which the changelog of a fact is read from.

// rectsOf lists the versions of the values of the seats of an entity.
func (l client) rectsOf(id string) (map[string]any, []map[string]any) {
	l.t.Helper()
	out := l.obj("HistoryService/GetPlane", map[string]any{"entity_id": id, "property_id": "prp_seats"})
	var rects []map[string]any
	for _, r := range out["rects"].([]any) {
		rects = append(rects, r.(map[string]any))
	}
	return out, rects
}

// TestPlaneHasEveryValue changes and corrects a value. The plane holds each belief, who had it and nothing of another
// entity.
func TestPlaneHasEveryValue(t *testing.T) {
	l, id := seats(t)
	l.state(200, id, "10", "2024-01-01", "")
	l.state(200, id, "20", "2025-01-01", "")
	l.state(200, l.entity("Borealis Ltd"), "99", "2025-01-01", "")
	_, rects := l.rectsOf(id)
	last := rects[len(rects)-1]
	for _, r := range rects {
		if r["value"] == "20" {
			last = r
		}
	}
	l.do(200, "KnowledgeService/EditFact",
		map[string]any{"id": last["id"].(string), "edit": map[string]any{"value": "25"}, "reviewer": "Ann"})
	out, rects := l.rectsOf(id)
	got := map[string]string{}
	for _, r := range rects {
		l.want(r["here"] == true && r["value"] != "99", "a version of something else: %v", r)
		if r["tx_to"] == nil {
			got[r["value"].(string)] = r["state"].(string)
		}
		if r["value"] == "25" {
			l.want(r["author"] == "Ann" && r["author_kind"] == "human", "corrected by %v", r)
		}
	}
	l.want(got["10"] == "superseded" && got["20"] == "rejected" && got["25"] == "committed", "states %v", got)
	l.want(out["cardinality"] == "one" && out["truncated"] == false && len(out["sources"].([]any)) == 0, "%v", out)
	empty, none := l.rectsOf("ent_nope")
	l.want(len(none) == 0 && len(empty["sources"].([]any)) == 0, "of nothing: %v", empty)
}

// TestPlaneFollowsAMerge merges an entity into another. Its fact brings the versions from before the merge along.
func TestPlaneFollowsAMerge(t *testing.T) {
	l, a := seats(t)
	b := l.entity("Beta")
	l.state(200, b, "10", "2024-01-01", "")
	l.do(200, "KnowledgeService/MergeEntities", map[string]any{"target": a, "sources": []string{b}})
	_, rects := l.rectsOf(a)
	before, after := 0, 0
	for _, r := range rects {
		if r["here"] == true {
			after++
		} else {
			before++
		}
	}
	l.want(before > 0 && after > 0, "%d versions before the merge, %d after: %v", before, after, rects)
}

// Tests of the history: walking it page by page shows every row of both logs once.

// history walks the history a page at a time and lists the rows it counts and shows.
func (l client) history(query map[string]any) (rows []string, pages int) {
	l.t.Helper()
	for ; pages < 500; pages++ {
		out := l.obj("WorkbenchService/ListHistory", query)
		for _, it := range out["items"].([]any) {
			g := it.(map[string]any)
			for _, e := range g["entries"].([]any) {
				rows = append(rows, fmt.Sprint(g["layer"], e.(map[string]any)["seq"]))
			}
		}
		if out["next_before"] == nil {
			return rows, pages + 1
		}
		query["before"] = out["next_before"].(string)
	}
	l.t.Fatal("the history does not end")
	return nil, 0
}

// TestHistoryShowsEveryRowOnce walks the history of both logs in pages of several sizes.
func TestHistoryShowsEveryRowOnce(t *testing.T) {
	l, id := seats(t)
	for i := range 5 {
		l.state(200, id, fmt.Sprint(i), fmt.Sprintf("2026-02-0%d", i+1), "")
		l.ops(map[string]any{"op": "add_class", "label": fmt.Sprintf("class %d", i)})
	}
	log := l.items("WorkbenchService/ListLog", nil)
	for _, limit := range []int{1, 2, 3, 200} {
		rows, pages := l.history(map[string]any{"limit": limit})
		seen := map[string]bool{}
		for _, r := range rows {
			l.want(!seen[r], "limit %d: %s twice", limit, r)
			seen[r] = true
		}
		l.want(len(rows) == len(log) && (pages > 3) == (limit != 200), "limit %d: %d rows of %d in %d pages", limit,
			len(rows), len(log), pages)
	}
	n, _ := l.history(map[string]any{"limit": 1, "layer": "tbox"})
	l.want(len(n) == 7, "tbox rows %v", n)
	for _, bad := range []string{"12", "nope", "YXxifGM"} {
		l.do(400, "WorkbenchService/ListHistory", map[string]any{"before": bad})
	}
}

// TestTiesInTheHistory gives rows of both logs one time, as a clock may.
func TestTiesInTheHistory(t *testing.T) {
	l, _ := seats(t)
	w, at := l.wb(), "2030-01-01T00:00:00.000000+00:00"
	for i := range 3 {
		row := store.Row{"op": map[string]any{"op": "note"}, "author_kind": "human", "author": fmt.Sprint(i),
			"version": "", "created_at": at}
		for tb, layer := range map[*store.Table]string{knowledge.Oplog: "abox", registry.OpLog: "tbox"} {
			r, st := store.Copy(row), w.k.Store()
			if layer == "tbox" {
				r["version"], st = "9.0.0", w.reg.St
			}
			if _, err := st.Insert(w.ctx, tb, r); err != nil {
				t.Fatal(err)
			}
		}
	}
	rows, err := w.logRows(histQuery{})
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range rows {
		p := placeOf(r)
		rest, err := w.logRows(histQuery{before: &p})
		l.want(err == nil && len(rest) == len(rows)-i-1, "after row %d there are %d of %d", i, len(rest), len(rows))
	}
}

// Tests that a search and a question at a viewed point in time do not know what came later.

// viewing asks a call as things were known at a time.
func (l client) viewing(path, body, tx string) string {
	l.t.Helper()
	req, err := http.NewRequestWithContext(l.t.Context(), "POST", l.srv.URL+path, strings.NewReader(body))
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-tx-at", tx)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		l.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != http.StatusOK {
		l.t.Fatalf("%s: %d %s %v", path, res.StatusCode, b, err)
	}
	return string(b)
}

// TestSearchAndAskAtAViewedTime adds an entity and looks for it, for its like and for an answer as of before.
func TestSearchAndAskAtAViewedTime(t *testing.T) {
	l, id := seats(t)
	l.state(200, id, "10", "2024-01-01", "")
	at := tick()
	l.entity("Acme Corp Later")
	now := tick()
	for path, body := range map[string]string{finding + "Search": `{"query":"Acme Corp"}`,
		finding + "Similar": `{"entity_id":"` + id + `"}`} {
		if got := l.viewing(path, body, at); strings.Contains(got, "Acme Corp Later") {
			t.Errorf("%s knows what came later: %s", path, got)
		}
		if got := l.viewing(path, body, now); !strings.Contains(got, "Acme Corp Later") {
			t.Errorf("%s misses what was there: %s", path, got)
		}
	}
	const q = `{"question":"How many seats does Acme Corp have?"}`
	l.want(strings.Contains(l.viewing(asking+"Ask", q, now), "**10**"), "asked with x-tx-at now")
	got := l.viewing(asking+"Ask", q, "2020-01-01")
	l.want(!strings.Contains(got, "**10**"), "asked with x-tx-at 2020: %s", got)
}

// Tests of cloning a namespace over every domain, through the calls and the job worker, on the demo's data.

// cloneLab is a gateway over a fresh database.
type cloneLab struct {
	t   *testing.T
	d   *core.Domains
	url string
}

// newLab opens every domain on a fresh database, with the demo's data in the default namespace.
func newLab(t *testing.T) *cloneLab {
	t.Helper()
	ctx := context.Background()
	d, err := core.Open(ctx, core.Options{URL: dbtest.Database(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	if err := demo.Seed(scope.With(ctx, scope.Default), d, demo.Options{Domain: "saas_support",
		Alerts: true}); err != nil {
		t.Fatal(err)
	}
	_, h := guarded(d)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &cloneLab{t: t, d: d, url: srv.URL}
}

// call makes a call in a namespace and returns the status and the decoded answer.
func (l *cloneLab) call(call, ns string, body map[string]any) (int, any) {
	l.t.Helper()
	raw, _ := json.Marshal(body)
	if body == nil {
		raw = []byte("{}")
	}
	req, err := http.NewRequest(http.MethodPost, l.url+procedure(call), bytes.NewReader(raw))
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-argus-namespace", ns)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		l.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	var v any
	if json.Unmarshal(b, &v) != nil {
		v = string(b)
	}
	return res.StatusCode, v
}

// work runs the jobs that are waiting.
func (l *cloneLab) work() {
	l.t.Helper()
	w := &jobs.Worker{Store: l.d.Jobs, Kinds: []string{namespaces.JobKind, namespaces.SampleKind,
		namespaces.DeleteKind}, Handler: l.d.Run, Concurrency: 4, Backoff: func(int) time.Duration { return 0 }}
	for {
		n, err := w.RunOnce(context.Background())
		if err != nil {
			l.t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
}

// entry finds a namespace in the list.
func (l *cloneLab) entry(name string) namespaces.Namespace {
	l.t.Helper()
	list, err := l.d.Namespaces.List(context.Background(), scope.DefaultTenant)
	if err != nil {
		l.t.Fatal(err)
	}
	for _, n := range list {
		if n.Name == name {
			return n
		}
	}
	return namespaces.Namespace{}
}

// clones asks for clones of the default namespace.
func (l *cloneLab) clones(targets ...map[string]any) (int, any) {
	return l.call(spaces+"Clone", "default", map[string]any{"targets": targets})
}

// same compares what two namespaces answer to a call.
func (l *cloneLab) same(call, a, b string) {
	l.t.Helper()
	ca, va := l.call(call, a, nil)
	cb, vb := l.call(call, b, nil)
	if ca != http.StatusOK || cb != http.StatusOK || !reflect.DeepEqual(va, vb) {
		l.t.Errorf("%s differs: %s says %d %.300v, %s says %d %.300v", call, a, ca, va, b, cb, vb)
	}
}

// tick returns a moment after every write so far.
func tick() string {
	time.Sleep(3 * time.Millisecond)
	at := bitemporal.Today()
	time.Sleep(3 * time.Millisecond)
	return at
}

// facts is how many facts a namespace has.
func (l *cloneLab) facts(ns string) float64 {
	l.t.Helper()
	_, v := l.call("KnowledgeService/ListFacts", ns, map[string]any{"limit": 1})
	n, _ := v.(map[string]any)["total"].(float64)
	return n
}

// TestCloning runs every case on one demo database, since seeding it takes most of the time.
func TestCloning(t *testing.T) {
	l := newLab(t)
	for _, c := range []struct {
		name string
		run  func(t *testing.T, l *cloneLab)
	}{{"now and then", cloneNowAndThen}, {"refusals", cloneRefusals}, {"twice", cloneTwice},
		{"stale", cloneLeavesTheStaleBehind}, {"by layer", cloneByLayer}} {
		t.Run(c.name, func(t *testing.T) {
			l.t = t
			c.run(t, l)
		})
	}
}

// cloneNowAndThen clones the demo as it is and as it was before a source was removed.
func cloneNowAndThen(t *testing.T, l *cloneLab) {
	ctx := context.Background()
	before, had := tick(), l.facts("default")
	l.loseFacts(ctx)
	code, v := l.clones(map[string]any{"name": "now", "title": "As it is"},
		map[string]any{"name": "then", "as_of": before})
	if code != http.StatusOK || l.entry("now").State != namespaces.Cloning {
		t.Fatal(code, v, l.entry("now"))
	}
	l.work()
	for _, n := range []string{"now", "then"} {
		if e := l.entry(n); e.State != namespaces.Ready || e.ClonedFrom != "default" || e.AsOf == "" {
			t.Fatalf("%s is %+v", n, e)
		}
	}
	for _, path := range []string{"OntologyService/GetGraph", "KnowledgeService/ListFacts",
		"KnowledgeService/ListEntities", "WorkbenchService/GetOverview", "TeamService/ListMembers",
		"OntologyService/GetDocument"} {
		l.same(path, "default", "now")
	}
	if n := l.facts("then"); n != had {
		t.Errorf("the clone of before has %v facts, the source had %v", n, had)
	}
	_, now := l.call(finding+"Search", "now", map[string]any{"query": "customer"})
	if hits, _ := json.Marshal(now); len(hits) < 100 {
		t.Errorf("the clone cannot be searched: %s", hits)
	}
	l.apart(ctx)
}

// loseFacts removes sources until facts go with one.
func (l *cloneLab) loseFacts(ctx context.Context) {
	l.t.Helper()
	docs, err := l.d.Docs.List(ctx, documents.Query{})
	if err != nil {
		l.t.Fatal(err)
	}
	had := l.facts("default")
	for _, d := range docs {
		if code, v := l.call("SourcesService/DeleteSource", "default",
			map[string]any{"id": d.ID}); code != http.StatusOK {
			l.t.Fatal(code, v)
		}
		if l.facts("default") < had {
			return
		}
	}
	l.t.Fatal("removing sources changed nothing, so the test proves nothing")
}

// apart checks that a clone answers for the past as its source does and does not feel the source's changes.
func (l *cloneLab) apart(ctx context.Context) {
	l.t.Helper()
	l.call(spaces+"Create", "then", map[string]any{"name": "later"})
	if e := l.entry("later"); e.State != namespaces.Ready {
		l.t.Errorf("a namespace created from a clone is not in the tenant's list: %+v", e)
	}
	st, err := l.d.Knowledge.Store().For(ctx, scope.Scope{Tenant: "default", Namespace: "now"})
	if err != nil {
		l.t.Fatal(err)
	}
	waiting, err := l.d.Extraction.Follow(scope.With(ctx, st.Scope()))
	if err != nil || len(waiting) != 0 {
		l.t.Errorf("the clone reads its documents again: %v %v", waiting, err)
	}
	n := l.facts("default")
	if _, err := st.Delete(ctx, st.Table("assertions"), nil); err != nil {
		l.t.Fatal(err)
	}
	if l.facts("default") != n || l.facts("now") != 0 {
		l.t.Error("deleting in the clone reached the source")
	}
}

// cloneRefusals asks for clones that cannot be made.
func cloneRefusals(t *testing.T, l *cloneLab) {
	l.clones(map[string]any{"name": "taken"})
	l.work()
	l.call(spaces+"Create", "default", map[string]any{"name": "empty"})
	many := make([]map[string]any, namespaces.MaxTargets+1)
	for i := range many {
		many[i] = map[string]any{"name": "n" + string(rune('a'+i))}
	}
	for name, c := range map[string]struct {
		code    int
		says    string
		targets []map[string]any
	}{
		"nothing":  {400, "1 to 20", nil},
		"too many": {400, "1 to 20", many},
		"no name":  {400, "needs a name", []map[string]any{{}}},
		"bad name": {400, "1-63", []map[string]any{{"name": "no/slash"}}},
		"itself":   {400, "new name", []map[string]any{{"name": "default"}}},
		"twice":    {400, "twice", []map[string]any{{"name": "x"}, {"name": "X "}}},
		"no time":  {400, "ISO-8601", []map[string]any{{"name": "x", "as_of": "last week"}}},
		"future":   {400, "future", []map[string]any{{"name": "x", "as_of": "2999-01-01"}}},
		"before":   {400, "first record", []map[string]any{{"name": "x", "as_of": "2001-01-01"}}},
		"taken":    {400, "already has content", []map[string]any{{"name": "x"}, {"name": "taken"}}},
		"empty":    {400, "already", []map[string]any{{"name": "empty"}}},
	} {
		code, v := l.clones(c.targets...)
		if raw, _ := json.Marshal(v); code != c.code || !strings.Contains(string(raw), c.says) {
			t.Errorf("%s: %d %.200s", name, code, raw)
		}
	}
	if e := l.entry("x"); e.Name != "" {
		t.Errorf("a refused request left %+v", e)
	}
	if code, v := l.call(spaces+"Clone", "nobody-used-this", map[string]any{"targets": []any{
		map[string]any{"name": "x"}}}); code != 400 {
		t.Errorf("cloning nothing: %d %v", code, v)
	}
}

// cloneTwice runs a finished job again, and a failed clone again under its name.
func cloneTwice(t *testing.T, l *cloneLab) {
	ctx := context.Background()
	l.clones(map[string]any{"name": "copy"})
	l.work()
	to := scope.Scope{Tenant: scope.DefaultTenant, Namespace: "copy"}
	j, err := l.d.Jobs.Get(ctx, to.Tenant, l.entry("copy").Job)
	if err != nil {
		t.Fatal(err)
	}
	st, err := l.d.Knowledge.Store().For(ctx, to)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Delete(ctx, st.Table("assertions"), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := l.d.Namespaces.Copy(ctx, j); err != nil || l.facts("copy") != 0 {
		t.Error("a job that ran twice replaced what was done in the clone", err)
	}
	layers := l.d.Namespaces.Layers
	l.d.Namespaces.Layers = append([]namespaces.Layer{{Name: "broken", Parts: []namespaces.Part{broken{}}}},
		layers...)
	l.clones(map[string]any{"name": "again"})
	l.work()
	if e := l.entry("again"); e.State != namespaces.Failed || !strings.Contains(e.Error, "disk on fire") {
		t.Fatalf("%+v", e)
	}
	l.d.Namespaces.Layers = layers
	if code, v := l.clones(map[string]any{"name": "again"}); code != http.StatusOK {
		t.Fatal(code, v)
	}
	l.work()
	if e := l.entry("again"); e.State != namespaces.Ready || l.facts("again") != l.facts("default") {
		t.Errorf("%+v", e)
	}
}

// broken is a part that cannot be cloned.
type broken struct{}

// Name is broken.
func (broken) Name() string { return "broken" }

// First is nothing.
func (broken) First(context.Context, scope.Scope) (string, error) { return "", nil }

// Erase does nothing.
func (broken) Erase(context.Context, scope.Scope) error { return nil }

// Clone fails for good.
func (broken) Clone(context.Context, scope.Scope, scope.Scope, string) (int, error) {
	return 0, jobs.Fatal(errors.New("disk on fire"))
}

// cloneLeavesTheStaleBehind clones a moment at which a file was being read. Who has a role on the namespace
// now has it on the clone, whenever the moment was.
func cloneLeavesTheStaleBehind(t *testing.T, l *cloneLab) {
	ctx := context.Background()
	in := l.d.Ingest.Store()
	if _, err := in.Insert(ctx, in.Table("runs"), store.Row{"id": "run_x", "kind": "upload", "status": "running",
		"started_at": store.Now()}); err != nil {
		t.Fatal(err)
	}
	at := tick()
	late := []people.Invented{{Name: "Robin Late", Role: "viewer"}}
	if err := l.d.Access.Invent(ctx, scope.DefaultTenant, scope.DefaultNamespace, late); err != nil {
		t.Fatal(err)
	}
	l.clones(map[string]any{"name": "stale", "as_of": at})
	l.work()
	to := scope.Scope{Tenant: scope.DefaultTenant, Namespace: "stale"}
	din, _ := in.For(ctx, to)
	if r, err := din.Get(ctx, din.Table("runs"), "run_x"); err != nil || store.Str(r, "status") != "failed" {
		t.Error("an upload goes on for ever in the clone", r, err)
	}
	team, err := l.d.Access.Team(ctx, to.Tenant, to.Namespace)
	if !slices.ContainsFunc(team, func(m people.Teammate) bool { return m.Name == "Robin Late" }) {
		t.Errorf("the team of the clone is %v, %v", team, err)
	}
}

// documents are the ids of the documents that a scope knew at a moment.
func (l *cloneLab) documents(s scope.Scope, at string) (map[string]bool, error) {
	ctx := store.WithView(scope.With(context.Background(), s), bitemporal.Point{TxAt: at})
	docs, err := l.d.Docs.List(ctx, documents.Query{})
	ids := map[string]bool{}
	for _, d := range docs {
		ids[d.ID] = true
	}
	return ids, err
}

// cloneByLayer clones the knowledge without the documents, and then the documents, and checks that the ids meet.
func cloneByLayer(t *testing.T, l *cloneLab) {
	ctx := context.Background()
	to := scope.Scope{Tenant: scope.DefaultTenant, Namespace: "layered"}
	lower, upper := l.d.Namespaces.Layers[0], l.d.Namespaces.Layers[1]
	at := tick()
	if _, err := upper.Clone(ctx, scope.Default, to, at); err != nil {
		t.Fatal(err)
	}
	known, err := l.documents(to, at)
	if err != nil || len(known) != 0 {
		t.Fatalf("cloning the knowledge brought %d documents, %v", len(known), err)
	}
	if got, want := l.facts("layered"), l.facts("default"); got != want {
		t.Errorf("%v facts, the source has %v", got, want)
	}
	if _, err := lower.Clone(ctx, scope.Default, to, at); err != nil {
		t.Fatal(err)
	}
	source, err := l.documents(scope.Default, at)
	if err != nil {
		t.Fatal(err)
	}
	if known, err = l.documents(to, at); err != nil || !maps.Equal(known, source) {
		t.Errorf("%d documents, the source has %d, %v", len(known), len(source), err)
	}
}

// Tests of what is worked out from documents in a clone: records, the documents of a taxonomy and labellings.

// clone copies the default namespace, as it is or as it was, and does the work that the copies wait for until they are
// as they should be.
func (l client) clone(done func() bool, to ...namespaces.Target) {
	l.t.Helper()
	ctx := context.Background()
	if _, err := l.d.Namespaces.Clone(ctx, scope.Default, to, "tester"); err != nil {
		l.t.Fatal(err)
	}
	w := &jobs.Worker{Store: l.d.Jobs, Kinds: []string{namespaces.JobKind, records.FollowKind, taxonomies.FollowKind},
		Handler: l.d.Run, Backoff: func(int) time.Duration { return 0 }}
	for until := time.Now().Add(20 * time.Second); time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
		if _, err := w.RunOnce(ctx); err != nil {
			l.t.Fatal(err)
		}
		if done() {
			return
		}
	}
	l.t.Error("the clones do not become what they should be")
}

// inside is the scope of a namespace and a context in it.
func inside(ns string) (context.Context, scope.Scope) {
	sc := scope.Scope{Tenant: scope.DefaultTenant, Namespace: ns}
	return scope.With(context.Background(), sc), sc
}

// recordsIn counts the records of a namespace that have an active entity of their own.
func (l client) recordsIn(ns string) int {
	l.t.Helper()
	ctx, sc := inside(ns)
	got, err := l.d.Records.Find(ctx, sc, &recordsv1.FindRecordsRequest{})
	if err != nil {
		l.t.Fatal(err)
	}
	k, err := l.d.KnowledgeIn(ctx)
	if err != nil {
		l.t.Fatal(err)
	}
	own := map[string]bool{}
	for _, r := range got.GetRecords() {
		if r.GetEntityId() == "" {
			continue
		}
		if e, err := k.Entity(ctx, r.GetEntityId()); err == nil && store.Str(e, "status") == "active" {
			own[r.GetEntityId()] = true
		}
	}
	return len(own)
}

// repeats are the facts of a namespace that are there twice.
func (l client) repeats(ns string) []store.Row {
	l.t.Helper()
	ctx, _ := inside(ns)
	k, err := l.d.KnowledgeIn(ctx)
	if err != nil {
		l.t.Fatal(err)
	}
	facts, err := k.Store().Rows(ctx, knowledge.Assertions, store.Query{Where: expr.Eq("status", "committed")})
	if err != nil || len(facts) == 0 {
		l.t.Fatalf("%d facts in %s, %v", len(facts), ns, err)
	}
	var out []store.Row
	seen := map[string]bool{}
	for _, f := range facts {
		key := fmt.Sprint(f["subject_id"], f["property_id"], f["object_id"], f["value"], f["value_text"])
		if seen[key] {
			out = append(out, f)
		}
		seen[key] = true
	}
	return out
}

// TestCloneHasTheRecordsOfItsDocuments clones a namespace as it is, and as it was before records came and one went.
// Each clone gets a record, and an entity of it, for each of its documents, and no fact twice.
func TestCloneHasTheRecordsOfItsDocuments(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.drop("a.jsonl", alert(0), alert(1), alert(2))
	before := tick()
	l.drop("b.jsonl", alert(3), alert(4), alert(5))
	ctx, _ := inside("default")
	docs, err := d.Docs.List(ctx, documents.Query{Current: true})
	if err != nil {
		t.Fatal(err)
	}
	l.do(200, "SourcesService/DeleteSource", map[string]any{"id": docs[0].ID})
	l.follow()
	l.clone(func() bool { return l.recordsIn("now") == 5 && l.recordsIn("then") == 3 },
		namespaces.Target{Name: "now"}, namespaces.Target{Name: "then", AsOf: before})
	for _, ns := range []string{"now", "then"} {
		if twice := l.repeats(ns); len(twice) > 0 {
			t.Errorf("%s says something twice: %v", ns, twice)
		}
	}
}

// TestCloneFilesItsOwnDocuments clones a taxonomy, and has a labelling that is under way stop in the copy.
func TestCloneFilesItsOwnDocuments(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	made := l.drafted()
	before := tick()
	l.letters("parcel", 100, 8)
	l.taxonomy(made.Id)
	for _, table := range clusters.Tables {
		if table.Name != "labellings" {
			continue
		}
		if _, err := d.Clusters.Home.Insert(t.Context(), table, store.Row{"criterion": "The tone", "each": false,
			"many": 4, "max_calls": 50, "calls": 0, "texts": 0, "left_over": 0, "step": 0, "state": "running",
			"drafted": false, "grown": false, "seq": 1}); err != nil {
			t.Fatal(err)
		}
	}
	counts := func(ns string) int32 {
		ctx, sc := inside(ns)
		got, err := d.Taxonomies.One(ctx, sc, made.Id)
		if err != nil {
			return 0
		}
		return got.Documents
	}
	l.clone(func() bool { return counts("now") == 53 && counts("then") == 45 },
		namespaces.Target{Name: "now"}, namespaces.Target{Name: "then", AsOf: before})
	ctx, sc := inside("now")
	ls, err := d.Clusters.ListLabels(ctx, sc)
	if err != nil || len(ls.Labellings) != 1 || ls.Labellings[0].State !=
		clustersv1.LabellingState_LABELLING_STATE_STOPPED {
		t.Errorf("the clone goes on with a labelling that nobody started there: %v, %v", ls, err)
	}
}

// Tests of the samples: loading one through the routes and the job worker, its tour, and deleting it again.

// sampleLab is an empty workspace whose settings ask for a model at every step, with a model that counts its calls.
func sampleLab(t *testing.T) (*cloneLab, *forbidden) {
	t.Helper()
	model := &forbidden{}
	c := askForModels(t, model, false)
	return &cloneLab{t: t, d: c.d, url: c.srv.URL}, model
}

// load asks for the sample from the default namespace and returns the namespace it goes to.
func (l *cloneLab) load() string {
	l.t.Helper()
	code, v := l.call("NamespacesService/LoadSample", "default", map[string]any{"id": "artemis"})
	if code != http.StatusOK {
		l.t.Fatal(code, v)
	}
	return v.(map[string]any)["samples"].([]any)[0].(map[string]any)["namespace"].(string)
}

// TestASampleIsLoadedAndDeleted goes through the life of a sample.
func TestASampleIsLoadedAndDeleted(t *testing.T) {
	l, model := sampleLab(t)
	ns := l.load()
	if e := l.entry(ns); e.State != namespaces.Loading || e.Sample != "artemis" {
		t.Fatalf("it starts as %+v", e)
	}
	if code, _ := l.call("NamespacesService/RemoveSample", ns, nil); code != http.StatusBadRequest {
		t.Error("a sample can be deleted while it is loaded:", code)
	}
	if again := l.load(); again != ns {
		t.Error("asked twice, it is loaded twice")
	}
	l.work()
	if e := l.entry(ns); e.State != namespaces.Ready {
		t.Fatalf("%+v", e)
	}
	if l.facts(ns) < 60 || l.facts("default") != 0 {
		t.Errorf("%v facts in the sample, %v beside it", l.facts(ns), l.facts("default"))
	}
	t.Run("the tour", func(t *testing.T) { sampleTour(t, l, ns) })
	t.Run("the design", func(t *testing.T) { sampleDesign(t, l, ns) })
	t.Run("the news", func(t *testing.T) { sampleNews(t, l, ns) })
	_, w := l.call(asking+"Suggest", ns, map[string]any{})
	if why := fmt.Sprint(w.(map[string]any)["writer"]); !strings.Contains(why, "Models are turned off") {
		t.Error("the sample says about its models:", why)
	}
	if n := model.calls.Load(); n != 0 {
		t.Errorf("a model was called %d times", n)
	}
	t.Run("deleting", func(t *testing.T) { sampleGone(t, l, ns) })
}

// sampleDesign checks what the sample has to show about its ontology: a problem that the checkup finds, a property that
// is phased out, what uses one, what is usually known of a mission, and an office that nothing has confirmed for years.
func sampleDesign(t *testing.T, l *cloneLab, ns string) {
	read := func(call string, body map[string]any) map[string]any {
		code, v := l.call(call, ns, body)
		if code != http.StatusOK {
			t.Fatal(call, code, v)
		}
		return v.(map[string]any)
	}
	found := read("OntologyService/Checkup", nil)["items"].([]any)
	if !strings.Contains(fmt.Sprint(found), "narrower:worksFor") {
		t.Errorf("the checkup found %v", found)
	}
	uses := fmt.Sprint(read("OntologyService/GetUses", map[string]any{"id": "launchDate"})["uses"])
	for _, want := range []string{"second launch attempt", "Note each new launch date"} {
		if !strings.Contains(uses, want) {
			t.Errorf("%q does not use the launch date: %s", want, uses)
		}
	}
	uses = fmt.Sprint(read("OntologyService/GetUses", map[string]any{"id": "commander"})["uses"])
	for _, want := range []string{"statement", "test"} {
		if !strings.Contains(uses, "kind:"+want) {
			t.Errorf("no %s uses the commander: %s", want, uses)
		}
	}
	list := read("KnowledgeService/ListEntities", map[string]any{"q": "Artemis IV"})["items"].([]any)
	id := list[0].(map[string]any)["id"]
	if m := fmt.Sprint(read("KnowledgeService/GetEntity", map[string]any{"id": id})["missing"]); !strings.Contains(m,
		"label:rocket") {
		t.Errorf("Artemis IV misses %s", m)
	}
	work := read("TeamService/ListWork", map[string]any{"kind": "aged"})
	if old := fmt.Sprint(work["items"]); work["aged"] == 0.0 || !strings.Contains(old, "Jim Free") ||
		!strings.Contains(old, "nothing has confirmed it for") {
		t.Errorf("past their time: %v", work)
	}
}

// TestASampleOfAnOlderVersion checks that a namespace with an older edition gets no tour of things it never had, and
// that the new edition can be loaded beside it.
func TestASampleOfAnOlderVersion(t *testing.T) {
	l, _ := sampleLab(t)
	was, err := l.d.Namespaces.LoadSample(t.Context(), scope.DefaultTenant, "artemis", 0, "NASA", "Ana")
	if err != nil {
		t.Fatal(err)
	}
	l.work()
	_, v := l.call("NamespacesService/ListSamples", was.Name, nil)
	out := v.(map[string]any)
	if cur := out["current"].(map[string]any); cur["old"] != true || cur["tour"] != nil {
		t.Errorf("the old sample is %v with %v stops", cur["old"], cur["tour"])
	}
	if x := out["samples"].([]any)[0].(map[string]any); x["namespace"] != nil {
		t.Errorf("the new sample counts as loaded in %v", x["namespace"])
	}
	ns := l.load()
	if ns == was.Name {
		t.Fatal("the old namespace was filled again")
	}
	l.work()
	if l.facts(was.Name) == 0 || l.facts(ns) == 0 {
		t.Errorf("%v facts in the old sample, %v in the new one", l.facts(was.Name), l.facts(ns))
	}
}

// sampleTour takes the tour: its questions have the answers it promises.
func sampleTour(t *testing.T, l *cloneLab, ns string) {
	_, v := l.call("NamespacesService/ListSamples", ns, nil)
	cur, _ := v.(map[string]any)["current"].(map[string]any)
	if cur == nil {
		t.Fatal("no tour in", v)
	}
	want := []string{"**Randy Bresnik**", "**lunar South Pole**", "**no earlier than 2025**", "**April 1, 2026**",
		"**Bob Hines** works for", "**Artemis IV**'s launch date is **2028**",
		"Nothing on record is called “Apollo 11”"}
	for _, x := range cur["tour"].([]any) {
		st := x.(map[string]any)
		if q, ok := st["ask"].(string); ok {
			_, a := l.call(asking+"Ask", ns, map[string]any{"question": q})
			got := fmt.Sprint(a.(map[string]any)["answer"])
			if len(want) == 0 || !strings.Contains(got, want[0]) {
				t.Fatalf("%s: %s, still expected: %v", q, got, want)
			}
			want = want[1:]
		}
	}
	if len(want) > 0 {
		t.Error("no question for", want)
	}
	for q, want := range map[string]string{
		"When will Apollo 11 launch?":              "none Nothing on record is called “Apollo 11”",
		"when will apollo 11 launch?":              "none Nothing on record is called “apollo 11”",
		"who commands artemis ii":                  "answered **Artemis II** commander",
		"Which missions launch in 2028?":           "answered **Artemis IV**'s launch date is **2028** [1].",
		"How many missions launch after 2026?":     "answered **3** missions match after 2026:\n- **Artemis III**",
		"Which missions launched before 2024?":     "answered **Artemis I**'s launch date is **Nov. 16, 2022**",
		"List missions that launch by 2027":        "answered **3** facts on record match up to 2027",
		"Which missions launch in 2035?":           "none No fact on record answers this in 2035.",
		"Which missions launch late 2027?":         "none No fact on record answers this in late 2027.",
		"Did Artemis I launch in 2022?":            "answered Yes. **Artemis I**'s launch date is **Nov.",
		"Does Artemis III launch in 2028?":         "answered Nothing on record says that “launch date” of",
		"Who was administrator in 2022?":           "answered In 2022, **NASA** administrator **Bill Nelson**",
		"Who flies on Artemis II?":                 "partial **Artemis II** rocket **SLS**",
		"Which missions launch today?":             "partial **7** facts",
		"Why was Artemis II delayed?":              "partial This is what is on record about **Artemis II**",
		"Who works for NASA today?":                "answered **8** facts",
		"Who does Reid Wiseman work for?":          "answered **Reid Wiseman** works for **NASA**",
		"Who was the commander in 2023?":           "answered In 2023, **Artemis II** commander **Reid Wiseman**",
		"Which astronauts flew on Expedition 59?":  "none Nothing on record is called “Expedition 59”",
		"When will Artemis 2 launch?":              "answered **2** facts on record match:\n- **Artemis II**",
		"What does Christina Hammock Koch do?":     "answered This is what is on record about **Christina Hammock",
		"Which facilities are at Johnson?":         "answered **Vibration Acoustic Test Facility",
		"Where is the Kennedy Space Center found?": "answered ",

		"How many missions are there?":                           "answered There are **5** missions on record:",
		"How many astronauts are there?":                         "answered There are **11** astronauts on record",
		"How many astronauts fly on Artemis II, at what price?":  "partial Nothing was counted",
		"Which missions launch before 2027 but after Artemis I?": "partial **2** facts on record match before",
	} {
		_, v := l.call(asking+"Ask", ns, map[string]any{"question": q})
		a := v.(map[string]any)
		if got := fmt.Sprint(a["status"], " ", a["answer"]); !strings.HasPrefix(got, want) {
			t.Errorf("%s: %s, want %s", q, got, want)
		}
	}
	if _, v := l.call("NamespacesService/ListSamples", "default", nil); v.(map[string]any)["current"] != nil {
		t.Error("the default namespace has a tour")
	}
	sampleFilters(t, l, ns)
}

// sampleFilters looks for launch dates by filter. The words "launch date" also name launch pads, which must not keep
// the dates of a mission away. A filter value that does not exist is refused with those that do.
func sampleFilters(t *testing.T, l *cloneLab, ns string) {
	t.Helper()
	ctx := scope.With(context.Background(), scope.Scope{Tenant: scope.DefaultTenant, Namespace: ns})
	k, err := l.d.KnowledgeIn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ents, err := k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.Eq("name", "Artemis II")})
	if err != nil || len(ents) != 1 {
		t.Fatal(ents, err)
	}
	for field, value := range map[string]string{"property_id": "launchDate", "entity_id": store.Str(ents[0], "id"),
		"class_id": "Mission"} {
		_, v := l.call("SearchService/Search", ns, map[string]any{"query": "launch date", "kinds": []string{"facts"},
			"limit": 50, field: value})
		if got := fmt.Sprint(v); !strings.Contains(got, "April 1, 2026") {
			t.Errorf("launch date with %s=%s does not find the one of Artemis II: %.300s", field, value, got)
		}
	}
	for call, body := range map[string]map[string]any{
		"KnowledgeService/ListFacts":    {"review": "nonsense"},
		"KnowledgeService/ListEntities": {"review": "nonsense"},
		"KnowledgeService/GetGraph":     {"review": []string{"nonsense"}},
		"SearchService/Search":          {"query": "commander", "review": []string{"nonsense"}},
	} {
		code, v := l.call(call, ns, body)
		if code != http.StatusBadRequest || !strings.Contains(fmt.Sprint(v), "UNREVIEWED, REVIEWED, ACCEPTED") {
			t.Errorf("%s with a review that does not exist gave %d %.200v", call, code, v)
		}
	}
	if code, v := l.call("KnowledgeService/ListFacts", ns, map[string]any{"state": "old"}); code != 400 {
		t.Errorf("a state that does not exist gave %d %.200v", code, v)
	}
}

// sampleNews checks that whoever loaded the sample finds alerts and one disagreement to settle.
func sampleNews(t *testing.T, l *cloneLab, ns string) {
	ctx, sc := context.Background(), scope.Scope{Tenant: scope.DefaultTenant, Namespace: ns}
	a, err := l.d.Alerts.For(ctx, sc)
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.List(ctx, "reviewer", alerts.ListQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(got.Items, func(x store.Row) bool {
		return strings.Contains(store.Str(x, "title"), "destination low Earth orbit (was lunar South Pole)")
	}) {
		t.Errorf("no alert about the new destination in %d", len(got.Items))
	}
	rv, err := l.d.Review.For(ctx, sc)
	if err != nil {
		t.Fatal(err)
	}
	if items, err := rv.Items(ctx, "conflict"); err != nil || len(items) != 1 {
		t.Errorf("%d disagreements, %v", len(items), err)
	}
}

// sampleGone deletes the sample: nothing of it is left in any domain, in the search or in the list, and nothing else
// can be deleted that way.
func sampleGone(t *testing.T, l *cloneLab, ns string) {
	sc := scope.Scope{Tenant: scope.DefaultTenant, Namespace: ns}
	l.call(spaces+"Create", "default", map[string]any{"name": "mine"})
	for _, other := range []string{"default", "mine"} {
		if code, _ := l.call("NamespacesService/RemoveSample", other, nil); code != http.StatusBadRequest {
			t.Errorf("%s can be deleted: %d", other, code)
		}
	}
	if code, v := l.call("NamespacesService/RemoveSample", ns, nil); code != http.StatusOK {
		t.Fatal(code, v)
	}
	if e := l.entry(ns); e.Name != "" {
		t.Errorf("%+v is still listed", e)
	}
	nothingStored(t, l, sc)
	noWorksLeft(t, l, sc)
	now := kset.Current()
	kset.Install(&kset.Resolver{Deployment: wantModels(true), Namespace: now.Namespace, TTL: now.TTL})
	defer kset.Install(now)
	if code, v := l.call(finding+"Search", ns, map[string]any{"query": "Bresnik"}); code != http.StatusOK ||
		strings.Contains(fmt.Sprint(v), "Randy Bresnik") {
		t.Errorf("the search still finds it: %d %v", code, v)
	}
	if next := l.load(); next == ns {
		t.Error("the next one has the name of the deleted one")
	}
}

// nothingStored checks that no domain holds anything in a scope, and that the search does not follow it.
func nothingStored(t *testing.T, l *cloneLab, sc scope.Scope) {
	t.Helper()
	ctx := context.Background()
	for _, st := range []*store.Store{l.d.Ingest.Store(), l.d.RegStore, l.d.Knowledge.Store(), l.d.Extraction.St,
		l.d.Review.Store(), l.d.Alerts.Store(), l.d.LiveDocs.Home,
		l.d.Clusters.Home, l.d.Records.Home, l.d.Taxonomies.Home} {
		here, err := st.For(ctx, sc)
		if err != nil {
			t.Fatal(err)
		}
		if at, err := here.FirstKnown(ctx); at != "" || err != nil {
			t.Errorf("something from %s is left, %v", at, err)
		}
	}
	if at, err := l.d.Settings.Store.First(ctx, sc); !at.IsZero() || err != nil {
		t.Errorf("settings from %s are left, %v", at, err)
	}
	scopes, err := l.d.Search.Scopes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range scopes {
		if s == sc {
			t.Error("the search still follows it")
		}
	}
}

// noWorksLeft checks that what people and rules did is gone too.
func noWorksLeft(t *testing.T, l *cloneLab, sc scope.Scope) {
	t.Helper()
	ctx := context.Background()
	if at, err := l.d.Reasoner.Store.First(ctx, sc); !at.IsZero() || err != nil {
		t.Errorf("statements from %s are left, %v", at, err)
	}
	if sets, err := l.d.Tests.Datasets(ctx, sc); len(sets) != 0 || err != nil {
		t.Errorf("%d datasets are left, %v", len(sets), err)
	}
	if team, err := l.d.Access.Team(ctx, sc.Tenant, sc.Namespace); err != nil ||
		slices.ContainsFunc(team, func(m people.Teammate) bool { return m.Sample }) {
		t.Errorf("made-up people are left in %+v, %v", team, err)
	}
	if _, v := l.call(ruling+"ListRules", sc.Namespace, map[string]any{}); strings.Contains(fmt.Sprint(v),
		"note-new-dates") {
		t.Error("an automation is left")
	}
}

// TestASampleThatFailsIsLoadedAgain breaks the loading half way.
func TestASampleThatFailsIsLoadedAgain(t *testing.T) {
	l, _ := sampleLab(t)
	fill := l.d.Namespaces.Fill
	l.d.Namespaces.Fill = func(ctx context.Context, s scope.Scope, id, by string) error {
		if err := fill(ctx, s, id, by); err != nil {
			return err
		}
		return jobs.Fatal(errors.New("disk on fire"))
	}
	ns := l.load()
	l.work()
	if e := l.entry(ns); e.State != namespaces.Failed || !strings.Contains(e.Error, "disk on fire") {
		t.Fatalf("%+v", e)
	}
	l.d.Namespaces.Fill = fill
	if again := l.load(); again != ns {
		t.Errorf("%s is left behind for %s", ns, again)
	}
	l.work()
	if e := l.entry(ns); e.State != namespaces.Ready {
		t.Fatalf("%+v", e)
	}
	job, err := l.d.Jobs.Get(context.Background(), scope.DefaultTenant, l.entry(ns).Job)
	if err != nil {
		t.Fatal(err)
	}
	n := l.facts(ns)
	if _, err := l.d.Namespaces.Load(context.Background(), job); err != nil || l.facts(ns) != n {
		t.Error("a job that ran twice loaded the sample again", err)
	}
	if code, _ := l.call("NamespacesService/LoadSample", "default",
		map[string]any{"id": "no"}); code != http.StatusNotFound {
		t.Error("a sample that does not exist is loaded:", code)
	}
}

// TestASampleIsNotDeletedUnderItsClone deletes a sample while a clone of it waits, and again once the clone is ready.
func TestASampleIsNotDeletedUnderItsClone(t *testing.T) {
	l, _ := sampleLab(t)
	ns := l.load()
	l.work()
	had := l.facts(ns)
	keep := map[string]any{"targets": []any{map[string]any{"name": "keep"}}}
	if code, v := l.call(spaces+"Clone", ns, keep); code != http.StatusOK {
		t.Fatal(code, v)
	}
	if code, v := l.call("NamespacesService/RemoveSample", ns, nil); code != http.StatusBadRequest {
		t.Errorf("deleting it under its clone gave %d %v", code, v)
	}
	l.work()
	if e := l.entry("keep"); e.State != namespaces.Ready || l.facts("keep") != had {
		t.Errorf("the clone is %+v with %v facts, the sample had %v", e, l.facts("keep"), had)
	}
	if code, v := l.call("NamespacesService/RemoveSample", ns, nil); code != http.StatusOK {
		t.Errorf("deleting it after its clone gave %d %v", code, v)
	}
	if l.facts("keep") != had {
		t.Errorf("the clone lost facts with its sample: %v of %v", l.facts("keep"), had)
	}
}

// closed checks that calls and files in the namespace copy are refused with some words, but not the list of namespaces.
func (l *cloneLab) closed(says string) {
	l.t.Helper()
	for call, body := range map[string]map[string]any{"KnowledgeService/ListFacts": {},
		"OntologyService/EditOntology": {"ops": []map[string]any{{"op": "add_class", "label": "Late"}}},
		finding + "Search":             {"query": "Acme"}} {
		if code, v := l.call(call, "copy", body); code != http.StatusNotFound ||
			!strings.Contains(fmt.Sprint(v), says) {
			l.t.Errorf("%s in it gave %d %v", call, code, v)
		}
	}
	req, err := http.NewRequest(http.MethodPost, l.url+"/ui/uploads?name=late.md", strings.NewReader("Ada."))
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("x-argus-namespace", "copy")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		l.t.Fatal(err)
	}
	if _ = res.Body.Close(); res.StatusCode != http.StatusNotFound {
		l.t.Errorf("a file dropped in it gave %d", res.StatusCode)
	}
	if code, v := l.call(spaces+"List", "copy", nil); code != http.StatusOK {
		l.t.Errorf("the list of namespaces from it gave %d %v", code, v)
	}
}

// TestADeletedNamespaceIsClosed deletes a clone while somebody is in it. From then on every call in it is refused but
// those about the list of namespaces, and one that is made again by its name holds nothing of it, though this process
// answered questions about it before.
func TestADeletedNamespaceIsClosed(t *testing.T) {
	l := newLab(t)
	l.clones(map[string]any{"name": "copy"})
	l.work()
	had := l.facts("default")
	if l.facts("copy") != had || had == 0 {
		t.Fatalf("the clone has %v facts of %v", l.facts("copy"), had)
	}
	remove := func(confirm string) (int, any) {
		return l.call(spaces+"Delete", "copy", map[string]any{"name": "copy", "confirm": confirm})
	}
	if code, v := remove("Copy"); code != http.StatusBadRequest || l.entry("copy").State != namespaces.Ready {
		t.Errorf("with another name in confirm it gave %d %v", code, v)
	}
	if code, v := remove("copy"); code != http.StatusOK || !strings.Contains(fmt.Sprint(v), "deleting") {
		t.Fatal(code, v)
	}
	l.closed("the namespace copy is being deleted")
	l.work()
	l.closed("the namespace copy was deleted")
	nothingStored(t, l, scope.Scope{Tenant: scope.DefaultTenant, Namespace: "copy"})
	if e := l.entry("copy"); e.Name != "" || l.facts("default") != had {
		t.Errorf("it is listed as %+v, and its source has %v facts of %v", e, l.facts("default"), had)
	}
	if code, v := l.call(spaces+"Create", "copy", map[string]any{"name": "copy"}); code != http.StatusOK {
		t.Fatal(code, v)
	}
	_, found := l.call(finding+"Search", "copy", map[string]any{"query": "Acme"})
	if n := l.facts("copy"); n != 0 || strings.Contains(fmt.Sprint(found), "Acme Corp") {
		t.Errorf("made again it has %v facts, and the search finds %v", n, found)
	}
	l.same("OntologyService/GetDocument", "copy", "nowhere")
}

// TestANamespaceMadeByWritingIsListed: what somebody writes into a namespace that nobody added can be found again, also
// when its name was a slip. A look at one leaves nothing, and neither does work that comes after one was deleted.
func TestANamespaceMadeByWritingIsListed(t *testing.T) {
	l := newLab(t)
	if code, v := l.call("OntologyService/GetDocument", "nowhere", nil); code != http.StatusOK {
		t.Fatal(code, v)
	}
	code, v := l.call("OntologyService/EditOntology", "defolt", map[string]any{"ops": []map[string]any{
		{"op": "add_class", "label": "Renewal", "definition": "A contract that was extended."}}})
	if code != http.StatusOK {
		t.Fatal(code, v)
	}
	ghost := scope.Scope{Tenant: scope.DefaultTenant, Namespace: "ghost"}
	if err := l.d.Search.Touch(t.Context(), ghost); err != nil {
		t.Fatal(err)
	}
	if n := l.entry("defolt"); n.State != namespaces.Ready || n.Title != "defolt" || n.CreatedAt == "" {
		t.Errorf("the namespace is listed as %+v", n)
	}
	for _, name := range []string{"nowhere", "ghost"} {
		if n := l.entry(name); n.Name != "" {
			t.Errorf("%s holds nothing and is listed: %+v", name, n)
		}
	}
	other, err := l.d.Namespaces.List(t.Context(), "acme")
	if err != nil || len(other) != 1 {
		t.Errorf("another workspace sees %+v, %v", other, err)
	}
	if code, v := l.clones(map[string]any{"name": "defolt"}); code == http.StatusOK {
		t.Errorf("a clone replaced it: %v", v)
	}
	if _, err := l.d.Namespaces.Create(t.Context(), scope.DefaultTenant, "defolt", "Renewals", "Ana"); err != nil {
		t.Fatal(err)
	}
	if n := l.entry("defolt"); n.Title != "Renewals" {
		t.Errorf("after it was added by name: %+v", n)
	}
}

// TestANewWorkspaceHasASample starts a new installation and a used one: only the new one finds the sample, beside an
// empty default namespace, and one that was deleted does not come back.
func TestANewWorkspaceHasASample(t *testing.T) {
	l, _ := sampleLab(t)
	ctx := context.Background()
	welcome := func(want bool) {
		t.Helper()
		if did, err := l.d.Welcome(ctx, scope.DefaultTenant, "reviewer"); err != nil || did != want {
			t.Fatalf("welcomed %v, %v", did, err)
		}
	}
	welcome(true)
	welcome(false)
	l.work()
	list, err := l.d.Namespaces.List(ctx, scope.DefaultTenant)
	if err != nil || len(list) != 2 || list[1].Sample != "artemis" || list[1].State != namespaces.Ready {
		t.Fatalf("%+v, %v", list, err)
	}
	if n := l.facts("default"); n != 0 {
		t.Errorf("%v facts are in the namespace of the user", n)
	}
	if code, v := l.call("NamespacesService/RemoveSample", list[1].Name, nil); code != http.StatusOK {
		t.Fatal(code, v)
	}
	welcome(false)

	l, _ = sampleLab(t)
	l.call(spaces+"Create", "default", map[string]any{"name": "mine"})
	welcome(false)
}

// Tests of live documents over the real domains: the graph, Ask, the queue, the network and the deletion of a source.
// No model is at hand.

// live calls LiveDocsService and returns the answer.
func (l client) live(method, body string) map[string]any {
	l.t.Helper()
	code, out := l.calls(method, body)
	l.want(code == http.StatusOK, "%s: %d %v", method, code, out)
	return out
}

// calls is a call that may fail.
func (l client) calls(method, body string) (int, map[string]any) {
	l.t.Helper()
	w := l.rpc(l.d.LiveDocs.Calls(), method, body)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		l.t.Fatal(err)
	}
	return w.Code, out
}

// writes runs the writing jobs that wait.
func (l client) writes() {
	l.t.Helper()
	w := &jobs.Worker{Store: l.d.Jobs, Kinds: []string{livedocs.WriteKind}, Handler: l.d.Run}
	for {
		n, err := w.RunOnce(l.t.Context())
		if err != nil {
			l.t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
}

// checks waits until a change has filed a check, runs it and what it files.
func (l client) checks() {
	l.t.Helper()
	filed := false
	for range 200 {
		st, err := l.d.Jobs.Stats(l.t.Context())
		if err != nil {
			l.t.Fatal(err)
		}
		if filed = st[jobs.Ready].Depth > 0; filed {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	l.want(filed, "the change filed no check")
	if _, err := l.d.Run(l.t.Context(), jobs.Job{Kind: livedocs.CheckKind, Scope: scope.Default}); err != nil {
		l.t.Fatal(err)
	}
	l.writes()
}

// TestLiveDocuments writes a document from calls, changes a fact, reads it as it was, and deletes its sources.
func TestLiveDocuments(t *testing.T) {
	l := loaded(t)
	d := l.live("PutDocument", `{"definition":{"name":"Acme Corp","prompt":"What we know about Acme Corp",
		"sections":[{"title":"Plan","prompt":"Which plan Acme Corp subscribes to"}]}}`)
	id := d["id"].(string)
	get := func(at string) string {
		t.Helper()
		return fmt.Sprint(l.live("GetDocument", fmt.Sprintf(`{"id":%q,"known_at":%q}`, id, at))["text"])
	}
	l.writes()
	first := get("")
	l.want(strings.Contains(first, "Summit") && strings.Contains(first, "doc_id") &&
		strings.Contains(first, "writer:rules"), "first text %s", first)
	before := bitemporal.Micros(time.Now())
	acme := l.hits(map[string]any{"query": "Acme Corp", "kinds": []string{"entity"}})[0]["id"].(string)
	l.obj("KnowledgeService/EditEntity", map[string]any{"id": acme, "name": "Acme Corporation", "effective": "now"})
	l.checks()
	l.want(strings.Contains(get(""), "Acme Corporation"), "after the change %s", get(""))
	l.want(!strings.Contains(get(before), "Acme Corporation"), "as it was %s", get(before))
	vs := l.live("ListVersions", fmt.Sprintf(`{"id":%q}`, id))["versions"].([]any)
	l.want(len(vs) == 2 && strings.Contains(fmt.Sprint(vs[0]), "sources changed"), "versions %v", vs)
	preview := fmt.Sprint(l.live("PreviewDocument", fmt.Sprintf(`{"id":%q,"as_of":"1990-01-01"}`, id)))
	l.want(!strings.Contains(preview, "Summit"), "before any fact held %s", preview)
	a := l.obj(asking+"Ask", map[string]any{"question": "Which plan does Acme Corporation subscribe to?",
		"include": map[string]any{"documents": true}})
	l.want(strings.Contains(fmt.Sprint(a["citations"]), "kind:document"), "ask does not read it: %v", a)
	docs, err := l.d.Docs.List(t.Context(), documents.Query{})
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range docs {
		l.do(200, "SourcesService/DeleteSource", map[string]any{"id": x.ID, "purge": true})
	}
	for _, at := range []string{"", before} {
		l.want(!strings.Contains(get(at), "Summit"), "words of deleted sources at %q: %s", at, get(at))
	}
	code, out := l.calls("GetDocument", `{"id":"nope"}`)
	l.want(code == http.StatusNotFound, "an unknown document: %d %v", code, out)
}

// Tests of the answer tests over the real domains: Ask, the graph, the queue and the deletion of a document.

// tested runs questions against the loaded namespace and returns their results.
func (l client) tested(o *pb.AskOptions, qs ...*pb.Question) []*pb.Result {
	l.t.Helper()
	ctx, s := l.t.Context(), l.d.Tests
	d, err := s.PutDataset(ctx, "default", &pb.Dataset{Name: "Plans"})
	if err != nil {
		l.t.Fatal(err)
	}
	if _, err := s.PutQuestions(ctx, "default", d.Id, qs, nil); err != nil {
		l.t.Fatal(err)
	}
	run, err := s.StartRun(ctx, scope.Default, &pb.StartRunRequest{DatasetId: d.Id, UseModel: true, Grade: true,
		Ask: o})
	if err != nil {
		l.t.Fatal(err)
	}
	w := &jobs.Worker{Store: l.d.Jobs, Kinds: []string{answertests.JobKind}, Handler: l.d.Run}
	for range qs {
		if _, err := w.RunOnce(ctx); err != nil {
			l.t.Fatal(err)
		}
	}
	rs, _, err := s.Results(ctx, "default", run.Id)
	if err != nil {
		l.t.Fatal(err)
	}
	return rs
}

// TestAnswerTests asks for a fact, an unknown thing, and rows of the graph, with no model at hand.
func TestAnswerTests(t *testing.T) {
	l := loaded(t)
	plan := func(value string) *pb.Question {
		return &pb.Question{Text: "Which plan does Acme Corp subscribe to?", Checks: &pb.Checks{Facts: []*pb.Fact{
			{Subject: "Acme Corp", Property: "subscribes to", Value: value}}}}
	}
	query := func(rows ...string) *pb.Question {
		return &pb.Question{Text: "Who is on Summit?", Checks: &pb.Checks{Sparql: &pb.Sparql{Rows: rows, Query: l.named(
			"SELECT ?a WHERE { ?s ont:subscribes_to /rdfs:label 'Summit' ; rdfs:label ?a }")}}}
	}
	early := query()
	early.AsOf = "1990-01-01"
	broken := query("x")
	broken.Checks.Sparql.Query = "SELECT nope"
	worded := plan("Summit")
	worded.Checks.Answer = "The Summit plan"
	rs := l.tested(nil,
		plan("Summit"), plan("Launch"), query("Cobalt Inc", "Acme Corp"), query("Acme Corp"), broken, worded,
		&pb.Question{Text: "Who won the chess final in Reykjavik?", Checks: &pb.Checks{Unknown: true}})
	for i, want := range []pb.Verdict{1, 3, 1, 3, 4, 4, 1} {
		l.want(rs[i].Done && rs[i].Verdict == want, "question %d: %v", i, rs[i])
	}
	l.want(rs[0].Answer.Text != "" && len(rs[0].Answer.Citations) > 0 && rs[0].Answer.Citations[0].Quote != "",
		"the answer is kept %v", rs[0].Answer)
	for _, d := range l.items("SourcesService/ListSources", nil) {
		l.do(200, "SourcesService/DeleteSource", map[string]any{"id": d["id"].(string)})
	}
	got, _, err := l.d.Tests.Results(t.Context(), "default", rs[0].RunId)
	l.want(err == nil && got[0].Answer.Erased && got[0].Answer.Text == "" && got[0].Verdict == 1,
		"the words of deleted documents are gone %v %v", got, err)
}

// TestAnswerTestsAskOptions asks with passages only, and refuses options that leave nothing to answer from.
func TestAnswerTestsAskOptions(t *testing.T) {
	l, no := loaded(t), proto.Bool(false)
	rs := l.tested(&pb.AskOptions{Include: &askv1.Include{Facts: no}}, &pb.Question{
		Text: "Which plan does Acme Corp subscribe to?", Checks: &pb.Checks{Unknown: true}})
	l.want(len(rs[0].Answer.GetCitations()) > 0, "an answer from passages %v", rs[0])
	for _, c := range rs[0].Answer.GetCitations() {
		l.want(c.Kind == "passage", "a citation that is no passage %v", c)
	}
	said := map[string]bool{}
	for _, day := range []string{"2026-07-20", "2020-07-20"} {
		rs = l.tested(&pb.AskOptions{Today: day}, &pb.Question{Text: "What did Acme Corp subscribe to 2 months ago?",
			Checks: &pb.Checks{Unknown: true}})
		said[rs[0].Answer.Text] = true
	}
	l.want(len(said) == 2, "the day does not matter: %v", said)
	for _, o := range []*pb.AskOptions{{Include: &askv1.Include{Facts: no, Passages: no}},
		{Limits: &askv1.Limits{BudgetUsd: 1}}, {Today: "yesterday"}} {
		_, err := l.d.Tests.StartRun(t.Context(), scope.Default, &pb.StartRunRequest{DatasetId: "any", Ask: o})
		l.want(errors.Is(err, fault.ErrInvalid), "refused %v: %v", o, err)
	}
	_, err := l.d.Tests.StartRun(t.Context(), scope.Default, &pb.StartRunRequest{DatasetId: "any", Namespace: "nope"})
	l.want(errors.Is(err, fault.ErrNotFound), "a namespace that nobody made: %v", err)
}

// Tests of rules over the whole service: a rule from its text
// through a person's correction to the run.

// plan is the form of a rule on another plan of an account.
func plan(property string) map[string]any {
	note := map[string]any{"name": "note", "tool": "log",
		"with": map[string]any{"text": "{subject.name}: {before.value} to {after.value}"}}
	return map[string]any{"name": "plan-changed", "kinds": []string{"argus.fact.corrected"},
		"property": property, "steps": []any{note}}
}

// TestAutomationRoutes writes a rule, tries it, publishes it, corrects a fact and reads the run.
func TestAutomationRoutes(t *testing.T) {
	l := loaded(t)
	catalog := l.obj(ruling+"GetCatalog", map[string]any{})
	property := ""
	for _, p := range catalog["properties"].([]any) {
		if m := p.(map[string]any); strings.HasPrefix(m["id"].(string), "subscribes") {
			property = m["id"].(string)
		}
	}
	l.want(property != "" && len(catalog["actions"].([]any)) == 7, "catalog %v", catalog)
	good, wrong := plan(property), plan("nowhere")
	bad := l.obj(ruling+"CheckRule", map[string]any{"form": wrong})
	l.want(len(bad["problems"].([]any)) == 1, "check %v", bad)
	l.do(400, ruling+"SaveRule", map[string]any{})
	l.do(200, ruling+"SaveRule", map[string]any{"form": wrong})
	l.do(400, ruling+"SaveRule", map[string]any{"form": wrong})
	l.do(400, ruling+"PublishRule", map[string]any{"id": "plan-changed"})
	saved := l.obj(ruling+"SaveRule", map[string]any{"id": "plan-changed", "form": good})
	l.want(saved["state"] == "draft" && len(saved["problems"].([]any)) == 0, "saved %v", saved)
	live := l.obj(ruling+"PublishRule", map[string]any{"id": "plan-changed"})["rule"].(map[string]any)
	l.want(live["state"] == "live" && live["version"] == 1.0, "live %v", live)

	about := l.correctPlan()
	w := &jobs.Worker{Store: l.d.Jobs, Kinds: []string{rules.JobKind}, Handler: l.d.Run}
	var runs []any
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		runs = l.obj(ruling+"ListRuns", map[string]any{"rule": "plan-changed"})["runs"].([]any)
		if len(runs) == 1 && runs[0].(map[string]any)["state"] != "waiting" {
			break
		}
		if _, err := w.RunOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	l.want(len(runs) == 1, "runs %v", runs)
	run := runs[0].(map[string]any)
	l.want(run["state"] == "finished" && run["about"] == about, "run %v", run)
	steps := l.obj(ruling+"GetRun", map[string]any{"id": run["id"]})["steps"].([]any)
	l.want(len(steps) == 1, "steps %v", steps)
	l.do(400, ruling+"AnswerRun", map[string]any{"id": run["id"], "answer": "again"})
	tried := l.obj(ruling+"TryRule", map[string]any{"form": good})
	l.want(tried["started"] == 1.0, "tried %v", tried)

	paused := l.obj(ruling+"PauseRule", map[string]any{"id": "plan-changed", "why": "test"})
	l.want(paused["state"] == "paused", "paused %v", paused)
	hist := l.obj(ruling+"GetHistory", map[string]any{"id": "plan-changed"})
	l.want(len(hist["versions"].([]any)) == 1 && len(hist["entries"].([]any)) == 4, "history %v", hist)
	l.do(200, ruling+"DeleteRule", map[string]any{"id": "plan-changed"})
	l.do(404, ruling+"GetRule", map[string]any{"id": "plan-changed"})
	l.do(400, ruling+"PutConnection", map[string]any{"name": "pager", "kind": "webhook", "url": "http://10.0.0.1"})
}

// correctPlan changes the plan of an account by hand and returns the name of the account.
func (l client) correctPlan() string {
	l.t.Helper()
	page := l.obj("KnowledgeService/ListFacts", map[string]any{"limit": 100})
	var fact map[string]any
	other := ""
	for _, f := range page["items"].([]any) {
		m := f.(map[string]any)
		if m["property"].(map[string]any)["label"] != "subscribes to" {
			continue
		}
		if fact == nil {
			fact = m
		} else if id := idOf(m["object"]); id != idOf(fact["object"]) {
			other = id
		}
	}
	l.want(fact != nil && other != "", "two plans in %v", page["items"])
	l.do(200, "KnowledgeService/EditFact",
		map[string]any{"id": fact["id"].(string), "edit": map[string]any{"object_id": other}})
	return fact["subject"].(map[string]any)["name"].(string)
}

// idOf is the id of a thing.
func idOf(v any) string {
	m, _ := v.(map[string]any)
	id, _ := m["id"].(string)
	return id
}

// Tests of showing people the prompts that their guidance goes into.

// guide is a message about a part of the guidance, with what is said about it as JSON when there is any.
func guide(part, said string) string {
	if said == "" {
		return fmt.Sprintf(`{"part": %q}`, part)
	}
	return fmt.Sprintf(`{"part": %q, "guide": %s}`, part, said)
}

// preview asks for the prompts of a part as somebody of the team.
func (l client) preview(who, part, body string) []map[string]any {
	l.t.Helper()
	code, out := l.as(who, settings+"PreviewGuidance", guide(part, body))
	l.want(code == http.StatusOK, "%s previews %s: %d %v", who, part, code, out)
	var all []map[string]any
	for _, p := range out["prompts"].([]any) {
		all = append(all, p.(map[string]any))
	}
	return all
}

// TestPreviewGuidance shows the prompts of every step with a text that is not saved, to somebody who may only read.
func TestPreviewGuidance(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.team()
	for _, part := range guidance.Parts() {
		was := l.preview("Vera", part.Name, "")
		now := l.preview("Vera", part.Name, `{"text": "Mind the {zebra}."}`)
		l.want(len(now) == len(part.Steps), "%s shows %d prompts for %v", part.Name, len(now), part.Steps)
		for i, p := range now {
			system := fmt.Sprint(p["system"])
			l.want(p["step"] == part.Steps[i] && p["message"] != nil, "%s: %v", part.Name, p)
			l.want(strings.Count(system, "Mind the {zebra}.") == 1, "%s of %s lacks the text: %s", p["step"],
				part.Name, system)
			l.want(strings.HasPrefix(system, fmt.Sprint(was[i]["system"])), "%s changed more", p["step"])
			l.want(fmt.Sprint(p["said"]) == "[Mind the {zebra}.]", "%s marks %v", p["step"], p["said"])
			l.want(p["off"] == true, "a model does %s, and none is set up", p["step"])
		}
	}
	first, _, _ := strings.Cut(prompts.Text("guidance/answers"), "\n")
	shows := func(body string) bool {
		return strings.Contains(fmt.Sprint(l.preview("Vera", "answers", body)[0]["system"]), first)
	}
	l.want(shows("") && !shows(`{"replace": true}`), "replacing leaves the standard text")
}

// TestPreviewSaved shows what is saved, a text in its place, and saves nothing itself.
func TestPreviewSaved(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.team()
	code, out := l.as("Vera", settings+"SetGuidance", guide("facts", `{"text": "Note prices."}`))
	l.want(code == http.StatusForbidden, "a viewer saves guidance: %d %v", code, out)
	code, out = l.as("Stu", settings+"SetGuidance", guide("facts", `{"text": "Note prices."}`))
	l.want(code == http.StatusOK, "a steward saves guidance: %d %v", code, out)
	for body, want := range map[string]string{"": "[Note prices.]", `{"text": "Note deadlines."}`: "[Note deadlines.]",
		`{"text": ""}`: "[]"} {
		got := l.preview("Vera", "facts", body)[0]
		l.want(fmt.Sprint(got["said"]) == want, "%q shows %v, want %s", body, got["said"], want)
	}
	code, _ = l.as("Vera", settings+"PreviewGuidance", guide("weather", ""))
	l.want(code == http.StatusBadRequest, "an unknown part: %d", code)
	saved := l.preview("Vera", "facts", "")
	l.want(slices.ContainsFunc(saved, func(p map[string]any) bool {
		return strings.Contains(fmt.Sprint(p["system"]), "Note prices.")
	}), "the preview changed what is saved")
}

// TestAnswersSayWhatIsUnread asks about something that no fact answers while a document waits, one was never asked for,
// one failed and a file did not come in.
func TestAnswersSayWhatIsUnread(t *testing.T) {
	l := loaded(t)
	ask := func(q string) string {
		t.Helper()
		a := l.obj(asking+"Ask", map[string]any{"question": q})
		return fmt.Sprint(a["status"], a["notes"])
	}
	const nowhere = "Who owns the lighthouse?"
	l.want(!strings.Contains(ask(nowhere), "read"), "all is read: %s", ask(nowhere))

	l.do(200, "IngestService/PutDocument", map[string]any{"format": "text", "ref": "notes", "content": "Zenith."})
	w := l.wb()
	_, err := l.d.Extraction.Follow(w.ctx)
	l.want(err == nil, "follow: %v", err)
	got := ask(nowhere)
	l.want(strings.HasPrefix(got, "none") && strings.Contains(got, "1 document is in the sources but never read"),
		"never read: %s", got)
	got = ask("Which plan does the account Zebra Corp subscribe to?")
	l.want(strings.HasPrefix(got, "none") && strings.Contains(got, "never read"), "an unknown name: %s", got)
	in, err := l.d.IngestIn(w.ctx)
	l.want(err == nil, "ingest: %v", err)
	runs := &store.Table{Name: "runs", Columns: store.Cols("id", store.Text, "kind", store.Text, "status", store.Text,
		"params", store.JSON, "stats", store.JSON, "error", store.Text, "started_at", store.Stamp, "finished_at",
		store.Stamp)}
	for _, f := range []struct{ name, status string }{{"a.pdf", "failed"}, {"b.pdf", "failed"}, {"b.pdf", "done"},
		{"c.pdf", "queued"}} {
		_, err = in.Store().Insert(w.ctx, runs, store.Row{"kind": "upload", "status": f.status,
			"started_at": store.Now(), "params": map[string]any{"name": f.name}, "stats": map[string]any{}})
		l.want(err == nil, "%s: %v", f.name, err)
	}
	got = ask(nowhere)
	l.want(strings.Contains(got, "1 document is still waiting") && strings.Contains(got, "1 uploaded file is not in"),
		"uploads: %s", got)
	l.want(!strings.Contains(ask("Which plan does Acme Corp subscribe to?"), "waiting"), "said beside a full answer")
}
