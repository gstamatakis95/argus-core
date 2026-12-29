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
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies"
)

// sorts calls TaxonomiesService, reads the answer into out and returns the status.
func (l client) sorts(method, body string, out proto.Message) int {
	l.t.Helper()
	path, h := (&taxonomies.Handler{S: l.d.Taxonomies}).Mount()
	r := httptest.NewRequestWithContext(l.t.Context(), http.MethodPost, path+method, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		l.t.Log(method, w.Body.String())
	} else if err := protojson.Unmarshal(w.Body.Bytes(), out); err != nil {
		l.t.Fatal(err)
	}
	return w.Code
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
		raw := l.do(201, "POST", "/documents", nil, map[string]any{"format": "text", "content": letter(about, from+i),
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

	l.do(200, "DELETE", "/documents/"+more[0], map[string]string{"by": "dana"}, nil)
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
	dom, err := llmgateway.Build(t.Context(), llmgateway.Options{})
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
