// Server is Argus as a library: it opens every domain over one Postgres database and serves them as one
// HTTP handler (gRPC, gRPC-Web, Connect JSON, files, the workbench and MCP), with the work that goes on
// beside it. cmd/argus is this package with core's defaults. A platform embeds it and plugs in where search
// documents and files live (ports/search, ports/blob), model providers (ports/llmgateway) and what it sends to its
// telemetry (ports/telemetry). Everything else is core's.

package server_test

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/records"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/taxonomies"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/pg"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	kitscope "github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/review"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/operations"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	opsport "github.com/gstamatakis95/argus-knowledge-base/ports/operations"
	"github.com/gstamatakis95/argus-knowledge-base/ports/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/search"
	"github.com/gstamatakis95/argus-knowledge-base/ports/stream"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
	"github.com/gstamatakis95/argus-knowledge-base/server"
)

// Tests of trying and undoing: every operation that says it can be undone is tried, done and undone, and the graph is
// compared with what it was before.

// graphState is every open version of what people see, as JSON by kind and id. Notes to people, the feed and the
// numbers of change sets stay when a change is undone.
func graphState(t *testing.T, d *core.Domains, namespace string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, st := range []*store.Store{d.RegStore, d.Knowledge.Store(), d.Review.Store()} {
		at, err := st.For(t.Context(), scope.Scope{Tenant: scope.Default.Tenant, Namespace: namespace})
		if err != nil {
			t.Fatal(err)
		}
		rows, err := at.RawRows(t.Context(), store.Versions, store.Query{Where: expr.And(expr.IsNull("tx_to"),
			expr.Not(expr.In("kind", "team_notifications", "team_events", "change_sets", "change_ops")))})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if st == d.RegStore && r["kind"] != "class" && r["kind"] != "property" {
				continue
			}
			b, _ := json.Marshal([]any{r["data"], r["valid_from"], r["valid_to"]})
			out[fmt.Sprintf("%v %v %v", r["kind"], r["id"], r["valid_from"])] = string(b)
		}
	}
	return out
}

// differs lists what two states do not have in common.
func differs(a, b map[string]string) []string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(a)) {
		if a[k] != b[k] {
			out = append(out, fmt.Sprintf("%s\n  was %s\n  is  %s", k, a[k], b[k]))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(b)) {
		if _, ok := a[k]; !ok {
			out = append(out, k+" is new: "+b[k])
		}
	}
	return out
}

// undoing is a server with a small graph and an agent in it.
type undoing struct {
	agent
	d    *core.Domains
	ids  map[string]string
	seen map[string]bool
	told bool // a person told the agent what to do
	ns   string
}

// call runs an agent tool in the namespace of the graph. The default one needs no naming, and some tools take none.
func (u *undoing) call(name string, args map[string]any) (map[string]any, bool) {
	u.t.Helper()
	if u.ns == scope.Default.Namespace {
		return u.agent.call(name, args)
	}
	in := maps.Clone(args)
	in["namespace"] = u.ns
	return u.agent.call(name, in)
}

// newUndoing makes the graph in the default namespace.
func newUndoing(t *testing.T) *undoing {
	t.Helper()
	return undoingIn(t, scope.Default.Namespace)
}

// undoingIn makes the graph in a namespace, through the operations themselves.
func undoingIn(t *testing.T, namespace string) *undoing {
	t.Helper()
	d, err := core.Open(t.Context(), core.Options{URL: dbtest.Database(t)})
	if err != nil {
		t.Fatal(err)
	}
	s := server.Of(d, server.Options{})
	t.Cleanup(s.Close)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	u := &undoing{agent: connect(t, ts.URL, nil), d: d, ids: map[string]string{}, seen: map[string]bool{},
		ns: namespace}
	add := func(name, operation, key string, args map[string]any) {
		out, _ := u.does(changes, operation, u.ns, args).(map[string]any)
		id, _ := out[key].(string)
		if id == "" {
			t.Fatalf("%s gave no %s: %v", operation, key, out)
		}
		u.ids[name] = id
	}
	u.does(changes, "edit_ontology", u.ns, map[string]any{"ops": []any{
		map[string]any{"op": "add_class", "id": "cls_company", "label": "Company", "definition": "A firm."},
		map[string]any{"op": "add_class", "id": "cls_client", "label": "Client", "definition": "A firm that buys."},
		map[string]any{"op": "add_property", "id": "prp_seats", "label": "seats", "definition": "How many seats.",
			"kind": "data", "domain": "cls_company", "range": "integer"},
		map[string]any{"op": "add_property", "id": "prp_owns", "label": "owns", "definition": "Holds.",
			"kind": "object", "domain": "cls_company", "range": "cls_company"}}})
	for _, n := range []string{"Acme", "Acme Inc", "Globex", "Initech"} {
		add(n, "add_entity", "id", map[string]any{"name": n, "class_id": "cls_company"})
	}
	add("seats", "add_fact", "assertion_id", map[string]any{"subject_id": u.ids["Acme"],
		"property_id": "prp_seats", "value": 10})
	add("owns", "add_fact", "assertion_id", map[string]any{"subject_id": u.ids["Acme"], "property_id": "prp_owns",
		"object_id": u.ids["Globex"]})
	return u
}

// roundTrip tries an operation, does it and undoes it, and checks that trying left everything as it was and undoing
// brought it back.
func (u *undoing) roundTrip(operation string, args map[string]any) {
	u.t.Helper()
	u.seen[operation] = true
	before := graphState(u.t, u.d, u.ns)
	in := map[string]any{"operation": operation, "arguments": args, "agent": "Hermes", "preview": true,
		"decided_by_person": u.told}
	tried, bad := u.call(changes, in)
	if bad {
		u.t.Errorf("trying %s: %v", operation, tried)
		return
	}
	would, _ := tried["would_change"].(map[string]any)
	if things, _ := would["things"].([]any); len(things) == 0 {
		u.t.Errorf("trying %s shows nothing: %v", operation, tried)
	}
	if ds := differs(before, graphState(u.t, u.d, u.ns)); len(ds) > 0 {
		u.t.Fatalf("trying %s changed\n%s", operation, strings.Join(ds, "\n"))
	}
	delete(in, "preview")
	done, bad := u.call(changes, in)
	if bad {
		u.t.Errorf("%s: %v", operation, done)
		return
	}
	if len(differs(before, graphState(u.t, u.d, u.ns))) == 0 {
		u.t.Errorf("%s changed nothing", operation)
	}
	undo, _ := done["undo"].(map[string]any)
	if undo == nil {
		u.t.Errorf("%s does not say how to undo it: %v", operation, done)
		return
	}
	undo["agent"] = "Hermes"
	if out, bad := u.call(changes, undo); bad {
		u.t.Errorf("undoing %s: %v", operation, out)
	}
	if ds := differs(before, graphState(u.t, u.d, u.ns)); len(ds) > 0 {
		u.t.Errorf("undoing %s left\n%s", operation, strings.Join(ds, "\n"))
	}
}

// lastChange adds an entity and is the id of that change.
func (u *undoing) lastChange() string {
	u.t.Helper()
	out, _ := u.call(changes, map[string]any{"operation": "add_entity", "agent": "Hermes",
		"arguments": map[string]any{"name": "Hooli", "class_id": "cls_company"}})
	undo, _ := out["undo"].(map[string]any)
	args, _ := undo["arguments"].(map[string]any)
	return field(args, "id")
}

// TestEveryChangeCanBeUndone tries, does and undoes the operations that say so, in the default namespace and in another
// one, whose place on the list of namespaces is kept in the default one.
func TestEveryChangeCanBeUndone(t *testing.T) {
	for _, namespace := range []string{scope.Default.Namespace, "lab"} {
		t.Run(namespace, func(t *testing.T) { everyChange(undoingIn(t, namespace)) })
	}
}

// everyChange takes each operation there and back.
func everyChange(u *undoing) {
	acme, twin, globex, seats := u.ids["Acme"], u.ids["Acme Inc"], u.ids["Globex"], u.ids["seats"]
	op := func(m map[string]any) map[string]any { return map[string]any{"ops": []any{m}} }
	u.roundTrip("edit_ontology", addClass("Renewal"))
	u.roundTrip("edit_ontology", op(map[string]any{"op": "merge", "source": "cls_company", "target": "cls_client"}))
	u.roundTrip("edit_ontology", op(map[string]any{"op": "deprecate", "target": "prp_seats"}))
	u.told = true
	u.roundTrip("lock_ontology_element", map[string]any{"target": "cls_client"})
	u.told = false
	u.roundTrip("add_entity", map[string]any{"name": "Umbrella", "class_id": "cls_company"})
	u.roundTrip("edit_entity", map[string]any{"id": acme, "name": "Acme Corp"})
	u.roundTrip("retype_entities", map[string]any{"ids": []any{acme, twin}, "class_id": "cls_client"})
	u.roundTrip("merge_entities", map[string]any{"sources": []any{twin}, "target": acme})
	u.roundTrip("merge_entities", map[string]any{"sources": []any{acme}, "target": globex})
	u.roundTrip("keep_entities_apart", map[string]any{"a": acme, "b": twin})
	u.roundTrip("set_entity_validity", map[string]any{"id": acme, "valid_from": "2020-01-01"})
	u.roundTrip("write_entity_summary", map[string]any{"id": acme, "text": "A firm."})
	u.roundTrip("add_fact", map[string]any{"subject_id": globex, "property_id": "prp_seats", "value": 5})
	u.roundTrip("edit_fact", map[string]any{"id": seats, "edit": map[string]any{"value": 12}})
	u.roundTrip("set_fact_validity", map[string]any{"id": seats, "valid_from": "2024-01-01", "valid_to": "2025-01-01"})
	u.told = true
	u.roundTrip("set_review_status", map[string]any{"kind": "fact", "id": seats, "review": "ACCEPTED"})
	u.roundTrip("set_review_status", map[string]any{"kind": "fact", "id": seats, "review": "REJECTED"})
	u.roundTrip("set_review_statuses", map[string]any{"items": []any{
		map[string]any{"kind": "fact", "id": seats, "review": "REVIEWED"},
		map[string]any{"kind": "entity", "id": acme, "review": "ACCEPTED"}}})
	u.told = false
	u.roundTrip("add_guidance", map[string]any{"kind": "forbid_entity", "payload": map[string]any{"name": "Nobody"}})
	u.roundTrip("add_comment", map[string]any{"target_kind": "entity", "target_id": acme, "body": "Is this right?"})
	u.roundTrip("undo_change", map[string]any{"id": u.lastChange()})
	u.roundTrip("propose_change", map[string]any{"title": "Add it", "ops": addClass("Offer")["ops"]})
	u.told = true
	u.roundTrip("keep_ontology_elements_apart", map[string]any{"a": "cls_company", "b": "cls_client"})
	u.told = false
	u.roundTrip("write_facts", map[string]any{"entities": []any{map[string]any{"id": "x1", "name": "Vandelay",
		"class_iri": "cls_company"}}})
	u.roundTrip("save_view", map[string]any{"name": "Mine", "view": "facts", "query": map[string]any{"q": "Acme"}})
	u.roundTrip("remove_guidance", u.made("add_guidance", map[string]any{"kind": "forbid_entity",
		"payload": map[string]any{"name": "Somebody"}}))
	u.roundTrip("resolve_discussion", u.made("add_comment", map[string]any{"target_kind": "entity", "target_id": acme,
		"body": "And this?"}))
	u.told = true
	u.roundTrip("decide_proposal", map[string]any{"action": "apply", "id": u.made("propose_change", map[string]any{
		"title": "Add that", "ops": addClass("Quote")["ops"]})["id"]})
	u.told = false
	u.does(changes, "edit_ontology", "elsewhere", map[string]any{"ops": []any{map[string]any{"op": "add_class",
		"id": "cls_planet", "label": "Planet", "definition": "It goes round a star."}}})
	u.does(changes, "add_entity", "elsewhere", map[string]any{"name": "Mars", "class_id": "cls_planet"})
	u.roundTrip("merge_ontology", map[string]any{"from": map[string]any{"namespace": "elsewhere"}})
	u.triesAll()
}

// made runs an operation and is the id of what it made.
func (u *undoing) made(operation string, args map[string]any) map[string]any {
	u.t.Helper()
	out := u.does(changes, operation, u.ns, args)
	id := field(out, "id")
	if id == "" {
		u.t.Fatalf("%s gave no id: %v", operation, out)
	}
	return map[string]any{"id": id}
}

// triesAll tries every other operation that says it can be tried, with an id that is none. Each says what is wrong
// with that, and none fails for a reason of its own.
func (u *undoing) triesAll() {
	u.t.Helper()
	var all []*opsport.Operation
	for _, a := range operations.Core().Areas {
		all = append(all, a.Operations...)
	}
	for _, o := range all {
		if !o.Tries || u.seen[o.Name] {
			continue
		}
		args := map[string]any{}
		required, _ := o.Input["required"].([]any)
		for _, k := range required {
			args[k.(string)] = "none"
		}
		out, _ := u.call(changes, map[string]any{"operation": o.Name, "arguments": args, "agent": "Hermes",
			"preview": true, "decided_by_person": true})
		if code, _ := out["status"].(float64); code >= http.StatusInternalServerError {
			u.t.Errorf("trying %s: %v", o.Name, out)
		}
	}
}

// TestUndoAsksBeforeItGoesOverALaterChange refuses to undo what somebody changed since, unless it is forced.
func TestUndoAsksBeforeItGoesOverALaterChange(t *testing.T) {
	u := newUndoing(t)
	fact := u.ids["seats"]
	edit := func(v int) map[string]any {
		out, _ := u.call(changes, map[string]any{"operation": "edit_fact", "agent": "Hermes",
			"arguments": map[string]any{"id": fact, "edit": map[string]any{"value": v}}})
		undo, _ := out["undo"].(map[string]any)
		if undo == nil {
			t.Fatalf("no way to undo: %v", out)
		}
		fact = field(out["result"], "assertion_id")
		return undo["arguments"].(map[string]any)
	}
	first, second := edit(11), edit(12)
	code, why := u.refused(changes, "undo_change", first)
	if code != http.StatusBadRequest || !strings.Contains(why, "Hermes") {
		t.Errorf("undoing under a later change answered %v %s", code, why)
	}
	u.does(changes, "undo_change", "default", second)
	u.does(changes, "undo_change", "default", first)
	if code, _ := u.refused(changes, "undo_change", first); code != http.StatusBadRequest {
		t.Errorf("a second undo answered %v", code)
	}
	if s := text(u.does(reads, "list_agent_changes", "default", nil)); !strings.Contains(s, `"undone_by":"Hermes"`) {
		t.Errorf("the list does not say who undid it: %s", s)
	}
}

// TestEveryOperationSaysHowToUndoIt fails for a change that can neither be tried nor says what to do instead.
func TestEveryOperationSaysHowToUndoIt(t *testing.T) {
	for _, a := range operations.Core().Areas {
		for _, o := range a.Operations {
			if o.Reads != (!o.Tries && o.Undo == "") {
				t.Errorf("%s: a change needs either tries or undo, and what only reads needs neither", o.Name)
			}
		}
	}
}

// Tests that what an agent gets wrong is answered with how to put it right.

// said is the whole answer of a tool as it was sent.
func (a agent) said(name string, args map[string]any) string {
	a.t.Helper()
	res, err := a.s.CallTool(a.t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		a.t.Fatalf("%s %v: %v", name, args, err)
	}
	b := strings.Builder{}
	for _, c := range res.Content {
		b.WriteString(c.(*mcp.TextContent).Text)
	}
	return strings.ReplaceAll(b.String(), `\"`, `"`)
}

// TestErrorsSayHowToFixThem makes the usual mistakes and looks for the way out in the answer.
func TestErrorsSayHowToFixThem(t *testing.T) {
	u := newUndoing(t)
	add := func(class, name string) map[string]any {
		return map[string]any{"operation": "add_entity", "arguments": map[string]any{"name": name, "class_id": class}}
	}
	for _, c := range []struct {
		tool string
		in   map[string]any
		want string
	}{
		{"search_facts", map[string]any{"query": "seats", "class_id": "Cliant"}, "Did you mean Client (cls_client)?"},
		{"facts_as_of", map[string]any{"subject_id": "Globx"}, "Did you mean Globex (" + u.ids["Globex"] + ")?"},
		{"facts_as_of", map[string]any{"subject_id": "Zzz"}, "search_entities finds entities"},
		{"facts_as_of", map[string]any{"property_id": "colour"}, "There is owns (prp_owns), seats (prp_seats)."},
		{"fact_history", map[string]any{"fact_id": "a_1"}, "give the ids of facts"},
		{"entity_timeline", map[string]any{"entity": "Acme"}, `Did you mean entity_id?`},
		{"entity_timeline", map[string]any{}, `entity_timeline needs "entity_id"`},
		{"search", map[string]any{"query": "x", "limit": "ten"}, "limit of search must be a whole number"},
		{"get_entity", map[string]any{"entity_id": "Acmee"}, "Did you mean Acme"},
		{"read_operation", map[string]any{"operation": "list_entity"}, "Did you mean list_entities"},
		{"find_operations", map[string]any{"area": "facts and stuff"}, "The areas are "},
		{"find_operations", map[string]any{"words": "x"}, "It takes "},
		{changes, add("Cliant", "Hooli"), "Did you mean Client (cls_client)?"},
		{changes, map[string]any{"operation": "add_entity", "arguments": map[string]any{"nam": "x"}},
			"Did you mean name?"},
		{changes, map[string]any{"operation": "edit_ontology", "arguments": map[string]any{"ops": []any{
			map[string]any{"op": "rename", "target": "cls_companyy", "label": "Firm"}}}},
			"Did you mean Company (cls_company)?"},
		{changes, map[string]any{"operation": "edit_ontology", "arguments": map[string]any{"ops": []any{
			map[string]any{"op": "add_property", "id": "prp_x", "label": "x"}}}}, `add_property needs`},
		{"suggest_fact", map[string]any{"subject": "Globx", "property": "seats", "object": 3, "why": "x"}, "Globex"},
		{"suggest_fact", map[string]any{"subject": "Hooli", "subject_class": "Compny", "property": "seats", "object": 3,
			"why": "x"}, "Did you mean Company (cls_company)?"},
	} {
		if text := u.said(c.tool, c.in); !strings.Contains(text, c.want) {
			t.Errorf("%s %v\n got  %s\n want %s", c.tool, c.in, text, c.want)
		}
	}
}

// TestNamesStandForIDs gives the names of things where the tools take ids.
func TestNamesStandForIDs(t *testing.T) {
	u := newUndoing(t)
	for tool, in := range map[string]map[string]any{
		"facts_as_of":     {"subject_id": "acme", "property_id": "Seats"},
		"get_entity":      {"entity_id": "Acme"},
		"entity_timeline": {"entity_id": "Acme"},
		"neighbours":      {"entity_id": "Acme", "property_ids": []any{"owns"}, "direction": "out"},
		"find_paths":      {"from_id": "Acme", "to_id": "Globex"},
		"count":           {"by": "value", "property_ids": []any{"owns"}},
	} {
		text := u.said(tool, in)
		if strings.Contains(text, `"error"`) || !strings.Contains(text, "seats") && !strings.Contains(text, "Globex") {
			t.Errorf("%s %v: %s", tool, in, text)
		}
	}
}

// Tests of whose hand a change is: what an agent does counts at once and stays an agent's, it never goes against what a
// person confirmed, and a person's decision that an agent passes on is the person's.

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
	do("edit_entity", map[string]any{"id": acme, "name": "Acme Corp"})
	do("retype_entities", map[string]any{"ids": []any{u.ids["Initech"]}, "class_id": "cls_client"})
	do("set_entity_validity", map[string]any{"id": acme, "valid_from": "2020-01-01"})
	do("write_entity_summary", map[string]any{"id": acme, "text": "A firm."})
	seats = field(do("edit_fact", map[string]any{"id": seats, "edit": map[string]any{"value": 12}}), "assertion_id")
	do("set_fact_validity", map[string]any{"id": seats, "valid_from": "2024-01-01"})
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
	refuses("edit_fact", map[string]any{"id": seats, "edit": map[string]any{"value": 12}})
	refuses("set_fact_validity", map[string]any{"id": seats, "valid_to": "2025-01-01"})
	refuses("set_review_status", status("fact", seats, "REJECTED"))
	refuses("edit_entity", map[string]any{"id": twin, "name": "Other"})
	refuses("retype_entities", map[string]any{"ids": []any{twin}, "class_id": "cls_client"})
	refuses("merge_entities", map[string]any{"sources": []any{twin}, "target": acme})
	u.decided("keep_entities_apart", map[string]any{"a": acme, "b": u.ids["Globex"]})
	refuses("merge_entities", map[string]any{"sources": []any{acme}, "target": u.ids["Globex"]})
	u.does(changes, "edit_fact", "default", map[string]any{"id": owns, "edit": map[string]any{
		"object_id": u.ids["Initech"]}})

	list, _ := u.does(reads, "list_agent_changes", "default", nil).(map[string]any)
	if s := text(list); !strings.Contains(s, `"decided_by":"Hermes"`) || !strings.Contains(s, `"who":"Hermes"`) {
		t.Errorf("the list does not say who decided: %s", s)
	}
}

// TestAddDocuments adds several documents in one call: what is wrong with one is said beside it, and the rest is stored.
func TestAddDocuments(t *testing.T) {
	u := newUndoing(t)
	text := func(ref, content string) map[string]any { return map[string]any{"ref": ref, "content": content} }
	add := func(docs ...any) []any {
		out, _ := u.does(changes, "add_documents", "default", map[string]any{"documents": docs}).(map[string]any)
		items, _ := out["documents"].([]any)
		return items
	}
	items := add(text("n-1", "Globex has 40 seats."), text("n-2", ""), text("n-1", "Again."), text("n-3", "Acme."))
	if len(items) != 4 {
		t.Fatalf("%d answers for 4 documents: %v", len(items), items)
	}
	for i, why := range []string{"", "ref and content", "the same ref", ""} {
		said := field(items[i], "error")
		if (why == "") != (said == "") || !strings.Contains(said, why) || (field(items[i], "id") == "") != (why != "") {
			t.Errorf("document %d: %v", i, items[i])
		}
	}
	if again := add(text("n-1", "Globex has 40 seats.")); field(again[0], "id") != field(items[0], "id") {
		t.Errorf("the same document again is another one: %v", again)
	}
	if out, bad := u.call(changes, map[string]any{"operation": "add_documents",
		"arguments": map[string]any{"documents": []any{}}}); !bad {
		t.Errorf("no documents at all: %v", out)
	}
}

// TestAddFacts adds facts read in a document: they count at once as the agent's, each with its quote, and what does not
// hold up is refused alone.
func TestAddFacts(t *testing.T) {
	u := newUndoing(t)
	doc := field(u.does(changes, "add_document", "default", map[string]any{"ref": "note-1",
		"content": "Globex has 40 seats. Umbrella is owned by Globex. Acme has 10 seats and Initech has 7."}), "id")
	fact := func(subject, property string, object any, quote string) map[string]any {
		return map[string]any{"subject": subject, "property": property, "object": object, "quote": quote, "doc_id": doc}
	}
	made := fact("Globex", "owns", "Umbrella", "Umbrella is owned by Globex")
	made["object_class"] = "Company"
	before := graphState(t, u.d, u.ns)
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
	page := text(u.does(reads, "get_fact", "default", map[string]any{"id": field(items[0], "fact_id")}))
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
	if ds := differs(before, graphState(t, u.d, u.ns)); len(ds) > 0 {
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
	scout.does(changes, "edit_fact", "default", map[string]any{"id": u.ids["seats"],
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
		if code, b := post(t, ts.URL+"/argus.ingest.v1.IngestService/PutDocument", token, "",
			string(body)); code != http.StatusOK {
			t.Fatalf("%d %s", code, b)
		}
	}
	if _, err := u.d.Run(t.Context(), jobs.Job{Kind: records.FollowKind, Scope: kitscope.Default}); err != nil {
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

// Tests of the news for an agent: everything that changed since it last looked, once, in one call.

// kindOf reads the counts of one kind from the news.
func kindOf(t *testing.T, news map[string]any, kind string) [3]float64 {
	t.Helper()
	all, _ := news["changed"].(map[string]any)
	k, _ := all[kind].(map[string]any)
	if k == nil {
		t.Fatalf("no %s in %v", kind, news)
	}
	n := func(name string) float64 { x, _ := k[name].(float64); return x }
	return [3]float64{n("new"), n("changed"), n("ended")}
}

// TestNewsSinceTheLastLook looks, changes things, and looks again.
func TestNewsSinceTheLastLook(t *testing.T) {
	u := newUndoing(t)
	look := func(in map[string]any) map[string]any {
		out, bad := u.call("what_changed", in)
		if bad {
			t.Fatal(out)
		}
		return out
	}
	me := map[string]any{"agent": "Hermes"}
	first := firstLooks(t, look, me)
	u.does(changes, "add_fact", "default", map[string]any{"subject_id": u.ids["Globex"], "property_id": "prp_seats",
		"value": 5})
	u.does(changes, "edit_ontology", "default", map[string]any{"ops": []any{
		map[string]any{"op": "rename", "target": "cls_client", "label": "Buyer"}}})
	u.does(changes, "edit_fact", "default", map[string]any{"id": u.ids["seats"], "edit": map[string]any{"value": 12}})
	u.does(changes, "merge_entities", "default", map[string]any{"sources": []any{u.ids["Acme Inc"]},
		"target": u.ids["Acme"]})
	sug, bad := u.call("suggest_fact", map[string]any{"subject": "Initech", "property": "owns", "object": "Globex",
		"why": "They said so.", "agent": "Hermes"})
	if bad {
		t.Fatal(sug)
	}
	other := look(map[string]any{"agent": "Iris", "since": first["until"]})
	news := look(me)
	for who, n := range map[string]map[string]any{"another agent": other, "the agent": news} {
		if kindOf(t, n, "facts") != [3]float64{2, 0, 1} || kindOf(t, n, "classes") != [3]float64{0, 1, 0} {
			t.Errorf("%s is told %v", who, n)
		}
	}
	if w, _ := news["waiting_for_a_person"].(map[string]any); w["suggestions"] != 1.0 {
		t.Errorf("a suggestion waits, and the news say %v", w)
	}
	if out, bad := u.call(changes, map[string]any{"operation": "decide_suggestion", "decided_by_person": true,
		"arguments": map[string]any{"id": sug["id"], "action": "reject", "note": "No."}}); bad {
		t.Fatal(out)
	}
	mine, _ := look(me)["your_suggestions"].([]any)
	if len(mine) != 1 || field(mine[0], "status") != "rejected" || field(mine[0], "note") != "No." {
		t.Errorf("the suggestion of the agent was rejected, and it is told %v", mine)
	}
}

// firstLooks looks for the first time and once more, and returns the first news.
func firstLooks(t *testing.T, look func(map[string]any) map[string]any, me map[string]any) map[string]any {
	t.Helper()
	first := look(me)
	if first["note"] == nil || kindOf(t, first, "facts") != [3]float64{2, 0, 0} ||
		kindOf(t, first, "entities") != [3]float64{4, 0, 0} || kindOf(t, first, "classes") != [3]float64{2, 0, 0} {
		t.Errorf("the first look: %v", first)
	}
	if again := look(me); again["note"] != nil || again["since"] != first["until"] ||
		kindOf(t, again, "facts") != [3]float64{} {
		t.Errorf("nothing changed, and yet: %v", again)
	}
	return first
}

// Tests of what agents do over MCP besides asking: they look an operation up and run it, under the rights of whoever
// they come as, in the scope they came for, and through everything a host puts in front of core.

// agent is a session over MCP.
type agent struct {
	t *testing.T
	s *mcp.ClientSession
}

// headers puts headers on every request.
type headers map[string]string

// RoundTrip sends a request with the headers.
func (h headers) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range h {
		r.Header.Set(k, v)
	}
	return http.DefaultTransport.RoundTrip(r)
}

// connect starts a session over HTTP with some headers.
func connect(t *testing.T, url string, h headers) agent {
	t.Helper()
	return session(t, &mcp.StreamableClientTransport{Endpoint: url + "/mcp", DisableStandaloneSSE: true,
		HTTPClient: &http.Client{Transport: h}})
}

// session starts a session over a transport.
func session(t *testing.T, tr mcp.Transport) agent {
	t.Helper()
	s, err := mcp.NewClient(&mcp.Implementation{Name: "Claude Code", Version: "0"}, nil).Connect(t.Context(), tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return agent{t, s}
}

// call runs a tool and returns its answer and whether it went wrong.
func (a agent) call(name string, args map[string]any) (map[string]any, bool) {
	a.t.Helper()
	res, err := a.s.CallTool(a.t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		a.t.Fatalf("%s %v: %v", name, args, err)
	}
	out := map[string]any{}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		a.t.Fatal(err)
	}
	return out, res.IsError
}

// does runs an operation that must work and returns its result.
func (a agent) does(tool, operation, namespace string, args map[string]any) any {
	a.t.Helper()
	out, bad := a.call(tool, map[string]any{"operation": operation, "arguments": args, "namespace": namespace,
		"agent": "Hermes"})
	if bad {
		a.t.Fatalf("%s: %v", operation, out)
	}
	return out["result"]
}

// refused runs an operation that must not work and returns the status and the reason.
func (a agent) refused(tool, operation string, args map[string]any) (float64, string) {
	a.t.Helper()
	out, bad := a.call(tool, map[string]any{"operation": operation, "arguments": args})
	if !bad {
		a.t.Fatalf("%s was let through: %v", operation, out)
	}
	code, _ := out["status"].(float64)
	return code, out["error"].(string)
}

// field is a text in an object.
func field(v any, name string) string {
	m, _ := v.(map[string]any)
	s, _ := m[name].(string)
	return s
}

// text is a value as JSON, to look for something in it.
func text(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

const (
	reads   = "read_operation"
	changes = "change_operation"
)

// serve runs a server over HTTP.
func serve(t *testing.T, o server.Options) string {
	t.Helper()
	ts := httptest.NewServer(open(t, dbtest.Database(t), o).Handler())
	t.Cleanup(ts.Close)
	return ts.URL
}

// llmOff is a change of the settings.
var llmOff = map[string]any{"settings": map[string]any{"llm": map[string]any{"off": true}}, "merge": true}

// addClass is the change of an ontology that adds a class.
func addClass(name string) map[string]any {
	return map[string]any{"ops": []any{map[string]any{"op": "add_class", "label": name, "definition": "A test."}}}
}

// TestAgentLooksOperationsUp finds operations by subject, by words and by name, with what they take.
func TestAgentLooksOperationsUp(t *testing.T) {
	a := connect(t, serve(t, server.Options{}), nil)
	all, _ := a.call("find_operations", nil)
	if s := text(all); !strings.Contains(s, "ontology") || !strings.Contains(s, "automations") {
		t.Errorf("the overview is %s", s)
	}
	found, _ := a.call("find_operations", map[string]any{"query": "merge entities"})
	if s := text(found); !strings.Contains(s, "merge_entities") {
		t.Errorf("a search gave %s", s)
	}
	one, _ := a.call("find_operations", map[string]any{"names": []string{"edit_ontology"}})
	if s := text(one); !strings.Contains(s, `"ops"`) || strings.Contains(s, `"reviewer"`) {
		t.Errorf("edit_ontology takes %s", s)
	}
}

// TestAgentChangesThings does over MCP what people do on the workbench: over a route, over a contract, with a file and
// in another namespace, each time under the agent's name.
func TestAgentChangesThings(t *testing.T) {
	a := connect(t, serve(t, server.Options{}), nil)
	a.does(changes, "edit_ontology", "", addClass("Spaceship"))
	if s := text(a.does(reads, "list_change_sets", "", nil)); !strings.Contains(s, "Hermes") {
		t.Errorf("the change is not under the agent's name: %s", s)
	}
	a.does(changes, "add_person_or_agent", "", map[string]any{"tenant": "default", "name": "Ada", "role": "admin"})
	if s := text(a.does(reads, "list_team_members", "", nil)); !strings.Contains(s, "Ada") {
		t.Errorf("the team is %s", s)
	}
	up := a.does(changes, "upload_file", "", map[string]any{"name": "plans.md",
		"content_base64": base64.StdEncoding.EncodeToString([]byte(page))})
	if !strings.Contains(text(up), "plans.md") {
		t.Errorf("the upload is %v", up)
	}
	a.does(changes, "change_settings", "", llmOff)
	if s := text(a.does(reads, "get_settings", "", nil)); !strings.Contains(s, `"off":true`) ||
		!strings.Contains(s, "Hermes") {
		t.Errorf("the settings are %s", s)
	}
	a.does(changes, "create_namespace", "", map[string]any{"name": "moon"})
	a.does(changes, "edit_ontology", "moon", addClass("Crater"))
	here, there := text(a.does(reads, "get_ontology_document", "", nil)),
		text(a.does(reads, "get_ontology_document", "moon", nil))
	if strings.Contains(here, "Crater") || !strings.Contains(there, "Crater") || strings.Contains(there, "Spaceship") {
		t.Error("a change went into the wrong namespace")
	}
	run := a.does(changes, "run_population", "", map[string]any{})
	if s := text(a.does(reads, "list_extraction_runs", "", nil)); !strings.Contains(s, field(run, "id")) {
		t.Errorf("the run %v is not among %s", run, s)
	}
}

// tracing is a sink that marks the requests of its trace.
type tracing struct{ *telemetry.Memory }

// Inject writes a mark.
func (tracing) Inject(_ context.Context, h http.Header) { h.Set("x-trace", "on") }

// TestCallsOfAgentsAreMeasured checks what telemetry is told: the operation and how it went, a span that goes on in the
// operation's own request, and no name that an agent made up.
func TestCallsOfAgentsAreMeasured(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(tracing{mem})
	defer telemetry.Use(telemetry.Null{})
	var traced atomic.Bool
	a := connect(t, serve(t, server.Options{Wrap: func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/argus.registry.v1.OntologyService/GetDocument" && r.Header.Get("x-trace") == "on" {
				traced.Store(true)
			}
			next.ServeHTTP(w, r)
		})
	}}), nil)
	a.does(reads, "get_ontology_document", "", nil)
	a.refused(reads, "my_secret", nil)
	a.refused(reads, "list_facts", map[string]any{"colour": "red"})
	for _, c := range []map[string]string{
		{"tool": reads, "operation": "get_ontology_document", "outcome": "ok", "agent": "claude"},
		{"tool": reads, "operation": "list_facts", "outcome": "invalid"},
	} {
		if mem.Total("argus.mcp.calls", c) != 1 {
			t.Errorf("no call was counted as %v", c)
		}
	}
	if mem.Total("argus.mcp.calls", map[string]string{"operation": "my_secret"}) != 0 {
		t.Error("an operation that does not exist became a tag")
	}
	if !slices.Contains(mem.Spans, "argus.mcp.tool") || !traced.Load() {
		t.Errorf("the spans are %v, the operation is in the trace: %v", mem.Spans, traced.Load())
	}
}

// TestAgentIsToldWhatIsWrong checks the refusals an agent can learn from.
func TestAgentIsToldWhatIsWrong(t *testing.T) {
	a := connect(t, serve(t, server.Options{}), nil)
	for _, c := range []struct {
		tool, operation string
		args            map[string]any
		says            string
	}{
		{reads, "fly_to_the_moon", nil, "There is no operation"},
		{reads, "edit_ontology", nil, changes},
		{changes, "list_facts", nil, reads},
		{changes, "delete_document", nil, "id"},
		{changes, "delete_document", map[string]any{"id": ".."}, "not found"},
		{reads, "list_facts", map[string]any{"colour": "red"}, "colour"},
		{reads, "get_document", map[string]any{"id": "doc_0000000000000000"}, ""},
	} {
		if _, why := a.refused(c.tool, c.operation, c.args); why == "" || !strings.Contains(why, c.says) {
			t.Errorf("%s %v says %q", c.operation, c.args, why)
		}
	}
}

// TestLongAnswersComeInParts reads an answer that is too long for an agent bit by bit.
func TestLongAnswersComeInParts(t *testing.T) {
	long := `{"a":"` + strings.Repeat("é", 120_000) + `"}`
	c := opsport.MustLoad([]byte(`{"areas":[{"name":"host","about":"The host.","operations":[
		{"name":"read_long","at":"GET /long","does":"Read it.","input":{"type":"object"}}]}]}`)).
		HandledBy(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(long)) }))
	a := connect(t, serve(t, server.Options{Operations: []*opsport.Catalogue{c}}), nil)
	var got strings.Builder
	for from := 0.0; ; {
		out, _ := a.call(reads, map[string]any{"operation": "read_long", "from": from})
		got.WriteString(out["text"].(string))
		next, more := out["next_from"].(float64)
		if !more {
			break
		}
		from = next
	}
	if got.String() != long {
		t.Errorf("%d bytes came back of %d", got.Len(), len(long))
	}
}

// TestAgentHasTheRightsOfItsToken has members come with their own tokens. An agent does what the member may, under the
// member's name.
func TestAgentHasTheRightsOfItsToken(t *testing.T) {
	url := serve(t, server.Options{Token: "root"})
	root := connect(t, url, headers{"Authorization": "Bearer root"})
	token := func(name, role string) headers {
		m := root.does(changes, "add_person_or_agent", "", map[string]any{"tenant": "default", "name": name,
			"role": role, "kind": "agent"})
		return headers{"Authorization": "Bearer " + field(m, "token"), "x-argus-actor": "Somebody"}
	}
	ada, vera := connect(t, url, token("Ada", "admin")), connect(t, url, token("Vera", "viewer"))
	ada.does(changes, "edit_ontology", "", addClass("Spaceship"))
	if s := text(ada.does(reads, "list_change_sets", "", nil)); !strings.Contains(s, "Ada") ||
		strings.Contains(s, "Hermes") || strings.Contains(s, "Somebody") {
		t.Errorf("a member's change is recorded as %s", s)
	}
	vera.does(reads, "get_ontology_document", "", nil)
	for op, args := range map[string]map[string]any{
		"edit_ontology":       addClass("Rocket"),
		"add_person_or_agent": {"tenant": "default", "name": "Eve", "role": "admin"},
		"write_facts":         {},
		"change_settings":     llmOff,
	} {
		code, why := vera.refused(changes, op, args)
		if code != http.StatusForbidden || !strings.Contains(why, "right") {
			t.Errorf("%s for a viewer: %v %s", op, code, why)
		}
	}
	if out, _ := vera.call(changes, map[string]any{"operation": "write_facts"}); !strings.Contains(text(out["instead"]),
		"suggest_fact") {
		t.Errorf("a refused agent is not told what it can do instead: %v", out)
	}
	res, err := http.Post(url+"/mcp", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("without a token the tools answer %d", res.StatusCode)
	}
}

// host is what a platform puts around core: rules of its own, before core's.
func host(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/EditOntology") && r.Header.Get("x-late") != "" {
			http.Error(w, `{"detail":"the host says no"}`, http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// TestAgentGoesThroughTheHost checks that an operation passes everything the host puts in front of core, that the
// workspace stays the caller's, that the agent tools need their own rights, and that a host's operation gets its
// headers.
func TestAgentGoesThroughTheHost(t *testing.T) {
	c := opsport.MustLoad([]byte(`{"areas":[{"name":"host","about":"The host.","operations":[
		{"name":"greet_user","at":"GET /hello","does":"Say hello.","input":{"type":"object"}}]}]}`)).
		HandledBy(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"hello":"` + r.Header.Get("x-late") + `"}`))
		}))
	url := serve(t, server.Options{Token: "root", Wrap: host, Operations: []*opsport.Catalogue{c}})
	if code, b := post(t, url+"/argus.access.v1.AccessService/CreateWorkspace", "root", "",
		`{"id": "acme", "name": "Acme"}`); code != http.StatusOK {
		t.Fatalf("%d %s", code, b)
	}
	tokens := crew(t, url, "root", "acme", newcomer{"Ada", "editor", ""}, newcomer{"Vera", "member", ""})
	ada := connect(t, url, headers{"Authorization": "Bearer " + tokens["Ada"]})
	late := connect(t, url, headers{"Authorization": "Bearer " + tokens["Ada"], "x-late": "yes"})
	vera := connect(t, url, headers{"Authorization": "Bearer " + tokens["Vera"]})
	ada.does(changes, "edit_ontology", "", addClass("Spaceship"))
	ada.does(reads, "check_consistency", "", nil)
	if s := text(ada.does(reads, "list_change_sets", "", nil)); !strings.Contains(s, "Ada") {
		t.Errorf("the change is recorded as %s", s)
	}
	if s := text(connect(t, url, headers{"Authorization": "Bearer root"}).does(reads, "get_ontology_document", "",
		nil)); strings.Contains(s, "Spaceship") {
		t.Errorf("the change left the workspace: %s", s)
	}
	if code, why := late.refused(changes, "edit_ontology", addClass("Rocket")); code != http.StatusForbidden ||
		why != "the host says no" {
		t.Errorf("what the host refuses: %v %s", code, why)
	}
	if code, why := vera.refused(changes, "import_owl", nil); code != http.StatusForbidden ||
		!strings.Contains(why, "Edit the ontology") {
		t.Errorf("a call: %v %s", code, why)
	}
	for _, tool := range []string{"suggest_fact", "ask_graph"} {
		if out, bad := vera.call(tool, map[string]any{}); !bad || !strings.Contains(field(out, "error"), "right") {
			t.Errorf("%s without the right: %v", tool, out)
		}
	}
	if out, _ := ada.call("ask_graph", map[string]any{"question": "Who?"}); strings.Contains(field(out, "error"),
		"right") {
		t.Error("whoever may ask is refused")
	}
	if got := late.does(reads, "greet_user", "", nil); field(got, "hello") != "yes" {
		t.Errorf("the host's operation answers %v", got)
	}
}

// TestAgentOnTheSameMachine runs the tools on standard input and output. The operations work in the scope the server
// was started for, although no request names a tenant.
func TestAgentOnTheSameMachine(t *testing.T) {
	s := open(t, dbtest.Database(t), server.Options{Token: "root"})
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin, stdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = inR, outW
	defer func() { os.Stdin, os.Stdout = stdin, stdout }()
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.Stdio(ctx, scope.Scope{Tenant: "acme", Namespace: "moon"}) }()
	a := session(t, &mcp.IOTransport{Reader: outR, Writer: inW})
	a.does(changes, "edit_ontology", "", addClass("Crater"))
	if got := text(a.does(reads, "get_ontology_document", "", nil)); !strings.Contains(got, "Crater") {
		t.Errorf("the ontology is %s", got)
	}
	a.does(reads, "get_settings", "", nil)
	scopes, err := s.Scopes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, sc := range scopes {
		if sc.Tenant != "acme" && sc.Namespace == "moon" {
			t.Errorf("the change went to %v", sc)
		}
	}
	stop()
	_ = a.s.Close()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Logf("the session ended with %v", err)
	}
}

// requests is a sink that writes down which requests it traces.
type requests struct {
	*telemetry.Memory
	mu   sync.Mutex
	seen []string
}

// Request opens a span and writes down how it ends.
func (s *requests) Request(r *http.Request) (context.Context, func(string, string, int)) {
	return r.Context(), func(method, route string, code int) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.seen = append(s.seen, fmt.Sprint(method, " ", route, " ", code))
	}
}

// TestRequestsAreTraced checks that a sink sees requests by their route, the one behind an operation of an agent too,
// and no probe.
func TestRequestsAreTraced(t *testing.T) {
	sink := &requests{Memory: &telemetry.Memory{}}
	telemetry.Use(sink)
	defer telemetry.Use(telemetry.Null{})
	url := serve(t, server.Options{})
	a := connect(t, url, nil)
	sink.mu.Lock()
	sink.seen = nil
	sink.mu.Unlock()
	a.does(reads, "get_ontology_document", "", nil)
	get(t, url, "/health", "")
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if !slices.Contains(sink.seen, "POST /argus.registry.v1.OntologyService/GetDocument 200") ||
		!slices.Contains(sink.seen, "POST /mcp 200") {
		t.Errorf("the traces are %v", sink.seen)
	}
	if slices.ContainsFunc(sink.seen, func(s string) bool { return strings.Contains(s, "health") }) {
		t.Errorf("a probe was traced: %v", sink.seen)
	}
}

// Tests of signing in with a username and password: the account every installation starts with, what a password opens,
// who may change one, and that nothing opens with admin where it was not asked for.

// accessCalls is where the calls of the access service are.
const accessCalls = "/argus.access.v1.AccessService/"

// browser is somebody at a running Argus.
type browser struct {
	*testing.T
	base string
	web  *http.Client
}

// house serves an Argus where people sign in with a password.
func house(t *testing.T, o server.Options) *browser {
	o.Passwords = true
	s := open(t, "memory://"+t.Name()+o.Token, o)
	if _, err := s.FirstAdmin(t.Context()); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return (&browser{T: t, base: ts.URL}).another()
}

// another is a second browser.
func (b *browser) another() *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{T: b.T, base: b.base, web: &http.Client{Jar: jar}}
}

// send sends JSON and returns the status and the answer.
func (b *browser) send(path, body string, head ...string) (int, string) {
	b.Helper()
	r, _ := http.NewRequestWithContext(b.Context(), http.MethodPost, b.base+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(head); i += 2 {
		r.Header.Set(head[i], head[i+1])
	}
	resp, err := b.web.Do(r)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out)
}

// want sends JSON and fails unless the status is the one given.
func (b *browser) want(status int, path, body string, head ...string) string {
	b.Helper()
	got, out := b.send(path, body, head...)
	if got != status {
		b.Errorf("%s %s: %d, want %d: %.300s", path, body, got, status, out)
	}
	return out
}

// signIn is the body of a sign-in.
func signIn(name, password string) string {
	raw, _ := json.Marshal(map[string]string{"username": name, "password": password})
	return string(raw)
}

// ways is what the page that asks is told.
func (b *browser) ways() string {
	b.Helper()
	r, _ := http.NewRequestWithContext(b.Context(), http.MethodGet, b.base+"/sign-in", nil)
	resp, err := b.web.Do(r)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return string(out)
}

// TestAdminOpensANewInstallation checks the first account, the change of its password, and that other sessions end.
func TestAdminOpensANewInstallation(t *testing.T) {
	b := house(t, server.Options{})
	b.want(401, accessCalls+"Me", "{}")
	if w := b.ways(); !strings.Contains(w, `"passwords":true,"standard":true`) {
		t.Errorf("the ways in: %s", w)
	}
	b.want(401, "/sign-in", signIn("admin", "nimda"))
	b.want(401, "/sign-in", signIn("nobody", "admin"))
	b.want(400, "/sign-in", "admin")
	b.want(403, "/sign-in", signIn("admin", "admin"), "Sec-Fetch-Site", "cross-site")
	b.want(204, "/sign-in", signIn(" Admin", "admin"))
	other := b.another()
	other.want(204, "/sign-in", signIn("admin", "admin"))
	me := b.want(200, accessCalls+"Me", "{}")
	for _, has := range []string{`"username":"admin"`, `"standard_password":true`, `"my_role":"owner"`} {
		if !strings.Contains(strings.ReplaceAll(me, " ", ""), has) {
			t.Errorf("%s is not in %s", has, me)
		}
	}
	set := accessCalls + "SetPassword"
	b.want(400, set, `{"tenant": "default", "password": "new", "currentPassword": "wrong"}`)
	b.want(400, set, `{"tenant": "default", "currentPassword": "admin"}`)
	b.want(200, set, `{"tenant": "default", "password": "new", "currentPassword": "admin"}`)
	b.want(200, accessCalls+"Me", "{}")
	other.want(401, accessCalls+"Me", "{}")
	other.want(401, "/sign-in", signIn("admin", "admin"))
	other.want(204, "/sign-in", signIn("admin", "new"))
	if w := b.ways(); !strings.Contains(w, `"standard":false`) {
		t.Errorf("the ways in after the change: %s", w)
	}
	other.want(204, "/sign-out", "")
	other.want(401, accessCalls+"Me", "{}")
}

// TestAPasswordGoesWithACall checks agents and scripts can send the username and password, also to the tools.
func TestAPasswordGoesWithACall(t *testing.T) {
	b := house(t, server.Options{})
	list := `{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}`
	accept := []string{"Accept", "application/json, text/event-stream"}
	for want, basic := range map[int]string{200: "Basic YWRtaW46YWRtaW4=", 401: "Basic YWRtaW46bm8="} {
		b.want(want, accessCalls+"Me", "{}", "Authorization", basic)
		b.want(want, "/mcp", list, append(accept, "Authorization", basic)...)
	}
	b.want(403, accessCalls+"Me", "{}", "Authorization", "Basic YWRtaW46YWRtaW4=", "Sec-Fetch-Site", "cross-site")
}

// TestPeopleWithPasswords checks who may give whom a password.
func TestPeopleWithPasswords(t *testing.T) {
	b := house(t, server.Options{})
	b.want(204, "/sign-in", signIn("admin", "admin"))
	add := accessCalls + "AddMember"
	ann := b.want(200, add, `{"tenant": "default", "name": "Ann", "role": "admin", "username": "Ann", "password": "a"}`)
	if strings.Contains(ann, "argus_") || !strings.Contains(ann, `"username"`) {
		t.Errorf("Ann was added as %s", ann)
	}
	b.want(200, add, `{"tenant": "default", "name": "Bob", "role": "viewer", "username": "bob", "password": "b"}`)
	b.want(409, add, `{"tenant": "default", "name": "Cat", "role": "viewer", "username": "bob", "password": "c"}`)
	b.want(400, add, `{"tenant": "default", "name": "Cat", "role": "viewer", "username": "cat"}`)
	b.want(400, add, `{"tenant": "default", "name": "Bot", "kind": "agent", "role": "viewer", "username": "bot",
		"password": "c"}`)
	ids := idsByUsername(t, b.want(200, accessCalls+"ListMembers", `{"tenant": "default"}`))
	set := func(by *browser, status int, user, password string) {
		t.Helper()
		by.want(status, accessCalls+"SetPassword",
			`{"tenant": "default", "userId": "`+ids[user]+`", "password": "`+password+`"}`)
	}
	her, him := b.another(), b.another()
	her.want(204, "/sign-in", signIn("ann", "a"))
	him.want(204, "/sign-in", signIn("bob", "b"))
	set(him, 403, "ann", "x")
	set(her, 403, "admin", "x")
	set(her, 200, "bob", "b2")
	him.want(401, accessCalls+"Me", "{}")
	him.want(204, "/sign-in", signIn("bob", "b2"))
	b.want(200, accessCalls+"CreateWorkspace", `{"name": "Other"}`)
	set(b, 200, "ann", "a2")
	her.want(401, "/sign-in", signIn("ann", "a"))
}

// idsByUsername reads who has which username from a list of members.
func idsByUsername(t *testing.T, members string) map[string]string {
	t.Helper()
	var in struct {
		Members []struct {
			Username string
			User     struct{ ID string }
		}
	}
	if err := json.Unmarshal([]byte(members), &in); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, m := range in.Members {
		out[m.Username] = m.User.ID
	}
	return out
}

// TestGuessingIsSlow checks a username has to wait after many wrong passwords, with the right one too, and nobody else
// with it: neither other people nor a browser that is signed in already.
func TestGuessingIsSlow(t *testing.T) {
	b := house(t, server.Options{})
	in := b.another()
	in.want(204, "/sign-in", signIn("admin", "admin"))
	b.want(200, accessCalls+"Me", "{}", "Authorization", "Basic YWRtaW46YWRtaW4=")
	done := make(chan int, 21)
	for range 21 {
		go func() {
			code, _ := b.another().send("/sign-in", signIn("admin", "wrong"))
			done <- code
		}()
	}
	codes := map[int]int{}
	for range 21 {
		codes[<-done]++
	}
	if codes[401] != 20 || codes[429] != 1 {
		t.Errorf("wrong passwords were answered with %v", codes)
	}
	for _, path := range []string{accessCalls + "Me", "/mcp"} {
		req, _ := http.NewRequest(http.MethodPost, b.base+path, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		req.SetBasicAuth("admin", "wrong")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusTooManyRequests {
			t.Errorf("one more wrong password at %s was answered with %d", path, res.StatusCode)
		}
	}
	b.want(429, accessCalls+"Me", "{}", "Authorization", "Basic YWRtaW46YWRtaW4=")
	b.want(429, "/sign-in", signIn("admin", "admin"))
	in.want(200, accessCalls+"Me", "{}")
	in.want(200, accessCalls+"AddMember",
		`{"tenant": "default", "name": "Dana", "role": "editor", "username": "dana", "password": "tulip"}`)
	b.another().want(204, "/sign-in", signIn("dana", "tulip"))
}

// TestAnInstallationWithATokenDoesNotOpenWithAdmin checks the API token is the first password, also for an account that
// was made before there was one.
func TestAnInstallationWithATokenDoesNotOpenWithAdmin(t *testing.T) {
	b := house(t, server.Options{Token: "long-secret"})
	b.want(401, "/sign-in", signIn("admin", "admin"))
	b.want(204, "/sign-in", signIn("admin", "long-secret"))
	b.want(200, accessCalls+"Me", "{}", "Authorization", "Bearer long-secret")
	s := open(t, "memory://"+t.Name()+"later", server.Options{Passwords: true})
	if still, err := s.FirstAdmin(t.Context()); err != nil || !still {
		t.Fatalf("a new installation: %v %v", still, err)
	}
	s = open(t, "memory://"+t.Name()+"later", server.Options{Passwords: true, Token: "long-secret"})
	if still, err := s.FirstAdmin(t.Context()); err != nil || still {
		t.Fatalf("with a token it still opens with admin: %v %v", still, err)
	}
}

// TestWhoSignedInIsWhoActs checks that a header cannot name another author for somebody who signed in, nor keep them
// from what is their own, in the first workspace and in one they made.
func TestWhoSignedInIsWhoActs(t *testing.T) {
	b := house(t, server.Options{})
	b.want(204, "/sign-in", signIn("admin", "admin"))
	b.want(200, accessCalls+"CreateWorkspace", `{"name": "Fourth"}`)
	for _, tenant := range []string{"default", "fourth"} {
		head := []string{"x-argus-tenant", tenant, "x-argus-actor", "reviewer"}
		for _, call := range []string{"argus.review.v1.TeamService/Pulse", "argus.review.v1.TeamService/GetInbox",
			"argus.alerts.v1.AlertsService/Count", "argus.alerts.v1.AlertsService/ListAlerts",
			"argus.alerts.v1.AlertsService/GetPrefs"} {
			b.want(200, "/"+call, "{}", head...)
		}
		b.want(403, "/argus.alerts.v1.AlertsService/ListAlerts", `{"member": "reviewer"}`, head...)
		me := b.want(200, "/argus.review.v1.TeamService/GetMe", "{}", head...)
		if !strings.Contains(me, `"name":"admin"`) || !strings.Contains(me, `"member":true`) {
			t.Errorf("in %s they are %.200s", tenant, me)
		}
		b.want(200, "/argus.registry.v1.OntologyService/EditOntology",
			`{"ops": [{"op": "add_class", "label": "Probe"}]}`, head...)
		if v := b.want(200, "/argus.registry.v1.OntologyService/ListVersions", "{}", head...); !strings.Contains(v,
			`"author":"admin"`) || strings.Contains(v, "reviewer") {
			t.Errorf("in %s the change is by %.300s", tenant, v)
		}
	}
}

// TestAHostWithoutPasswordsHasNone checks a host that embeds core never opens with admin unless it asks for passwords.
func TestAHostWithoutPasswordsHasNone(t *testing.T) {
	ts := httptest.NewServer(open(t, "memory://"+t.Name(), server.Options{Token: "root"}).Handler())
	defer ts.Close()
	b := (&browser{T: t, base: ts.URL}).another()
	b.want(404, "/sign-in", signIn("admin", "admin"))
	b.want(401, accessCalls+"Me", "{}", "Authorization", "Basic YWRtaW46YWRtaW4=")
	b.want(200, accessCalls+"Me", "{}", "Authorization", "Bearer root")
	b.want(400, accessCalls+"SetPassword", `{"tenant": "default", "password": "x"}`, "Authorization", "Bearer root")
	if w := b.ways(); !strings.Contains(w, `"passwords":false,"standard":false`) {
		t.Errorf("the ways in: %s", w)
	}
}

// TestTheFirstPasswordNeedsAnAddressOfItsOwn has the page of a site whose name leads to this machine try the password
// that every new installation starts with. Another password works at any name.
func TestTheFirstPasswordNeedsAnAddressOfItsOwn(t *testing.T) {
	b := house(t, server.Options{Config: server.Config{SignIn: server.SignIn{PublicURL: "https://argus.example.org"}}})
	at := func(host, password string) (int, int) {
		ask := func(path, body string, basic bool) int {
			r, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, b.base+path, strings.NewReader(body))
			r.Host = host
			r.Header.Set("Content-Type", "application/json")
			if basic {
				r.SetBasicAuth("admin", password)
			}
			resp, err := http.DefaultClient.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			return resp.StatusCode
		}
		return ask("/sign-in", signIn("admin", password), false), ask(accessCalls+"Me", "{}", true)
	}
	for host, open := range map[string]bool{"evil.example.com:8080": false, "evil.example.com.": false,
		"127.0.0.1.nip.io": false, "localhost:8080": true, "127.0.0.1:8080": true, "[::1]:8080": true, "argus": true,
		"mac.local:8080": true, "Argus.Example.org": true} {
		page, call := at(host, "admin")
		if want := map[bool][2]int{true: {204, 200}, false: {403, 403}}[open]; [2]int{page, call} != want {
			t.Errorf("admin at %s: %d and %d, want %v", host, page, call, want)
		}
	}
	b.want(204, "/sign-in", signIn("admin", "admin"))
	b.want(200, accessCalls+"SetPassword", `{"tenant": "default", "password": "new", "currentPassword": "admin"}`)
	if page, call := at("evil.example.com", "new"); page != 204 || call != 200 {
		t.Errorf("a password of one's own at another name: %d and %d", page, call)
	}
}

// Tests of who may make calls over the domains' contracts, and what they reach.

// post sends JSON as somebody and returns the status and the body.
func post(t *testing.T, url, token, actor, body string) (int, string) {
	t.Helper()
	r, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("x-argus-actor", actor)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(b)
}

// newcomer is somebody to add to a workspace: their name, their role in it, and their role on its default namespace.
type newcomer struct{ name, role, here string }

// crew adds people who sign in with tokens to a workspace, as somebody who may, and returns the token of each.
func crew(t *testing.T, base, token, tenant string, who ...newcomer) map[string]string {
	t.Helper()
	tokens := map[string]string{}
	for _, n := range who {
		body := map[string]any{"tenant": tenant, "name": n.name, "role": n.role}
		if n.here != "" {
			body["grants"] = []any{map[string]any{"namespace": "default", "role": n.here}}
		}
		b, _ := json.Marshal(body)
		code, says := post(t, base+"/argus.access.v1.AccessService/AddMember", token, "", string(b))
		var made struct{ Token string }
		if err := json.Unmarshal([]byte(says), &made); err != nil || code != http.StatusOK || made.Token == "" {
			t.Fatalf("adding %s: %d %s (%v)", n.name, code, says, err)
		}
		tokens[n.name] = made.Token
	}
	return tokens
}

// TestRPCRules checks that a call needs a token, and that a viewer reads and does not change the ontology, both with a
// token of their own and when whoever runs the program acts for them.
func TestRPCRules(t *testing.T) {
	ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{Token: "secret"}).Handler())
	defer ts.Close()
	tokens := crew(t, ts.URL, "secret", "default", newcomer{"Ada", "admin", ""}, newcomer{"Vic", "viewer", ""})
	add := `{"statements": [{"partOf": {"part": "Piston", "whole": "Engine"}}]}`
	ask := `{"part": "Piston", "whole": "Engine"}`
	for _, c := range []struct {
		method, token, actor, body string
		code                       int
		want                       string
	}{
		{"Assert", "", "Ada", add, http.StatusUnauthorized, "sign in"},
		{"IsPartOf", "wrong", "Ada", ask, http.StatusUnauthorized, "sign in"},
		{"Assert", "secret", "Vic", add, http.StatusForbidden, "Edit the ontology"},
		{"Assert", tokens["Vic"], "Ada", add, http.StatusForbidden, "Edit the ontology"},
		{"Assert", tokens["Ada"], "Vic", add, http.StatusOK, `"committed":true`},
		{"IsPartOf", "secret", "Vic", ask, http.StatusOK, "TRUTH_YES"},
		{"IsPartOf", tokens["Vic"], "", ask, http.StatusOK, "TRUTH_YES"},
	} {
		code, b := post(t, ts.URL+"/argus.reasoner.v1.ReasonerService/"+c.method, c.token, c.actor, c.body)
		if code != c.code || !strings.Contains(strings.ReplaceAll(b, " ", ""), strings.ReplaceAll(c.want, " ", "")) {
			t.Errorf("%s as %s: %d %s", c.method, c.actor, code, b)
		}
	}
}

// TestSuggestingNeedsItsOwnRight checks that a caller who may only read runs the reading tools and not the others.
func TestSuggestingNeedsItsOwnRight(t *testing.T) {
	ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{}).Handler())
	defer ts.Close()
	vic := crew(t, ts.URL, "", "default", newcomer{"Vic", "viewer", ""})["Vic"]
	for tool, want := range map[string]int{"suggest_fact": 403, "report_wrong_answer": 403, "suggestion_status": 200} {
		code, b := post(t, ts.URL+"/argus.ask.v1.AskService/CallTool", vic, "",
			`{"name": "`+tool+`", "argumentsJson": "{}"}`)
		if code != want || want == 403 && !strings.Contains(b, "Suggest facts") {
			t.Errorf("%s: %d %s", tool, code, b)
		}
	}
}

// TestToolsNeedTheToken checks that the agent tools at /mcp ask for the token that the calls over contracts ask for.
func TestToolsNeedTheToken(t *testing.T) {
	s := open(t, dbtest.Database(t), server.Options{Token: "secret"})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	for token, want := range map[string]int{"": 401, "wrong": 401, "secret": 200} {
		code, b := tools(t, ts.URL, token)
		if code != want || (want == 200) != strings.Contains(b, "ask_graph") {
			t.Errorf("token %q: %d %.200s", token, code, b)
		}
	}
}

// TestToolsNeedAMember checks that /mcp is for members when the workbench is.
func TestToolsNeedAMember(t *testing.T) {
	url := dbtest.Database(t)
	ts := httptest.NewServer(open(t, url, server.Options{}).Handler())
	defer ts.Close()
	ada := crew(t, ts.URL, "", "default", newcomer{"Ada", "member", ""})["Ada"]
	shut := httptest.NewServer(open(t, url, server.Options{Token: "root"}).Handler())
	defer shut.Close()
	for token, want := range map[string]int{"": 401, "wrong": 401, ada: 200} {
		if code, b := tools(t, shut.URL, token); code != want {
			t.Errorf("token %q: %d %.200s", token, code, b)
		}
	}
}

// tools asks /mcp for the list of the tools.
func tools(t *testing.T, base, token string) (int, string) {
	t.Helper()
	r, err := http.NewRequest(http.MethodPost, base+"/mcp",
		strings.NewReader(`{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": {}}`))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(b)
}

// TestWhoMayMoveTheClock checks that a viewer scans for alerts and does not do so as of another day.
func TestWhoMayMoveTheClock(t *testing.T) {
	s := open(t, dbtest.Database(t), server.Options{})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	crew(t, ts.URL, "", "default", newcomer{"Ada", "admin", ""}, newcomer{"Vic", "viewer", ""})
	for _, c := range []struct {
		path, actor, body string
		code              int
	}{
		{"/argus.alerts.v1.AlertsService/Scan", "Vic", `{}`, 200},
		{"/argus.alerts.v1.AlertsService/Scan", "Vic", `{"today": "2099-01-01"}`, 403},
		{"/argus.alerts.v1.AlertsService/Scan", "Vic", `{"since": "2000-01-01"}`, 403},
		{"/argus.alerts.v1.AlertsService/Scan", "Ada", `{"today": "2099-01-01"}`, 200},
	} {
		if code, b := post(t, ts.URL+c.path, "", c.actor, c.body); code != c.code {
			t.Errorf("%s %s as %s: %d %s", c.path, c.body, c.actor, code, b)
		}
	}
}

// TestWhoseAlertsACallReaches calls the contract of alerts with tokens of members and with that of whoever runs the
// program. A name in the message counts only for the last.
func TestWhoseAlertsACallReaches(t *testing.T) {
	ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{Token: "secret"}).Handler())
	defer ts.Close()
	tokens := crew(t, ts.URL, "secret", "default", newcomer{"Ada", "viewer", ""}, newcomer{"Vic", "viewer", ""})
	for _, c := range []struct {
		token, body string
		code        int
	}{
		{tokens["Vic"], `{"member": "Ada"}`, 403},
		{tokens["Ada"], `{"member": "Vic"}`, 403},
		{tokens["Vic"], `{"member": "vic"}`, 200},
		{tokens["Vic"], `{}`, 200},
		{"secret", `{"member": "Ada"}`, 200},
		{"", `{"member": "Ada"}`, 401},
	} {
		code, b := post(t, ts.URL+"/argus.alerts.v1.AlertsService/ListAlerts", c.token, "", c.body)
		if code != c.code || code == 200 && !strings.Contains(b, `"member":true`) {
			t.Errorf("%s: %d %s, want %d", c.body, code, b, c.code)
		}
	}
}

// send posts JSON with headers and returns the status and the body.
func send(t *testing.T, url, body string, headers map[string]string) (int, string) {
	t.Helper()
	r, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(b)
}

// TestACallStaysWhereItsCallerWasChecked calls with a role on one namespace, and names another namespace in every place
// that a request has for it.
func TestACallStaysWhereItsCallerWasChecked(t *testing.T) {
	ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{Token: "secret"}).Handler())
	defer ts.Close()
	tokens := crew(t, ts.URL, "secret", "default", newcomer{"Ada", "member", "admin"},
		newcomer{"Vic", "member", "editor"})
	const prefs, sets = "/argus.alerts.v1.AlertsService/PutPrefs", "/argus.registry.v1.RegistryService/ListChangeSets"
	const run = "/argus.answertests.v1.AnswerTestsService/StartRun"
	const edit = "/argus.registry.v1.OntologyService/EditOntology"
	ada, here := `"member": "Ada", "soonDays": 30`, `"scope": {"tenant": "default", "namespace": "default"}`
	for _, c := range []struct {
		what, path, body string
		headers          map[string]string
		code             int
	}{
		{"an empty namespace", prefs, `{` + here + `}`, map[string]string{"Argus-Namespace": "empty"}, 403},
		{"an empty namespace", sets, `{` + here + `}`, map[string]string{"Argus-Namespace": "empty"}, 403},
		{"an empty namespace alone", sets, `{"scope": {"namespace": "default"}}`,
			map[string]string{"Argus-Namespace": "empty"}, 403},
		{"another workspace", sets, `{` + here + `}`, map[string]string{"Argus-Tenant": "other"}, 403},
		{"a run elsewhere", run, `{"namespace": "empty", "datasetId": "x"}`, nil, 403},
		{"as Ada", prefs + "?ns=empty", `{` + ada + `}`, nil, 403},
		{"another in the message", sets, `{"scope": {"namespace": "empty"}}`, nil, 403},
		{"an edit", edit, `{}`, map[string]string{"x-argus-namespace": "empty"}, 403},
		{"an edit, the other header", edit, `{}`, map[string]string{"Argus-Namespace": "empty"}, 403},
		{"the other header", sets, `{}`, map[string]string{"X-Argus-Namespace": "empty"}, 403},
		{"where they may", prefs, `{"soonDays": 5, ` + here + `}`, nil, 200},
		{"where they may", sets, `{` + here + `}`, nil, 200},
	} {
		head := map[string]string{"Authorization": "Bearer " + tokens["Vic"]}
		maps.Copy(head, c.headers)
		if code, b := send(t, ts.URL+c.path, c.body, head); code != c.code {
			t.Errorf("%s, %s %s: %d %s, want %d", c.what, c.path, c.body, code, b, c.code)
		}
	}
	for _, c := range []struct {
		path, cookie string
		code         int
	}{{"", "", 200}, {"?ns=empty", "", 403}, {"", "argus_ns=empty", 403}} {
		r, err := http.NewRequest(http.MethodGet, ts.URL+"/ontology/export"+c.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+tokens["Vic"])
		r.Header.Set("Cookie", c.cookie)
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != c.code {
			t.Errorf("a file at %q with the cookie %q: %d, want %d", c.path, c.cookie, res.StatusCode, c.code)
		}
	}
	_, b := post(t, ts.URL+"/argus.alerts.v1.AlertsService/GetPrefs", tokens["Ada"], "", `{}`)
	if strings.Contains(b, `"soonDays":30`) {
		t.Errorf("Ada's preferences were changed: %s", b)
	}
	for path, body := range map[string]string{sets: `{"scope": {"namespace": "other"}}`,
		"/argus.namespaces.v1.NamespacesService/Clone": `{"scope": {"namespace": "other"},
			"targets": [{"name": "copy"}]}`,
	} {
		code, b := post(t, ts.URL+path, "secret", "", body)
		if code != 200 && !strings.Contains(b, "other has nothing in it to clone") {
			t.Errorf("whoever runs the program calls %s: %d %s", path, code, b)
		}
	}
}

// TestCallsAreBounded sends more than a call, a call with a file and a call of the agent tools may.
func TestCallsAreBounded(t *testing.T) {
	s := open(t, dbtest.Database(t), server.Options{})
	h := s.Handler()
	long := strings.Repeat("a", 33<<20)
	for _, c := range []struct {
		path, body string
		code       int
		want       string
	}{
		{"/argus.reasoner.v1.ReasonerService/IsPartOf", `{"part": "` + long + `"}`, 429, "resource_exhausted"},
		{"/argus.ingest.v1.IngestService/Parse", `{"filename": "a.xyz", "data": "` + long + `"}`, 400, "xyz"},
		{"/argus.ingest.v1.IngestService/Parse", `{"filename": "` + long + long + long + long + `"}`, 429,
			"resource_exhausted"},
		{"/mcp", `{"jsonrpc": "` + long[:5<<20] + `"}`, 413, ""},
	} {
		r := httptest.NewRequest(http.MethodPost, c.path, strings.NewReader(c.body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s with %d bytes: %d %.200s", c.path, len(c.body), w.Code, w.Body)
		}
	}
}

// TestPeopleOverTheAPI: whoever runs the program manages people with a call, and an agent it made does what its role
// allows with the same calls. A set API token is asked for.
func TestPeopleOverTheAPI(t *testing.T) {
	for _, c := range []struct {
		name, token string
		nobody      int
	}{{"open", "", http.StatusOK}, {"token", "tok", http.StatusUnauthorized}} {
		t.Run(c.name, func(t *testing.T) {
			ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{Token: c.token}).Handler())
			defer ts.Close()
			ask := func(method, token, body string) (int, map[string]any) {
				req, err := http.NewRequest(http.MethodPost, ts.URL+"/argus.access.v1.AccessService/"+method,
					strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Content-Type", "application/json")
				if token != "" {
					req.Header.Set("Authorization", "Bearer "+token)
				}
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = res.Body.Close() }()
				out := map[string]any{}
				_ = json.NewDecoder(res.Body).Decode(&out)
				return res.StatusCode, out
			}
			if code, out := ask("Me", "", "{}"); code != c.nobody {
				t.Fatalf("a call without a token gets %d %v", code, out)
			}
			code, out := ask("AddMember", c.token,
				`{"tenant":"default","name":"Reader","kind":"agent","role":"viewer"}`)
			agent, _ := out["token"].(string)
			if code != http.StatusOK || agent == "" {
				t.Fatalf("adding an agent gets %d %v", code, out)
			}
			if code, out = ask("ListMembers", agent, `{"tenant":"default"}`); code != http.StatusOK {
				t.Errorf("the agent reads people: %d %v", code, out)
			}
			if code, out = ask("CreateTeam", agent,
				`{"tenant":"default","name":"Mine"}`); code != http.StatusForbidden {
				t.Errorf("a reading agent makes a team: %d %v", code, out)
			}
		})
	}
}

// Tests of which namespaces a database knows of: the ones somebody wrote into and not the ones somebody only named, all
// of them gone with their workspace, and none taken over by a clone.

// look answers a GET of somebody in a namespace.
func look(t *testing.T, url, token, namespace string) (int, string) {
	t.Helper()
	r, err := http.NewRequest(http.MethodPost, url, strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("x-argus-namespace", namespace)
	w := httptest.NewRecorder()
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if err := res.Write(w); err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, w.Body.String()
}

// soon waits until something is so.
func soon(t *testing.T, what string, is func() bool) {
	t.Helper()
	for range 200 {
		if is() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("it never came to this: " + what)
}

// TestADeletedWorkspaceLeavesNothing writes into namespaces that nobody made, over a route and over a call. The next
// workspace of the same key finds nothing of it.
func TestADeletedWorkspaceLeavesNothing(t *testing.T) {
	s := open(t, dbtest.Database(t), server.Options{Token: "root", Config: config.Config{NoSample: true}})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	go func() { _ = s.Work(t.Context()) }()
	owner := func() string {
		soon(t, "the key is free", func() bool {
			code, _ := post(t, ts.URL+accessCalls+"CreateWorkspace", "root", "", `{"name": "Acme"}`)
			return code == http.StatusOK
		})
		return crew(t, ts.URL, "root", "acme", newcomer{"Ada", "owner", ""})["Ada"]
	}
	const route, call = "/argus.registry.v1.OntologyService/GetDocument",
		"/argus.reasoner.v1.ReasonerService/ListStatements"
	asked := func(token string) string {
		_, found := look(t, ts.URL+route, token, "hidden")
		_, more := send(t, ts.URL+call, `{}`, map[string]string{"Authorization": "Bearer " + token,
			"Argus-Namespace": "called"})
		return found + more
	}
	ada := owner()
	if code, b := send(t, ts.URL+"/argus.registry.v1.OntologyService/EditOntology",
		`{"ops": [{"op": "add_class", "name": "TopSecret",
		"label": "TopSecret", "definition": "Something only Acme knows."}]}`, map[string]string{
			"Authorization": "Bearer " + ada, "x-argus-namespace": "hidden"}); code != http.StatusOK {
		t.Fatal(code, b)
	}
	if code, b := send(t, ts.URL+"/argus.reasoner.v1.ReasonerService/Assert",
		`{"statements": [{"partOf": {"part": "Piston", "whole": "Engine"}}]}`, map[string]string{
			"Authorization": "Bearer " + ada, "Argus-Namespace": "called"}); code != http.StatusOK {
		t.Fatal(code, b)
	}
	if found := asked(ada); !strings.Contains(found, "TopSecret") || !strings.Contains(found, "Piston") {
		t.Fatalf("it was not written: %s", found)
	}
	if code, b := post(t, ts.URL+accessCalls+"DeleteWorkspace", "root", "",
		`{"tenant": "acme", "confirm": "acme"}`); code != http.StatusOK {
		t.Fatal(code, b)
	}
	if found := asked(owner()); strings.Contains(found, "TopSecret") || strings.Contains(found, "Piston") {
		t.Errorf("the next owner of the key reads what the last one wrote: %s", found)
	}
}

// TestReadersLeaveNoScopes reads in namespaces that nobody made.
func TestReadersLeaveNoScopes(t *testing.T) {
	s := open(t, dbtest.Database(t), server.Options{Token: "root"})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	vic := crew(t, ts.URL, "root", "default", newcomer{"Vic", "viewer", ""})["Vic"]
	before, err := s.Scopes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for i := range 10 {
		if code, b := look(t, ts.URL+"/argus.review.v1.TeamService/GetMe", vic,
			fmt.Sprint("junk", i)); code != http.StatusOK {
			t.Fatal(code, b)
		}
		if code, b := send(t, ts.URL+"/argus.search.v1.SearchService/Search", `{"query": "x"}`, map[string]string{
			"Authorization": "Bearer " + vic, "Argus-Namespace": fmt.Sprint("trash", i)}); code != http.StatusOK {
			t.Fatal(code, b)
		}
	}
	after, err := s.Scopes(t.Context())
	if err != nil || len(after) > len(before)+1 {
		t.Errorf("a viewer left %d scopes, before there were %d (%v)", len(after), len(before), err)
	}
}

// TestOnlyWhatIsThere sends the header of the workbench, which lets a request into no namespace that nobody made.
// Without it a read finds nothing there and a write makes it, and then the header lets everybody in.
func TestOnlyWhatIsThere(t *testing.T) {
	ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{Token: "root"}).Handler())
	defer ts.Close()
	who := crew(t, ts.URL, "root", "default", newcomer{"Vic", "viewer", ""}, newcomer{"Eve", "editor", ""})
	const read = "/argus.registry.v1.OntologyService/GetDocument"
	const write = "/argus.registry.v1.OntologyService/EditOntology"
	const thing = `{"ops": [{"op": "add_class", "label": "Thing"}]}`
	want := func(name, path, body, there string, code int) {
		t.Helper()
		got, b := send(t, ts.URL+path, body, map[string]string{"Authorization": "Bearer " + who[name],
			"x-argus-namespace": "ghost", "x-argus-only-there": there})
		if got != code || code == http.StatusNotFound && !strings.Contains(b, "the namespace ghost is not here") {
			t.Errorf("%s at %s with %q: %d %s", name, path, there, got, b)
		}
	}
	for _, name := range []string{"Vic", "Eve"} {
		want(name, read, `{}`, "1", http.StatusNotFound)
		want(name, read, `{}`, "", http.StatusOK)
		want(name, "/argus.review.v1.TeamService/Pulse", `{"route": "#/overview"}`, "1", http.StatusNotFound)
		want(name, "/argus.namespaces.v1.NamespacesService/List", `{}`, "1", http.StatusOK)
	}
	want("Eve", write, thing, "1", http.StatusNotFound)
	want("Eve", "/ui/uploads?name=a.md", "Ada runs billing.", "1", http.StatusNotFound)
	want("Eve", write, thing, "", http.StatusOK)
	want("Vic", read, `{}`, "1", http.StatusOK)
}

// TestAViewerMakesNoNamespace says which screen is open, comments and watches in a namespace that nobody made. An
// editor makes it by writing there, and then the viewer may comment in it.
func TestAViewerMakesNoNamespace(t *testing.T) {
	s := open(t, dbtest.Database(t), server.Options{Token: "root"})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	who := crew(t, ts.URL, "root", "default", newcomer{"Vic", "viewer", ""}, newcomer{"Eve", "editor", ""})
	in := func(name string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + who[name], "x-argus-namespace": "junk"}
	}
	const comment = `{"target_kind": "class", "target_id": "cls_thing", "body": "What is it?"}`
	want := func(name, path, body string, code int) {
		t.Helper()
		if got, b := send(t, ts.URL+path, body, in(name)); got != code {
			t.Fatalf("%s at %s: %d %s", name, path, got, b)
		}
	}
	made := func() bool {
		all, err := s.Scopes(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(all, func(sc scope.Scope) bool { return sc.Namespace == "junk" })
	}
	want("Vic", "/argus.review.v1.TeamService/Pulse", `{"route": "#/overview"}`, http.StatusOK)
	want("Eve", "/argus.review.v1.TeamService/Pulse", `{"route": "#/overview"}`, http.StatusOK)
	want("Vic", "/argus.review.v1.TeamService/AddComment", comment, http.StatusNotFound)
	want("Vic", "/argus.alerts.v1.AlertsService/Watch",
		`{"watch": {"target_kind": "class", "target_id": "cls_thing"}}`, http.StatusNotFound)
	if made() {
		t.Error("a viewer made a namespace")
	}
	want("Eve", "/argus.registry.v1.OntologyService/EditOntology",
		`{"ops": [{"op": "add_class", "id": "cls_thing", "label": "Thing"}]}`, http.StatusOK)
	want("Vic", "/argus.review.v1.TeamService/AddComment", comment, http.StatusOK)
	if !made() {
		t.Error("the namespace of an editor is not known")
	}
}

// TestWhoDeletesANamespace has everybody try who may not: the roles below an owner's, and somebody whose role is on
// that namespace only. The owner may, and the job of the server erases it.
func TestWhoDeletesANamespace(t *testing.T) {
	s := open(t, dbtest.Database(t), server.Options{Token: "root"})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	go func() { _ = s.Work(t.Context()) }()
	who := crew(t, ts.URL, "root", "default", newcomer{"Olga", "owner", ""}, newcomer{"Ada", "admin", ""},
		newcomer{"Eve", "editor", ""}, newcomer{"Vic", "viewer", ""})
	const calls = "/argus.namespaces.v1.NamespacesService/"
	if code, b := post(t, ts.URL+calls+"Create", who["Olga"], "", `{"name": "claims"}`); code != http.StatusOK {
		t.Fatal(code, b)
	}
	_, says := post(t, ts.URL+accessCalls+"AddMember", "root", "", `{"tenant": "default", "name": "Ben",
		"role": "member", "grants": [{"namespace": "claims", "role": "editor"}]}`)
	_, ben, _ := strings.Cut(says, `"token":"`)
	who["Ben"], _, _ = strings.Cut(ben, `"`)
	remove := func(name string) (int, string) {
		return send(t, ts.URL+calls+"Delete", `{"name": "claims", "confirm": "claims"}`,
			map[string]string{"Authorization": "Bearer " + who[name], "x-argus-namespace": "claims"})
	}
	for _, name := range []string{"Ada", "Eve", "Vic", "Ben"} {
		if code, b := remove(name); code != http.StatusForbidden || !strings.Contains(b, "Delete the workspace") {
			t.Errorf("%s got %d %s", name, code, b)
		}
	}
	listed := func() string { _, b := post(t, ts.URL+calls+"List", who["Olga"], "", `{}`); return b }
	if !strings.Contains(listed(), `"name":"claims"`) {
		t.Fatal("somebody without the right deleted it")
	}
	if code, b := remove("Olga"); code != http.StatusOK {
		t.Fatal(code, b)
	}
	soon(t, "it is erased", func() bool { return !strings.Contains(listed(), `"name":"claims"`) })
	if code, b := send(t, ts.URL+"/argus.knowledge.v1.KnowledgeService/ListFacts", `{}`, map[string]string{
		"Authorization": "Bearer " + who["Ben"], "x-argus-namespace": "claims"}); code < http.StatusBadRequest {
		t.Errorf("whoever had a role on it got %d %s", code, b)
	}
	if code, b := post(t, ts.URL+accessCalls+"ListAudit", who["Olga"], "", `{"tenant": "default"}`); code != 200 ||
		!strings.Contains(b, "deleted the namespace claims") {
		t.Errorf("the access log says %d %s", code, b)
	}
}

// TestReadingLeavesNoRows looks at the alerts and searches in a namespace that nobody made, and then finds nothing of
// it in the tables that keep how far a read came.
func TestReadingLeavesNoRows(t *testing.T) {
	url := dbtest.Database(t)
	ts := httptest.NewServer(open(t, url, server.Options{Token: "root"}).Handler())
	defer ts.Close()
	eve := crew(t, ts.URL, "root", "default", newcomer{"Eve", "editor", ""})["Eve"]
	for call, body := range map[string]string{"argus.search.v1.SearchService/Search": `{"query": "Acme"}`,
		"argus.alerts.v1.AlertsService/ListAlerts": `{}`} {
		if code, b := send(t, ts.URL+"/"+call, body, map[string]string{
			"Authorization": "Bearer " + eve, "Argus-Namespace": "hidden"}); code != http.StatusOK {
			t.Fatal(call, code, b)
		}
	}
	hidden := scope.Scope{Tenant: "default", Namespace: "hidden"}
	for schema, tables := range map[string][]string{"alerts": {"kv", "versions"}, "search": {"kv"}} {
		d, err := db.Open(t.Context(), url, schema)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		for _, name := range tables {
			err := d.InTx(t.Context(), hidden, func(ctx context.Context, tx db.Tx) error {
				rows, err := tx.Select(ctx, &db.Table{Name: name}, db.Query{Cols: []string{"namespace"}})
				if len(rows) > 0 {
					t.Errorf("%d rows in %s of %s", len(rows), name, schema)
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
}

// TestACloneTakesNoNamespace clones into an empty namespace of somebody else.
func TestACloneTakesNoNamespace(t *testing.T) {
	ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{Token: "root"}).Handler())
	defer ts.Close()
	for _, name := range []string{"calls", "board"} {
		if code, b := post(t, ts.URL+"/argus.namespaces.v1.NamespacesService/Create", "root", "",
			`{"name": "`+name+`"}`); code != http.StatusOK {
			t.Fatal(code, b)
		}
	}
	_, says := post(t, ts.URL+accessCalls+"AddMember", "root", "", `{"tenant": "default", "name": "Eve",
		"role": "member", "grants": [{"namespace": "calls", "role": "editor"}]}`)
	_, eve, _ := strings.Cut(says, `"token":"`)
	eve, _, _ = strings.Cut(eve, `"`)
	in := map[string]string{"Authorization": "Bearer " + eve, "x-argus-namespace": "calls"}
	if code, b := send(t, ts.URL+"/argus.registry.v1.OntologyService/EditOntology",
		`{"ops": [{"op": "add_class", "name": "Thing"}]}`,
		in); code != http.StatusOK {
		t.Fatal(code, b)
	}
	if code, b := send(t, ts.URL+"/argus.namespaces.v1.NamespacesService/Clone", `{"targets": [{"name": "board"}]}`,
		in); code != http.StatusBadRequest {
		t.Errorf("a clone into the namespace of somebody else gave %d %s", code, b)
	}
	if code, b := send(t, ts.URL+"/argus.namespaces.v1.NamespacesService/Clone", `{"targets": [{"name": "copy"}]}`,
		in); code != http.StatusOK {
		t.Errorf("a clone under a new name gave %d %s", code, b)
	}
}

// TestAProgramWelcomesWhoeverComesFirst loads the sample beside a new default namespace, once.
func TestAProgramWelcomesWhoeverComesFirst(t *testing.T) {
	s := open(t, dbtest.Database(t), server.Options{Token: "root"})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	for range 2 {
		if err := s.Welcome(t.Context(), "Ada"); err != nil {
			t.Fatal(err)
		}
	}
	_, found := send(t, ts.URL+"/argus.namespaces.v1.NamespacesService/List", `{}`,
		map[string]string{"Authorization": "Bearer root"})
	if strings.Count(found, `"name":"artemis-`) != 1 {
		t.Errorf("the namespaces are %s", found)
	}
}

// Tests of core as a library, from outside its package: what a platform plugs in is used, scopes stay apart, a
// shared index is followed by several processes, and an agent can call the tools over MCP.

// page is a small file the rules can read.
const page = "# Acme Corp\n\n| Customer | Plan | Seats |\n| --- | --- | --- |\n| Acme Corp | Enterprise | 40 |\n" +
	"| Globex | Starter | 12 |\n| Initech | Enterprise | 25 |\n"

// shared is an index two processes use: core's own with a state kept beside it, counting full rebuilds.
type shared struct {
	*docs.LocalIndex
	mu       sync.Mutex
	states   map[string]search.State
	replaced int
}

// newShared makes an empty shared index.
func newShared() *shared {
	return &shared{LocalIndex: docs.NewLocalIndex(), states: map[string]search.State{}}
}

// Name is shared.
func (s *shared) Name() string { return "shared" }

// Replace counts and passes on.
func (s *shared) Replace(ctx context.Context, sc search.Scope, kind string, docs []search.Doc) error {
	s.mu.Lock()
	s.replaced++
	s.mu.Unlock()
	return s.LocalIndex.Replace(ctx, sc, kind, docs)
}

// State reads a scope's state.
func (s *shared) State(_ context.Context, sc search.Scope, layer string) (search.State, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.states[sc.Key()+layer]
	return st, ok, nil
}

// Keep writes a scope's state.
func (s *shared) Keep(_ context.Context, sc search.Scope, layer string, st search.State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.states[sc.Key()+layer] = st
	return nil
}

// open opens a server on a database.
func open(t *testing.T, url string, o server.Options) *server.Server {
	t.Helper()
	o.DatabaseURL, o.Config.Files = url, t.TempDir()
	s, err := server.Open(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// get answers a path in a tenant as JSON.
func get(t *testing.T, base, path, tenant string) (int, map[string]any, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, base+path, nil)
	if tenant != "" {
		req.Header.Set("Argus-Tenant", tenant)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	_ = json.Unmarshal(b, &out)
	return resp.StatusCode, out, resp.Header
}

// find searches for a customer as a tenant.
func find(t *testing.T, base, tenant string) (int, map[string]any) {
	t.Helper()
	head := map[string]string{}
	if tenant != "" {
		head["Argus-Tenant"] = tenant
	}
	code, b := send(t, base+"/argus.search.v1.SearchService/Search", `{"query": "globex"}`, head)
	out := map[string]any{}
	_ = json.Unmarshal([]byte(b), &out)
	return code, out
}

// results counts the results of a search answer.
func results(m map[string]any) int {
	l, _ := m["results"].([]any)
	return len(l)
}

// twoProcesses opens a worker and an API over one database and one shared index. The worker has read a file for the
// tenant acme and the relay has passed it on.
func twoProcesses(t *testing.T) (*server.Server, string, *shared) {
	t.Helper()
	ctx, url, ix := context.Background(), dbtest.Database(t), newShared()
	worker, api := open(t, url, server.Options{Index: ix}), open(t, url, server.Options{Index: ix})
	ts := httptest.NewServer(api.Handler())
	t.Cleanup(ts.Close)
	acme, _ := scope.New("acme", "")
	v, err := worker.ReadFile(ctx, acme, server.File{Name: "plans.md", Data: []byte(page), By: "ada"})
	if err != nil || v["status"] != "done" || v["doc_id"] == nil {
		t.Fatalf("upload %v %v", v, err)
	}
	n, lag, err := worker.RelayOnce(ctx)
	if err != nil || n == 0 || lag != 0 {
		t.Fatalf("the relay wrote %d documents, lag %v (%v)", n, lag, err)
	}
	return worker, ts.URL, ix
}

// TestSharedIndexIsTakenOver finds in one process what another indexed, without building the index again.
func TestSharedIndexIsTakenOver(t *testing.T) {
	_, url, ix := twoProcesses(t)
	before := ix.replaced
	code, found := find(t, url, "acme")
	if code != http.StatusOK || results(found) == 0 {
		t.Fatalf("acme finds nothing: %d %v", code, found)
	}
	if ix.replaced != before {
		t.Errorf("a new process rebuilt a current index (%d replacements)", ix.replaced-before)
	}
}

// TestTenantsStayApart checks that a second tenant finds nothing of the first, and which scopes a relay follows.
func TestTenantsStayApart(t *testing.T) {
	worker, url, _ := twoProcesses(t)
	if _, other := find(t, url, "umbrella"); results(other) != 0 {
		t.Fatalf("another tenant sees acme's documents: %v", other)
	}
	if ss, err := worker.Scopes(context.Background()); err != nil || len(ss) != 3 {
		t.Fatalf("scopes %v (%v), want default, acme and umbrella", ss, err)
	}
	if code, _ := find(t, url, "Not A Tenant"); code != http.StatusBadRequest {
		t.Errorf("a bad tenant name gave %d", code)
	}
}

// TestWhereSearchIs opens a database that keeps its search documents beside the data, and two that share another
// Postgres for them. Each finds what it holds and nothing of the others, and a new process on the same database goes on
// with the same documents.
func TestWhereSearchIs(t *testing.T) {
	dbtest.Server(t)
	shared := dbtest.Database(t)
	first, second := dbtest.Database(t), dbtest.Database(t)
	finds := func(url, in string) int {
		t.Helper()
		ts := httptest.NewServer(open(t, url, server.Options{Config: server.Config{SearchURL: in}}).Handler())
		defer ts.Close()
		_, ready, _ := get(t, ts.URL, "/readyz", "")
		code, found := find(t, ts.URL, "")
		if code != http.StatusOK || ready["search"] != "postgres" {
			t.Fatalf("search gave %d %v, ready %v", code, found, ready)
		}
		return results(found)
	}
	for _, in := range []string{"database://", shared} {
		o := server.Options{Config: server.Config{SearchURL: in}}
		v, err := open(t, first, o).ReadFile(t.Context(), scope.Default, server.File{Name: in + "plans.md",
			Data: []byte(page)})
		if err != nil || v["status"] != "done" {
			t.Fatalf("upload %v %v", v, err)
		}
		if finds(first, in) == 0 {
			t.Error("a second process on the database finds nothing")
		}
		if n := finds(second, in); n != 0 {
			t.Errorf("another database finds %d documents that are not its own", n)
		}
	}
}

// TestSearchThatDoesNotAnswer names what is missing at the start.
func TestSearchThatDoesNotAnswer(t *testing.T) {
	dbtest.Server(t)
	_, err := server.Open(t.Context(), server.Options{DatabaseURL: dbtest.Database(t),
		Config: server.Config{SearchURL: "postgres://argus:argus@127.0.0.1:1/argus?sslmode=disable"}})
	if err == nil || !strings.Contains(err.Error(), "search_url") {
		t.Fatalf("got %v", err)
	}
}

// TestGaugesCoverEveryScope counts a file read for a tenant that is not the default one.
func TestGaugesCoverEveryScope(t *testing.T) {
	worker, _, _ := twoProcesses(t)
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	if err := worker.Gauges(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := mem.Total("argus.kb.documents", nil); n != 1 {
		t.Errorf("%v documents, want 1", n)
	}
}

// TestRefusedFile tells a file core does not read from a failure.
func TestRefusedFile(t *testing.T) {
	s := open(t, dbtest.Database(t), server.Options{})
	_, err := s.ReadFile(context.Background(), scope.Default, server.File{Name: "a.exe", Data: []byte("MZ")})
	if !errors.Is(err, server.ErrRefused) {
		t.Fatalf("got %v", err)
	}
	if !server.Readable("a.PDF") || server.Readable("a.exe") || len(server.Supported()) == 0 {
		t.Error("the kinds of files core reads are wrong")
	}
}

// TestProbesWrapAndMCP checks readiness, the request id, the platform's wrapper around every route and an agent's
// session over HTTP.
func TestProbesWrapAndMCP(t *testing.T) {
	ctx := context.Background()
	var wrapped int
	var route string
	s := open(t, dbtest.Database(t), server.Options{Version: "1.2.3", AccessLog: true,
		Wrap: func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				wrapped++
				next.ServeHTTP(w, r)
				route = server.Route(r.Context())
			})
		}})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	code, ready, h := get(t, ts.URL, "/readyz", "")
	if code != http.StatusOK || ready["search"] != "in-process" || ready["version"] != "1.2.3" || wrapped != 1 ||
		len(h.Get(server.RequestID)) != 32 {
		t.Fatalf("ready %d %v, wrapped %d, headers %v", code, ready, wrapped, h)
	}
	if route != "/readyz" {
		t.Errorf("the wrapper saw the route %q", route)
	}
	c, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx,
		&mcp.StreamableClientTransport{Endpoint: ts.URL + "/mcp", DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	tools, err := c.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkTools(t, tools.Tools)
	res, err := c.CallTool(ctx, &mcp.CallToolParams{Name: "ask_graph", Arguments: map[string]any{
		"question": "Who uses Summit?"}})
	if err != nil || res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, `"citations"`) {
		t.Fatalf("answer %+v (%v)", res, err)
	}
	res, err = c.CallTool(ctx, &mcp.CallToolParams{Name: "fact_history", Arguments: map[string]any{"fact_id": "no"}})
	if err != nil || !res.IsError {
		t.Fatalf("a fact that does not exist: %+v (%v)", res, err)
	}
}

// checkTools checks how many tools an agent sees and which of them say that they do more than read.
func checkTools(t *testing.T, tools []*mcp.Tool) {
	t.Helper()
	var out []string
	for _, tl := range tools {
		if !tl.Annotations.ReadOnlyHint {
			out = append(out, tl.Name)
		}
	}
	slices.Sort(out)
	if len(tools) != 31 ||
		!slices.Equal(out, []string{"add_facts", "change_operation", "report_wrong_answer", "suggest_fact"}) {
		t.Errorf("%d tools, and these write: %v", len(tools), out)
	}
}

// listed is a document on the workbench.
type listed struct {
	Title    string
	Facts    int
	Entities int
}

// TestFactsAreReadFromAnotherDocumentStore gives core a document store that is not its own. The knowledge layer finds
// its documents, proposes an ontology and reads facts from them, and they show on the workbench.
func TestFactsAreReadFromAnotherDocumentStore(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	docs, ns := documents.NewMemory(), fmt.Sprintf("elsewhere-%d", time.Now().UnixNano())
	for _, name := range []string{"one", "two", "three"} {
		raw, err := ingest.Bytes(ctx, name+".md", []byte(page), name)
		if err != nil {
			t.Fatal(err)
		}
		in := documents.Input{SourceRef: name, SourceType: raw.SourceType, Title: raw.Title, Body: raw.Body,
			Meta: map[string]any{"upload": map[string]any{"name": name}}}
		for _, x := range raw.Segments {
			in.Segments = append(in.Segments, documents.Segment{Start: x.Start, End: x.End, Kind: x.Kind,
				Speaker: x.Speaker, Role: x.Role, Heading: x.Heading})
		}
		docs.Put(scope.Scope{Tenant: scope.Default.Tenant, Namespace: ns}, in)
	}
	s, err := server.Open(ctx, server.Options{DatabaseURL: dbtest.URL(t), Documents: docs})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h := s.Handler()
	get := func() []listed {
		r := httptest.NewRequest(http.MethodPost, "/argus.knowledge.v1.SourcesService/ListSources",
			strings.NewReader(`{}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("x-argus-namespace", ns)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var got struct{ Items []listed }
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("%v: %s", err, w.Body)
		}
		return got.Items
	}
	if got := get(); len(got) != 3 || got[0].Entities != 0 {
		t.Fatalf("before anything was read: %+v", got)
	}
	worked := make(chan struct{})
	defer func() {
		stop()
		<-worked
	}()
	go func() {
		defer close(worked)
		_ = s.Work(ctx)
	}()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if got := get(); got[0].Entities > 0 && got[0].Facts > 0 {
			return
		}
	}
	t.Fatalf("nothing was read: %+v", get())
}

// TestUnknownMethodsShareOneTag checks that a caller cannot make new series by inventing methods.
func TestUnknownMethodsShareOneTag(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{}).Handler())
	defer ts.Close()
	for _, method := range []string{"XAAAA1", "XAAAA2", http.MethodGet} {
		req, err := http.NewRequestWithContext(context.Background(), method, ts.URL+"/healthz", nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
	}
	other := mem.Total("argus.http.requests", map[string]string{"method": "other"})
	if get := mem.Total("argus.http.requests", map[string]string{"method": "GET"}); other != 2 || get != 1 {
		t.Errorf("%v other and %v GET requests", other, get)
	}
}

// TestCallerWhoLeavesIsNoServerError checks that a request its caller gives up counts as 4xx, and that a failure with
// the caller still there counts as 5xx.
func TestCallerWhoLeavesIsNoServerError(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	started := make(chan struct{})
	wrap := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/slow":
				close(started)
				<-r.Context().Done()
				w.WriteHeader(http.StatusInternalServerError)
			case "/broken":
				w.WriteHeader(http.StatusInternalServerError)
			default:
				next.ServeHTTP(w, r)
			}
		})
	}
	ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{Wrap: wrap}).Handler())
	ctx, leave := context.WithCancel(context.Background())
	go func() {
		<-started
		leave()
	}()
	for path, ctx := range map[string]context.Context{"/slow": ctx, "/broken": context.Background()} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if res, err := http.DefaultClient.Do(req); err == nil {
			_ = res.Body.Close()
		} else if path == "/broken" {
			t.Fatal(err)
		}
	}
	ts.Close()
	left := mem.Total("argus.http.requests", map[string]string{"status_class": "4xx"})
	if broken := mem.Total("argus.http.requests", map[string]string{"status_class": "5xx"}); left != 1 || broken != 1 {
		t.Errorf("%v requests given up and %v broken, want 1 of each", left, broken)
	}
}

// TestBrowsersAreToldWhatNoPageNeeds reads the headers of the workbench, with and without scripts of the host, of a
// guide and of an answer.
func TestBrowsersAreToldWhatNoPageNeeds(t *testing.T) {
	for head, own := range map[string]bool{"": true, "<script>1</script>": false} {
		h := open(t, "memory://headers"+strconv.FormatBool(own), server.Options{Head: head}).Handler()
		for path, scripts := range map[string]bool{"/": own, "/docs/": false, "/health": false} {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
			policy := w.Header().Get("Content-Security-Policy")
			if !strings.Contains(policy, "frame-ancestors 'self'") ||
				strings.Contains(policy, "script-src") != scripts ||
				w.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Errorf("%s with head %q: %v", path, head, w.Header())
			}
		}
	}
}

// A test of the streams of argus.yaml: from a message in Kafka to a document in the namespace of its stream.

// TestStream writes a message to a topic and finds it in the namespace of its stream. A mapping that cannot work ends
// the work at once.
func TestStream(t *testing.T) {
	c, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, "events"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	from := config.Stream{Name: "crm", Kind: config.Kafka, Brokers: c.ListenAddrs(), Topic: "events", Group: "argus",
		Map: `{id: .key, text: .note}`, Namespace: "sales"}
	cfg := server.Config{Streams: []config.Stream{from}, Settings: config.Settings{Settings: &settingsv1.Settings{
		Extraction: &settingsv1.Extraction{ReadNew: proto.String("all")}}}}
	s := open(t, dbtest.Database(t), server.Options{Token: "root", Config: cfg})
	ctx, stop := context.WithCancel(t.Context())
	over := make(chan error, 1)
	go func() { over <- s.Work(ctx) }()
	cl, err := kgo.NewClient(kgo.SeedBrokers(c.ListenAddrs()...), kgo.DefaultProduceTopic("events"))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	r := &kgo.Record{Value: []byte(`{"key":"C-1","note":"Acme Corp pays 40 euros a month."}`)}
	if err := cl.ProduceSync(ctx, r).FirstErr(); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	soon(t, "the message is a document", func() bool {
		_, body := look(t, ts.URL+"/argus.knowledge.v1.SourcesService/ListSources", "root", "sales")
		return strings.Contains(body, "crm/C-1")
	})
	stop()
	select {
	case err := <-over:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(20 * time.Second):
		t.Error("the work did not stop")
	}
	cfg.Streams[0].Map = "{"
	broken := open(t, dbtest.Database(t), server.Options{Config: cfg})
	if err := broken.Work(t.Context()); err == nil || !strings.Contains(err.Error(), "the stream crm") {
		t.Errorf("a broken mapping: %v", err)
	}
}

// TestStreamWaitsForItsWorkspace listens for a workspace that nobody made. Its messages stay in the queue, so that
// whoever makes a workspace of that name does not find documents from before.
func TestStreamWaitsForItsWorkspace(t *testing.T) {
	queue := stream.NewMemory("crm")
	s := open(t, dbtest.Database(t), server.Options{Token: "root", Streams: []stream.Subscription{{Source: queue,
		Scope: scope.Scope{Tenant: "ghost", Namespace: "default"}}}})
	queue.Send("C-1", `{"id": "C-1", "text": "The old customer pays 40 euros a month."}`)
	ctx, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	if err := s.Listen(ctx); err != nil {
		t.Fatal(err)
	}
	if queue.Left() != 1 {
		t.Error("the message was taken for a workspace that is not there")
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	if code, b := post(t, ts.URL+"/argus.access.v1.AccessService/CreateWorkspace", "root", "",
		`{"name": "Ghost"}`); code != http.StatusOK {
		t.Fatalf("%d %s", code, b)
	}
	ctx, stop = context.WithCancel(t.Context())
	defer stop()
	go func() { _ = s.Listen(ctx) }()
	soon(t, "the message is taken once there is a workspace", func() bool { return queue.Left() == 0 })
}

// The way of a whole database from every release to the tables of today, on a real server. testdata/ has the database
// of each release, and `make keep-database VERSION=v0.4.0` adds one.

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
		"knowledge.v1.SourcesService/ListSources": "Harbor", "knowledge.v1.KnowledgeService/ListFacts": "Harbor Foods",
		"knowledge.v1.KnowledgeService/ListEntities": "Ada Lane", "registry.v1.OntologyService/GetDocument": "Company",
		"workbench.v1.WorkbenchService/ListLog":     "add_property",
		"knowledge.v1.HistoryService/CheckVersions": `"ok":true`,
		"workbench.v1.WorkbenchService/ListHistory": "tbox",
	} {
		code, b := look(t, ts.URL+"/argus."+path, "root", "default")
		if code != http.StatusOK || !strings.Contains(b, words) {
			t.Errorf("%s gave %d %.200s", path, code, b)
		}
	}
	auth := map[string]string{"Authorization": "Bearer root"}
	if _, b := send(t, ts.URL+"/argus.settings.v1.SettingsService/Get", "{}", auth); !strings.Contains(b, "7") ||
		strings.Contains(b, "profile") || strings.Contains(b, "tree_block") {
		t.Errorf("the settings are %s", b)
	}
	if code, b := send(t, ts.URL+"/argus.ingest.v1.IngestService/PutDocument",
		`{"format": "text", "ref": "note-2", "title": "New",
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

// goneSettings puts settings into a database that this version does not have any more.
const goneSettings = `UPDATE settings.namespace_settings SET body = body || '{"align": {"enabled": true},
	"algorithms": {"discovery": {"name": "profile"}, "reader": {"name": "model", "params": {"tree_block": 60}}}}'`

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
			execute(t, old, goneSettings)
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
			_, b := send(t, ts.URL+"/argus.knowledge.v1.SourcesService/ListUploads", `{"ids": ["`+run.ID+`"]}`,
				map[string]string{"Authorization": "Bearer root"})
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

// TestTheWall names the tables whose rows Postgres does not keep apart for the role of argus. AGENTS.md says why there
// are any. A new table is not one of them.
func TestTheWall(t *testing.T) {
	dbtest.Server(t)
	url := dbtest.Database(t)
	if err := server.Migrate(t.Context(), url, "dev"); err != nil {
		t.Fatal(err)
	}
	d, err := pg.Open(t.Context(), url, "public")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var open []string
	err = d.Pool.QueryRow(t.Context(), `SELECT array_agg(nspname || '.' || relname ORDER BY nspname, relname)
		FROM pg_class c JOIN pg_namespace n ON n.oid = relnamespace WHERE relkind = 'r' AND NOT relforcerowsecurity
		AND relname <> 'migrations' AND nspname = ANY ($1)`, server.Schemas()).Scan(&open)
	want := []string{"access.followed_grants", "access.grant_changes", "access.logins", "access.passwords",
		"access.users", "argus_ops.jobs", "search.scopes"}
	if err != nil || !slices.Equal(open, want) {
		t.Errorf("the wall leaves out %v, %v", open, err)
	}
}

// leaving is an index whose engine can go away.
type leaving struct {
	*docs.LocalIndex
	away atomic.Bool
}

// gone is the error while the engine is away.
func (l *leaving) gone() error {
	if l.away.Load() {
		return fault.Away(errors.New("dial tcp 10.0.0.7:9200: refused"), "search does not answer right now")
	}
	return nil
}

// Rank ranks unless the engine is away.
func (l *leaving) Rank(ctx context.Context, s search.Scope, q search.Query) (search.Ranked, error) {
	if err := l.gone(); err != nil {
		return search.Ranked{}, err
	}
	return l.LocalIndex.Rank(ctx, s, q)
}

// Counts counts unless the engine is away.
func (l *leaving) Counts(ctx context.Context, s search.Scope) (map[string]int, error) {
	if err := l.gone(); err != nil {
		return nil, err
	}
	return l.LocalIndex.Counts(ctx, s)
}

// TestWithoutTheSearch: while the search engine is away, a search says so in words and without its address, and a
// question is answered from what is left, with a note.
func TestWithoutTheSearch(t *testing.T) {
	ix := &leaving{LocalIndex: docs.NewLocalIndex()}
	ts := httptest.NewServer(open(t, "memory://"+t.Name(), server.Options{Index: ix}).Handler())
	defer ts.Close()
	if code, b := send(t, ts.URL+"/ui/uploads?name=a.txt", "The quarterly zeppelin tour was moved to May.",
		nil); code != http.StatusAccepted {
		t.Fatal(code, b)
	}
	ix.away.Store(true)
	for call, body := range map[string]string{"Search": `{"query": "zeppelin"}`, "Status": "{}"} {
		code, b := send(t, ts.URL+"/argus.search.v1.SearchService/"+call, body, nil)
		if code != http.StatusServiceUnavailable || !strings.Contains(b, "search does not answer right now") ||
			!strings.Contains(b, `"unavailable"`) || strings.Contains(b, "10.0.0.7") {
			t.Errorf("%s: %d %s", call, code, b)
		}
	}
	const ask = "/argus.ask.v1.AskService/Ask"
	if code, b := send(t, ts.URL+ask, `{"question": "When is the zeppelin tour?"}`, nil); code != http.StatusOK ||
		!strings.Contains(b, "Search does not answer right now") {
		t.Errorf("a question: %d %s", code, b)
	}
	ix.away.Store(false)
	if code, b := send(t, ts.URL+ask, `{"question": "When is the zeppelin tour?"}`, nil); code != http.StatusOK ||
		strings.Contains(b, "does not answer") {
		t.Errorf("a question afterwards: %d %s", code, b)
	}
}

// TestANewerDatabase checks what an argus says that runs while a newer one changes the database, in any of its schemas.
// It is not ready any more, and its calls say the reason in place of blaming the server.
func TestANewerDatabase(t *testing.T) {
	dbtest.Server(t)
	url := dbtest.Database(t)
	ts := httptest.NewServer(open(t, url, server.Options{Version: "v1.0.0"}).Handler())
	defer ts.Close()
	if code, b, _ := get(t, ts.URL, "/readyz", ""); code != http.StatusOK {
		t.Fatalf("before: %d %v", code, b)
	}
	const note = `INSERT INTO %s.migrations (version, name, program, one_way)
		VALUES (900, '00900_new.sql', 'v2.0.0', %t);`
	execute(t, url, fmt.Sprintf(note, "access", false))
	if code, b, _ := get(t, ts.URL, "/readyz", ""); code != http.StatusOK {
		t.Fatalf("after an addition: %d %v", code, b)
	}
	for _, schema := range server.Schemas() {
		clear := "DELETE FROM " + schema + ".migrations WHERE version = 900;"
		execute(t, url, clear+fmt.Sprintf(note, schema, true))
		code, b, _ := get(t, ts.URL, "/readyz", "")
		if code != http.StatusServiceUnavailable || !strings.Contains(fmt.Sprint(b), "Start v2.0.0 or a later one") {
			t.Errorf("after a change of %s: %d %v", schema, code, b)
		}
		execute(t, url, clear)
	}
	execute(t, url, fmt.Sprintf(note, "review", true)+`SELECT pg_terminate_backend(pid) FROM pg_stat_activity
		WHERE datname = current_database() AND pid <> pg_backend_pid()`)
	says := func(call string) {
		t.Helper()
		soon(t, "the reason", func() bool {
			code, b := send(t, ts.URL+call, "{}", nil)
			return code == http.StatusServiceUnavailable && strings.Contains(b, "Start v2.0.0 or a later one")
		})
	}
	says("/argus.review.v1.ReviewService/ListItems")
	execute(t, url, fmt.Sprintf(note, "access", true)+`SELECT pg_terminate_backend(pid) FROM pg_stat_activity
		WHERE datname = current_database() AND pid <> pg_backend_pid()`)
	says("/argus.access.v1.AccessService/Me")
	if _, err := server.Open(t.Context(), server.Options{DatabaseURL: url}); !errors.Is(err, server.ErrNewer) {
		t.Errorf("another start gave %v", err)
	}
}

// Tests of the walls: every call, route and agent tool says which right it needs, and a token of one workspace gets
// nowhere in another, whichever of them it tries.

// plugIn is the name of the contracts that plug-ins serve, and core only calls.
const plugIn = "ProviderService"

// calls are the procedures of every contract that core serves, and whether one side streams.
func calls() map[string]bool {
	out := map[string]bool{}
	protoregistry.GlobalFiles.RangeFiles(func(f protoreflect.FileDescriptor) bool {
		for i := range f.Services().Len() {
			s := f.Services().Get(i)
			if s.Name() == plugIn {
				continue
			}
			for j := range s.Methods().Len() {
				if m := s.Methods().Get(j); strings.HasPrefix(string(s.FullName()), "argus.") {
					out["/"+string(s.FullName())+"/"+string(m.Name())] = m.IsStreamingClient() || m.IsStreamingServer()
				}
			}
		}
		return true
	})
	return out
}

// TestEveryCallNeedsARight fails when a contract has a call that nobody serves: the table that serves a call says which
// right it needs.
func TestEveryCallNeedsARight(t *testing.T) {
	open(t, dbtest.Database(t), server.Options{}).Handler()
	n := 0
	for at := range calls() {
		n++
		need := access.ActionOf(at)
		if _, ok := access.ActionByID(need); !ok && need != access.Anyone {
			t.Errorf("%s needs %q, which is no right: list it in the Calls of its domain", at, need)
		}
		if need == access.Anyone && !strings.HasPrefix(at, "/argus.access.v1.AccessService/") {
			t.Errorf("anybody may call %s", at)
		}
	}
	if n < 150 {
		t.Errorf("only %d calls were looked at", n)
	}
}

// fileRoutes are the routes for files, which are no calls.
var fileRoutes = [][2]string{{"GET", "/ontology/export"}, {"GET", "/temporal/export"},
	{"GET", "/ui/team/export/facts"}, {"POST", "/ui/uploads"}}

// TestNobodyLeavesTheirWorkspace takes the token of an owner of one workspace to another one, with every route, every
// call and every agent tool. Each is refused, whether a header names the other workspace or the message does.
func TestNobodyLeavesTheirWorkspace(t *testing.T) {
	ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{Token: "root"}).Handler())
	defer ts.Close()
	for _, name := range []string{"Acme", "Umbrella"} {
		if code, b := post(t, ts.URL+"/argus.access.v1.AccessService/CreateWorkspace", "root", "",
			`{"name": "`+name+`"}`); code != http.StatusOK {
			t.Fatalf("%d %s", code, b)
		}
	}
	token := "Bearer " + crew(t, ts.URL, "root", "acme", newcomer{"Ada", "owner", ""})["Ada"]
	refused := func(method, path, body string, head map[string]string) {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", token)
		for k, v := range head {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		ts.Config.Handler.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s %s %s with %v: %d %.200s", method, path, body, head, w.Code, w.Body)
		}
	}
	over := map[string]string{"Argus-Tenant": "umbrella"}
	for _, r := range fileRoutes {
		refused(r[0], r[1], "{}", over)
		refused(r[0], r[1], "{}", map[string]string{"X-Argus-Tenant": "umbrella"})
	}
	for at, streams := range calls() {
		if streams || strings.HasPrefix(at, "/argus.access.v1.") {
			continue
		}
		refused("POST", at, "{}", over)
		if scoped(at) {
			refused("POST", at, `{"scope": {"tenant": "umbrella"}}`, nil)
		}
	}
	refused("POST", "/mcp", `{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}`, over)
}

// scoped tells whether the message of a call names a scope of its own.
func scoped(at string) bool {
	d, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(
		strings.ReplaceAll(strings.Trim(at, "/"), "/", ".")))
	if err != nil {
		return false
	}
	f := d.(protoreflect.MethodDescriptor).Input().Fields().ByName("scope")
	return f != nil && f.Message() != nil && f.Message().FullName() == "argus.common.v1.Scope"
}

// open to anybody who is signed in: about oneself, or how to become a member.
var ownCalls = []string{"Me", "UpdateMe", "ListWorkspaces", "CreateWorkspace", "ListMyInvites", "AcceptInvite",
	"DeclineInvite", "ListProviders", "GetCatalogue", "GetCatalog", "LinkLogin", "CreateToken", "ListTokens"}

// TestTheAccessCallsKeepToOneWorkspace asks AccessService about another workspace, in the message as its calls do.
func TestTheAccessCallsKeepToOneWorkspace(t *testing.T) {
	ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{Token: "root"}).Handler())
	defer ts.Close()
	for _, name := range []string{"Acme", "Umbrella"} {
		post(t, ts.URL+"/argus.access.v1.AccessService/CreateWorkspace", "root", "", `{"name": "`+name+`"}`)
	}
	token := crew(t, ts.URL, "root", "acme", newcomer{"Ada", "owner", ""})["Ada"]
	n := 0
	for at := range calls() {
		name, ours := strings.CutPrefix(at, "/argus.access.v1.AccessService/")
		if !ours || slices.Contains(ownCalls, name) {
			continue
		}
		n++
		if code, b := post(t, ts.URL+at, token, "", `{"tenant": "umbrella"}`); code < 400 || code >= 500 {
			t.Errorf("%s: %d %.200s", name, code, b)
		}
	}
	if n < 20 {
		t.Errorf("only %d calls were looked at", n)
	}
}

// asking are the calls of a service that change nothing.
func asking(service string) []string {
	var out []string
	for at := range calls() {
		name := at[strings.LastIndex(at, "/")+1:]
		changes := slices.ContainsFunc([]string{"Set", "Pin", "Unpin", "Change", "Start", "Delete", "Create", "Update",
			"Place", "Decide", "Undo", "AskFor", "ReadPattern"},
			func(verb string) bool { return strings.HasPrefix(name, verb) })
		if strings.HasPrefix(at, "/argus."+service+".") && !changes {
			out = append(out, at)
		}
	}
	return out
}

// TestWhatIsMadeOfDocumentsIsReadLikeThem asks for clusters, records and taxonomies as a member who may only open the
// workspace, and as the owner of a workspace that is paused. Both are refused, as they are for the documents.
func TestWhatIsMadeOfDocumentsIsReadLikeThem(t *testing.T) {
	ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{Token: "root"}).Handler())
	defer ts.Close()
	post(t, ts.URL+"/argus.access.v1.AccessService/CreateWorkspace", "root", "", `{"name": "Acme"}`)
	who := crew(t, ts.URL, "root", "acme", newcomer{"Ada", "owner", ""}, newcomer{"Mia", "member", ""})
	in := func(name string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + who[name], "Argus-Tenant": "acme"}
	}
	all := []string{"/argus.knowledge.v1.SourcesService/ListSources"}
	for _, service := range []string{"clusters", "records", "taxonomies"} {
		some := asking(service)
		if len(some) < 4 {
			t.Fatalf("%s has only the reads %v", service, some)
		}
		all = append(all, some...)
	}
	for _, at := range all {
		if code, b := send(t, ts.URL+at, `{}`, in("Mia")); code != http.StatusForbidden {
			t.Errorf("a member who may not read the graph asks %s: %d %.200s", at, code, b)
		}
	}
	if code, b := send(t, ts.URL+"/argus.clusters.v1.ClustersService/GetClusters", `{}`, in("Ada")); code !=
		http.StatusOK {
		t.Fatalf("the owner: %d %s", code, b)
	}
	if code, b := send(t, ts.URL+"/argus.access.v1.AccessService/PauseWorkspace", `{"tenant": "acme"}`,
		in("Ada")); code != http.StatusOK {
		t.Fatalf("%d %s", code, b)
	}
	for _, at := range all {
		if code, b := send(t, ts.URL+at, `{}`, in("Ada")); code != http.StatusForbidden {
			t.Errorf("%s in a paused workspace: %d %.200s", at, code, b)
		}
	}
}
