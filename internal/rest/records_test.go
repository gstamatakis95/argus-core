// Tests of records over the real domains: files with JSON objects come in, any field filters them, kinds are proposed
// and corrected, and the graph follows what the records say, also when they change or go. No model is at hand.

package rest

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/records/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/records"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// recorded calls RecordsService, reads the answer into out and returns the status.
func (l client) recorded(method, body string, out proto.Message) int {
	l.t.Helper()
	w := l.rpc(l.d.Records.Calls(), method, body)
	return l.answered(method, w, out)
}

// find counts the records that pass some filters.
func (l client) find(filters string) *pb.FindRecordsResponse {
	l.t.Helper()
	out := &pb.FindRecordsResponse{}
	code := l.recorded("FindRecords", `{"filters":[`+filters+`]}`, out)
	l.want(code == http.StatusOK, "find %s: %d", filters, code)
	return out
}

// kinds lists the kinds.
func (l client) kinds() *pb.ListKindsResponse {
	l.t.Helper()
	out := &pb.ListKindsResponse{}
	l.want(l.recorded("ListKinds", `{}`, out) == http.StatusOK, "no kinds")
	return out
}

// setKind changes a kind and lets the records follow.
func (l client) setKind(k *pb.Kind) *pb.SetKindResponse {
	l.t.Helper()
	body, err := protojson.Marshal(&pb.SetKindRequest{Kind: k})
	if err != nil {
		l.t.Fatal(err)
	}
	out := &pb.SetKindResponse{}
	l.want(l.recorded("SetKind", string(body), out) == http.StatusOK, "kind not set")
	l.follow()
	return out
}

// follow lets the records follow the documents and the kinds.
func (l client) follow() {
	l.t.Helper()
	if _, err := l.d.Run(l.t.Context(), jobs.Job{Kind: records.FollowKind, Scope: scope.Default}); err != nil {
		l.t.Fatal(err)
	}
}

// drop reads a file of JSON objects, one to a line.
func (l client) drop(name string, objects ...map[string]any) {
	l.t.Helper()
	var b strings.Builder
	for _, o := range objects {
		raw, err := json.Marshal(o)
		if err != nil {
			l.t.Fatal(err)
		}
		b.Write(append(raw, '\n'))
	}
	view, err := l.d.Ingest.Read(scope.With(l.t.Context(), scope.Default), ingest.Drop{Name: name,
		Data: []byte(b.String()), By: "tester"})
	l.want(err == nil, "%s: %v", name, err)
	l.want(view.Status == "done", "%s: %+v", name, view)
	l.follow()
}

// table drops a table and reads its facts.
func (l client) table(name, text string) {
	l.t.Helper()
	view, err := l.d.Ingest.Read(scope.With(l.t.Context(), scope.Default), ingest.Drop{Name: name, Data: []byte(text),
		By: "tester"})
	l.want(err == nil && view.Status == "done", "%s: %+v %v", name, view, err)
	job := extraction.LearnJob(basic.Deref(view.DocID), name)
	job.Scope = scope.Default
	if _, err := l.d.Run(l.t.Context(), job); err != nil {
		l.t.Fatal(err)
	}
}

// alert is a security alert. Every third one has a field that the others lack.
func alert(n int) map[string]any {
	host := n % 3
	a := map[string]any{"id": fmt.Sprintf("A-%d", n), "title": "Suspicious sign-in", "timestamp": fmt.Sprintf(
		"2026-12-%02dT10:00:00Z", n+1), "severity": []string{"high", "low"}[n%2], "score": n * 10,
		"host": map[string]any{"name": fmt.Sprintf("web-%d", host), "os": []string{"linux", "linux", "windows"}[host]},
		"user": map[string]any{"name": fmt.Sprintf("user%d", n%4)}, "sensor_build": fmt.Sprintf("b%d", n*7),
		"tags": []string{"auth", fmt.Sprintf("t%d", n)}}
	if n%3 == 0 {
		a["geo_note"] = fmt.Sprintf("near-%d", n)
	}
	return a
}

// someAlerts are the first alerts.
func someAlerts(n int) []map[string]any {
	out := make([]map[string]any, n)
	for i := range out {
		out[i] = alert(i)
	}
	return out
}

// stated lists the live facts as "subject | property | value or object".
func (l client) stated() []string {
	l.t.Helper()
	w := l.wb()
	reg, err := l.d.RegistryIn(w.ctx)
	if err != nil {
		l.t.Fatal(err)
	}
	o, err := reg.Ontology(w.ctx, "")
	if err != nil {
		l.t.Fatal(err)
	}
	es, err := w.k.Store().Rows(w.ctx, knowledge.Entities, store.Query{})
	if err != nil {
		l.t.Fatal(err)
	}
	name := map[string]string{}
	for _, e := range es {
		name[store.Str(e, "id")] = store.Str(e, "name")
	}
	fs, err := w.k.Store().Rows(w.ctx, knowledge.Assertions, store.Query{Where: expr.Eq("status", "committed")})
	if err != nil {
		l.t.Fatal(err)
	}
	var out []string
	for _, f := range fs {
		to := name[store.Str(f, "object_id")]
		if to == "" {
			to = fmt.Sprint(f["value"])
		}
		p, _ := o.Get(store.Str(f, "property_id")).(*registry.PropertyDef)
		out = append(out, name[store.Str(f, "subject_id")]+" | "+p.Label+" | "+to)
	}
	slices.Sort(out)
	return out
}

// TestRecordsAreFilteredByAnyField filters records with different fields, without any kind being set up.
func TestRecordsAreFilteredByAnyField(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.drop("alerts.jsonl", someAlerts(6)...)
	l.drop("odd.json", map[string]any{"colour": "teal", "size_cm": 12})
	for filter, want := range map[string]int32{
		`{"field":"host.name","values":["web-1"]}`:                                        2,
		`{"field":"host.name","test":"TEST_IS_NOT","values":["web-1"]}`:                   5,
		`{"field":"score","test":"TEST_FROM","values":["30"]}`:                            3,
		`{"field":"timestamp","test":"TEST_UP_TO","values":["2026-12-02"]}`:               2,
		`{"field":"geo_note","test":"TEST_HAS"}`:                                          2,
		`{"field":"geo_note","test":"TEST_HAS_NOT"}`:                                      5,
		`{"field":"tags[]","values":["t3","t4"]}`:                                         2,
		`{"test":"TEST_CONTAINS","values":["TEAL"]}`:                                      1,
		`{"field":"colour","values":["teal"]}`:                                            1,
		`{"field":"severity","values":["high"]},{"field":"user.name","values":["user2"]}`: 1,
	} {
		got := l.find(filter)
		l.want(got.Total == want && len(got.Records) == int(want), "%s: %d, want %d", filter, got.Total, want)
	}
	for _, bad := range []string{`{"test":"TEST_HAS"}`, `{"field":"a"}`,
		`{"field":"a","test":"TEST_FROM","values":["x"]}`} {
		l.want(l.recorded("FindRecords", `{"filters":[`+bad+`]}`, nil) == http.StatusBadRequest, "taken: %s", bad)
	}
	fields := &pb.GetFieldsResponse{}
	l.want(l.recorded("GetFields", `{"search":"geo"}`, fields) == http.StatusOK && len(fields.Fields) == 1 &&
		fields.Fields[0].Records == 2 && fields.LookedAt == 7, "fields: %v", fields)
	page := &pb.FindRecordsResponse{}
	l.recorded("FindRecords", `{"page":{"size":4},"columns":["host.name"]}`, page)
	l.want(len(page.Records) == 4 && page.Total == 7 && page.Page.Next == "4", "page: %v", page)
	next := &pb.FindRecordsResponse{}
	l.recorded("FindRecords", `{"page":{"size":4,"cursor":"4"}}`, next)
	l.want(len(next.Records) == 3 && next.Page.Next == "", "next page: %v", next)
	one := &pb.Record{}
	l.want(l.recorded("GetRecord", fmt.Sprintf(`{"id":%q}`, l.find(`{"field":"id","values":["A-3"]}`).Records[0].Id),
		one) == http.StatusOK && len(one.Values) == 12, "record: %v", one)
	l.want(l.recorded("GetRecord", `{"id":"doc_none"}`, nil) == http.StatusNotFound, "found what is not there")
}

// TestAKindOfRecordsFeedsTheGraph lets argus propose a kind, corrects it, renames it, switches it off and takes a
// change back.
func TestAKindOfRecordsFeedsTheGraph(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.drop("alerts.jsonl", someAlerts(12)...)
	ks := l.kinds()
	l.want(len(ks.Kinds) == 1 && ks.Records == 12 && ks.Unsorted == 0, "kinds: %v", ks)
	k := ks.Kinds[0]
	l.want(k.Name == "Alert" && k.Active && k.Records == 12 && k.Waiting == 0 && k.Note == "", "kind: %v", k)
	facts := l.stated()
	l.want(len(facts) == 12*4+3, "facts: %s", strings.Join(facts, "\n"))
	l.has("web-2 | os | windows", "Suspicious sign-in (A-3) | host | web-0", "Suspicious sign-in (A-3) | user | user3",
		"Suspicious sign-in (A-3) | severity | low")

	k.Rules = slices.DeleteFunc(k.Rules, func(r *pb.Rule) bool { return r.Field == "score" || r.Field == "user.name" })
	k.Rules = append(k.Rules, &pb.Rule{Field: "tags[]", Goes: pb.Goes_GOES_THING, Name: "Tag"},
		&pb.Rule{Field: "sensor_build", Goes: pb.Goes_GOES_FACT, Name: "build"})
	k.Name, k.NameField = "Sign-in alert", "id"
	set := l.setKind(k)
	facts = l.stated()
	l.want(len(facts) == 12*5+3, "%d facts after the change: %s", len(facts), strings.Join(facts, "\n"))
	l.has("A-3 | tags | t3", "A-3 | tags | auth", "A-3 | build | b21", "A-3 | host | web-0")
	k = l.kinds().Kinds[0]
	l.want(k.Name == "Sign-in alert" && k.Waiting == 0 && k.Rules[4].People && !k.Rules[0].People, "kind: %v", k)
	l.want(l.find(`{"field":"id","values":["A-3"]}`).Records[0].EntityId != "", "no entity")

	k.Active = false
	l.setKind(k)
	l.want(len(l.stated()) == 0, "left: %v", l.stated())
	l.setKind(set.Before)
	facts = l.stated()
	l.want(len(facts) == 12*4+3, "%d facts after undo: %s", len(facts), strings.Join(facts, "\n"))
	l.has("Suspicious sign-in (A-3) | user | user3")

	for _, bad := range []string{`{"kind":{"id":"knd_none","name":"X"}}`, `{"like":"doc_none"}`} {
		l.want(l.recorded("SetKind", bad, nil) == http.StatusNotFound, "taken: %s", bad)
	}
	for _, bad := range []string{`"name":""`, `"name":"A","rules":[{"field":"a","name":"b"}]`,
		`"name":"A","rules":[{"field":"a","goes":"GOES_FACT","name":"b","about":"c"}]`,
		`"name":"A","rules":[{"field":"a","goes":"GOES_FACT","name":"b"},` +
			`{"field":"a","goes":"GOES_THING","name":"b"}]`} {
		l.want(l.recorded("SetKind", fmt.Sprintf(`{"kind":{"id":%q,%s}}`, k.Id, bad), nil) == http.StatusBadRequest,
			"taken: %s", bad)
	}
}

// has checks that facts are live.
func (l client) has(facts ...string) {
	l.t.Helper()
	have := l.stated()
	for _, f := range facts {
		l.want(slices.Contains(have, f), "no %q in\n%s", f, strings.Join(have, "\n"))
	}
}

// TestTheGraphFollowsARecord changes a record, which keeps what it said before in the history, takes a class out of the
// ontology, and deletes a document.
func TestTheGraphFollowsARecord(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.drop("alerts.jsonl", someAlerts(6)...)
	newer := alert(1)
	newer["severity"], newer["timestamp"], newer["host"] = "critical", "2026-12-20T08:00:00Z",
		map[string]any{"name": "web-9", "os": "linux"}
	l.drop("alerts.jsonl", append([]map[string]any{alert(0), newer}, someAlerts(6)[2:]...)...)
	l.want(l.find("").Total == 6, "records: %d", l.find("").Total)
	l.has("Suspicious sign-in (A-1) | severity | critical", "Suspicious sign-in (A-1) | host | web-9",
		"Suspicious sign-in (A-1) | user | user1", "Suspicious sign-in (A-2) | host | web-2")
	w := l.wb()
	past, err := w.k.Store().Rows(w.ctx, knowledge.Assertions, store.Query{Where: expr.Eq("status", "superseded")})
	l.want(err == nil && len(past) == 2, "in the past: %v %v", past, err)
	for _, f := range past {
		l.want(store.Str(f, "valid_from") == "2026-12-02T10:00:00.000000+00:00" &&
			store.Str(f, "valid_to") == "2026-12-20T08:00:00.000000+00:00", "period: %v", f)
	}

	before := len(l.stated())
	l.obj("KnowledgeService/RunPasses", nil)
	l.want(len(l.stated()) == before, "a knowledge pass changed the records: %v", l.stated())

	k := l.kinds().Kinds[0]
	host, err := l.class(k.Rules[0].Name)
	l.want(err == nil && host != "", "no class for %v", k.Rules[0])
	for _, id := range l.about(host) {
		l.ops(map[string]any{"op": "deprecate", "target": id})
	}
	l.ops(map[string]any{"op": "deprecate", "target": host})
	k.NameField = "id"
	l.setKind(k)
	again, err := l.class("Host")
	l.want(err == nil && again == "", "the class is back: %s %v", again, err)
	l.has("A-2 | severity | high")

	gone := l.find(`{"field":"id","values":["A-2"]}`).Records[0].Id
	l.do(200, "SourcesService/DeleteSource", map[string]any{"id": gone})
	l.want(l.find("").Total == 5, "still there")
	l.want(!strings.Contains(strings.Join(l.stated(), "\n"), "A-2 |"), "its facts are left: %v", l.stated())
}

// about are the ids of the properties that use a class.
func (l client) about(class string) []string {
	l.t.Helper()
	reg, err := l.d.RegistryIn(l.wb().ctx)
	if err != nil {
		l.t.Fatal(err)
	}
	o, err := reg.Ontology(l.wb().ctx, "")
	if err != nil {
		l.t.Fatal(err)
	}
	var out []string
	for _, p := range append(o.ActiveProperties("object"), o.ActiveProperties("data")...) {
		if p.Domain == class || p.Range == class {
			out = append(out, p.ID)
		}
	}
	return out
}

// class is the id of an active class.
func (l client) class(label string) (string, error) {
	reg, err := l.d.RegistryIn(l.wb().ctx)
	if err != nil {
		return "", err
	}
	o, err := reg.Ontology(l.wb().ctx, "")
	if err != nil {
		return "", err
	}
	for _, c := range o.ActiveClasses() {
		if c.Label == label {
			return c.ID, nil
		}
	}
	return "", nil
}

// TestAKindWaitsForAPerson leaves the graph alone where the settings ask for it, and makes a kind of one record.
func TestAKindWaitsForAPerson(t *testing.T) {
	d, srv := serve(t, &settingsv1.Settings{Extraction: &settingsv1.Extraction{ReadNew: proto.String("none")}})
	l := client{t: t, d: d, srv: srv}
	l.drop("alerts.jsonl", someAlerts(6)...)
	k := l.kinds().Kinds[0]
	l.want(!k.Active && len(k.Rules) > 0 && len(l.stated()) == 0, "not waiting: %v", k)
	k.Active = true
	l.setKind(k)
	l.has("web-2 | os | windows")

	l.drop("odd.json", map[string]any{"colour": "teal", "name": "Paint"},
		map[string]any{"colour": "red", "name": "Ink"})
	l.want(l.kinds().Unsorted == 2, "unsorted: %v", l.kinds())
	set := &pb.SetKindResponse{}
	l.want(l.recorded("SetKind", fmt.Sprintf(`{"like":%q}`, l.find(`{"field":"colour","values":["red"]}`).
		Records[0].Id), set) == http.StatusOK, "no kind")
	l.follow()
	l.want(set.Kind.Records == 2 && set.Kind.NameField == "name" && l.kinds().Unsorted == 0, "kind: %v", set.Kind)
}

// midway is a graph where something happens while the rules of a kind get their places, once.
type midway struct {
	records.Graph
	then func()
}

// Words has it happen after the answer.
func (g *midway) Words(ctx context.Context, s records.Spec) (records.Spec, error) {
	out, err := g.Graph.Words(ctx, s)
	if then := g.then; then != nil {
		g.then = nil
		then()
	}
	return out, err
}

// TestAJobSeesThatItsKindChanged takes a kind out of the graph while a job that read it before is about to write its
// records. The job goes by what the person said last. It used to write them all the same, and the job of the second
// change took them out again, for as long as the first one went on.
func TestAJobSeesThatItsKindChanged(t *testing.T) {
	d, srv := serve(t, &settingsv1.Settings{Extraction: &settingsv1.Extraction{ReadNew: proto.String("none")}})
	l := client{t: t, d: d, srv: srv}
	l.drop("alerts.jsonl", someAlerts(6)...)
	k := l.kinds().Kinds[0]
	k.Active = true
	d.Records.Graph = &midway{Graph: d.Records.Graph, then: func() {
		off := l.kinds().Kinds[0]
		off.Active = false
		l.setKind(off)
	}}
	l.setKind(k)
	k = l.kinds().Kinds[0]
	l.want(!k.Active && k.Waiting == 0 && len(l.stated()) == 0, "%d wait, the graph says %v", k.Waiting, l.stated())
}

// told is a source of entries with fields.
type told []documents.Entry

// Name is the name of the source.
func (told) Name() string { return "sensors" }

// Entries hands them out.
func (s told) Entries(context.Context, string) iter.Seq2[documents.Entry, error] {
	return func(yield func(documents.Entry, error) bool) {
		for _, e := range s {
			if !yield(e, nil) {
				return
			}
		}
	}
}

// TestLoadedEntriesWithData loads entries whose data are fields, beside one with text alone.
func TestLoadedEntriesWithData(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	src := told{{ID: "note", Text: "Nothing happened."}}
	for n := range 5 {
		src = append(src, documents.Entry{ID: fmt.Sprintf("S-%d", n), HappenedAt: fmt.Sprintf("2026-12-0%d", n+1),
			Text: "The night shift looked at the sensor and found nothing that would explain the evening reading.",
			Data: map[string]any{"device_id": fmt.Sprintf("dev-%d", n%2), "status": []string{"ok", "down"}[n%2]}})
	}
	ctx := scope.With(t.Context(), scope.Default)
	got, err := core.LoadEntries(ctx, d, src, core.LoadOptions{StoreOnly: true})
	l.want(err == nil && got.Refused == 0, "loaded %+v, %v", got, err)
	found := l.find(`{"field":"device_id","values":["dev-1"]}`)
	l.want(found.Total == 2 && found.Records[0].Date[:10] == "2026-12-04", "found %v", found)
	l.want(l.find("").Total == 5, "records: %v", l.find(""))
	l.has("S-1 | device | dev-1", "S-1 | status | down")
	todo, err := d.Extraction.Follow(ctx)
	l.want(err == nil, "%v %v", todo, err)
}

// listed are the ids in the list of entities by class and name. None may stand there twice.
func (l client) listed() map[string]any {
	l.t.Helper()
	out := map[string]any{}
	for _, e := range l.items("KnowledgeService/ListEntities", map[string]any{"limit": 500}) {
		name := fmt.Sprint(e["class"], "/", e["name"])
		l.want(out[name] == nil, "listed twice: %s", name)
		out[name] = e["id"]
	}
	return out
}

// TestWhatComesBackIsTheSameEntity takes a kind out of the graph and puts it back, and removes a table and reads it
// again. What left is not in the list, and what comes back has the id it had.
func TestWhatComesBackIsTheSameEntity(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.drop("alerts.jsonl", someAlerts(12)...)
	was := l.listed()
	l.want(len(was) > 12, "listed: %v", was)
	k := l.kindCalled("Alert")
	k.Active = false
	l.setKind(k)
	l.follow()
	l.want(len(l.listed()) == 0, "out of the graph and listed: %v", l.listed())
	k = l.kindCalled("Alert")
	k.Active = true
	l.setKind(k)
	l.follow()
	l.want(reflect.DeepEqual(l.listed(), was), "back: %v, before %v", l.listed(), was)

	d, srv = serve(t)
	l = client{t: t, d: d, srv: srv}
	people := "Name,Employer,City,Role\nHelga Brandt,Nordlicht Raumfahrt GmbH,Bremen,Engineer\n" +
		"Ole Jansen,Nordlicht Raumfahrt GmbH,Kiel,Pilot\nMaria Papadopoulou,ELDO,Athens,Engineer\n"
	l.table("people.csv", people)
	was = l.listed()
	l.want(len(was) >= 2, "people: %v", was)
	for _, d := range l.items("SourcesService/ListSources", nil) {
		if strings.Contains(fmt.Sprint(d), "people.csv") {
			l.do(200, "SourcesService/DeleteSource", map[string]any{"id": d["id"]})
		}
	}
	l.want(len(l.listed()) == 0, "removed and listed: %v", l.listed())
	l.table("people.csv", people)
	l.want(reflect.DeepEqual(l.listed(), was), "read again: %v, before %v", l.listed(), was)
}

// TestASecondTableWithTheSameColumns reads two tables of people, in either order.
func TestASecondTableWithTheSameColumns(t *testing.T) {
	people := "Name,Employer,City,Role\nHelga Brandt,Nordlicht Raumfahrt GmbH,Bremen,Engineer\n" +
		"Ole Jansen,Nordlicht Raumfahrt GmbH,Kiel,Pilot\nMaria Papadopoulou,ELDO,Athens,Engineer\n"
	staff := "Name,Employer,City,Role\nZeta Quux,Quuxwerk AG,Linz,Engineer\nYpsilon Quux,Quuxwerk AG,Graz,Pilot\n" +
		"Xi Quux,Brenner AG,Wien,Cook\n"
	for _, order := range [][2]string{{"people.csv", "staff.csv"}, {"staff.csv", "people.csv"}} {
		d, srv := serve(t)
		l := client{t: t, d: d, srv: srv}
		text := map[string]string{"people.csv": people, "staff.csv": staff}
		for _, name := range order {
			l.table(name, text[name])
		}
		said := l.stated()
		l.want(len(said) == 18, "%v: %d facts: %q", order, len(said), said)
		classes := map[string]bool{}
		for _, e := range l.items("KnowledgeService/ListEntities", nil) {
			classes[fmt.Sprint(e["class"])] = true
		}
		l.want(len(classes) == 1, "%v: classes %v", order, classes)
	}
}

// kindCalled is the kind with a name.
func (l client) kindCalled(name string) *pb.Kind {
	l.t.Helper()
	for _, k := range l.kinds().Kinds {
		if k.Name == name {
			return k
		}
	}
	l.t.Fatalf("no kind %s", name)
	return nil
}

// TestAPersonLinksKinds takes a proposed link away, sets it again without naming the field, renames the kind that it
// leads to, deletes a record and takes a kind out of the graph.
func TestAPersonLinksKinds(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.drop("customers.jsonl", customers(6)...)
	l.drop("tickets.jsonl", tickets(12)...)
	k, to := l.kindCalled("Ticket"), l.kindCalled("Customer")
	at := slices.IndexFunc(k.Rules, func(r *pb.Rule) bool { return r.Field == "customer_id" })
	l.want(at >= 0 && k.Rules[at].RecordKind == to.Id && k.Rules[at].RecordField == "code", "rules %v", k.Rules)

	k.Rules[at].RecordKind, k.Rules[at].RecordField = "", ""
	was := l.setKind(k).Before
	l.has("Problem 0 | customer | C-100")
	l.setKind(was)
	l.has("Problem 0 | customer | Juniper Foods")

	k = l.kindCalled("Ticket")
	k.Rules[at].RecordField = ""
	l.want(l.setKind(k).Kind.Rules[at].RecordField == "code", "the field was not found")
	k.Rules = append(k.Rules, &pb.Rule{Field: "opened", Goes: pb.Goes_GOES_THING, RecordKind: to.Id})
	body, err := protojson.Marshal(&pb.SetKindRequest{Kind: k})
	l.want(err == nil && l.recorded("SetKind", string(body), &pb.SetKindResponse{}) == http.StatusBadRequest,
		"a link that leads nowhere was taken")

	to.Name = "Account"
	l.setKind(to)
	l.has("Problem 0 | customer account | Juniper Foods")
	l.want(l.kindCalled("Ticket").Note == "", "note %q", l.kindCalled("Ticket").Note)
	l.want(l.kindCalled("Ticket").Rules[at].Name == "Account", "rules %v", l.kindCalled("Ticket").Rules)

	l.do(200, "SourcesService/DeleteSource",
		map[string]any{"id": l.find(`{"field":"code","values":["C-100"]}`).Records[0].Id})
	l.follow()
	l.has("Problem 0 | customer account | C-100", "Problem 1 | customer account | Alder Bank")
	to = l.kindCalled("Account")
	to.Active = false
	l.setKind(to)
	l.has("Problem 1 | customer account | C-101")
	l.lacks("Problem 1 | customer account | Alder Bank", "Alder Bank | tier | silver")
}

// customers are records that tickets name by their codes.
func customers(n int) []map[string]any {
	out := make([]map[string]any, n)
	for i := range out {
		out[i] = map[string]any{"id": 7000 + i, "code": fmt.Sprintf("C-%d", 100+i), "name": []string{"Juniper Foods",
			"Alder Bank", "Globex", "Initech", "Umbra", "Vero"}[i],
			"tier": []string{"gold", "silver"}[i%2], "since": "2025-03-01"}
	}
	return out
}

// tickets name six customers, and each but the first one the ticket before it.
func tickets(n int) []map[string]any {
	out := make([]map[string]any, n)
	for i := range out {
		out[i] = map[string]any{"ticket_no": fmt.Sprintf("T-%d", i), "title": fmt.Sprintf("Problem %d", i),
			"customer_id": fmt.Sprintf("C-%d", 100+i%6), "status": []string{"open", "closed"}[i%2],
			"opened": fmt.Sprintf("2026-12-%02d", i+1)}
		if i > 0 {
			out[i]["parent_ticket"] = fmt.Sprintf("T-%d", i-1)
		}
	}
	return out
}

// lacks checks that no live fact is one of some.
func (l client) lacks(facts ...string) {
	l.t.Helper()
	got := l.stated()
	for _, f := range facts {
		l.want(!slices.Contains(got, f), "there is %q among %q", f, got)
	}
}

// TestRecordsLeadToEachOther links tickets to the customers and tickets that they name by id, in whatever order the
// files come, and follows when a customer gets another code and its old one back.
func TestRecordsLeadToEachOther(t *testing.T) {
	for _, first := range []string{"customers", "tickets"} {
		t.Run(first+" first", func(t *testing.T) {
			d, srv := serve(t)
			l := client{t: t, d: d, srv: srv}
			if first == "customers" {
				l.drop("customers.jsonl", customers(6)...)
			}
			l.drop("tickets.jsonl", tickets(12)...)
			if first == "tickets" {
				l.has("Problem 0 | customer | C-100")
				l.drop("customers.jsonl", customers(6)...)
			}
			l.has("Problem 0 | customer | Juniper Foods", "Problem 7 | customer | Alder Bank",
				"Problem 7 | parent ticket | Problem 6", "Juniper Foods | tier | gold")
			l.lacks("Problem 0 | customer | C-100", "Problem 7 | parent ticket | T-6")
			w := l.wb()
			left, err := w.k.Store().Count(w.ctx, knowledge.Entities, expr.And(expr.Eq("status", "active"),
				expr.In("name", "C-100", "T-6")))
			l.want(err == nil && left == 0, "%d things are left that are called by an id: %v", left, err)

			some := customers(6)
			some[0]["code"] = "C-900"
			l.drop("customers.jsonl", some...)
			l.has("Problem 0 | customer | C-100", "Problem 1 | customer | Alder Bank")
			l.drop("customers.jsonl", customers(6)...)
			l.has("Problem 0 | customer | Juniper Foods")
			l.lacks("Problem 0 | customer | C-100")

			before := l.stated()
			l.follow()
			l.want(slices.Equal(before, l.stated()), "following again changed the graph")
		})
	}
}

// Tests of what becomes of records when their texts, their files or their kinds change in ways that are easy to get
// wrong.

// TestAnItemThatMovesInItsListStays drops six alerts, sends their tags to the graph, and drops the file again with
// the tags of one alert in another order, or with one more tag in front. The alert still has every tag, so
// the graph must too.
func TestAnItemThatMovesInItsListStays(t *testing.T) {
	for name, tags := range map[string][]string{"turned": {"t1", "auth"}, "one in front": {"new", "auth", "t1"}} {
		d, srv := serve(t)
		l := client{t: t, d: d, srv: srv}
		l.drop("alerts.jsonl", someAlerts(6)...)
		k := l.kinds().Kinds[0]
		k.Rules = append(k.Rules, &pb.Rule{Field: "tags[]", Goes: pb.Goes_GOES_THING, Name: "Tag"})
		k.NameField = "id"
		l.setKind(k)
		l.has("A-1 | tags | auth", "A-1 | tags | t1")
		newer := someAlerts(6)
		newer[1]["tags"] = tags
		l.drop("alerts.jsonl", newer...)
		l.follow()
		var got []string
		for _, f := range l.stated() {
			if strings.HasPrefix(f, "A-1 | tags") {
				got = append(got, f)
			}
		}
		for _, tag := range tags {
			if !slices.Contains(got, "A-1 | tags | "+tag) {
				t.Errorf("%s: the record has the tag %s, the graph has only %q", name, tag, got)
			}
		}
	}
}

// flaw is a vulnerability with the packages it affects, each as name and repaired version.
func flaw(n int, affected ...[2]string) map[string]any {
	list := make([]any, len(affected))
	for i, a := range affected {
		list[i] = map[string]any{"package": map[string]any{"name": a[0], "ecosystem": "Go"}, "fixed": a[1]}
	}
	return map[string]any{"id": fmt.Sprintf("CVE-2099-%04d", n), "severity": []string{"high", "low"}[n%2],
		"published": fmt.Sprintf("2026-12-%02d", n), "affected": list}
}

// flaws are vulnerabilities that share packages, where the version belongs to the pair of the two.
func flaws() []map[string]any {
	return []map[string]any{flaw(1, [2]string{"alphalib", "1.4.2"}, [2]string{"betalib", "2.0.1"}),
		flaw(2, [2]string{"alphalib", "1.5.0"}), flaw(3, [2]string{"betalib", "2.10.0"}, [2]string{"gammalib", "3.1"}),
		flaw(4, [2]string{"gammalib", "2.10.0"})}
}

// TestItemsOfAListKeepTheirValuesTogether has argus see that the version belongs to neither the vulnerability nor the
// package alone, and follows the items when they move, change, go and come back.
func TestItemsOfAListKeepTheirValuesTogether(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.drop("vulnerabilities.jsonl", flaws()...)
	k := l.kinds().Kinds[0]
	l.want(slices.ContainsFunc(k.Rules, func(r *pb.Rule) bool {
		return r.Field == "affected[]" && r.Goes == pb.Goes_GOES_ITEM && r.Name == "Affected package"
	}), "no rule for the items: %v", k.Rules)
	first := []string{"CVE-2099-0001 | affected | CVE-2099-0001, alphalib",
		"CVE-2099-0001, alphalib | package | alphalib", "CVE-2099-0001, alphalib | fixed | 1.4.2",
		"CVE-2099-0001, betalib | package | betalib", "CVE-2099-0001, betalib | fixed | 2.0.1",
		"CVE-2099-0002, alphalib | fixed | 1.5.0"}
	l.has(first...)
	before := l.stated()

	moved := flaws()
	moved[0] = flaw(1, [2]string{"betalib", "2.0.1"}, [2]string{"alphalib", "1.4.2"})
	l.drop("vulnerabilities.jsonl", moved...)
	l.want(slices.Equal(l.stated(), before), "the order of a list changed the graph: %v", l.stated())
	w := l.wb()
	past, err := w.k.Store().Rows(w.ctx, knowledge.Assertions, store.Query{Where: expr.Ne("status", "committed")})
	l.want(err == nil && len(past) == 0, "in the past: %v %v", past, err)

	moved[0] = flaw(1, [2]string{"alphalib", "1.4.3"})
	moved[0]["published"] = "2026-12-20"
	l.drop("vulnerabilities.jsonl", moved...)
	l.has("CVE-2099-0001, alphalib | fixed | 1.4.3")
	l.lacks("CVE-2099-0001, alphalib | fixed | 1.4.2", "CVE-2099-0001, betalib | fixed | 2.0.1",
		"CVE-2099-0001 | affected | CVE-2099-0001, betalib")
	entities := len(l.listed())
	l.obj("KnowledgeService/RunPasses", nil)
	l.want(len(l.listed()) == entities, "a pass merged items: %v", l.listed())

	l.drop("vulnerabilities.jsonl", flaws()...)
	l.has(first...)

	k = l.kinds().Kinds[0]
	k.Active = false
	set := l.setKind(k)
	l.want(len(l.stated()) == 0 && len(l.listed()) == 0, "left: %v %v", l.stated(), l.listed())
	l.setKind(set.Before)
	l.want(slices.Equal(l.stated(), before), "after the undo: %v", l.stated())
	k.Active = true
	k.Rules = slices.DeleteFunc(k.Rules, func(r *pb.Rule) bool { return r.Goes == pb.Goes_GOES_ITEM })
	l.setKind(k)
	l.has("CVE-2099-0001 | affected package | alphalib", "CVE-2099-0001 | fixed | 1.4.2")
	l.lacks(first...)
	for _, r := range k.Rules {
		if r.Field == "affected[].fixed" {
			r.About = "affected[].package.name"
		}
	}
	l.setKind(k)
	l.has("alphalib | fixed | 1.4.2", "betalib | fixed | 2.0.1", "gammalib | fixed | 3.1")
}

// TestFiltersHoldForOneItemOfAList finds a vulnerability by two fields of a list only when one item has both.
func TestFiltersHoldForOneItemOfAList(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	open := flaw(5, [2]string{"alphalib", ""}, [2]string{"betalib", "2.2"})
	l.drop("vulnerabilities.jsonl", append(flaws(), open)...)
	name, version := `{"field":"affected[].package.name","values":[%q]}`, `{"field":"affected[].fixed","values":[%q]}`
	for filter, want := range map[string]int32{
		fmt.Sprintf(name+","+version, "gammalib", "2.10.0"):                                   1,
		fmt.Sprintf(name+","+version, "betalib", "2.10.0"):                                    1,
		fmt.Sprintf(name+","+version, "alphalib", "2.0.1"):                                    0,
		fmt.Sprintf(name+","+name, "alphalib", "betalib"):                                     2,
		fmt.Sprintf(name, "alphalib") + `,{"field":"affected[].fixed","test":"TEST_HAS_NOT"}`: 1,
		fmt.Sprintf(name, "alphalib") + `,{"field":"severity","values":["low"]}`:              2,
	} {
		l.want(l.find(filter).Total == want, "%s: %d, want %d", filter, l.find(filter).Total, want)
	}

	w := l.wb()
	_, st, err := d.Records.Home.In(w.ctx, scope.Default)
	l.want(err == nil, "%v", err)
	_, err = st.Update(w.ctx, records.Tables[0], expr.NotNull("id"), "", store.Row{"items": nil})
	l.want(err == nil, "%v", err)
	both := fmt.Sprintf(name+","+version, "alphalib", "2.0.1")
	l.want(l.find(both).Total == 1, "records of an older version: %d", l.find(both).Total)
	l.follow()
	l.want(l.find(both).Total == 0, "their items were not read: %d", l.find(both).Total)
}

// TestAPersonSetsTheItemsOfAList has lists in lists, items that are called the same and items without a name, and
// refuses what is no list of objects.
func TestAPersonSetsTheItemsOfAList(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	order := func(n int, lines ...any) map[string]any {
		return map[string]any{"id": fmt.Sprintf("O-%d", n), "status": "open", "tags": []string{"a"}, "lines": lines}
	}
	line := func(sku string, count int, parcels ...any) any {
		return map[string]any{"sku": sku, "count": count, "parcels": parcels}
	}
	parcel := func(weight int) any { return map[string]any{"weight": weight} }
	first := order(1, line("bolt", 2, parcel(5), parcel(7)), line("bolt", 9), line("nut", 4, parcel(5)))
	rest := []map[string]any{order(2, line("nut", 1)), order(3, line("bolt", 3, parcel(1)))}
	l.drop("orders.jsonl", append(rest, first)...)
	k := l.kinds().Kinds[0]
	rule := func(field string, goes pb.Goes, name string) *pb.Rule {
		return &pb.Rule{Field: field, Goes: goes, Name: name}
	}
	k.Rules = []*pb.Rule{rule("lines[].parcels[].weight", pb.Goes_GOES_FACT, "weight"),
		rule("lines[].sku", pb.Goes_GOES_THING, "Part"), rule("lines[].count", pb.Goes_GOES_FACT, "count"),
		rule("lines[].parcels[]", pb.Goes_GOES_ITEM, "Parcel"), rule("lines[]", pb.Goes_GOES_ITEM, "Order line"),
		rule("status", pb.Goes_GOES_FACT, "status")}
	l.setKind(k)
	want := []string{"O-1 | lines | O-1, bolt", "O-1, bolt | sku | bolt", "O-1, bolt | count | 2",
		"O-1 | lines | O-1, bolt (2)", "O-1, bolt (2) | count | 9", "O-1, bolt | parcels | O-1, bolt, 2",
		"O-1, bolt, 2 | weight | 7", "O-1, nut, 1 | weight | 5", "O-1 | status | open"}
	l.has(want...)
	before := l.stated()
	l.drop("orders.jsonl", append(rest, order(1, line("nut", 4, parcel(5)), line("bolt", 9),
		line("bolt", 2, parcel(5), parcel(7))))...)
	l.want(slices.Equal(l.stated(), before), "the order changed the graph: %v", l.stated())
	for _, bad := range []string{"lines", "tags[]"} {
		k.Rules = []*pb.Rule{rule(bad, pb.Goes_GOES_ITEM, "Thing")}
		body, err := protojson.Marshal(&pb.SetKindRequest{Kind: k})
		l.want(err == nil && l.recorded("SetKind", string(body), nil) == http.StatusBadRequest, "taken: %s", bad)
	}
}

// storedOnly stores a file as a load does, without following the documents for the facts, and runs the records job.
func (l client) storedOnly(name string, objects ...map[string]any) {
	l.t.Helper()
	var b strings.Builder
	for _, o := range objects {
		raw, _ := json.Marshal(o)
		b.Write(append(raw, '\n'))
	}
	ctx := core.FollowLater(scope.With(l.t.Context(), scope.Default))
	view, err := l.d.Ingest.Read(ctx, ingest.Drop{Name: name, Data: []byte(b.String()), By: "tester"})
	l.want(err == nil && view.Status == "done", "%s: %v", name, err)
	l.follow()
}

// TestTwoNewerTextsBeforeTheirFactsAreFollowed changes a record twice. The second text has neither the field
// sensor_build nor the tag t1.
func TestTwoNewerTextsBeforeTheirFactsAreFollowed(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.drop("alerts.jsonl", someAlerts(6)...)
	k := l.kinds().Kinds[0]
	k.Rules = append(k.Rules, &pb.Rule{Field: "tags[]", Goes: pb.Goes_GOES_THING, Name: "Tag"},
		&pb.Rule{Field: "sensor_build", Goes: pb.Goes_GOES_FACT, Name: "build"})
	k.NameField = "id"
	l.setKind(k)
	second := someAlerts(6)
	second[1]["score"] = 999
	l.storedOnly("alerts.jsonl", second...)
	third := someAlerts(6)
	third[1]["score"] = 1000
	delete(third[1], "sensor_build")
	third[1]["tags"] = []string{"auth", "zzz"}
	l.storedOnly("alerts.jsonl", third...)
	if err := d.Catch(t.Context(), scope.Default); err != nil {
		t.Fatal(err)
	}
	l.follow()
	for _, f := range l.stated() {
		if f == "A-1 | build | b7" || f == "A-1 | tags | t1" {
			t.Errorf("the record no longer says it, the graph still does: %s", f)
		}
	}
}

// TestEveryRecordOfAFileIsKept drops two files.
func TestEveryRecordOfAFileIsKept(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	view, err := l.d.Ingest.Read(scope.With(l.t.Context(), scope.Default), ingest.Drop{Name: "n.jsonl",
		Data: []byte("{\"id\":1,\"mass\":1}\n{\"id\":2,\"mass\":1e400}\n"), By: "tester"})
	if err != nil || view.Status != "done" {
		t.Errorf("a number with a large exponent: %v %s %s", err, view.Status, *view.Error)
	}
	l.drop("mix.jsonl", map[string]any{"id": "x", "colour": "blue"}, map[string]any{"id": "x", "colour": "green"},
		map[string]any{"id": "x (2)", "colour": "black"})
	if got := l.find(`{"field":"colour","test":"TEST_HAS"}`).Total; got != 3 {
		t.Errorf("%d records of 3", got)
	}
}

// TestAKindIsLearnedOnAfterAnUndo switches the kind of the tickets off and takes that back. The customers come later.
func TestAKindIsLearnedOnAfterAnUndo(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.drop("tickets.jsonl", tickets(12)...)
	k := l.kindCalled("Ticket")
	k.Active = false
	l.setKind(l.setKind(k).Before)
	l.drop("customers.jsonl", customers(6)...)
	if !slices.Contains(l.stated(), "Problem 0 | customer | Juniper Foods") {
		t.Errorf("the tickets are not linked to the customers, the author of the kind is %v",
			l.kindCalled("Ticket").Author)
	}
}

// TestAFieldWithoutLettersGetsNoRule lists the kind that argus proposed and sends it back switched off.
func TestAFieldWithoutLettersGetsNoRule(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	var objs []map[string]any
	for i := range 12 {
		objs = append(objs, map[string]any{"id": fmt.Sprintf("A-%d", i), "title": fmt.Sprintf("Thing %d", i),
			"severity": []string{"high", "low"}[i%2], "%": []string{"red", "green"}[i%2]})
	}
	l.drop("alerts.jsonl", objs...)
	k := l.kinds().Kinds[0]
	for _, r := range k.Rules {
		if r.Name == "" {
			t.Errorf("the rule for the field %q has no name", r.Field)
		}
	}
	k.Active = false
	body, _ := protojson.Marshal(&pb.SetKindRequest{Kind: k})
	if code := l.recorded("SetKind", string(body), &pb.SetKindResponse{}); code != http.StatusOK {
		t.Errorf("switching the kind off as it was listed: %d", code)
	}
}

// TestAPageBehindTheLastRecordIsEmpty asks for pages that are gone, one of them behind the largest number.
func TestAPageBehindTheLastRecordIsEmpty(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.drop("alerts.jsonl", someAlerts(6)...)
	for _, cursor := range []string{"6", "50", "9223372036854775807"} {
		out := &pb.FindRecordsResponse{}
		code := l.recorded("FindRecords", `{"page":{"size":4,"cursor":"`+cursor+`"}}`, out)
		if code != http.StatusOK || out.Total != 6 || len(out.Records) != 0 || out.GetPage().GetNext() != "" {
			t.Errorf("cursor %s: status %d, %v", cursor, code, out)
		}
	}
}

// What records report about their work.

// TestRecordsAreMeasured loads tickets before their customers, so that their links are open at first.
func TestRecordsAreMeasured(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.drop("tickets.jsonl", tickets(12)...)
	links := func(outcome string) float64 {
		return mem.Total("argus.records.links", map[string]string{"outcome": outcome})
	}
	before := links("found")
	l.drop("customers.jsonl", customers(6)...)
	l.want(links("found") >= before+12, "%v links were found, %v before the customers", links("found"), before)
	written := mem.Total("argus.records.written", map[string]string{"outcome": "written"})
	l.want(written >= 18, "%v records were written", written)
	k := l.kindCalled("Ticket")
	k.Active = false
	l.setKind(k)
	l.follow()
	removed := mem.Total("argus.records.written", map[string]string{"outcome": "removed"})
	l.want(removed == 12, "%v records were taken out", removed)
}
