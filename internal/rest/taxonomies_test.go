// Tests of taxonomies over the real domains: a tree is drafted from documents, new documents are filed, people change
// the tree and take it back, files go in and out, and a stand-in for a model answers what only a model can.

package rest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/taxonomies"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway/providers"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// sorts calls TaxonomiesService, reads the answer into out and returns the status.
func (l client) sorts(method, body string, out proto.Message) int {
	l.t.Helper()
	w := l.rpc(l.d.Taxonomies.Calls(), method, body)
	return l.answered(method, w, out)
}

// sorted is sorts for a call that must work.
func (l client) sorted(method, body string, out proto.Message) {
	l.t.Helper()
	code := l.sorts(method, body, out)
	l.want(code == http.StatusOK, "%s %s: %d", method, body, code)
}

// taxonomy reads a taxonomy after the jobs are done.
func (l client) taxonomy(id string) *pb.Taxonomy {
	l.t.Helper()
	for range 10 {
		l.follows(taxonomies.FollowKind)
	}
	out := &pb.Taxonomy{}
	l.sorted("GetTaxonomy", fmt.Sprintf(`{"id":%q}`, id), out)
	l.want(out.State == pb.State_STATE_READY, "not ready: %v %s", out.State, out.Note)
	return out
}

// changed makes steps and returns the answer.
func (l client) changed(id, steps string) *pb.ChangeTaxonomyResponse {
	l.t.Helper()
	out := &pb.ChangeTaxonomyResponse{}
	l.sorted("ChangeTaxonomy", fmt.Sprintf(`{"id":%q,"steps":[%s],"author":{"id":"dana"}}`, id, steps), out)
	return out
}

// suggested lists the open suggestions.
func (l client) suggested(id string) []*pb.Suggestion {
	l.t.Helper()
	out := &pb.ListSuggestionsResponse{}
	l.sorted("ListSuggestions", fmt.Sprintf(`{"taxonomyId":%q}`, id), out)
	return out.Suggestions
}

// spoken are the words of a few things that customers write about.
var spoken = map[string]string{
	"refund":   "refund card charge money invoice twice billed statement amount credited",
	"password": "password login reset locked email link expired attempt browser code",
	"parcel":   "parcel courier tracking delivery warehouse address delayed shipment door customs",
	"garden":   "tulip soil watering seeds compost pruning greenhouse bulbs fertilizer frost",
}

// letter is a text about one thing, with words that any letter has.
func letter(about string, n int) string {
	r := rand.New(rand.NewPCG(uint64(n), 7)) //nolint:gosec // it must repeat, not be secret
	words, common := strings.Fields(spoken[about]), strings.Fields("hello please help today thanks still again since")
	var out []string
	for range 3 {
		var s []string
		for range 6 {
			s = append(s, words[r.IntN(len(words))], common[r.IntN(len(common))])
		}
		out = append(out, strings.Join(s, " ")+".")
	}
	return strings.Join(out, " ")
}

// letters adds texts about one thing and returns their ids.
func (l client) letters(about string, from, n int) []string {
	l.t.Helper()
	ids := make([]string, n)
	for i := range ids {
		var d map[string]any
		raw := l.do(200, "IngestService/PutDocument",
			map[string]any{"format": "text", "content": letter(about, from+i),
				"ref": fmt.Sprintf("%s-%d", about, from+i)})
		if err := json.Unmarshal(raw, &d); err != nil {
			l.t.Fatal(err)
		}
		ids[i], _ = d["id"].(string)
	}
	return ids
}

// drafted makes a taxonomy of the letters about three things and returns it.
func (l client) drafted() *pb.Taxonomy {
	l.t.Helper()
	for _, about := range []string{"refund", "password", "parcel"} {
		l.letters(about, 0, 15)
	}
	t := &pb.Taxonomy{}
	l.sorted("CreateTaxonomy", `{"name":"Letters","author":{"id":"dana"}}`, t)
	l.want(t.State == pb.State_STATE_DRAFTING, "state %v", t.State)
	return l.taxonomy(t.Id)
}

// on is the subject whose words are about something.
func (l client) on(t *pb.Taxonomy, what string) *pb.Subject {
	l.t.Helper()
	i := slices.IndexFunc(t.Subjects, func(x *pb.Subject) bool {
		n := 0
		for _, w := range x.Words {
			if slices.Contains(strings.Fields(spoken[what]), w.Text) {
				n++
			}
		}
		return n > 4
	})
	if i < 0 {
		l.t.Fatalf("no subject about %s in %v", what, t.Subjects)
	}
	return t.Subjects[i]
}

// under reads the documents of a subject.
func (l client) under(t *pb.Taxonomy, subject string) *pb.GetSubjectResponse {
	l.t.Helper()
	out := &pb.GetSubjectResponse{}
	l.sorted("GetSubject", fmt.Sprintf(`{"taxonomyId":%q,"subjectId":%q,"limit":200}`, t.Id, subject), out)
	return out
}

// TestTaxonomyFromDocuments drafts a tree, files new documents, finds a new subject and forgets a deleted document.
func TestTaxonomyFromDocuments(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := l.drafted()
	l.want(len(tax.Subjects) == 3 && tax.Documents == 45 && tax.Filed == 45, "tree %v", tax)
	l.want(tax.Measures.Filed == 1 && tax.Measures.Levels == 1, "measures %v", tax.Measures)
	refunds := l.on(tax, "refund")
	l.want(refunds.Documents == 15 && refunds.Label != "", "refunds %v", refunds)
	got := l.under(tax, refunds.Id)
	l.want(got.Total == 15 && len(got.Documents) == 15 && got.Documents[0].Quote != "" &&
		got.Documents[0].By == pb.By_BY_ARGUS, "documents %v", got)

	more := l.letters("refund", 100, 5)
	tax = l.taxonomy(tax.Id)
	l.want(l.on(tax, "refund").Documents == 20, "new documents are not filed: %v", tax)
	of := &pb.GetDocumentSubjectsResponse{}
	l.sorted("GetDocumentSubjects", fmt.Sprintf(`{"documentId":%q}`, more[0]), of)
	l.want(len(of.Filed) == 1 && of.Filed[0].SubjectId == refunds.Id && of.Filed[0].Path[0] == refunds.Label, "%v", of)

	l.letters("garden", 0, 30)
	tax = l.taxonomy(tax.Id)
	l.want(l.on(tax, "garden").Documents >= 28 && len(tax.Subjects) == 4, "no new subject: %v", tax)
	done := &pb.ListChangesResponse{}
	l.sorted("ListChanges", fmt.Sprintf(`{"taxonomyId":%q}`, tax.Id), done)
	l.want(len(done.Changes) == 2 && done.Changes[0].Author.Id == "argus" && done.Changes[0].Reason != "", "%v", done)

	l.do(200, "SourcesService/DeleteSource", map[string]any{"id": more[0]})
	l.sorted("GetDocumentSubjects", fmt.Sprintf(`{"documentId":%q}`, more[0]), of)
	l.want(l.on(l.taxonomy(tax.Id), "refund").Documents == 19, "a deleted document is still filed")
}

// TestTaxonomyByHand changes a tree step by step, previews, places a document and takes everything back.
func TestTaxonomyByHand(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := l.drafted()
	refunds, parcels := l.on(tax, "refund").Id, l.on(tax, "parcel").Id
	money := `{"add":{"label":"Shop"}},{"move":{"id":%q,"parentId":"new:Shop"}},{"edit":{"id":%q,"label":"Money back"}}`
	steps := fmt.Sprintf(money, refunds, refunds)
	seen := &pb.ChangeTaxonomyResponse{}
	l.sorted("ChangeTaxonomy", fmt.Sprintf(`{"id":%q,"preview":true,"steps":[%s]}`, tax.Id, steps), seen)
	l.want(len(seen.Taxonomy.Subjects) == 4 && seen.ChangeId == "" && seen.Title != "", "preview %v", seen)
	l.want(len(l.taxonomy(tax.Id).Subjects) == 3, "a preview changed the tree")

	made := l.changed(tax.Id, steps)
	now := l.taxonomy(tax.Id)
	shop := now.Subjects[slices.IndexFunc(now.Subjects, func(x *pb.Subject) bool { return x.Label == "Shop" })]
	l.want(shop.DocumentsBelow == 15 && shop.Documents == 0 && shop.ByPerson, "shop %v", shop)
	merged := l.changed(tax.Id, fmt.Sprintf(`{"merge":{"ids":[%q],"into":%q}}`, parcels, refunds))
	now = l.taxonomy(tax.Id)
	l.want(len(now.Subjects) == 3 && now.Filed == 45, "merged %v", now)
	one := now.Subjects[slices.IndexFunc(now.Subjects, func(x *pb.Subject) bool { return x.Id == refunds })]
	l.want(one.Label == "Money back" && one.Documents == 30 && len(one.OtherNames) > 0, "merged %v", one)

	l.want(l.sorts("UndoChange", fmt.Sprintf(`{"id":%q}`, made.ChangeId), &pb.UndoChangeResponse{}) == 400,
		"a change is undone before the one after it")
	for _, id := range []string{merged.ChangeId, made.ChangeId} {
		l.sorted("UndoChange", fmt.Sprintf(`{"id":%q,"author":{"id":"dana"}}`, id), &pb.UndoChangeResponse{})
	}
	now = l.taxonomy(tax.Id)
	l.want(len(now.Subjects) == 3 && l.on(now, "refund").Documents == 15 && l.on(now, "parcel").Documents == 15,
		"undone %v", now)

	doc := l.under(tax, refunds).Documents[0].Id
	put := &pb.PlaceDocumentResponse{}
	l.sorted("PlaceDocument", fmt.Sprintf(`{"taxonomyId":%q,"subjectId":%q,"documentId":%q}`, tax.Id, parcels, doc),
		put)
	l.sorted("PlaceDocument", fmt.Sprintf(`{"taxonomyId":%q,"subjectId":%q,"documentId":%q,"out":true}`, tax.Id,
		refunds, doc), &pb.PlaceDocumentResponse{})
	now = l.taxonomy(tax.Id)
	l.want(l.on(now, "refund").Documents == 14 && l.on(now, "parcel").Documents == 16, "placed %v", now)
	l.sorted("UndoChange", fmt.Sprintf(`{"id":%q}`, put.ChangeId), &pb.UndoChangeResponse{})
	l.want(l.on(l.taxonomy(tax.Id), "parcel").Documents == 15, "the undone place is still there")

	for _, bad := range []string{`{"add":{"label":" "}}`, `{"remove":{"id":"nope"}}`, `{}`,
		fmt.Sprintf(`{"edit":{"id":%q,"label":%q}}`, refunds, l.on(now, "parcel").Label),
		fmt.Sprintf(`{"move":{"id":%q,"parentId":%q}}`, refunds, refunds)} {
		code := l.sorts("ChangeTaxonomy", fmt.Sprintf(`{"id":%q,"steps":[%s]}`, tax.Id, bad), seen)
		l.want(code == 400 || code == 404, "%s is taken", bad)
	}
}

// TestTaxonomyOfSubjectsByName files documents under subjects that a person only named, and suggests instead of
// changing what a person made.
func TestTaxonomyOfSubjectsByName(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := &pb.Taxonomy{}
	l.sorted("CreateTaxonomy", `{"name":"Mine","empty":true,"upkeep":"UPKEEP_ASK"}`, tax)
	l.changed(tax.Id, `{"add":{"label":"Refunds","otherNames":["card charge"]}},{"add":{"label":"Passwords",
		"definition":"Login and password reset"}}`)
	l.letters("refund", 0, 20)
	l.letters("password", 0, 20)
	l.letters("garden", 0, 20)
	tax = l.taxonomy(tax.Id)
	for _, x := range tax.Subjects {
		l.want(x.Documents >= 18 && x.Documents <= 22 && x.ByPerson, "subject %v", x)
	}
	rest := l.under(tax, "")
	l.want(rest.Subject == nil && rest.Total >= 18, "left over %d", rest.Total)
	open := l.suggested(tax.Id)
	l.want(len(open) == 1 && len(open[0].Steps) == 1 && open[0].Steps[0].GetAdd() != nil && !open[0].ByModel, "%v",
		open)
	got := &pb.DecideSuggestionResponse{}
	l.sorted("DecideSuggestion", fmt.Sprintf(`{"id":%q,"accept":true,"author":{"id":"dana"}}`, open[0].Id), got)
	l.want(got.ChangeId != "" && len(l.suggested(tax.Id)) == 0, "decided %v", got)
	l.want(l.on(l.taxonomy(tax.Id), "garden").Documents >= 18, "an accepted subject has no documents")
	l.want(l.sorts("DecideSuggestion", fmt.Sprintf(`{"id":%q}`, open[0].Id), got) == 400, "decided twice")
	l.want(l.sorts("AskForChanges", fmt.Sprintf(`{"taxonomyId":%q,"kind":"KIND_CHECK"}`, tax.Id),
		&pb.ListSuggestionsResponse{}) == 400, "a check without a model")
}

// TestTaxonomyFiles writes a taxonomy as SKOS and as CSV, reads both again, and refuses files that make no sense.
func TestTaxonomyFiles(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	csv := "id,subject,broader,definition,other names\n" +
		"1,Shop,,What we sell,\n2,Returns,1,\"Sent, back\",Send back | RMA\n" +
		"3,Garden,,,\n4,Returns,3,,\n"
	first := &pb.Taxonomy{}
	l.create("One", csv, "FORMAT_CSV", first)
	l.want(len(first.Subjects) == 4, "read %v", first.Subjects)
	for _, f := range []string{"FORMAT_SKOS", "FORMAT_CSV"} {
		file, again := &pb.ExportTaxonomyResponse{}, &pb.Taxonomy{}
		l.sorted("ExportTaxonomy", fmt.Sprintf(`{"id":%q,"format":%q}`, first.Id, f), file)
		l.want(strings.HasPrefix(file.FileName, "one."), "file %s", file.FileName)
		l.create("Again "+f, file.Content, f, again)
		l.want(shapeOf(again) == shapeOf(first), "%s: %s is not %s", f, shapeOf(again), shapeOf(first))
	}
	for _, bad := range []string{"", "a,b\n1,2\n", "subject,broader\nA,B\n", "subject,broader\nA,B\nB,A\n"} {
		body, _ := json.Marshal(map[string]any{"name": "Bad", "content": bad + " ", "format": "FORMAT_CSV"})
		l.want(l.sorts("CreateTaxonomy", string(body), &pb.Taxonomy{}) == 400, "%q is taken", bad)
	}
	l.want(l.sorts("CreateTaxonomy", `{"name":"one"}`, &pb.Taxonomy{}) == 400, "two with one name")
	all := &pb.ListTaxonomiesResponse{}
	l.sorted("ListTaxonomies", `{}`, all)
	l.want(len(all.Taxonomies) == 3 && !all.Model && all.WhyNoModel != "", "list %v", all)
	l.sorted("DeleteTaxonomy", fmt.Sprintf(`{"id":%q}`, first.Id), &pb.DeleteTaxonomyResponse{})
	l.want(l.sorts("GetTaxonomy", fmt.Sprintf(`{"id":%q}`, first.Id), first) == 404, "deleted and there")
}

// create makes a taxonomy from a file.
func (l client) create(name, content, format string, out *pb.Taxonomy) {
	l.t.Helper()
	body, err := json.Marshal(map[string]any{"name": name, "content": content, "format": format})
	if err != nil {
		l.t.Fatal(err)
	}
	l.sorted("CreateTaxonomy", string(body), out)
}

// shapeOf is a tree in words.
func shapeOf(t *pb.Taxonomy) string {
	at := map[string]string{}
	var out []string
	for _, x := range t.Subjects {
		at[x.Id] = at[x.ParentId] + "/" + x.Label
		slices.Sort(x.OtherNames)
		out = append(out, at[x.Id]+x.Definition+strings.Join(x.OtherNames, "|"))
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

// TestTaxonomyInTheGraph shows a taxonomy in the graph, follows its changes there and takes it out again.
func TestTaxonomyInTheGraph(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := l.drafted()
	refund := l.on(tax, "refund")
	refunds := refund.Id
	l.sorted("UpdateTaxonomy", fmt.Sprintf(`{"id":%q,"inGraph":true}`, tax.Id), tax)
	l.changed(tax.Id, fmt.Sprintf(`{"add":{"label":"Shop"}},{"move":{"id":%q,"parentId":"new:Shop"}}`, refunds))
	tax = l.taxonomy(tax.Id)
	at := map[string]string{}
	for _, x := range tax.Subjects {
		l.want(x.EntityId != "", "%s is not in the graph", x.Label)
		at[x.Label] = x.EntityId
	}
	ctx := scope.With(t.Context(), scope.Default)
	k := d.Knowledge
	mentions, err := k.Store().Count(ctx, knowledge.Mentions, expr.Eq("entity_id", at[refund.Label]))
	l.want(err == nil && mentions == 15, "%d mentions %v", mentions, err)
	l.want(l.linked(at["Shop"]) == 1, "refunds are not under the shop")
	l.changed(tax.Id, fmt.Sprintf(`{"move":{"id":%q}},{"edit":{"id":%q,"label":"Money back"}}`, refunds, refunds))
	l.taxonomy(tax.Id)
	l.want(l.linked(at["Shop"]) == 0, "the old link is still there")
	e, err := k.Entity(ctx, at[refund.Label])
	l.want(err == nil && store.Str(e, "name") == "Money back", "entity %v %v", e, err)
	l.sorted("UpdateTaxonomy", fmt.Sprintf(`{"id":%q,"inGraph":false}`, tax.Id), tax)
	e, err = k.Entity(ctx, at["Shop"])
	l.want(err == nil && store.Str(e, "status") == "orphaned", "entity %v %v", e, err)
}

// scripted stands in for a model: it answers by the first words of the prompt.
type scripted struct {
	forbidden
	broken bool
	asked  []string
}

// Info names it and says that it can answer in a form.
func (*scripted) Info() *gatewayv1.ProviderInfo { return &gatewayv1.ProviderInfo{Name: "scripted"} }

// Generate answers.
func (s *scripted) Generate(_ context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	if s.broken {
		return nil, errors.New("the model is out of order")
	}
	first, _, _ := strings.Cut(req.System, ".")
	s.asked = append(s.asked, first)
	in := map[string]any{}
	if err := json.Unmarshal([]byte(req.Messages[0].Content[0].GetText()), &in); err != nil {
		return nil, err
	}
	out, err := json.Marshal(s.answer(first, in))
	return &gatewayv1.GenerateResponse{Content: []*gatewayv1.ContentPart{{
		Part: &gatewayv1.ContentPart_Text{Text: string(out)}}}}, err
}

// about says which of the things something is about.
func about(x any) string {
	text, err := json.Marshal(x)
	for _, k := range []string{"refund", "password", "parcel", "garden"} {
		if err == nil && strings.Contains(string(text), strings.Fields(spoken[k])[0]) {
			return k
		}
	}
	return "nothing"
}

// fromTheTop gives documents their topics, or makes a subject of each topic.
func fromTheTop(documents, topics []any) map[string]any {
	var read, made []any
	for i, d := range documents {
		read = append(read, map[string]any{"n": i, "topic": about(d)})
	}
	for i, x := range topics {
		made = append(made, map[string]any{"label": "Letters on " + about(x), "definition": "Read by a model",
			"other_names": []any{}, "topics": []any{i}})
	}
	return map[string]any{"documents": read, "subjects": made}
}

// answer says what a good model could.
func (*scripted) answer(first string, in map[string]any) map[string]any {
	list := func(k string) []any { l, _ := in[k].([]any); return l }
	switch {
	case strings.HasPrefix(first, "You make a taxonomy"):
		out := []any{map[string]any{"label": "Orders", "parent": "", "definition": "What was bought",
			"other_names": []any{},
			"groups":      []any{}}}
		for i, g := range list("groups") {
			parent := "Orders"
			if about(g) == "password" {
				parent = ""
			}
			out = append(out, map[string]any{"label": "About " + about(g), "parent": parent, "definition": "Letters",
				"other_names": []any{}, "groups": []any{i, 99}})
		}
		return map[string]any{"subjects": out}
	case strings.HasPrefix(first, "You read documents"), strings.HasPrefix(first, "You make one level"):
		return fromTheTop(list("documents"), list("topics"))
	case strings.HasPrefix(first, "You name subjects"):
		var out []any
		for i, g := range list("subjects") {
			out = append(out, map[string]any{"n": i, "label": "Better " + about(g), "definition": "Named by a model",
				"other_names": []any{}})
		}
		return map[string]any{"names": out}
	case strings.HasPrefix(first, "You file documents"):
		var out []any
		for i := range list("documents") {
			out = append(out, map[string]any{"n": i, "subjects": []any{0, 77}, "quote": "Nobody knows this word"})
		}
		return map[string]any{"documents": out}
	case strings.HasPrefix(first, "You judge"):
		return map[string]any{"verdicts": []any{map[string]any{"n": 0, "good": false, "reason": "It is one letter"}}}
	}
	step := map[string]any{"op": "edit", "subject": "s1", "label": "Checked", "parent": "", "into": "",
		"definition":  "",
		"other_names": []any{}}
	lost := map[string]any{"op": "remove", "subject": "s99", "label": "", "parent": "", "into": "", "definition": "",
		"other_names": []any{}}
	return map[string]any{"changes": []any{
		map[string]any{"title": "Say it better", "reason": "It is clearer", "steps": []any{step}},
		map[string]any{"title": "Nonsense", "reason": "", "steps": []any{lost}}}}
}

// modelled serves the API with a stand-in for a model, which the taxonomies ask at every stage.
func modelled(t *testing.T) (client, *scripted) {
	t.Helper()
	dom, err := llmgateway.Build(t.Context(), llmgateway.Options{Providers: []port.Provider{providers.NewHash(0)}})
	if err != nil {
		t.Fatal(err)
	}
	m := &scripted{}
	dom.Gateway.Register(m)
	on := map[string]*settingsv1.Algorithm{}
	for _, stage := range []string{"taxonomy_build", "taxonomy_names", "taxonomy_filing", "taxonomy_upkeep"} {
		on[stage] = &settingsv1.Algorithm{Name: proto.String("model")}
	}
	rules := "heuristic"
	d, err := core.Open(t.Context(), core.Options{URL: dbtest.Database(t), LLM: dom, Config: config.Config{
		Settings: config.Settings{Settings: &settingsv1.Settings{Algorithms: on,
			Extraction: &settingsv1.Extraction{Backend: &rules}}}}})
	if err != nil {
		t.Fatal(err)
	}
	_, h := guarded(d)
	srv := httptest.NewServer(h)
	t.Cleanup(func() {
		srv.Close()
		d.Close()
	})
	return client{t: t, d: d, srv: srv}, m
}

// TestTaxonomyWithAModel has a stand-in for a model draft, name, file and judge, and asks it for changes.
func TestTaxonomyWithAModel(t *testing.T) {
	l, m := modelled(t)
	tax := l.drafted()
	var labels []string
	for _, x := range tax.Subjects {
		labels = append(labels, x.Label)
	}
	l.want(slices.Contains(labels, "Orders") && slices.Contains(labels, "About password") && tax.Measures.Levels == 2,
		"%v", labels)
	l.letters("garden", 0, 1)
	tax = l.taxonomy(tax.Id)
	l.want(tax.Filed == 46, "the model filed nothing: %v", tax)

	ask := func(more string) []*pb.Suggestion {
		out := &pb.ListSuggestionsResponse{}
		l.sorted("AskForChanges", fmt.Sprintf(`{"taxonomyId":%q,%s}`, tax.Id, more), out)
		return out.Suggestions
	}
	got := ask(`"kind":"KIND_CHECK"`)
	l.want(len(got) == 1 && got[0].ByModel && got[0].Title == "Say it better", "check %v", got)
	l.sorted("DecideSuggestion", fmt.Sprintf(`{"id":%q}`, got[0].Id), &pb.DecideSuggestionResponse{})
	l.want(len(ask(`"kind":"KIND_REQUEST","request":"Better names"`)) == 0, "a change is suggested again")
	named := ask(`"kind":"KIND_NAMES"`)
	l.want(len(named) >= 3 && strings.HasPrefix(named[0].Steps[0].GetEdit().GetLabel(), "Better "), "names %v", named)
	for _, first := range []string{"You make a taxonomy", "You file documents", "You check", "You change", "You name"} {
		l.want(slices.ContainsFunc(m.asked, func(s string) bool { return strings.HasPrefix(s, first) }), "never: %s",
			first)
	}
}

// TestTaxonomyFromTheTopDown has the stand-in read the documents themselves.
func TestTaxonomyFromTheTopDown(t *testing.T) {
	l, m := modelled(t)
	l.picks(map[string]string{"taxonomy_build": "topdown"})
	tax := l.drafted()
	at := l.on(tax, "refund")
	l.want(len(tax.Subjects) == 3 && at.Label == "Letters on refund" && at.Definition == "Read by a model", "%v", tax)
	l.want(tax.Filed == 45 && at.Documents == 15 && !slices.ContainsFunc(m.asked, func(s string) bool {
		return strings.HasPrefix(s, "You make a taxonomy")
	}), "filed %v, asked %v", tax, m.asked)
}

// TestTaxonomyWithABrokenModel makes the same tree as without a model when the model does not answer, and says so.
func TestTaxonomyWithABrokenModel(t *testing.T) {
	l, m := modelled(t)
	m.broken = true
	tax := l.drafted()
	l.want(len(tax.Subjects) == 3 && tax.Filed == 45, "tree %v", tax)
	l.want(l.sorts("AskForChanges", fmt.Sprintf(`{"taxonomyId":%q,"kind":"KIND_CHECK"}`, tax.Id),
		&pb.ListSuggestionsResponse{}) == 400, "a check by a broken model")
}

// TestTaxonomyPictures reads what the pictures of a tree are drawn from, and takes a wrong word away from a subject.
func TestTaxonomyPictures(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := l.drafted()
	refunds, parcels := l.on(tax, "refund"), l.on(tax, "parcel")
	l.want(tax.Every == pb.Every_EVERY_DAY && len(tax.Periods) == 1 && refunds.PerPeriod[0] == 15, "growth %v", tax)
	l.want(refunds.Words[0].Weight == 1 && refunds.Words[1].Weight <= 1, "words %v", refunds.Words)
	doc := l.under(tax, refunds.Id).Documents[0].Id
	l.sorted("PlaceDocument", fmt.Sprintf(`{"taxonomyId":%q,"subjectId":%q,"documentId":%q,"author":{"id":"dana"}}`,
		tax.Id, parcels.Id, doc), &pb.PlaceDocumentResponse{})
	tax = l.taxonomy(tax.Id)
	l.want(len(tax.Overlaps) == 1 && tax.Overlaps[0].Documents == 1, "overlaps %v", tax.Overlaps)

	word := refunds.Words[0].Text
	done := l.changed(tax.Id, fmt.Sprintf(`{"edit":{"id":%q,"withoutWords":[%q]}}`, refunds.Id, word))
	l.want(strings.HasSuffix(done.Title, "without "+word), "title %s", done.Title)
	tax = l.taxonomy(tax.Id)
	now := l.on(tax, "refund")
	l.want(now.Words[0].Text != word && slices.Equal(now.WithoutWords, []string{word}) && now.Documents >= 14, "%v",
		now)
	l.sorted("UndoChange", fmt.Sprintf(`{"id":%q,"author":{"id":"dana"}}`, done.ChangeId), &pb.UndoChangeResponse{})
	l.want(l.on(l.taxonomy(tax.Id), "refund").Words[0].Text == word, "the word is not back")
}

// A test that swaps the algorithms of taxonomies for ones that work in another way than those that come with argus: one
// that starts from a list it knows and goes down, one that learns from filed documents, and one that moves subjects.

// init adds the algorithms of this test to the stages.
func init() {
	algo.Register(taxonomies.Builders, "listed", "Goes down a list it knows.", struct{}{},
		func(taxonomies.Tools, struct{}) (taxonomies.Builder, error) { return listed{}, nil })
	algo.Register(taxonomies.Filers, "votes", "Learns which words documents under a subject have.", votes{Least: 3},
		func(_ taxonomies.Tools, v votes) (taxonomies.Filer, error) { return &v, nil })
	algo.Register(taxonomies.Keepers, "mover", "Puts a subject under another.", struct{}{},
		func(taxonomies.Tools, struct{}) (taxonomies.Keeper, error) { return mover{}, nil })
}

// listed is a builder that knows its subjects before it reads. It says which texts belong to the narrow ones alone, has
// one subject that no text is about, and goes deeper than it may.
type listed struct{}

// Build answers with the list.
func (listed) Build(_ context.Context, c *taxonomies.Corpus, _ taxonomies.Plan) ([]*taxonomies.Branch, error) {
	about := func(word string) []int {
		var out []int
		for i, t := range c.Texts {
			if strings.Contains(t.Body, word) {
				out = append(out, i)
			}
		}
		return out
	}
	deep := &taxonomies.Branch{Label: "Too deep", Texts: about("refund")}
	cards := &taxonomies.Branch{Label: "Cards", Under: []*taxonomies.Branch{deep}}
	return []*taxonomies.Branch{
		{Label: "Money", Under: []*taxonomies.Branch{{Label: "Refunds", Under: []*taxonomies.Branch{cards}}}},
		{Label: "Sign-in", Texts: about("password")},
		{Label: "Shipping", Texts: about("parcel")},
		{Label: "Plants"}}, nil
}

// votes is a filer that compares a text with every subject at once, by the words it learned from filed documents.
type votes struct {
	Least int `json:"least"`
	words map[string][]string
}

// Flat says that it looks at the whole tree.
func (*votes) Flat() bool { return true }

// Learn keeps the words of the documents under each subject.
func (*votes) Learn(ctx context.Context, _ *taxonomies.Tree, from taxonomies.Lessons) (json.RawMessage, error) {
	out := map[string][]string{}
	for sub, ids := range from.Filed {
		ts, err := from.Read(ctx, ids)
		if err != nil {
			return nil, err
		}
		for _, t := range ts {
			out[sub] = append(out[sub], strings.Fields(strings.ReplaceAll(t.Body, ".", ""))...)
		}
		slices.Sort(out[sub])
		out[sub] = slices.Compact(out[sub])
	}
	return json.Marshal(out)
}

// Recall takes the words back.
func (v *votes) Recall(learned json.RawMessage) error { return json.Unmarshal(learned, &v.words) }

// File answers with the subject that has the most words of a text, without a quote, and with one that is not there.
func (v *votes) File(_ context.Context, _ *taxonomies.Tree, ts []taxonomies.Text) ([][]taxonomies.Place, error) {
	out := make([][]taxonomies.Place, len(ts))
	for i, t := range ts {
		best, most := "", 0
		for sub, words := range v.words {
			n := 0
			for _, w := range words {
				if strings.Contains(t.Body, w) {
					n++
				}
			}
			if n > most {
				best, most = sub, n
			}
		}
		if most >= v.Least {
			out[i] = []taxonomies.Place{{Subject: "gone", Score: 1}, {Subject: best, Score: 0.42}}
		}
	}
	return out, nil
}

// mover is a keeper with one idea: what is about parcels belongs under money.
type mover struct{}

// Look has the idea without a key, as long as the subject is at the top.
func (mover) Look(_ context.Context, f *taxonomies.Findings) ([]taxonomies.Idea, error) {
	at := map[string]taxonomies.Subject{}
	for _, s := range f.Tree.Subjects {
		at[s.Label] = s
	}
	if at["Shipping"].ID == "" || at["Shipping"].Parent != "" {
		return nil, nil
	}
	return []taxonomies.Idea{{Kind: taxonomies.Other, Title: "Move Shipping", Reason: "It is paid for",
		Moves: []taxonomies.Move{{Op: "move", Subject: at["Shipping"].ID, Parent: at["Money"].ID}}}}, nil
}

// picks saves which algorithms the taxonomies run.
func (l client) picks(names map[string]string) {
	l.t.Helper()
	on := map[string]any{}
	for stage, name := range names {
		on[stage] = map[string]any{"name": name}
	}
	l.do(http.StatusOK, settings+"Put", map[string]any{"settings": map[string]any{"algorithms": on}})
}

// scores counts the documents under a subject that the votes placed, and checks that each has a quote.
func (l client) scores(t *pb.Taxonomy, subject string) (int, int) {
	l.t.Helper()
	voted, got := 0, l.under(t, subject).Documents
	for _, d := range got {
		l.want(d.Quote != "" && d.By == pb.By_BY_ARGUS, "document %v", d)
		if d.Score == 0.42 {
			voted++
		}
	}
	return voted, len(got)
}

// TestTaxonomySwapsAlgorithms runs all of the work with the other algorithms, and goes back to the standard ones.
func TestTaxonomySwapsAlgorithms(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.picks(map[string]string{"taxonomy_build": "listed", "taxonomy_filing": "votes", "taxonomy_upkeep": "mover"})
	tax := l.drafted()
	at := map[string]*pb.Subject{}
	for _, s := range tax.Subjects {
		at[s.Label] = s
	}
	l.want(len(tax.Subjects) == 6 && tax.Measures.Levels == 3 && at["Refunds"].ParentId == at["Money"].Id,
		"tree %v", tax)
	l.want(at["Shipping"].ParentId == at["Money"].Id, "the keeper moved nothing: %v", tax)
	l.want(tax.Filed == 45 && at["Cards"].Documents == 15 && at["Plants"].Documents == 0, "filed %v", tax)
	voted, all := l.scores(tax, at["Cards"].Id)
	l.want(voted == 15 && all == 15, "%d of %d documents by what was learned", voted, all)

	l.changed(tax.Id, fmt.Sprintf(`{"remove":{"id":%q}}`, at["Sign-in"].Id))
	tax = l.taxonomy(tax.Id)
	l.letters("refund", 100, 5)
	tax = l.taxonomy(tax.Id)
	voted, all = l.scores(tax, at["Cards"].Id)
	l.want(voted == all && all >= 20, "after a change %d of %d by what was learned", voted, all)

	l.picks(map[string]string{"taxonomy_filing": "words"})
	tax = l.taxonomy(tax.Id)
	voted, all = l.scores(tax, at["Cards"].Id)
	l.want(voted == 0 && all == 20, "%d of %d documents are still where the other algorithm put them", voted, all)
}

// newly reads what was filed after a cursor to the end, a few documents at a time.
func (l client) newly(id, after string) ([]taxonomies.Filed, string) {
	l.t.Helper()
	var out []taxonomies.Filed
	for {
		got, next, err := l.d.Taxonomies.FiledAfter(l.t.Context(), scope.Default, id, after, 7)
		if err != nil {
			l.t.Fatal(err)
		}
		if len(got) == 0 {
			return out, next
		}
		out, after = append(out, got...), next
	}
}

// TestTaxonomyIsFollowed reads the subjects and what is filed as another domain does, and then only what is new.
func TestTaxonomyIsFollowed(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := l.drafted()
	tree, version, err := d.Taxonomies.Tree(t.Context(), scope.Default, tax.Id)
	l.want(err == nil && len(tree.Subjects) == 3 && len(tree.Subjects[0].Words) > 0, "tree %v %v", tree, err)
	all, at := l.newly(tax.Id, "")
	seen := map[string]bool{}
	for _, f := range all {
		l.want(!seen[f.DocID] && len(f.Places) == 1 && f.Places[0].Subject != "", "filed %v", f)
		seen[f.DocID] = true
	}
	l.want(len(all) == 45, "%d documents", len(all))

	doc, refunds := l.letters("garden", 0, 1)[0], l.on(tax, "refund").Id
	l.taxonomy(tax.Id)
	all, at = l.newly(tax.Id, at)
	l.want(len(all) == 1 && all[0].DocID == doc && len(all[0].Places) == 0, "one that fits nowhere: %v", all)

	l.sorted("PlaceDocument", fmt.Sprintf(`{"taxonomyId":%q,"documentId":%q,"subjectId":%q}`, tax.Id, doc, refunds),
		&pb.PlaceDocumentResponse{})
	all, at = l.newly(tax.Id, at)
	l.want(len(all) == 1 && all[0].Places[0].Subject == refunds && all[0].Places[0].ByPerson, "by a person: %v", all)
	all, _ = l.newly(tax.Id, at)
	l.want(len(all) == 0, "nothing is new: %v", all)

	l.changed(tax.Id, fmt.Sprintf(`{"edit":{"id":%q,"label":"Money back"}}`, refunds))
	_, now, err := d.Taxonomies.Tree(t.Context(), scope.Default, tax.Id)
	l.want(err == nil && now != version, "the version of a changed tree is the same")
}

// Rest (internal/rest). Changes of the tree of a taxonomy that must not break it.

// TestMergesFollowEachOther merges A into B and B into C in one change. What a person decided about a document of A
// must be under C then.
func TestMergesFollowEachOther(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	doc := l.letters("garden", 0, 1)[0]
	lost := 0
	for i := range 12 {
		tax := &pb.Taxonomy{}
		l.sorted("CreateTaxonomy", fmt.Sprintf(`{"name":"T%d","empty":true,"upkeep":"UPKEEP_OFF"}`, i), tax)
		now := l.changed(tax.Id, `{"add":{"label":"Aaa"}},{"add":{"label":"Bbb"}},{"add":{"label":"Ccc"}}`).Taxonomy
		id := map[string]string{}
		for _, x := range now.Subjects {
			id[x.Label] = x.Id
		}
		l.sorted("PlaceDocument", fmt.Sprintf(`{"taxonomyId":%q,"subjectId":%q,"documentId":%q}`, tax.Id, id["Aaa"],
			doc), &pb.PlaceDocumentResponse{})
		l.changed(tax.Id, fmt.Sprintf(`{"merge":{"ids":[%q],"into":%q}},{"merge":{"ids":[%q],"into":%q}}`, id["Aaa"],
			id["Bbb"], id["Bbb"], id["Ccc"]))
		got := l.taxonomy(tax.Id)
		of := l.under(got, id["Ccc"])
		if of.Total != 1 || of.Documents[0].By != pb.By_BY_PERSON {
			lost++
		}
	}
	if lost > 0 {
		t.Fatalf("in %d of 12 taxonomies the document that a person filed is not under the merged subject", lost)
	}
}

// TestUndoRefusesTwoOfOneName renames X, adds a subject with the old name beside it and undoes the rename.
func TestUndoRefusesTwoOfOneName(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := &pb.Taxonomy{}
	l.sorted("CreateTaxonomy", `{"name":"Mine","empty":true,"upkeep":"UPKEEP_OFF"}`, tax)
	x := l.changed(tax.Id, `{"add":{"label":"Billing"}}`).Taxonomy.Subjects[0].Id
	first := l.changed(tax.Id, fmt.Sprintf(`{"edit":{"id":%q,"label":"Invoices"}}`, x))
	l.changed(tax.Id, `{"add":{"label":"Billing"}}`)
	code := l.sorts("UndoChange", fmt.Sprintf(`{"id":%q}`, first.ChangeId), &pb.UndoChangeResponse{})
	var names []string
	for _, s := range l.stateOf(tax.Id).Subjects {
		names = append(names, s.Label)
	}
	slices.Sort(names)
	t.Logf("undo answered %d, the top has %s", code, strings.Join(names, ", "))
	if len(names) == 2 && names[0] == names[1] {
		t.Fatalf("two subjects beside each other are called %s", names[0])
	}
}

// TestTwoEditorsMakeNoCircle repeats the two moves until both are taken.
func TestTwoEditorsMakeNoCircle(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := &pb.Taxonomy{}
	l.sorted("CreateTaxonomy", `{"name":"Mine","empty":true,"upkeep":"UPKEEP_OFF"}`, tax)
	now := l.changed(tax.Id, `{"add":{"label":"X"}},{"add":{"label":"Y"}}`).Taxonomy
	x, y := now.Subjects[0].Id, now.Subjects[1].Id
	move := func(id, under string) int {
		return l.sorts("ChangeTaxonomy", fmt.Sprintf(`{"id":%q,"steps":[{"move":{"id":%q,"parentId":%q}}]}`, tax.Id, id,
			under), &pb.ChangeTaxonomyResponse{})
	}
	for i := range 300 {
		var wg sync.WaitGroup
		var a, b int
		wg.Go(func() { a = move(x, y) })
		wg.Go(func() { b = move(y, x) })
		wg.Wait()
		got := &pb.Taxonomy{}
		l.sorted("GetTaxonomy", fmt.Sprintf(`{"id":%q}`, tax.Id), got)
		if a == 200 && b == 200 {
			t.Fatalf("round %d: both moves were taken, %d subjects in the tree and %d listed", i, got.SubjectCount,
				len(got.Subjects))
		}
		move(x, "")
		move(y, "")
	}
}

// TestUndoMakesNoCircle moves X from under P to the top, then P under X, then undoes the first move.
func TestUndoMakesNoCircle(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := &pb.Taxonomy{}
	l.sorted("CreateTaxonomy", `{"name":"Mine","empty":true,"upkeep":"UPKEEP_OFF"}`, tax)
	now := l.changed(tax.Id, `{"add":{"label":"P"}},{"add":{"label":"X","parentId":"new:P"}}`).Taxonomy
	id := map[string]string{}
	for _, x := range now.Subjects {
		id[x.Label] = x.Id
	}
	first := l.changed(tax.Id, fmt.Sprintf(`{"move":{"id":%q,"parentId":""}}`, id["X"]))
	l.changed(tax.Id, fmt.Sprintf(`{"move":{"id":%q,"parentId":%q}}`, id["P"], id["X"]))
	code := l.sorts("UndoChange", fmt.Sprintf(`{"id":%q}`, first.ChangeId), &pb.UndoChangeResponse{})
	t.Logf("undo of the first move answered %d", code)
	got := &pb.Taxonomy{}
	l.sorted("GetTaxonomy", fmt.Sprintf(`{"id":%q}`, tax.Id), got)
	t.Logf("subjectCount=%d, subjects listed=%d", got.SubjectCount, len(got.Subjects))
	for _, x := range got.Subjects {
		t.Logf("  %s under %q", x.Label, x.ParentId)
	}
	if code == 200 && len(got.Subjects) == 0 {
		t.Errorf("the undo made a cycle: both subjects are gone from the tree")
	}
	t.Log("now the job that follows the taxonomy runs")
	l.follows(taxonomies.FollowKind)
	t.Log("the job came back")
}

// Rest (internal/rest). What becomes of a taxonomy while its jobs and people work on it at the same time.

// worked runs the queued jobs of taxonomies as a worker does, and says how many there were.
func (l client) worked() int {
	l.t.Helper()
	n := 0
	for {
		got, err := l.d.Jobs.Claim(l.t.Context(), jobs.Claim{Kinds: []string{taxonomies.FollowKind}, Worker: "w",
			N: 10, Cap: 10, Lease: time.Minute})
		if err != nil {
			l.t.Fatal(err)
		}
		if len(got) == 0 {
			return n
		}
		for _, j := range got {
			n++
			if _, err := l.d.Run(l.t.Context(), j); err != nil {
				l.t.Fatal(err)
			}
			if _, err := l.d.Jobs.Finish(l.t.Context(), j.ID, "w", jobs.Outcome{End: "done"}); err != nil {
				l.t.Fatal(err)
			}
		}
	}
}

// stateOf reads the state of a taxonomy.
func (l client) stateOf(id string) *pb.Taxonomy {
	l.t.Helper()
	out := &pb.Taxonomy{}
	l.sorted("GetTaxonomy", fmt.Sprintf(`{"id":%q}`, id), out)
	return out
}

// TestTwoTaxonomiesInOneSecond makes two taxonomies in the same second, with a worker that is quick.
func TestTwoTaxonomiesInOneSecond(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	for _, about := range []string{"refund", "password", "parcel"} {
		l.letters(about, 0, 15)
	}
	l.worked()
	for try := range 5 {
		for time.Now().Nanosecond() > 300_000_000 {
			time.Sleep(10 * time.Millisecond)
		}
		at := time.Now().Unix()
		a, b := &pb.Taxonomy{}, &pb.Taxonomy{}
		l.sorted("CreateTaxonomy", fmt.Sprintf(`{"name":"First %d"}`, try), a)
		ran := l.worked()
		l.sorted("CreateTaxonomy", fmt.Sprintf(`{"name":"Second %d"}`, try), b)
		if time.Now().Unix() != at {
			continue
		}
		again := l.worked()
		t.Logf("jobs after the first: %d, after the second: %d", ran, again)
		t.Logf("first is %v, second is %v with %d subjects", l.stateOf(a.Id).State, l.stateOf(b.Id).State,
			len(l.stateOf(b.Id).Subjects))
		if l.stateOf(b.Id).State == pb.State_STATE_DRAFTING && again == 0 {
			t.Fatalf("the second taxonomy of a second has no job and stays a draft")
		}
		return
	}
}

// TestTakingBackNoDecisionLeavesTheTaxonomyReady clears a decision that is not there, twice.
func TestTakingBackNoDecisionLeavesTheTaxonomyReady(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := l.drafted()
	l.worked()
	refunds := l.on(tax, "refund").Id
	doc := l.under(tax, refunds).Documents[0].Id
	clear := fmt.Sprintf(`{"taxonomyId":%q,"subjectId":%q,"documentId":%q,"clear":true}`, tax.Id, refunds, doc)
	for i := range 2 {
		put := &pb.PlaceDocumentResponse{}
		l.sorted("PlaceDocument", clear, put)
		n := l.worked()
		t.Logf("round %d: change %q, jobs %d, state %v", i, put.ChangeId, n, l.stateOf(tax.Id).State)
	}
	if s := l.stateOf(tax.Id).State; s != pb.State_STATE_READY {
		t.Fatalf("the taxonomy stays %v and no job is queued", s)
	}
}

// TestNoDraftBesideWhatAPersonMade adds subjects while the taxonomy waits for documents. The draft comes on top.
func TestNoDraftBesideWhatAPersonMade(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := &pb.Taxonomy{}
	l.sorted("CreateTaxonomy", `{"name":"Letters"}`, tax)
	l.worked()
	t.Logf("with no documents: %v %q", l.stateOf(tax.Id).State, l.stateOf(tax.Id).Note)
	l.changed(tax.Id, `{"add":{"label":"Refunds","otherNames":["refund card charge"]}},{"add":{"label":"Passwords",
		"otherNames":["password login reset"]}},{"add":{"label":"Parcels","otherNames":["parcel courier delivery"]}}`)
	for _, about := range []string{"refund", "password", "parcel"} {
		l.letters(about, 0, 15)
	}
	got := l.taxonomy(tax.Id)
	for _, s := range got.Subjects {
		t.Logf("  %-28s by a person: %-5v documents: %d", s.Label, s.ByPerson, s.Documents)
	}
	if len(got.Subjects) > 3 {
		t.Fatalf("the draft added %d subjects beside the 3 that a person made", len(got.Subjects)-3)
	}
}

// refusing refuses every subject.
type refusing struct{ taxonomies.Graph }

// Show refuses.
func (refusing) Show(context.Context, taxonomies.Node) (string, error) {
	return "", fault.Invalid("The ontology does not take the words for subjects")
}

// TestOneTaxonomyDoesNotStopTheOthers puts one taxonomy in a graph that refuses it and makes a second one.
func TestOneTaxonomyDoesNotStopTheOthers(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	first := l.drafted()
	d.Taxonomies.Graph = refusing{d.Taxonomies.Graph}
	l.sorted("UpdateTaxonomy", fmt.Sprintf(`{"id":%q,"inGraph":true}`, first.Id), &pb.Taxonomy{})
	second := &pb.Taxonomy{}
	l.sorted("CreateTaxonomy", `{"name":"Second"}`, second)
	for range 6 {
		_, err := d.Run(t.Context(), jobs.Job{Kind: taxonomies.FollowKind, Scope: scope.Default})
		t.Logf("job: %v", err)
	}
	a, b := &pb.Taxonomy{}, &pb.Taxonomy{}
	l.sorted("GetTaxonomy", fmt.Sprintf(`{"id":%q}`, first.Id), a)
	l.sorted("GetTaxonomy", fmt.Sprintf(`{"id":%q}`, second.Id), b)
	t.Logf("first: %v, note %q. second: %v with %d subjects", a.State, a.Note, b.State, len(b.Subjects))
	if b.State == pb.State_STATE_DRAFTING {
		t.Fatalf("the second taxonomy is never drafted, and the first says nothing of the error")
	}
}

// interrupted calls once when the job shows the first subject.
type interrupted struct {
	taxonomies.Graph
	once *func()
}

// Show runs what waits and goes on.
func (g interrupted) Show(ctx context.Context, n taxonomies.Node) (string, error) {
	if do := *g.once; do != nil {
		*g.once = nil
		do()
	}
	return g.Graph.Show(ctx, n)
}

// TestTakenOutOfTheGraphWhileShown takes a taxonomy out of the graph while the job puts it there.
func TestTakenOutOfTheGraphWhileShown(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := l.drafted()
	var do func()
	d.Taxonomies.Graph = interrupted{d.Taxonomies.Graph, &do}
	do = func() {
		l.sorted("UpdateTaxonomy", fmt.Sprintf(`{"id":%q,"inGraph":false}`, tax.Id), &pb.Taxonomy{})
	}
	l.sorted("UpdateTaxonomy", fmt.Sprintf(`{"id":%q,"inGraph":true}`, tax.Id), &pb.Taxonomy{})
	now := l.taxonomy(tax.Id)
	left := 0
	for _, s := range now.Subjects {
		if s.EntityId != "" {
			left++
		}
	}
	t.Logf("in the graph: %v, subjects with an entity: %d of %d", now.InGraph, left, len(now.Subjects))
	if !now.InGraph && left > 0 {
		t.Fatalf("the taxonomy is not in the graph, and %d of its subjects are", left)
	}
}

// TestReadyOnlyWithCountsOfNow adds a subject and files a document there while a job is at its last step.
func TestReadyOnlyWithCountsOfNow(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := l.drafted()
	l.worked()
	doc := l.under(tax, tax.Subjects[0].Id).Documents[0].Id
	var do func()
	d.Taxonomies.Graph = interrupted{d.Taxonomies.Graph, &do}
	l.sorted("UpdateTaxonomy", fmt.Sprintf(`{"id":%q,"inGraph":true}`, tax.Id), &pb.Taxonomy{})
	fresh := ""
	do = func() {
		got := l.changed(tax.Id, `{"add":{"label":"By hand"}}`).Taxonomy
		for _, s := range got.Subjects {
			if s.Label == "By hand" {
				fresh = s.Id
			}
		}
		l.sorted("PlaceDocument", fmt.Sprintf(`{"taxonomyId":%q,"subjectId":%q,"documentId":%q}`, tax.Id, fresh, doc),
			&pb.PlaceDocumentResponse{})
	}
	l.follows(taxonomies.FollowKind)
	now := &pb.Taxonomy{}
	l.sorted("GetTaxonomy", fmt.Sprintf(`{"id":%q}`, tax.Id), now)
	there := l.under(now, fresh).Total
	shown := int32(-1)
	for _, s := range now.Subjects {
		if s.Id == fresh {
			shown = s.Documents
		}
	}
	t.Logf("state %v, the new subject has %d document, its count says %d", now.State, there, shown)
	if now.State == pb.State_STATE_READY && shown != there {
		t.Errorf("the taxonomy says it is ready and counts %d where %d is filed", shown, there)
	}
	t.Logf("jobs that still wait: %d", l.worked())
}

// TestPurgedDocumentLeavesTheTaxonomy purges a document and looks for what the taxonomy still says of it.
func TestPurgedDocumentLeavesTheTaxonomy(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	var doc map[string]any
	raw := l.do(200, "IngestService/PutDocument",
		map[string]any{"format": "text", "ref": "complaint-of-jane-zanzibar", "content": letter("refund", 99) +
			strings.Repeat(" The refund for zanzibarsecret is late.", 6)})
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	id, _ := doc["id"].(string)
	tax := l.drafted()
	of := &pb.GetDocumentSubjectsResponse{}
	l.sorted("GetDocumentSubjects", fmt.Sprintf(`{"documentId":%q}`, id), of)
	if len(of.Filed) == 0 {
		t.Skip("the document is under no subject")
	}
	l.sorted("PlaceDocument", fmt.Sprintf(`{"taxonomyId":%q,"subjectId":%q,"documentId":%q}`, tax.Id,
		l.on(tax, "parcel").Id, id), &pb.PlaceDocumentResponse{})
	l.do(200, "SourcesService/DeleteSource", map[string]any{"id": id, "purge": true})
	l.taxonomy(tax.Id)

	done := &pb.ListChangesResponse{}
	l.sorted("ListChanges", fmt.Sprintf(`{"taxonomyId":%q}`, tax.Id), done)
	named := false
	for _, c := range done.Changes {
		t.Logf("change: %s", c.Title)
		named = named || strings.Contains(c.Title, "zanzibar")
	}
	tree, _, err := d.Taxonomies.Tree(t.Context(), scope.Default, tax.Id)
	if err != nil {
		t.Fatal(err)
	}
	worded := false
	for _, s := range tree.Subjects {
		if v, ok := s.Words["zanzibarsecret"]; ok {
			t.Logf("subject %s is still found by zanzibarsecret (%.3f)", s.Label, v)
			worded = true
		}
	}
	shown := false
	for _, s := range l.taxonomy(tax.Id).Subjects {
		for _, w := range s.Words {
			shown = shown || w.Text == "zanzibarsecret"
		}
	}
	t.Logf("name in the history: %v, word kept with a subject: %v, word shown: %v", named, worded, shown)
	if named || worded {
		t.Fatalf("the purged document is still in the taxonomy")
	}
}

// What taxonomies report about their work.

// TestTaxonomiesAreMeasured drafts a tree, has argus add a subject to it, and reads what was reported.
func TestTaxonomiesAreMeasured(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := l.drafted()
	filed := mem.Total("argus.taxonomies.documents", map[string]string{"found_by": "argus"})
	l.want(filed >= 45, "%v documents were filed", filed)
	l.letters("garden", 0, 25)
	l.taxonomy(tax.Id)
	made := mem.Total("argus.taxonomies.changes", nil)
	l.want(made > 0, "no change of the tree was reported")
	none := mem.Total("argus.taxonomies.documents", map[string]string{"found_by": "none"})
	l.want(none > 0, "no document was without a subject")
}
