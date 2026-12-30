// Tests of whose hand a change is: what an agent does counts at once and stays an agent's, it never goes against what a
// person confirmed, and a person's decision that an agent passes on is the person's.

package server_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/records"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies"
	"github.com/gstamatakis95/argus-knowledge-base/server"
)

// decided runs an operation as the decision of the person whose sign-in the agent uses.
func (u *undoing) decided(operation string, args map[string]any) map[string]any {
	u.t.Helper()
	out, bad := u.call(changes, map[string]any{"operation": operation, "arguments": args, "agent": "Hermes",
		"decided_by_person": true})
	if bad {
		u.t.Fatalf("%s: %v", operation, out)
	}
	res, _ := out["result"].(map[string]any)
	return res
}

// marked lists what in the graph and the ontology looks as if a person had made or confirmed it.
func marked(t *testing.T, d *core.Domains) []string {
	t.Helper()
	var out []string
	look := func(st *store.Store, tb *store.Table, where expr.Expr) {
		rows, err := st.Rows(t.Context(), tb, store.Query{Where: where})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			out = append(out, tb.Name+" "+store.Str(r, "id")+" "+store.Str(r, "kind"))
		}
	}
	byHand := expr.Or(expr.Eq("locked", true), expr.Eq("origin", "human"))
	k, r := d.Knowledge.Store(), d.Review.Store()
	look(k, knowledge.Assertions, byHand)
	look(k, knowledge.Entities, byHand)
	look(k, knowledge.EntitySummaries, byHand)
	look(k, knowledge.Oplog, expr.Eq("author_kind", "human"))
	look(k, knowledge.EntityMerges, expr.Eq("author_kind", "human"))
	look(r, review.ReviewTags, nil)
	look(r, review.Rules, expr.Not(expr.In("kind", "cannot_link", "must_link")))
	reg, err := d.RegistryIn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	o, err := reg.Ontology(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	for id, c := range o.Classes {
		if c.Locked || c.Origin == "human" {
			out = append(out, "class "+id)
		}
	}
	for id, p := range o.Properties {
		if p.Locked || p.Origin == "human" {
			out = append(out, "property "+id)
		}
	}
	look(reg.St, registry.OpLog, expr.Eq("author_kind", "human"))
	return out
}

// TestAnAgentsWorkIsAnAgents lets an agent do everything it can to the graph, and nothing of it looks like a person's.
func TestAnAgentsWorkIsAnAgents(t *testing.T) {
	u := newUndoing(t)
	acme, twin, globex, seats := u.ids["Acme"], u.ids["Acme Inc"], u.ids["Globex"], u.ids["seats"]
	do := func(operation string, args map[string]any) any { return u.does(changes, operation, "default", args) }
	do("edit_ontology", map[string]any{"ops": []any{
		map[string]any{"op": "rename", "target": "cls_client", "label": "Customer"},
		map[string]any{"op": "set_parent", "target": "cls_client", "parent": "cls_company"}}})
	do("edit_entity", map[string]any{"eid": acme, "name": "Acme Corp"})
	do("retype_entities", map[string]any{"ids": []any{u.ids["Initech"]}, "class_id": "cls_client"})
	do("set_entity_validity", map[string]any{"eid": acme, "valid_from": "2020-01-01"})
	do("write_entity_summary", map[string]any{"eid": acme, "text": "A firm."})
	seats = field(do("edit_fact", map[string]any{"fid": seats, "edit": map[string]any{"value": 12}}), "assertion_id")
	do("set_fact_validity", map[string]any{"fid": seats, "valid_from": "2024-01-01"})
	do("merge_entities", map[string]any{"sources": []any{twin}, "target": acme})
	do("keep_entities_apart", map[string]any{"a": acme, "b": globex})
	do("set_review_status", map[string]any{"kind": "fact", "id": u.ids["owns"], "review": "REJECTED"})
	if ms := marked(t, u.d); len(ms) > 0 {
		t.Errorf("an agent did all of it, and this looks like a person's:\n%s", strings.Join(ms, "\n"))
	}
}

// TestAnAgentLeavesAPersonsWordAlone confirms things on a person's word and has the agent try to go against each.
func TestAnAgentLeavesAPersonsWordAlone(t *testing.T) {
	u := newUndoing(t)
	acme, twin, seats, owns := u.ids["Acme"], u.ids["Acme Inc"], u.ids["seats"], u.ids["owns"]
	status := func(kind, id, tag string) map[string]any {
		return map[string]any{"kind": kind, "id": id, "review": tag}
	}
	refuses := func(operation string, args map[string]any) {
		t.Helper()
		if _, why := u.refused(changes, operation, args); !strings.Contains(why, "person") {
			t.Errorf("%s is refused with %q", operation, why)
		}
	}
	refuses("set_review_status", status("fact", seats, "ACCEPTED"))
	refuses("set_review_status", status("class", "cls_client", "ACCEPTED"))
	u.decided("set_review_status", status("fact", seats, "ACCEPTED"))
	u.decided("set_review_status", status("entity", twin, "ACCEPTED"))
	if n := len(marked(t, u.d)); n == 0 {
		t.Fatal("a person decided, and nothing says so")
	}
	refuses("edit_fact", map[string]any{"fid": seats, "edit": map[string]any{"value": 12}})
	refuses("set_fact_validity", map[string]any{"fid": seats, "valid_to": "2025-01-01"})
	refuses("set_review_status", status("fact", seats, "REJECTED"))
	refuses("edit_entity", map[string]any{"eid": twin, "name": "Other"})
	refuses("retype_entities", map[string]any{"ids": []any{twin}, "class_id": "cls_client"})
	refuses("merge_entities", map[string]any{"sources": []any{twin}, "target": acme})
	u.decided("keep_entities_apart", map[string]any{"a": acme, "b": u.ids["Globex"]})
	refuses("merge_entities", map[string]any{"sources": []any{acme}, "target": u.ids["Globex"]})
	u.does(changes, "edit_fact", "default", map[string]any{"fid": owns, "edit": map[string]any{
		"object_id": u.ids["Initech"]}})

	list, _ := u.does(reads, "list_agent_changes", "default", nil).(map[string]any)
	if s := text(list); !strings.Contains(s, `"decided_by":"Hermes"`) || !strings.Contains(s, `"who":"Hermes"`) {
		t.Errorf("the list does not say who decided: %s", s)
	}
}

// TestAddFacts adds facts read in a document: they count at once as the agent's, each with its quote, and what does not
// hold up is refused alone.
func TestAddFacts(t *testing.T) {
	u := newUndoing(t)
	doc := field(u.does(changes, "add_document", "default", map[string]any{"format": "text", "ref": "note-1",
		"content": "Globex has 40 seats. Umbrella is owned by Globex. Acme has 10 seats and Initech has 7."}), "id")
	fact := func(subject, property string, object any, quote string) map[string]any {
		return map[string]any{"subject": subject, "property": property, "object": object, "quote": quote, "doc_id": doc}
	}
	made := fact("Globex", "owns", "Umbrella", "Umbrella is owned by Globex")
	made["object_class"] = "Company"
	before := graphState(t, u.d)
	in := map[string]any{"agent": "Hermes", "facts": []any{fact("Globex", "seats", 40, "Globex has 40 seats"), made,
		fact("Umbrella", "owns", "Acme", "Umbrella is owned"), fact("Acme", "seats", 10, "Acme has 10 seats"),
		fact("Initech", "seats", 7, "Initech has seven"), fact("Initech", "colour", 7, "Initech has 7"),
		fact("Nobody", "seats", 7, "Initech has 7")}}
	out, bad := u.call("add_facts", in)
	if bad {
		t.Fatal(out)
	}
	res, _ := out["result"].(map[string]any)
	items, _ := res["facts"].([]any)
	var got []string
	for _, x := range items {
		got = append(got, field(x, "status"))
	}
	if s := strings.Join(got, " "); s != "added added added already_known refused refused refused" {
		t.Fatalf("the facts came back as %s: %v", s, items)
	}
	for i, want := range map[int]string{4: "word for word", 5: "no property", 6: "nothing is called"} {
		if why := field(items[i], "note"); !strings.Contains(why, want) {
			t.Errorf("fact %d is refused with %q", i, why)
		}
	}
	if ms := marked(t, u.d); len(ms) > 0 {
		t.Errorf("facts of an agent look like a person's: %v", ms)
	}
	page := text(u.does(reads, "get_fact", "default", map[string]any{"fid": field(items[0], "fact_id")}))
	if !strings.Contains(page, "Globex has 40 seats") {
		t.Errorf("the fact does not have its quote: %s", page)
	}
	undo, _ := out["undo"].(map[string]any)
	if undo == nil {
		t.Fatalf("no way to undo: %v", out)
	}
	if back, bad := u.call(changes, undo); bad {
		t.Fatal(back)
	}
	if ds := differs(before, graphState(t, u.d)); len(ds) > 0 {
		t.Errorf("undoing left\n%s", strings.Join(ds, "\n"))
	}
}

// TestAFactWhoseSubjectIsNeverNamedWaits adds facts from documents that do and do not say who they are about. One that
// does not leaves the fact waiting, whatever happens to the ontology, until a document names the subject.
func TestAFactWhoseSubjectIsNeverNamedWaits(t *testing.T) {
	u := newUndoing(t)
	add := func(ref, title, text, quote string) (string, string) {
		doc := field(u.does(changes, "add_document", "default", map[string]any{"format": "text", "ref": ref,
			"title": title, "content": text}), "id")
		out, bad := u.call("add_facts", map[string]any{"agent": "Hermes", "facts": []any{map[string]any{
			"subject": "Umbrella", "subject_class": "Company", "property": "seats", "object": 31, "quote": quote,
			"doc_id": doc}}})
		if bad {
			t.Fatal(out)
		}
		one := out["result"].(map[string]any)["facts"].([]any)[0]
		return field(one, "status"), field(one, "note")
	}
	st, note := add("n-1", "", "Initech grew a lot. It has 31 seats.", "It has 31 seats")
	if st != "waiting" || !strings.Contains(note, "never names Umbrella") {
		t.Fatalf("not named: %s, %s", st, note)
	}
	items := text(u.does(reads, "list_review_items", "default", map[string]any{"kind": "violation"}))
	if !strings.Contains(items, "the document never names Umbrella") {
		t.Errorf("no question for a person: %s", items)
	}
	u.does(changes, "edit_ontology", "default", map[string]any{"ops": []any{map[string]any{"op": "set_domain_range",
		"target": "prp_seats", "domain": "cls_company", "range": "integer", "kind": "data"}}})
	if st, _ := add("n-2", "", "The company told us. They have 31 seats.", "They have 31 seats"); st == "added" {
		t.Error("a change of the ontology or another vague source lets the fact count")
	}
	if st, note := add("n-3", "Call with Umbrella", "They have 31 seats now.", "They have 31 seats"); st !=
		"already_known" {
		t.Errorf("named in the title: %s, %s", st, note)
	}
	items = text(u.does(reads, "list_review_items", "default", map[string]any{"kind": "violation"}))
	if strings.Contains(items, `"status":"open"`) {
		t.Errorf("still asked: %s", items)
	}
}

// TestAnAgentThatIsAMemberDecidesNothing gives an agent an account of its own: it builds the graph, says for whom it
// works, and cannot pass a decision off as a person's.
func TestAnAgentThatIsAMemberDecidesNothing(t *testing.T) {
	u := newUndoing(t)
	s := server.Of(u.d, server.Options{})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	defer s.Close()
	added := u.decided("add_person_or_agent", map[string]any{"tenant": "default", "name": "Scout", "kind": "agent",
		"role": "editor"})
	token := field(added, "token")
	if token == "" {
		t.Fatalf("no token: %v", added)
	}
	scout := &undoing{agent: connect(t, ts.URL, headers{"Authorization": "Bearer " + token}), d: u.d}
	scout.does(changes, "edit_fact", "default", map[string]any{"fid": u.ids["seats"],
		"edit": map[string]any{"value": 11}})
	if ms := marked(t, u.d); len(ms) > 0 {
		t.Errorf("a member that is an agent did it, and this looks like a person's: %v", ms)
	}
	verdict := map[string]any{"kind": "fact", "id": u.ids["owns"], "review": "ACCEPTED"}
	if code, why := scout.refused(changes, "set_review_status", verdict); code != http.StatusBadRequest ||
		!strings.Contains(why, "only a person") {
		t.Errorf("an agent accepts a fact and hears %v %s", code, why)
	}
	out, bad := scout.call(changes, map[string]any{"operation": "set_review_status", "arguments": verdict,
		"decided_by_person": true})
	if !bad || !strings.Contains(field(out, "error"), "member of your own") {
		t.Errorf("an agent says that a person decided, and hears %v", out)
	}
}

// TestAnAgentsKindAndTaxonomyAreAnAgents has an agent that is a member make a taxonomy and a kind of records
// over the contracts. Nothing of it looks like a person's.
func TestAnAgentsKindAndTaxonomyAreAnAgents(t *testing.T) {
	u := newUndoing(t)
	s := server.Of(u.d, server.Options{})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	defer s.Close()
	added := u.decided("add_person_or_agent", map[string]any{"tenant": "default", "name": "Scout", "kind": "agent",
		"role": "editor"})
	token := field(added, "token")
	for _, n := range []string{"1", "2", "3"} {
		body, _ := json.Marshal(map[string]any{"format": "json", "ref": "alert-" + n + ".json",
			"content": `{"id": "A-` + n + `", "host": "web-` + n + `", "severity": "high", "score": ` + n + `}`})
		if code, b := post(t, ts.URL+"/documents", token, "", string(body)); code != http.StatusCreated {
			t.Fatalf("%d %s", code, b)
		}
	}
	if _, err := u.d.Run(t.Context(), jobs.Job{Kind: records.FollowKind, Scope: scope.Default}); err != nil {
		t.Fatal(err)
	}
	code, b := post(t, ts.URL+"/argus.records.v1.RecordsService/ListKinds", token, "", `{}`)
	var listed struct{ Kinds []json.RawMessage }
	if err := json.Unmarshal([]byte(b), &listed); err != nil || len(listed.Kinds) == 0 {
		t.Fatalf("no kinds: %d %s", code, b)
	}
	before := len(marked(t, u.d))
	on := strings.NewReplacer(`"name":"Host"`, `"name":"Machine"`, `"name":"score"`, `"name":"risk"`).Replace(
		string(listed.Kinds[0]))
	if code, b = post(t, ts.URL+"/argus.records.v1.RecordsService/SetKind", token, "", `{"kind": `+on+`}`); code !=
		http.StatusOK {
		t.Fatalf("%d %s", code, b)
	}
	if ms := marked(t, u.d); len(ms) > before {
		t.Errorf("an agent set a kind of records, and this looks like a person's: %v", ms)
	}
	code, b = post(t, ts.URL+"/argus.taxonomies.v1.TaxonomiesService/CreateTaxonomy", token, "",
		`{"name": "Areas", "empty": true}`)
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, b)
	}
	var made struct{ ID string }
	_ = json.Unmarshal([]byte(b), &made)
	code, b = post(t, ts.URL+"/argus.taxonomies.v1.TaxonomiesService/ChangeTaxonomy", token, "",
		`{"id": "`+made.ID+`", "steps": [{"add": {"label": "Billing"}}]}`)
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, b)
	}
	nobodysHand(t, u.d)
}

// nobodysHand fails for every row of records and taxonomies that says a person made it.
func nobodysHand(t *testing.T, d *core.Domains) {
	t.Helper()
	homes := map[*store.Table]*store.Store{}
	for _, tb := range taxonomies.Tables {
		homes[tb] = d.Taxonomies.Home
	}
	for _, tb := range records.Tables {
		homes[tb] = d.Records.Home
	}
	for tb, home := range homes {
		if !tb.Has("author_kind") {
			continue
		}
		rows, err := home.Rows(t.Context(), tb, store.Query{})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if store.Str(r, "author_kind") == "human" || store.Bool(r, "by_person") {
				t.Errorf("an agent made it, and %s %s says a person did: author_kind=%s by_person=%v", tb.Name,
					store.Str(r, "id"), store.Str(r, "author_kind"), r["by_person"])
			}
		}
	}
}
