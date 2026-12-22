// Tests of SPARQL over the knowledge base, the competency questions and the agent tools that read across domains.

package gateway

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/ask"
	"github.com/gstamatakis95/argus-core/internal/kit/tool"
)

// prologue declares the prefixes the questions use.
const prologue = `PREFIX rdf: <http://www.w3.org/1999/02/22-rdf-syntax-ns#>
PREFIX rdfs: <http://www.w3.org/2000/01/rdf-schema#> PREFIX xsd: <http://www.w3.org/2001/XMLSchema#>
PREFIX ont: <https://argus.example/ont/> PREFIX bt: <https://argus.example/bitemporal#> `

// named completes a question: the prefixes, and ont:<label> with spaces as _ becomes the element with that label, since
// the agents make the ids.
func (l client) named(text string) string {
	l.t.Helper()
	o := l.obj("GET", "/ontology", nil, nil)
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
func (l client) sparql(query map[string]string, text string, history bool) []string {
	l.t.Helper()
	res := l.obj("POST", "/temporal/sparql", query, map[string]any{"query": l.named(text), "history": history})
	var out []string
	for _, r := range res["rows"].([]any) {
		var cells []string
		for _, v := range r.([]any) {
			cells = append(cells, str(v))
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
	got := l.sparql(nil, plans, false)
	l.want(slices.Equal(got, want), "plans %q", got)
	past := l.sparql(map[string]string{"tx_at": "2020-01-01"}, plans, false)
	l.want(len(past) == 0, "nothing was known in 2020: %q", past)
	const versions = "SELECT ?f WHERE { ?v a bt:FactVersion ; bt:versionOf ?f ; rdf:predicate ont:subscribes_to ; " +
		"bt:txFrom ?t FILTER NOT EXISTS { ?v bt:txTo ?x } FILTER(?t > '2020-01-01T00:00:00Z'^^xsd:dateTime) }"
	l.want(len(l.sparql(nil, versions, true)) == 4, "open versions of the four facts")
	l.want(len(l.sparql(nil, versions, false)) == 0, "versions only with history")
	yes := l.obj("POST", "/temporal/sparql", nil, map[string]any{"query": l.named("ASK { ?s a ont:account }")})
	l.want(yes["ask"] == true, "ask %v", yes)
	for _, bad := range []string{"DELETE WHERE { ?s ?p ?o }", "CONSTRUCT { ?s ?p ?o } WHERE { ?s ?p ?o }",
		"SELECT nope"} {
		l.do(400, "POST", "/temporal/sparql", nil, map[string]any{"query": bad})
	}
	l.do(422, "POST", "/temporal/sparql", nil, nil)
}

// TestCompetencyRun covers a question answered as expected, one that is not, one without an expectation, a yes or no
// question and one that does not parse.
func TestCompetencyRun(t *testing.T) {
	l := loaded(t)
	l.want(len(l.run()) == 0, "nothing to run")
	summit := l.named("SELECT ?a WHERE { ?s ont:subscribes_to /rdfs:label 'Summit' ; rdfs:label ?a }")
	for _, q := range []map[string]any{
		{"text": "right", "sparql": summit, "expected": []string{"Cobalt Inc", "Acme Corp"}},
		{"text": "wrong", "sparql": summit, "expected": []string{"Acme Corp"}},
		{"text": "open", "sparql": summit},
		{"text": "yes or no", "sparql": l.named("ASK { ?s a ont:account }"), "expected": []string{"true"}},
		{"text": "broken", "sparql": "SELECT nope"},
	} {
		l.do(201, "POST", "/competency-questions", nil, q)
	}
	got := l.run()
	for name, want := range map[string]any{"right": true, "wrong": false, "open": nil, "yes or no": true} {
		l.want(got[name]["runs"] == true && got[name]["matches_expected"] == want, "%s: %v", name, got[name])
	}
	l.want(len(got["right"]["answers"].([]any)) == 2, "answers %v", got["right"])
	l.want(got["broken"]["runs"] == false && got["broken"]["error"] != "", "broken %v", got["broken"])
}

// run runs the competency questions and returns the results by text.
func (l client) run() map[string]map[string]any {
	l.t.Helper()
	var rows []map[string]any
	if err := json.Unmarshal(l.do(200, "POST", "/competency-questions/run", nil, nil), &rows); err != nil {
		l.t.Fatal(err)
	}
	out := map[string]map[string]any{}
	for _, r := range rows {
		out[r["text"].(string)] = r
	}
	return out
}

// tool runs an agent tool and reads its JSON.
func (l client) tool(name, args string) map[string]any {
	l.t.Helper()
	out, err := l.d.Tool(l.t.Context(), name, []byte(args))
	if err != nil {
		l.t.Fatalf("%s: %v", name, err)
	}
	return toMap(map[string]any{"out": out})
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
	id := l.list("/entities", map[string]string{"q": "Acme"})[0]["id"].(string)
	e := l.tool("get_entity", `{"entity_id": "`+id+`"}`)["out"].(map[string]any)
	facts := e["facts"].([]any)
	l.want(e["name"] == "Acme Corp" && e["class"] == "account" && len(facts) >= 2, "entity %v", e)
	f := facts[0].(map[string]any)
	l.want(f["subject"] == "Acme Corp" && f["object"] != nil && len(f["evidence"].([]any)) > 0, "fact %v", f)
	none := l.tool("get_entity", `{"entity_id": "ent_nope"}`)["out"].(map[string]any)
	l.want(none["error"] == "no such entity", "none %v", none)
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

// TestToolsKeepTheContract checks the tools of Ask and of this package against contracts/agent-tools.json: the same
// names, descriptions and schemas, and only propose_edit missing.
func TestToolsKeepTheContract(t *testing.T) {
	b, err := os.ReadFile("../../contracts/agent-tools.json")
	if err != nil {
		t.Fatal(err)
	}
	var want []tool.Tool
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	served := map[string]string{}
	for _, s := range tool.All(ask.Tools(), []tool.Set{graphTools{}}) {
		x, _ := json.Marshal(s)
		served[s.Name] = string(x)
	}
	for _, w := range want {
		x, _ := json.Marshal(w)
		if got, ok := served[w.Name]; got != string(x) && (ok || w.Name != "propose_edit") {
			t.Errorf("%s differs from the contract", w.Name)
		}
		delete(served, w.Name)
	}
	if len(served) > 0 {
		t.Errorf("not in the contract: %v", served)
	}
}
