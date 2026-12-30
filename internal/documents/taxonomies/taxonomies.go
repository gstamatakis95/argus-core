// Package taxonomies is the taxonomies domain: trees of subjects, from broad to narrow, with the documents that are
// about each. A tree is drafted from the documents, brought in from a file or started empty. A
// job files new documents as they arrive and looks for changes that the documents call for.
// Every change to a tree goes through one place and can be taken back.
//
// The algorithms are in drafts.go and work without a language model. What a model can add goes through
// taxonomies.go. The
// domain reads documents through ports/documents, compares texts through Grouper and reaches the graph through
// the port Graph, and core fills the last two.
package taxonomies

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1/taxonomiesv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

// Quote is the part of a document that says what it is about, in characters.
type Quote struct {
	DocID      string
	Start, End int
	Text       string
}

// Node is a subject as the graph holds it.
type Node struct {
	Entity   string // empty for one that is not there yet
	Label    string
	Others   []string
	Taxonomy string
	Broader  string // the entity of the subject above, empty at the top
	Quotes   []Quote
}

// Graph is what the domain needs of the knowledge graph.
type Graph interface {
	// Show brings the entity of a subject, its link to the one above and the documents that mention it in line, and
	// returns the entity.
	Show(ctx context.Context, n Node) (string, error)
	// Hide takes the entity of a subject out of the graph, with what argus wrote about it.
	Hide(ctx context.Context, entity string) error
}

// Service is the domain. Home is any store of the schema.
type Service struct {
	Home  *store.Store
	Jobs  jobs.Store
	Docs  docs.Reader
	Group Grouper
	Graph Graph
	Gen   port.Generator // the LLM Gateway, nil when there is none

	mu    sync.Mutex
	filed map[scope.Scope]int64 // the last window that following was filed for
}

// file queues a job, unless the scope has one with the key.
func (s *Service) file(ctx context.Context, sc scope.Scope, key string, at time.Time) error {
	return jobs.Once(ctx, s.Jobs, sc, jobs.Job{Kind: FollowKind, DedupeKey: key, RunAfter: at})
}

// tree reads the row of a taxonomy.
func tree(ctx context.Context, st *store.Store, id string) (store.Row, error) {
	r, err := st.Get(ctx, trees, id)
	if err == nil && r == nil {
		err = fault.NotFound("There is no taxonomy %s", id)
	}
	return r, err
}

// of selects the rows of a taxonomy.
func of(id string, more ...expr.Expr) expr.Expr {
	return expr.And(append([]expr.Expr{expr.Eq("taxonomy_id", id)}, more...)...)
}

// load reads a taxonomy as the algorithms use it.
func (*Service) load(ctx context.Context, st *store.Store, tax store.Row) (*Tree, error) {
	id := store.Str(tax, "id")
	rows, err := st.Rows(ctx, subjects, store.Query{Where: of(id), Order: byAge})
	if err != nil {
		return nil, err
	}
	learned, err := st.Rows(ctx, profiles, store.Query{Where: of(id)})
	if err != nil {
		return nil, err
	}
	words := map[string]Profile{}
	for _, r := range learned {
		p := Profile{}
		for w := range store.Map(r, "words") {
			p[w] = store.Float(store.Map(r, "words"), w)
		}
		words[store.Str(r, "id")] = p
	}
	at, err := st.Get(ctx, progress, id)
	if err != nil {
		return nil, err
	}
	common := Common{}
	for w := range store.Map(at, "common") {
		common[w] = store.Float(store.Map(at, "common"), w)
	}
	out := make([]Subject, len(rows))
	for i, r := range rows {
		out[i] = subjectOf(r)
		out[i].Words = wordsOf(r, words)
	}
	return NewTree(planOf(tax), out, common, store.Float(at, "floor")), nil
}

// byAge orders rows by when they were made.
var byAge = []expr.Order{expr.Asc("created_at"), expr.Asc("id")}

// planOf is what people want of a taxonomy.
func planOf(tax store.Row) Plan {
	return Plan{Name: store.Str(tax, "name"), Purpose: store.Str(tax, "purpose"),
		Depth: int(store.Int(tax, "depth"))}
}

// subjectOf reads a subject from its row.
func subjectOf(r store.Row) Subject {
	return Subject{ID: store.Str(r, "id"), Parent: store.Str(r, "parent_id"), Label: store.Str(r, "label"),
		Definition: store.Str(r, "definition"), Others: store.Strings(r, "other_names"),
		Without:  store.Strings(r, "without"),
		ByPerson: store.Bool(r, "by_person"), WordsID: wordsID(r)}
}

// wordsID is the id that the words of a subject are kept under: another one after it absorbed others, so that it has
// its old words again when that is taken back.
func wordsID(r store.Row) string {
	return strings.Join(append([]string{store.Str(r, "id")}, store.Strings(r, "absorbed")...), "+")
}

// wordsOf are the words of a subject with those of the ones it absorbed, so that what fitted one of them still fits.
// They are nil when nothing was learned.
func wordsOf(r store.Row, learned map[string]Profile) Profile {
	if own := learned[wordsID(r)]; len(own) > 0 {
		return own
	}
	out := Profile{}
	for _, id := range append(store.Strings(r, "absorbed"), store.Str(r, "id")) {
		for w, v := range learned[id] {
			out[w] = max(out[w], v)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// texts reads documents as the algorithms take them.
func (s *Service) texts(ctx context.Context, ids []string) ([]Text, error) {
	ds, err := s.current(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]Text, len(ds))
	for i, d := range ds {
		out[i] = textOf(d)
	}
	return out, nil
}

// person is the kind of an author who is no agent.
const person = "human"

// kindOf is the kind of an author as rows hold it.
func kindOf(by *commonv1.Author) string {
	if by.GetKind() == commonv1.AuthorKind_AUTHOR_KIND_AGENT {
		return "agent"
	}
	return person
}

// argus is the author of what the service does on its own.
var argus = &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_AGENT, Id: "argus"}

// upkeeps are the ways of upkeep as rows hold them.
var upkeeps = map[pb.Upkeep]string{pb.Upkeep_UPKEEP_AUTO: "auto", pb.Upkeep_UPKEEP_ASK: "ask",
	pb.Upkeep_UPKEEP_OFF: "off"}

// states are the states as rows hold them.
var states = map[string]pb.State{drafting: pb.State_STATE_DRAFTING, filing: pb.State_STATE_FILING,
	ready: pb.State_STATE_READY, failed: pb.State_STATE_FAILED}

// The access actions of TaxonomiesService. A taxonomy shows lines of the documents, so it takes the right that
// reading the documents takes, and its files take the right to export. Changing one is an edit of the
// ontology's kind: it decides how everybody finds things.

// init registers the actions of the service's procedures.
func init() {
	access.Register(map[string]string{
		taxonomiesv1connect.TaxonomiesServiceListTaxonomiesProcedure:      access.OntologyRead,
		taxonomiesv1connect.TaxonomiesServiceGetTaxonomyProcedure:         access.OntologyRead,
		taxonomiesv1connect.TaxonomiesServiceGetSubjectProcedure:          access.OntologyRead,
		taxonomiesv1connect.TaxonomiesServiceGetDocumentSubjectsProcedure: access.OntologyRead,
		taxonomiesv1connect.TaxonomiesServiceListSuggestionsProcedure:     access.OntologyRead,
		taxonomiesv1connect.TaxonomiesServiceListChangesProcedure:         access.OntologyRead,
		taxonomiesv1connect.TaxonomiesServiceExportTaxonomyProcedure:      access.ExportRun,
		taxonomiesv1connect.TaxonomiesServiceCreateTaxonomyProcedure:      access.OntologyEdit,
		taxonomiesv1connect.TaxonomiesServiceUpdateTaxonomyProcedure:      access.OntologyEdit,
		taxonomiesv1connect.TaxonomiesServiceDeleteTaxonomyProcedure:      access.OntologyEdit,
		taxonomiesv1connect.TaxonomiesServiceChangeTaxonomyProcedure:      access.OntologyEdit,
		taxonomiesv1connect.TaxonomiesServicePlaceDocumentProcedure:       access.OntologyEdit,
		taxonomiesv1connect.TaxonomiesServiceDecideSuggestionProcedure:    access.OntologyEdit,
		taxonomiesv1connect.TaxonomiesServiceAskForChangesProcedure:       access.OntologyEdit,
		taxonomiesv1connect.TaxonomiesServiceUndoChangeProcedure:          access.OntologyEdit,
	})
}

// What a language model adds. The algorithms ask it through Asker, and a person asks it to check a tree, to write
// better names or to change the tree in the way a request says. What it answers is only ever a suggestion.

const (
	// Step is the step of the LLM Gateway that works on trees.
	Step = "subjects"
	// FileStep is the step that files documents, which happens far more often.
	FileStep = "file_documents"

	filePrompt = "taxonomies/file"
)

// asker asks a model through the LLM Gateway.
type asker struct {
	s      *Service
	models *commonv1.Models
}

// holding is an Asker for work with many calls. It says before each that the work goes on, so that no other job takes
// it over.
type holding struct {
	Asker
	hold func() error
}

// Ask holds the work and asks.
func (h holding) Ask(ctx context.Context, prompt string, in any, form map[string]any, out any) error {
	if err := h.hold(); err != nil {
		return err
	}
	return h.Asker.Ask(ctx, prompt, in, form, out)
}

// AskerOf asks a model through the LLM Gateway for work outside of a taxonomy, such as a benchmark.
func AskerOf(gen port.Generator) Asker { return asker{s: &Service{Gen: gen}} }

// tools are what the algorithms work with in the context's scope.
func (s *Service) tools(ctx context.Context) Tools {
	t := Tools{Group: s.Group}
	if s.whyNot(ctx, Step) == "" || s.whyNot(ctx, FileStep) == "" {
		t.Ask = asker{s: s}
	}
	return t
}

// tools are the same for a job at a taxonomy, which says before each call that it goes on.
func (w *worker) tools(ctx context.Context) Tools {
	t := w.s.tools(ctx)
	if t.Ask != nil {
		t.Ask = holding{Asker: t.Ask, hold: func() error { return w.goesOn(ctx) }}
	}
	return t
}

// whyNot says why no model may take a step, empty when one may.
func (s *Service) whyNot(ctx context.Context, step string) string {
	if s.Gen == nil {
		return "No model is configured."
	}
	return kset.WhyOff(ctx, step)
}

// Ask sends a prompt with its data and reads the answer into out. Any failure is a ErrModel.
func (a asker) Ask(ctx context.Context, prompt string, in any, form map[string]any, out any) error {
	step := Step
	if prompt == filePrompt {
		step = FileStep
	}
	if why := a.s.whyNot(ctx, step); why != "" {
		return fmt.Errorf("%w: %s", ErrModel, why)
	}
	data, err := json.Marshal(in)
	if err != nil {
		return err
	}
	schema, err := structpb.NewStruct(form)
	if err != nil {
		return err
	}
	spec := port.Resolve(ctx, step, a.models)
	call := &gatewayv1.CallContext{Step: step}
	if sc, ok := scope.From(ctx); ok {
		call.Scope = &commonv1.Scope{Tenant: sc.Tenant, Namespace: sc.Namespace}
	}
	resp, err := a.s.Gen.Generate(ctx, &gatewayv1.GenerateRequest{Context: call, Model: spec,
		System: instructions(prompt), MaxTokens: spec.GetMaxTokens(), OutputSchema: schema,
		Messages: []*gatewayv1.Message{{Role: "user",
			Content: []*gatewayv1.ContentPart{{Part: &gatewayv1.ContentPart_Text{Text: string(data)}}}}}})
	if err != nil {
		return fmt.Errorf("%w: %s", ErrModel, err.Error())
	}
	raw, err := answered(resp)
	if err == nil {
		err = json.Unmarshal(raw, out)
	}
	if err != nil {
		telemetry.Count("argus.llm.unusable", 1, map[string]string{"step": step})
		return fmt.Errorf("%w in a form that can be read: %s", ErrModel, err.Error())
	}
	return nil
}

// instructions are the prompts by their names.
func instructions(name string) string {
	switch name {
	case "taxonomies/arrange":
		return prompts.Text("taxonomies/arrange")
	case "taxonomies/topics":
		return prompts.Text("taxonomies/topics")
	case "taxonomies/divide":
		return prompts.Text("taxonomies/divide")
	case "taxonomies/name":
		return prompts.Text("taxonomies/name")
	case filePrompt:
		return prompts.Text("taxonomies/file")
	case "taxonomies/judge":
		return prompts.Text("taxonomies/judge")
	case "taxonomies/check":
		return prompts.Text("taxonomies/check")
	}
	return prompts.Text("taxonomies/change")
}

// answered is the JSON of an answer.
func answered(resp *gatewayv1.GenerateResponse) ([]byte, error) {
	if st := resp.GetStructured(); st != nil {
		return st.MarshalJSON()
	}
	for _, p := range resp.GetContent() {
		if t := strings.TrimSpace(p.GetText()); t != "" {
			return []byte(t), nil
		}
	}
	return nil, errors.New("the answer is empty")
}

// Look looks for changes now and stores what it finds as suggestions. It returns the open ones.
func (s *Service) Look(ctx context.Context, sc scope.Scope, m *pb.AskForChangesRequest) ([]*pb.Suggestion, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	tax, err := tree(ctx, st, m.GetTaxonomyId())
	if err != nil {
		return nil, err
	}
	w, err := s.worker(ctx, st, tax)
	if err != nil {
		return nil, err
	}
	f, err := w.findings(ctx)
	if err != nil {
		return nil, err
	}
	f.Within = m.GetSubjectId()
	if _, ok := f.Tree.Get(f.Within); f.Within != "" && !ok {
		return nil, fault.NotFound("There is no subject %s in this taxonomy", f.Within)
	}
	found, err := w.asked(ctx, f, m)
	if err != nil {
		return nil, err
	}
	for _, x := range found {
		e, err := begin(ctx, st, w.id, argus)
		if err != nil {
			return nil, err
		}
		if err := e.steps(ctx, x.steps); err != nil {
			if err := unfit(err); err != nil {
				return nil, err
			}
			continue
		}
		if err := s.suggest(ctx, st, w.id, x, open); err != nil {
			return nil, err
		}
	}
	return s.Suggestions(ctx, sc, w.id, false)
}

// asked finds changes in the way a request asks for.
func (w *worker) asked(ctx context.Context, f *Findings, m *pb.AskForChangesRequest) ([]idea, error) {
	kind := m.GetKind()
	if kind == pb.AskForChangesRequest_KIND_UNSPECIFIED || kind == pb.AskForChangesRequest_KIND_COUNTS {
		clear(f.Seen)
		return w.look(ctx, f)
	}
	if why := w.s.whyNot(ctx, Step); why != "" {
		return nil, fault.Conflict("This needs a language model. %s", why)
	}
	ask := asker{w.s, m.GetModels()}
	request := strings.TrimSpace(m.GetRequest())
	switch {
	case kind == pb.AskForChangesRequest_KIND_NAMES:
		return w.names(ctx, ask, f)
	case kind == pb.AskForChangesRequest_KIND_REQUEST && request == "":
		return nil, fault.Invalid("Say in the request what to change")
	case kind == pb.AskForChangesRequest_KIND_CHECK:
		request = ""
	}
	got, err := Consult(ctx, ask, f, request)
	if errors.Is(err, ErrModel) || errors.Is(err, ErrTooMany) {
		return nil, fault.Invalid("%s", sentence(err))
	}
	if err != nil {
		return nil, err
	}
	var out []idea
	for _, p := range got {
		steps := make([]*pb.Step, len(p.Moves))
		for i, m := range p.Moves {
			steps[i] = stepOf(m)
		}
		out = append(out, idea{key: keyOfSteps(steps), title: p.Title, reason: p.Reason, steps: steps, byModel: true})
	}
	return w.unseen(ctx, out)
}

// unseen leaves out the changes that were brought up before.
func (w *worker) unseen(ctx context.Context, xs []idea) ([]idea, error) {
	had, err := w.st.Distinct(ctx, suggestions, of(w.id), "key")
	return slices.DeleteFunc(xs, func(x idea) bool { return had[x.key] }), err
}

// stepOf is a step of an algorithm as the service takes it.
func stepOf(m Move) *pb.Step {
	switch m.Op {
	case "add":
		return &pb.Step{Step: &pb.Step_Add{Add: &pb.AddSubject{Label: m.Label, ParentId: m.Parent,
			Definition: m.Definition, OtherNames: m.Others}}}
	case "move":
		return &pb.Step{Step: &pb.Step_Move{Move: &pb.MoveSubject{Id: m.Subject, ParentId: m.Parent}}}
	case "merge":
		return &pb.Step{Step: &pb.Step_Merge{Merge: &pb.MergeSubjects{Ids: []string{m.Subject}, Into: m.Into}}}
	case "remove":
		return &pb.Step{Step: &pb.Step_Remove{Remove: &pb.RemoveSubject{Id: m.Subject}}}
	}
	return &pb.Step{Step: &pb.Step_Edit{Edit: describe(m.Subject, m.Label, m.Definition, m.Others)}}
}

// describe is a step that sets what is not empty.
func describe(id, label, definition string, others []string) *pb.EditSubject {
	x := &pb.EditSubject{Id: id, OtherNames: others}
	if label != "" {
		x.Label = &label
	}
	if definition != "" {
		x.Definition = &definition
	}
	return x
}

const (
	mostNamed = 60 // the subjects that get better names in one go
	readNamed = 20 // the documents of each that are read
)

// renaming is a tree on its way to better names.
type renaming struct {
	f     *Findings
	docs  []string
	at    map[string]int // the place of a document
	nodes map[string]*Branch
	order []string
}

// names has a model name the subjects that no person named. Each new name is a suggestion of its own.
func (w *worker) names(ctx context.Context, ask Asker, f *Findings) ([]idea, error) {
	r := &renaming{f: f, at: map[string]int{}, nodes: map[string]*Branch{}}
	var top []*Branch
	above := []string{}
	if x, ok := f.Tree.Get(f.Within); ok {
		top, above = []*Branch{r.node(x)}, f.Tree.Path(x.Parent)
	} else {
		top = r.under("")
	}
	ts, err := w.s.texts(ctx, r.docs)
	if err != nil {
		return nil, err
	}
	place := map[string]int{}
	for i, t := range ts {
		place[t.ID] = i
	}
	for _, n := range r.nodes {
		var now []int
		for _, i := range n.Texts {
			if at, ok := place[r.docs[i]]; ok {
				now = append(now, at)
			}
		}
		n.Texts = now
	}
	c := NewCorpus(ts, f.Tree.Common, w.s.Group)
	err = BetterNames(ctx, ask, c, f.Tree.Plan, above, top)
	if errors.Is(err, ErrModel) {
		return nil, fault.Invalid("%s", sentence(err))
	}
	if err != nil {
		return nil, err
	}
	return w.unseen(ctx, r.ideas())
}

// node is a subject without its name when argus named it, and with it when a person did.
func (r *renaming) node(x Subject) *Branch {
	n := &Branch{}
	if x.ByPerson || len(r.nodes) >= mostNamed {
		n.Label = x.Label
	} else {
		var docs []string
		for _, id := range r.f.Tree.Below(x.ID) {
			docs = append(docs, r.f.Docs[id]...)
		}
		for i := range min(len(docs), readNamed) {
			d := docs[i*len(docs)/min(len(docs), readNamed)]
			if _, ok := r.at[d]; !ok {
				r.at[d], r.docs = len(r.docs), append(r.docs, d)
			}
			n.Texts = append(n.Texts, r.at[d])
		}
		r.nodes[x.ID], r.order = n, append(r.order, x.ID)
	}
	n.Under = r.under(x.ID)
	return n
}

// under are the subjects under one.
func (r *renaming) under(id string) []*Branch {
	var out []*Branch
	for _, x := range r.f.Tree.Under(id) {
		out = append(out, r.node(x))
	}
	return out
}

// ideas are the names that a model gave, one change each.
func (r *renaming) ideas() []idea {
	var out []idea
	for _, id := range r.order {
		n := r.nodes[id]
		x, _ := r.f.Tree.Get(id)
		if n.Label == "" || n.Label == x.Label && n.Definition == x.Definition {
			continue
		}
		steps := []*pb.Step{{Step: &pb.Step_Edit{Edit: describe(id, n.Label, n.Definition,
			append(slices.Clone(x.Others), n.Others...))}}}
		title := "Rename " + x.Label + " to " + n.Label
		if n.Label == x.Label {
			title = "Describe " + x.Label
		}
		out = append(out, idea{key: keyOfSteps(steps), title: title, reason: n.Definition, steps: steps, byModel: true})
	}
	return out
}

// What was done to the trees. Every change is kept with the versions it replaced, so that it can be taken back, whoever
// made it.

// locked runs a change to a tree in one transaction while nobody else changes the same one. What a change was checked
// against is still so when it is written.
func locked(ctx context.Context, st *store.Store, tax string, do func(ctx context.Context) error) error {
	return st.Exclusive(ctx, "tree of "+tax, do)
}

// record runs a change to a tree in one transaction and keeps it there too. do returns what it did, in words, and doc
// is the document that it is about, if any. The id is empty when nothing changed.
func record(ctx context.Context, st *store.Store, tax, reason, doc string, by *commonv1.Author,
	do func(ctx context.Context) (string, error)) (string, error) {
	id := ""
	kept, _ := store.Keeping(ctx)
	err := locked(st.Acting(kept, kindOf(by), by.GetId(), reason, true), st, tax, func(ctx context.Context) error {
		title, err := do(ctx)
		if err != nil {
			return err
		}
		things := st.KeptSoFar(ctx)
		if len(things) == 0 {
			return nil
		}
		id, err = st.Insert(ctx, changes, store.Row{"taxonomy_id": tax, "title": title, "reason": reason,
			"things": store.Normalize(things), "author_kind": kindOf(by), "author": by.GetId(),
			"doc_id": basic.NilIfBlank(doc)})
		return err
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

// Change changes a tree, or says what it would be.
func (s *Service) Change(ctx context.Context, sc scope.Scope, m *pb.ChangeTaxonomyRequest, by *commonv1.Author) (
	*pb.ChangeTaxonomyResponse, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	if _, err := tree(ctx, st, m.GetId()); err != nil {
		return nil, err
	}
	if len(m.GetSteps()) == 0 {
		return nil, fault.Invalid("A change needs at least one step")
	}
	if m.GetPreview() {
		return s.preview(ctx, st, m, by)
	}
	id, title, err := s.change(ctx, st, m.GetId(), m.GetSteps(), m.GetReason(), by)
	if err != nil {
		return nil, err
	}
	now, err := s.One(ctx, sc, m.GetId())
	if err != nil {
		return nil, err
	}
	return &pb.ChangeTaxonomyResponse{Taxonomy: now, ChangeId: id, Title: title}, nil
}

// change makes steps and has the documents filed again where that is needed.
func (s *Service) change(ctx context.Context, st *store.Store, tax string, steps []*pb.Step, reason string,
	by *commonv1.Author) (id, title string, err error) {
	var e *edit
	id, err = record(ctx, st, tax, reason, "", by, func(ctx context.Context) (string, error) {
		if e, err = begin(ctx, st, tax, by); err != nil {
			return "", err
		}
		if err = e.steps(ctx, steps); err != nil {
			return "", err
		}
		return e.title(), e.write(ctx, st)
	})
	if err != nil {
		return "", "", err
	}
	if err := s.learnNew(ctx, st, tax, e.learn); err != nil {
		return "", "", err
	}
	return id, e.title(), s.busy(ctx, st, tax, id)
}

// preview is the tree as steps would make it.
func (s *Service) preview(ctx context.Context, st *store.Store, m *pb.ChangeTaxonomyRequest, by *commonv1.Author) (
	*pb.ChangeTaxonomyResponse, error) {
	e, err := begin(ctx, st, m.GetId(), by)
	if err != nil {
		return nil, err
	}
	if err := e.steps(ctx, m.GetSteps()); err != nil {
		return nil, err
	}
	rows := make([]store.Row, 0, len(e.order))
	for _, id := range e.order {
		rows = append(rows, e.rows[id])
	}
	tax, err := tree(ctx, st, m.GetId())
	if err != nil {
		return nil, err
	}
	out, err := s.shown(ctx, st, tax, rows)
	return &pb.ChangeTaxonomyResponse{Taxonomy: out, Title: e.title()}, err
}

// Changes lists what was done to a tree, the last first.
func (s *Service) Changes(ctx context.Context, sc scope.Scope, tax string, limit int) ([]*pb.Change, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	rows, err := st.Rows(ctx, changes, store.Query{Where: of(tax), Limit: min(cmp.Or(max(limit, 0), 50), 200),
		Order: []expr.Order{expr.Desc("created_at"), expr.Desc("id")}})
	if err != nil {
		return nil, err
	}
	out := make([]*pb.Change, len(rows))
	for i, r := range rows {
		out[i] = &pb.Change{Id: store.Str(r, "id"), Title: store.Str(r, "title"), Reason: store.Str(r, "reason"),
			Author: store.AuthorOf(r), CreatedAt: bitemporal.Stamp(store.Str(r, "created_at")),
			UndoneBy: store.Str(r, "undone_by")}
	}
	return out, nil
}

// Undo takes a change back, all of it or nothing.
func (s *Service) Undo(ctx context.Context, sc scope.Scope, id string, by *commonv1.Author) error {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return err
	}
	r, err := st.Get(ctx, changes, id)
	if err != nil {
		return err
	}
	if r == nil {
		return fault.NotFound("There is no change %s", id)
	}
	if by := store.Str(r, "undone_by"); by != "" {
		return fault.Invalid("This was undone already, by %s", by)
	}
	refs, tax := map[string]bool{}, store.Str(r, "taxonomy_id")
	err = locked(st.Acting(ctx, kindOf(by), by.GetId(), "undo "+id, true), st, tax, func(ctx context.Context) error {
		for _, x := range slices.Backward(store.List(r, "things")) {
			m, _ := x.(map[string]any)
			if err := refsOf(ctx, st, m, refs); err != nil {
				return err
			}
			k := store.Kept{Schema: store.Str(m, "schema"), Kind: store.Str(m, "kind"), ID: store.Str(m, "id"),
				Was: store.Strings(m, "was"), Own: store.Strings(m, "own"), Gone: store.Bool(m, "gone")}
			if err := st.Restore(ctx, k, false); err != nil {
				return err
			}
			if err := refsOf(ctx, st, m, refs); err != nil {
				return err
			}
		}
		e, err := begin(ctx, st, tax, by)
		if err != nil {
			return err
		}
		if err := e.sound(); err != nil {
			return err
		}
		_, err = st.Update(ctx, changes, expr.Eq("id", id), "", store.Row{"undone_by": cmp.Or(by.GetId(), "somebody")})
		return err
	})
	if later, ok := errors.AsType[*store.MovedOn](err); ok {
		return fault.Invalid("Undo the later changes to the same subjects first: %s", later.Error())
	}
	if err != nil {
		return err
	}
	if err := s.again(ctx, st, tax, refs); err != nil {
		return err
	}
	return s.busy(ctx, st, tax, "undone "+id)
}

// refsOf adds the source that a decision about a document is for, when a thing that is put back is one.
func refsOf(ctx context.Context, st *store.Store, thing map[string]any, refs map[string]bool) error {
	if store.Str(thing, "kind") != choices.Name {
		return nil
	}
	c, err := st.Get(ctx, choices, store.Str(thing, "id"))
	if err == nil && c != nil {
		refs[store.Str(c, "source_ref")] = true
	}
	return err
}

// again files the documents of some sources anew.
func (s *Service) again(ctx context.Context, st *store.Store, id string, refs map[string]bool) error {
	if len(refs) == 0 {
		return nil
	}
	tax, err := tree(ctx, st, id)
	if err != nil {
		return err
	}
	w, err := s.worker(ctx, st, tax)
	if err != nil {
		return err
	}
	for ref := range refs {
		ds, err := s.Docs.List(ctx, documents.Query{SourceRef: ref, Current: true})
		if err != nil {
			return err
		}
		for _, d := range ds {
			if err := w.refile(ctx, []string{d.ID}); err != nil {
				return err
			}
		}
	}
	return nil
}

// unchosen forgets what people decided about a source and some subjects.
func unchosen(ctx context.Context, st *store.Store, tax, ref string, ids ...string) error {
	_, err := st.Delete(ctx, choices, of(tax, expr.In("subject_id", ids...), expr.Eq("source_ref", ref)))
	return err
}

// placed reads the subject and the document that a request names.
func (s *Service) placed(ctx context.Context, st *store.Store, m *pb.PlaceDocumentRequest) (store.Row,
	documents.Document, error) {
	var none documents.Document
	x, err := st.Get(ctx, subjects, m.GetSubjectId())
	if err != nil {
		return nil, none, err
	}
	if x == nil || store.Str(x, "taxonomy_id") != m.GetTaxonomyId() {
		return nil, none, fault.NotFound("There is no subject %s in this taxonomy", m.GetSubjectId())
	}
	ds, err := s.current(ctx, []string{m.GetDocumentId()})
	if err != nil {
		return nil, none, err
	}
	if len(ds) == 0 {
		return nil, none, fault.NotFound("There is no document %s", m.GetDocumentId())
	}
	return x, ds[0], nil
}

// Place puts a document under a subject, keeps it out, or lets argus decide again.
func (s *Service) Place(ctx context.Context, sc scope.Scope, m *pb.PlaceDocumentRequest, by *commonv1.Author) (string,
	error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return "", err
	}
	x, d, err := s.placed(ctx, st, m)
	if err != nil {
		return "", err
	}
	id, err := record(ctx, st, m.GetTaxonomyId(), "", d.ID, by, func(ctx context.Context) (string, error) {
		if err := unchosen(ctx, st, m.GetTaxonomyId(), d.SourceRef, m.GetSubjectId(),
			m.GetFromSubjectId()); err != nil {
			return "", err
		}
		if m.GetClear() {
			return "Let argus decide about " + d.Name() + " and " + store.Str(x, "label"), nil
		}
		title := "Put " + d.Name() + " under " + store.Str(x, "label")
		if m.GetOut() {
			title = "Keep " + d.Name() + " out of " + store.Str(x, "label")
		}
		choice := func(subject string, out bool) store.Row {
			return store.Row{"taxonomy_id": m.GetTaxonomyId(), "subject_id": subject, "source_ref": d.SourceRef,
				"doc_id": d.ID, "keep_out": out, "author_kind": kindOf(by), "author": by.GetId()}
		}
		rows := []store.Row{choice(m.GetSubjectId(), m.GetOut())}
		if from := m.GetFromSubjectId(); from != "" && from != m.GetSubjectId() {
			rows = append(rows, choice(from, true))
		}
		return title, st.InsertMany(ctx, choices, rows)
	})
	if err != nil {
		return "", err
	}
	tax, err := tree(ctx, st, m.GetTaxonomyId())
	if err != nil {
		return "", err
	}
	w, err := s.worker(ctx, st, tax)
	if err != nil {
		return "", err
	}
	if err := w.refile(ctx, []string{d.ID}); err != nil {
		return "", err
	}
	return id, s.busy(ctx, st, m.GetTaxonomyId(), id)
}

// What a cloned namespace must not take over from its source as it was: how far the work on the taxonomies is.

// CloseCloned lets go of the jobs that held a taxonomy in the source, and has the documents of the clone filed. The
// trees and what people decided are those of its moment, the filings those of today.
func CloseCloned(ctx context.Context, _, to *store.Store) error {
	if _, err := to.Update(ctx, progress, expr.NotNull("id"), "", store.Row{"held_until": nil, "version": ""}); err !=
		nil {
		return err
	}
	if _, err := to.Update(ctx, progress, expr.Eq("state", ready), "", store.Row{"state": filing}); err != nil {
		return err
	}
	return to.KVSet(ctx, versionKey, "")
}

// Starting a taxonomy: a draft of the tree from the documents. The newest documents are read, put into groups that are
// alike, and named.

// sample is how many documents a tree is drafted from, the newest ones.
const sample = 3000

// fewest is how many documents a draft needs. Until there are as many the taxonomy waits.
const fewest = 10

// errWaits is returned for a draft that needs more documents.
var errWaits = errors.New("the tree is drafted once there are 10 documents")

// errMade is returned for a draft that came later than the subjects of a person. The next job goes on with those.
var errMade = errors.New("somebody made subjects while the tree was drafted")

// newest reads the newest documents, as many as a tree is drafted from.
func (s *Service) newest(ctx context.Context) ([]Text, error) {
	var ts []Text
	for len(ts) < sample {
		ds, err := s.Docs.List(ctx, documents.Query{Current: true, Order: documents.Newest, Offset: len(ts),
			Limit: pageSize, Body: true})
		if err != nil {
			return nil, err
		}
		for _, d := range ds {
			ts = append(ts, textOf(d))
		}
		if len(ds) < pageSize {
			break
		}
	}
	return ts, nil
}

// draft makes the tree of a taxonomy that has none. Where people made subjects while it waited for documents, theirs is
// the tree. An error of a model alone comes with a tree that is made without it.
func (s *Service) draft(ctx context.Context, st *store.Store, tax store.Row) (err error) {
	ctx, done := telemetry.Work(ctx, "taxonomies", "draft")
	defer func() { done(err) }()
	id := store.Str(tax, "id")
	if n, err := st.Count(ctx, subjects, of(id)); err != nil || n > 0 {
		return errors.Join(err, note(ctx, st, id, store.Row{"state": filing}))
	}
	ts, err := s.newest(ctx)
	if err != nil {
		return err
	}
	if len(ts) < fewest {
		return errWaits
	}
	c, top, said, err := s.grown(ctx, st, tax, ts)
	if err != nil {
		return err
	}
	if err := hold(ctx, st, id); err != nil {
		return err
	}
	sizes, err := planted(ctx, st, id, c, top, len(ts))
	if err != nil {
		return err
	}
	for sub, texts := range sizes {
		if len(texts) == 0 {
			continue
		}
		if err := keepWords(ctx, st, id, sub, ProfileIn(c, texts), len(texts)); err != nil {
			return err
		}
	}
	return said
}

// planted writes a drafted tree unless there is one by now, and returns the texts under each of its subjects. n is how
// many texts it was made from.
func planted(ctx context.Context, st *store.Store, id string, c *Corpus, top []*Branch, n int) (
	map[string][]int, error) {
	sizes := map[string][]int{}
	_, err := record(ctx, st, id, "", "", argus, func(ctx context.Context) (string, error) {
		e, err := begin(ctx, st, id, argus)
		if err != nil {
			return "", err
		}
		if err := e.plant(ctx, "", top, sizes); err != nil {
			return "", err
		}
		if len(e.gone)+len(e.order) != len(sizes) {
			return "", errMade
		}
		if err := e.write(ctx, st); err != nil {
			return "", err
		}
		return fmt.Sprintf("Draft %d subjects from %d documents", len(sizes), n), note(ctx, st, id,
			store.Row{"state": filing, "floor": FloorOf(c, top), "common": store.Normalize(c.Common),
				"counted": n})
	})
	return sizes, err
}

// grown drafts a tree from texts and names it. said is what a model did not do.
func (s *Service) grown(ctx context.Context, st *store.Store, tax store.Row, ts []Text) (c *Corpus,
	top []*Branch, said, err error) {
	c = NewCorpus(ts, nil, s.Group)
	tools := s.tools(ctx)
	if tools.Ask != nil {
		tools.Ask = holding{Asker: tools.Ask, hold: func() error { return hold(ctx, st, store.Str(tax, "id")) }}
	}
	build, err := Builders.Build(tools, kset.Algorithm(ctx, Builders.Name()), nil)
	if err != nil {
		return nil, nil, nil, err
	}
	namer, err := Namers.Build(tools, kset.Algorithm(ctx, Namers.Name()), nil)
	if err != nil {
		return nil, nil, nil, err
	}
	top, err = build.Build(ctx, c, planOf(tax))
	if errors.Is(err, ErrModel) {
		said, err = err, nil
	}
	if err != nil {
		return nil, nil, nil, err
	}
	if top, err = Tidy(top, len(ts), planOf(tax).Depth); err != nil {
		return nil, nil, nil, err
	}
	err = namer.Name(ctx, c, planOf(tax), top)
	if errors.Is(err, ErrModel) {
		said, err = err, nil
	}
	return c, top, said, err
}

// plant adds the subjects of a draft under one, and notes the texts of each.
func (e *edit) plant(ctx context.Context, parent string, nodes []*Branch, texts map[string][]int) error {
	for _, n := range nodes {
		label, err := e.free(n.Label, parent, "")
		for i := 2; err != nil && i < 100; i++ {
			label, err = e.free(fmt.Sprintf("%s %d", n.Label, i), parent, "")
		}
		if err != nil {
			return err
		}
		before := len(e.order)
		if err := e.add(ctx, &pb.AddSubject{Label: label, ParentId: parent, Definition: n.Definition,
			OtherNames: n.Others}); err != nil {
			return err
		}
		id := e.order[before]
		texts[id] = n.Texts
		if err := e.plant(ctx, id, n.Under, texts); err != nil {
			return err
		}
	}
	return nil
}

// Changing a tree. A change is a list of steps that are made in memory first, where each is checked, and then written
// together. So one with a wrong step changes nothing, and a preview is the same work without the writing.

const (
	mostSubjects = 5000 // of one taxonomy
	labelLong    = 200  // the characters of a name
	newPrefix    = "new:"
)

// edit is a change in the making. rows are the subjects as they will be.
type edit struct {
	tax     string
	by      *commonv1.Author
	rows    map[string]store.Row
	order   []string
	fresh   map[string]string // the ids of new subjects by their folded names
	changed map[string]bool
	gone    []passed // the subjects that went, in their order
	learn   map[string][]string
	done    []string // what was done, in words
}

// passed is a subject that went, and the one that took over what it had, empty for none.
type passed struct{ from, into string }

// begin reads a tree to change it.
func begin(ctx context.Context, st *store.Store, tax string, by *commonv1.Author) (*edit, error) {
	rows, err := st.Rows(ctx, subjects, store.Query{Where: of(tax), Order: byAge})
	if err != nil {
		return nil, err
	}
	e := &edit{tax: tax, by: by, rows: map[string]store.Row{}, fresh: map[string]string{}, changed: map[string]bool{},
		learn: map[string][]string{}}
	for _, r := range rows {
		id := store.Str(r, "id")
		e.rows[id], e.order = r, append(e.order, id)
	}
	return e, nil
}

// steps makes steps, one after the other.
func (e *edit) steps(ctx context.Context, steps []*pb.Step) error {
	for _, x := range steps {
		var err error
		switch x := x.GetStep().(type) {
		case *pb.Step_Add:
			err = e.add(ctx, x.Add)
		case *pb.Step_Edit:
			err = e.edit(x.Edit)
		case *pb.Step_Move:
			err = e.move(x.Move)
		case *pb.Step_Merge:
			err = e.merge(x.Merge)
		case *pb.Step_Remove:
			err = e.remove(x.Remove.GetId())
		default:
			err = fault.Invalid("A step must be one of add, edit, move, merge and remove")
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// find is a subject by its id, or by "new:" and its name for one that an earlier step added.
func (e *edit) find(id string) (string, store.Row, error) {
	if name, ok := strings.CutPrefix(id, newPrefix); ok {
		id = e.fresh[foldName(name)]
	}
	r := e.rows[id]
	if r == nil {
		return "", nil, fault.NotFound("There is no subject %s in this taxonomy", id)
	}
	return id, r, nil
}

// foldName is a name as subjects are told apart by: without regard to case, accents and the number of spaces.
func foldName(name string) string { return textutil.Fold(strings.Join(strings.Fields(name), " ")) }

// parent is the id of a subject that something goes under, empty for the top.
func (e *edit) parent(id string) (string, error) {
	if id == "" {
		return "", nil
	}
	id, _, err := e.find(id)
	return id, err
}

// free checks a name: it is there, not too long, and no subject beside it has it.
func (e *edit) free(label, parent, self string) (string, error) {
	label = strings.Join(strings.Fields(label), " ")
	if label == "" {
		return "", fault.Invalid("A subject needs a name")
	}
	if len([]rune(label)) > labelLong {
		return "", fault.Invalid("The name of a subject has at most %d characters", labelLong)
	}
	for _, id := range e.order {
		r := e.rows[id]
		if r != nil && id != self && store.Str(r, "parent_id") == parent &&
			textutil.Fold(store.Str(r, "label")) == textutil.Fold(label) {
			return "", fault.Invalid("There is a subject %s in this place already", label)
		}
	}
	return label, nil
}

// touch marks a subject as changed, and as a person's when a person changes it.
func (e *edit) touch(id string) {
	e.changed[id] = true
	if kindOf(e.by) == person {
		e.rows[id]["by_person"] = true
	}
}

// add adds a subject.
func (e *edit) add(ctx context.Context, x *pb.AddSubject) error {
	parent, err := e.parent(x.GetParentId())
	if err != nil {
		return err
	}
	label, err := e.free(x.GetLabel(), parent, "")
	if err != nil {
		return err
	}
	if len(e.rows) >= mostSubjects {
		return fault.Invalid("A taxonomy has at most %d subjects", mostSubjects)
	}
	id := textutil.NewIDIn(ctx, "sbj")
	e.rows[id] = store.Row{"id": id, "taxonomy_id": e.tax, "parent_id": parent, "label": label,
		"other_names": names(x.GetOtherNames(), label), "definition": strings.TrimSpace(x.GetDefinition()),
		"absorbed": []any{}, "without": []any{}, "by_person": kindOf(e.by) == person, "author_kind": kindOf(e.by),
		"author":     e.by.GetId(),
		"created_at": store.NowOf(ctx)}
	e.order = append(e.order, id)
	e.fresh[textutil.Fold(label)] = id
	e.learn[id] = x.GetLearnFrom()
	e.changed[id] = true
	e.say("Add %s", e.path(id))
	return nil
}

// names are other names, each once and none the name itself.
func names(others []string, label string) []any {
	seen, out := map[string]bool{textutil.Fold(label): true}, []any{}
	for _, o := range others {
		o = strings.Join(strings.Fields(o), " ")
		if key := textutil.Fold(o); o != "" && !seen[key] {
			seen[key] = true
			out = append(out, o)
		}
	}
	return out
}

// edit changes what a subject is called and how it is described.
func (e *edit) edit(x *pb.EditSubject) error {
	id, r, err := e.find(x.GetId())
	if err != nil {
		return err
	}
	was := store.Str(r, "label")
	if x.Label != nil {
		label, err := e.free(x.GetLabel(), store.Str(r, "parent_id"), id)
		if err != nil {
			return err
		}
		r["label"] = label
	}
	if x.Definition != nil {
		r["definition"] = strings.TrimSpace(x.GetDefinition())
	}
	others := store.Strings(r, "other_names")
	if x.GetSetOtherNames() || len(x.GetOtherNames()) > 0 {
		others = x.GetOtherNames()
	}
	r["other_names"] = names(others, store.Str(r, "label"))
	words := x.GetSetWithoutWords() || len(x.GetWithoutWords()) > 0
	if words {
		r["without"] = names(textutil.Words(strings.Join(x.GetWithoutWords(), " ")), "")
	}
	e.touch(id)
	switch now := store.Str(r, "label"); {
	case now != was:
		e.say("Rename %s to %s", was, now)
	case words && len(store.Strings(r, "without")) > 0:
		e.say("Find %s without %s", was, strings.Join(store.Strings(r, "without"), ", "))
	case words:
		e.say("Find %s by all its words", was)
	default:
		e.say("Describe %s", was)
	}
	return nil
}

// above tells whether a subject is another one or somewhere above it.
func (e *edit) above(id, other string) bool {
	for n := 0; other != "" && n <= len(e.rows); n++ {
		if other == id {
			return true
		}
		other = store.Str(e.rows[other], "parent_id")
	}
	return false
}

// sound refuses a tree in which a subject is above itself, or two in one place have one name. An undo can make one,
// because it puts single subjects back while others were changed after them.
func (e *edit) sound() error {
	beside := map[[2]string]bool{}
	for _, id := range e.order {
		r := e.rows[id]
		if up := store.Str(r, "parent_id"); e.rows[up] != nil && e.above(id, up) {
			return fault.Invalid("Undo the later changes first: %s would be under itself", store.Str(r, "label"))
		}
		at := [2]string{store.Str(r, "parent_id"), foldName(store.Str(r, "label"))}
		if beside[at] {
			return fault.Invalid("Undo the later changes first, or rename one: there would be two subjects %s in "+
				"one place", store.Str(r, "label"))
		}
		beside[at] = true
	}
	return nil
}

// move puts a subject with all under it somewhere else.
func (e *edit) move(x *pb.MoveSubject) error {
	id, r, err := e.find(x.GetId())
	if err != nil {
		return err
	}
	parent, err := e.parent(x.GetParentId())
	if err != nil {
		return err
	}
	if e.above(id, parent) {
		return fault.Invalid("%s cannot be moved under itself", store.Str(r, "label"))
	}
	if _, err := e.free(store.Str(r, "label"), parent, id); err != nil {
		return err
	}
	r["parent_id"] = parent
	e.touch(id)
	if parent == "" {
		e.say("Move %s to the top", store.Str(r, "label"))
	} else {
		e.say("Move %s under %s", store.Str(r, "label"), e.path(parent))
	}
	return nil
}

// merge makes subjects part of another one.
func (e *edit) merge(x *pb.MergeSubjects) error {
	into, target, err := e.find(x.GetInto())
	if err != nil {
		return err
	}
	if len(x.GetIds()) == 0 {
		return fault.Invalid("A merge needs the subjects to merge")
	}
	for _, from := range x.GetIds() {
		from, r, err := e.find(from)
		if err != nil {
			return err
		}
		if from == into {
			continue
		}
		if e.above(from, into) {
			target["parent_id"] = store.Str(r, "parent_id")
		}
		label := store.Str(r, "label")
		target["other_names"] = names(append(append(store.Strings(target, "other_names"), label),
			store.Strings(r, "other_names")...), store.Str(target, "label"))
		target["absorbed"] = basic.Anys(append(append(store.Strings(target, "absorbed"), from),
			store.Strings(r, "absorbed")...))
		e.lift(from, into)
		e.gone = append(e.gone, passed{from, into})
		e.touch(into)
		e.say("Merge %s into %s", label, store.Str(target, "label"))
	}
	return nil
}

// remove takes a subject out. Those under it move up.
func (e *edit) remove(id string) error {
	id, r, err := e.find(id)
	if err != nil {
		return err
	}
	e.say("Remove %s", store.Str(r, "label"))
	e.lift(id, store.Str(r, "parent_id"))
	e.gone = append(e.gone, passed{id, ""})
	return nil
}

// lift puts the subjects under one somewhere else and takes it out. One whose name is taken there gets a number.
func (e *edit) lift(from, to string) {
	for _, id := range e.order {
		r := e.rows[id]
		if r == nil || id == to || store.Str(r, "parent_id") != from {
			continue
		}
		label := store.Str(r, "label")
		for i := 2; ; i++ {
			if _, err := e.free(store.Str(r, "label"), to, id); err == nil {
				break
			}
			r["label"] = label + " " + expr.Format(i)
		}
		r["parent_id"] = to
		e.changed[id] = true
	}
	delete(e.rows, from)
	delete(e.changed, from)
	e.order = slices.DeleteFunc(e.order, func(id string) bool { return id == from })
}

// path is a subject with those above it, in words.
func (e *edit) path(id string) string {
	var out []string
	for n := 0; id != "" && n <= len(e.rows); n++ {
		out = append(out, store.Str(e.rows[id], "label"))
		id = store.Str(e.rows[id], "parent_id")
	}
	slices.Reverse(out)
	return strings.Join(out, " > ")
}

// say notes what a step did.
func (e *edit) say(format string, args ...any) {
	e.done = append(e.done, fmt.Sprintf(format, args...))
}

// title is what the change did, in a sentence.
func (e *edit) title() string {
	if len(e.done) > 3 {
		return strings.Join(e.done[:3], ", ") + " and " + expr.Format(len(e.done)-3) + " more"
	}
	return strings.Join(e.done, ", ")
}

// people tells whether the change touches a subject that a person made or changed.
func (e *edit) people(ctx context.Context, st *store.Store) (bool, error) {
	ids := make([]string, 0, len(e.changed)+len(e.gone))
	for id := range e.changed {
		ids = append(ids, id, store.Str(e.rows[id], "parent_id"))
	}
	for _, g := range e.gone {
		ids = append(ids, g.from)
	}
	n, err := st.Count(ctx, subjects, of(e.tax, expr.In("id", ids...), expr.Eq("by_person", true)))
	return n > 0, err
}

// write stores the change.
func (e *edit) write(ctx context.Context, st *store.Store) error {
	for _, g := range e.gone {
		if _, err := st.Delete(ctx, subjects, expr.Eq("id", g.from)); err != nil {
			return err
		}
		if err := passOn(ctx, st, e.tax, g.from, g.into); err != nil {
			return err
		}
	}
	var added []store.Row
	for _, id := range e.order {
		r := e.rows[id]
		if !e.changed[id] {
			continue
		}
		if _, isNew := e.learn[id]; isNew {
			added = append(added, r)
			continue
		}
		vals := store.Row{}
		for _, c := range []string{"parent_id", "label", "other_names", "definition", "absorbed", "without",
			"by_person"} {
			vals[c] = r[c]
		}
		if _, err := st.Update(ctx, subjects, expr.Eq("id", id), "", vals); err != nil {
			return err
		}
	}
	return st.InsertMany(ctx, subjects, added)
}

// passOn gives what people decided about the documents of a subject to the one that took it over, or drops it.
func passOn(ctx context.Context, st *store.Store, tax, from, into string) error {
	where := of(tax, expr.Eq("subject_id", from))
	if into == "" {
		_, err := st.Delete(ctx, choices, where)
		return err
	}
	_, err := st.Update(ctx, choices, where, "", store.Row{"subject_id": into})
	return err
}

// Taxonomies as files. SKOS is the standard that taxonomy tools share, and CSV opens in a spreadsheet. What is written
// can be read again.

const (
	namespaceIRI = "urn:argus:taxonomy:"
	between      = " | " // stands between the other names of a subject in a CSV file
)

// columns are the columns of a CSV file.
var columns = []string{"id", "subject", "broader", "definition", "other names"}

// skos is a term of SKOS.
func skos(name string) rdf.Term { return rdf.I(rdf.SKOS + name) }

// Export writes a taxonomy as a file.
func (s *Service) Export(ctx context.Context, sc scope.Scope, id string, f pb.Format) (*pb.ExportTaxonomyResponse,
	error) {
	t, err := s.One(ctx, sc, id)
	if err != nil {
		return nil, err
	}
	name := strings.Join(textutil.Words(t.Name), "-")
	if name == "" {
		name = "taxonomy"
	}
	if f == pb.Format_FORMAT_CSV {
		out, err := asCSV(t)
		return &pb.ExportTaxonomyResponse{Content: out, FileName: name + ".csv", MediaType: "text/csv"}, err
	}
	return &pb.ExportTaxonomyResponse{Content: asSKOS(t), FileName: name + ".ttl", MediaType: "text/turtle"}, nil
}

// asCSV writes one line per subject.
func asCSV(t *pb.Taxonomy) (string, error) {
	var b bytes.Buffer
	w := csv.NewWriter(&b)
	rows := [][]string{columns}
	for _, x := range t.Subjects {
		rows = append(rows, []string{x.Id, plain(x.Label), x.ParentId, plain(x.Definition),
			plain(strings.Join(x.OtherNames, between))})
	}
	err := w.WriteAll(rows)
	return b.String(), err
}

// formula are the characters that make a spreadsheet take a cell for a formula.
const formula = "=+-@"

// plain keeps a spreadsheet from running a text as a formula, with the mark that it knows for a text.
func plain(s string) string {
	if s != "" && strings.ContainsRune(formula, rune(s[0])) {
		return "'" + s
	}
	return s
}

// unplain takes that mark away.
func unplain(s string) string {
	if len(s) > 1 && s[0] == '\'' && strings.ContainsRune(formula, rune(s[1])) {
		return s[1:]
	}
	return s
}

// asSKOS writes a concept scheme.
func asSKOS(t *pb.Taxonomy) string {
	g := rdf.NewGraph()
	g.Bind("skos", rdf.SKOS)
	g.Bind("tax", namespaceIRI)
	kind, scheme := rdf.I(rdf.RDF+"type"), rdf.I(namespaceIRI+t.Id)
	g.Add(scheme, kind, skos("ConceptScheme"))
	g.Add(scheme, skos("prefLabel"), rdf.L(t.Name))
	if t.Purpose != "" {
		g.Add(scheme, skos("definition"), rdf.L(t.Purpose))
	}
	for _, x := range t.Subjects {
		c := rdf.I(namespaceIRI + x.Id)
		g.Add(c, kind, skos("Concept"))
		g.Add(c, skos("inScheme"), scheme)
		g.Add(c, skos("prefLabel"), rdf.L(x.Label))
		if x.Definition != "" {
			g.Add(c, skos("definition"), rdf.L(x.Definition))
		}
		for _, o := range x.OtherNames {
			g.Add(c, skos("altLabel"), rdf.L(o))
		}
		if x.ParentId == "" {
			g.Add(scheme, skos("hasTopConcept"), c)
			continue
		}
		g.Add(c, skos("broader"), rdf.I(namespaceIRI+x.ParentId))
	}
	return g.Turtle()
}

// line is a subject of a file.
type line struct {
	id, label, broader, definition string
	others                         []string
}

// read makes the steps that add the subjects of a file.
func read(content string, f pb.Format) ([]*pb.Step, error) {
	var lines []line
	var err error
	switch f {
	case pb.Format_FORMAT_CSV:
		lines, err = fromCSV(content)
	case pb.Format_FORMAT_SKOS:
		lines, err = fromSKOS(content)
	default:
		return nil, fault.Invalid("Say in which format the file is, SKOS or CSV")
	}
	if err != nil {
		return nil, err
	}
	if len(lines) == 0 {
		return nil, fault.Invalid("The file has no subject")
	}
	return adding(lines)
}

// adding orders subjects so that each comes after the one above it. New subjects are known by their names while they
// are added, so where a name comes twice the steps use the id of the file in its place, and rename it after that.
// done is 1 for a line that is being added and 2 after that.
func adding(lines []line) ([]*pb.Step, error) {
	at, times := map[string]line{}, map[string]int{}
	for _, l := range lines {
		at[l.id] = l
		times[foldName(l.label)]++
	}
	key := func(l line) string {
		if times[foldName(l.label)] <= 1 {
			return l.label
		}
		name := l.label + " (" + l.id + ")"
		for times[foldName(name)] > 0 {
			name += "'"
		}
		return name
	}
	var adds, renames []*pb.Step
	done := map[string]int{}
	var add func(l line) error
	add = func(l line) error {
		switch done[l.id] {
		case 1:
			return fault.Invalid("%s is above itself", l.label)
		case 2:
			return nil
		}
		done[l.id] = 1
		x := &pb.AddSubject{Label: key(l), Definition: l.definition, OtherNames: l.others}
		if l.broader != "" {
			up, ok := at[l.broader]
			if !ok {
				return fault.Invalid("%s is under %s, which the file does not have", l.label, l.broader)
			}
			if err := add(up); err != nil {
				return err
			}
			x.ParentId = newPrefix + key(up)
		}
		adds = append(adds, &pb.Step{Step: &pb.Step_Add{Add: x}})
		if key(l) != l.label {
			renames = append(renames, &pb.Step{Step: &pb.Step_Edit{Edit: &pb.EditSubject{Id: newPrefix + key(l),
				Label: &l.label}}})
		}
		done[l.id] = 2
		return nil
	}
	for _, l := range lines {
		if err := add(l); err != nil {
			return nil, err
		}
	}
	return append(adds, renames...), nil
}

// fromCSV reads a CSV file. It needs the columns subject and broader. broader is the id of a line, or its subject when
// the file has no ids.
func fromCSV(content string) ([]line, error) {
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(content, "\ufeff")))
	r.FieldsPerRecord, r.TrimLeadingSpace = -1, true
	head, err := r.Read()
	if err != nil {
		return nil, fault.Invalid("The file has no line with the names of the columns")
	}
	for i := range head {
		head[i] = strings.ToLower(strings.TrimSpace(head[i]))
	}
	if !slices.Contains(head, "subject") {
		return nil, fault.Invalid("The file needs a column called subject, and one called broader for the subject " +
			"above")
	}
	var out []line
	for {
		row, err := r.Read()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fault.Invalid("The file cannot be read: %s", err.Error())
		}
		get := func(col string) string {
			if i := slices.Index(head, col); i >= 0 && i < len(row) {
				return unplain(strings.TrimSpace(row[i]))
			}
			return ""
		}
		l := line{id: get("id"), label: get("subject"), broader: get("broader"), definition: get("definition")}
		if l.label == "" {
			continue
		}
		if l.id == "" {
			l.id = l.label
		}
		for o := range strings.SplitSeq(get("other names"), strings.TrimSpace(between)) {
			l.others = append(l.others, o)
		}
		out = append(out, l)
	}
}

// fromSKOS reads the concepts of a Turtle file. One with several broader ones goes under the first.
func fromSKOS(content string) ([]line, error) {
	g, err := rdf.ReadTurtle(content, namespaceIRI)
	if err != nil {
		return nil, fault.Invalid("The file cannot be read: %s", err.Error())
	}
	first := func(s rdf.Term, name string) string {
		v, ok := g.Value(s, skos(name))
		if !ok {
			return ""
		}
		return strings.TrimSpace(v.Value)
	}
	var out []line
	for _, c := range g.Subjects(rdf.I(rdf.RDF+"type"), skos("Concept")) {
		l := line{id: c.Value, label: first(c, "prefLabel"), broader: first(c, "broader"),
			definition: first(c, "definition")}
		if l.broader == "" {
			if up := g.Subjects(skos("narrower"), c); len(up) > 0 {
				l.broader = up[0].Value
			}
		}
		if l.label == "" {
			continue
		}
		for _, o := range g.Objects(c, skos("altLabel")) {
			l.others = append(l.others, o.Value)
		}
		out = append(out, l)
	}
	return out, nil
}

// What other domains read of a taxonomy: its tree, and which documents were filed since they last looked. A reader with
// a million documents goes on from its cursor and never reads all of them again.

// Filed is a document with its places, none when it fits nowhere.
type Filed struct {
	DocID  string
	Places []FiledPlace
}

// FiledPlace is a subject that a document is filed under. Scores tell the places of one document apart. That of a
// place a person chose is no measure of how sure it is.
type FiledPlace struct {
	Subject  string
	Score    float64
	ByPerson bool
}

// Tree reads the subjects of a taxonomy, and a version that is another one when they or their words change.
func (s *Service) Tree(ctx context.Context, sc scope.Scope, id string) (*Tree, string, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, "", err
	}
	tax, err := tree(ctx, st, id)
	if err != nil {
		return nil, "", err
	}
	t, err := s.load(ctx, st, tax)
	if err != nil {
		return nil, "", err
	}
	raw, err := json.Marshal(t.Subjects)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(raw)
	return t, hex.EncodeToString(sum[:8]), nil
}

// FiledAfter reads the documents that were filed after a cursor, in the order of that, and the cursor to go on from.
// An empty cursor is the beginning. It is at the end when it returns no document. A document that is filed again
// comes again, with all its places. One that was deleted does not come, the documents say that themselves.
func (s *Service) FiledAfter(ctx context.Context, sc scope.Scope, id, after string, limit int) ([]Filed, string,
	error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, "", err
	}
	if _, err := tree(ctx, st, id); err != nil {
		return nil, "", err
	}
	at, doc, _ := strings.Cut(after, " ")
	step, err := strconv.ParseInt("0"+at, 10, 64)
	if err != nil {
		return nil, "", fault.Invalid("%q is not a cursor", after)
	}
	next := expr.Or(expr.Gt("step", step), expr.And(expr.Eq("step", step), expr.Gt("doc_id", doc)))
	size := max(limit, 1)
	for {
		rows, err := st.Rows(ctx, filings, store.Query{Where: of(id, expr.Ge("step", step), next), Limit: size + 1,
			Order: []expr.Order{expr.Asc("step"), expr.Asc("doc_id"), expr.Desc("score")}})
		if err != nil {
			return nil, "", err
		}
		out, cursor := together(rows, len(rows) > size)
		if len(out) > 0 || len(rows) <= size {
			return out, cmp.Or(cursor, after), nil
		}
		size *= 2
	}
}

// together puts the rows of each document together, and gives the cursor after the last one. When there are more rows
// the last document is left out, because some of its rows may be missing.
func together(rows []store.Row, more bool) ([]Filed, string) {
	var out []Filed
	var cursors []string
	for _, r := range rows {
		doc := store.Str(r, "doc_id")
		if len(out) == 0 || out[len(out)-1].DocID != doc {
			out = append(out, Filed{DocID: doc})
			cursors = append(cursors, strconv.FormatInt(store.Int(r, "step"), 10)+" "+doc)
		}
		if sub := store.Str(r, "subject_id"); sub != "" {
			last := &out[len(out)-1]
			last.Places = append(last.Places, FiledPlace{Subject: sub, Score: store.Float(r, "score"),
				ByPerson: store.Str(r, "found_by") == byPerson})
		}
	}
	if more {
		out, cursors = out[:len(out)-1], cursors[:len(cursors)-1]
	}
	if len(out) == 0 {
		return nil, ""
	}
	return out, cursors[len(cursors)-1]
}

// The work on taxonomies. A change of the documents or of a tree files one job per scope and window. The job drafts a
// tree that has none yet, files the documents that changed, files again those that a change of the tree touches, has
// subjects learn from their documents, and looks for changes that the documents call for. It works in small steps, each
// of which can be repeated, and files another job when a minute was not enough.

const (
	// FollowKind is the kind of the jobs that work on the taxonomies.
	FollowKind = "taxonomies.follow"

	window   = 5 * time.Second // changes are collected before a job looks at them together
	shift    = time.Minute     // one job goes on for this long
	lease    = 5 * time.Minute // a job that said nothing for this long is lost
	pageSize = 200             // documents read at a time

	claims = "taxonomies" // the lock over who works on which taxonomy

	versionKey = "taxonomies.version" // the state of the documents that every taxonomy has reached
)

// The states of the work on a taxonomy.
const (
	drafting = "drafting"
	filing   = "filing"
	ready    = "ready"
	failed   = "failed"
)

// Changed files a job after something in a scope changed. It costs next to nothing when it is called again in the same
// window, and three small reads when there is nothing to do.
func (s *Service) Changed(ctx context.Context, sc scope.Scope) error {
	end := time.Now().UnixNano()/int64(window) + 1
	s.mu.Lock()
	done := s.filed[sc] >= end
	s.mu.Unlock()
	if done {
		return nil
	}
	c, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return err
	}
	if n, err := st.Count(c, trees, nil); err != nil || n == 0 {
		return err
	}
	version, err := s.Docs.Version(c)
	if err != nil {
		return err
	}
	if known, err := st.KVGet(c, versionKey, ""); err != nil || known == version {
		return err
	}
	if err := s.file(ctx, sc, strconv.FormatInt(end, 10), time.Unix(0, end*int64(window))); err != nil {
		return err
	}
	s.mu.Lock()
	if s.filed == nil {
		s.filed = map[scope.Scope]int64{}
	}
	s.filed[sc] = max(s.filed[sc], end)
	s.mu.Unlock()
	return nil
}

// soon files a job that runs now. Its key is one that no job had, because that of a finished one stays taken.
func (s *Service) soon(ctx context.Context, sc scope.Scope) error {
	return s.file(ctx, sc, textutil.NewID("now"), time.Now())
}

// Rethink files a job after the settings of a scope changed, because they may name other algorithms.
func (s *Service) Rethink(ctx context.Context, sc scope.Scope) error {
	c, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return err
	}
	if n, err := st.Count(c, trees, nil); err != nil || n == 0 {
		return err
	}
	return s.soon(ctx, sc)
}

// busy says that a changed tree is not up to date, and files the job that brings it there. change is its id, empty when
// nothing changed.
func (s *Service) busy(ctx context.Context, st *store.Store, tax, change string) error {
	if change == "" {
		return nil
	}
	if err := ask(ctx, st, tax, store.Row{}); err != nil {
		return err
	}
	return s.soon(ctx, st.Scope())
}

// ask notes that there is new work on a taxonomy, also for a job that is at it. Its end does not say then that the
// taxonomy is ready.
func ask(ctx context.Context, st *store.Store, tax string, vals store.Row) error {
	return st.Exclusive(ctx, claims, func(ctx context.Context) error {
		p, err := st.Get(ctx, progress, tax)
		if err != nil || p == nil {
			return err
		}
		vals["asked"] = store.Int(p, "asked") + 1
		if store.Str(p, "state") == ready {
			vals["state"] = filing
		}
		return note(ctx, st, tax, vals)
	})
}

// Follow is the handler of taxonomies.follow jobs.
func (s *Service) Follow(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	left, err := s.CatchUp(ctx, j.Scope, time.Now().Add(shift))
	if left {
		at := time.Now().Add(time.Second)
		err = errors.Join(err, s.file(ctx, j.Scope, "after "+strconv.FormatInt(j.ID, 10), at))
	}
	return nil, err
}

// CatchUp works on every taxonomy of a scope until it is up to date or the time is over, and tells whether something is
// left to do. One that fails says so and does not keep the others waiting.
func (s *Service) CatchUp(ctx context.Context, sc scope.Scope, until time.Time) (bool, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return false, err
	}
	if err := kset.Known(ctx); err != nil {
		return false, err
	}
	version, err := s.Docs.Version(ctx)
	if err != nil {
		return false, err
	}
	all, err := st.Rows(ctx, trees, store.Query{Order: byAge})
	if err != nil {
		return false, err
	}
	left := false
	var failures []error
	for _, tax := range all {
		more, err := s.work(ctx, st, tax, version, until)
		if ctx.Err() != nil {
			return false, errors.Join(err, ctx.Err())
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("the taxonomy %s: %w", store.Str(tax, "name"), err))
		}
		left = left || more
	}
	if left || len(failures) > 0 {
		return left, errors.Join(failures...)
	}
	return false, st.KVSet(ctx, versionKey, version)
}

// claim takes the right to work on a taxonomy, false when another job is working on it.
func claim(ctx context.Context, st *store.Store, id string) (store.Row, error) {
	var out store.Row
	return out, st.Exclusive(ctx, claims, func(ctx context.Context) error {
		p, err := st.Get(ctx, progress, id)
		if err != nil || p == nil {
			return err
		}
		if until, err := time.Parse(time.RFC3339Nano, store.Str(p, "held_until")); err == nil &&
			time.Now().Before(until) {
			return nil
		}
		out = p
		return hold(ctx, st, id)
	})
}

// hold says that the work goes on.
func hold(ctx context.Context, st *store.Store, id string) error {
	return note(ctx, st, id, store.Row{"held_until": time.Now().Add(lease).UTC().Format(time.RFC3339Nano)})
}

// note writes how far the work on a taxonomy is.
func note(ctx context.Context, st *store.Store, id string, vals store.Row) error {
	_, err := st.Update(ctx, progress, expr.Eq("id", id), "", vals)
	return err
}

// work brings one taxonomy up to date and tells whether something is left to do.
func (s *Service) work(ctx context.Context, st *store.Store, tax store.Row, version string, until time.Time) (bool,
	error) {
	id := store.Str(tax, "id")
	p, err := claim(ctx, st, id)
	if err != nil || p == nil {
		return p == nil, err
	}
	vals, left, err := s.bring(ctx, st, tax, p, version, until)
	if vals == nil {
		vals = store.Row{}
		if err != nil && ctx.Err() == nil {
			vals["note"] = sentence(err)
		}
	}
	return left, errors.Join(err, release(context.WithoutCancel(ctx), st, id, vals, store.Int(p, "asked")))
}

// release notes what came of the work and lets go of the taxonomy. When its tree changed since asked, it is not ready,
// whatever the work found: another job counts again.
func release(ctx context.Context, st *store.Store, id string, vals store.Row, asked int64) error {
	return st.Exclusive(ctx, claims, func(ctx context.Context) error {
		p, err := st.Get(ctx, progress, id)
		if err != nil || p == nil {
			return err
		}
		if vals["state"] == ready && store.Int(p, "asked") != asked {
			vals["state"] = filing
		}
		vals["held_until"] = nil
		return note(ctx, st, id, vals)
	})
}

// bring does the work on a taxonomy that this job holds. It returns what to note at the end.
func (s *Service) bring(ctx context.Context, st *store.Store, tax, p store.Row, version string, until time.Time) (
	store.Row, bool, error) {
	said := ""
	if state := store.Str(p, "state"); state == drafting || state == failed {
		err := s.draft(ctx, st, tax)
		if errors.Is(err, errWaits) {
			return store.Row{"state": drafting, "note": sentence(err)}, false, nil
		}
		if err != nil && !errors.Is(err, ErrModel) {
			return store.Row{"state": failed, "note": sentence(err)}, false, err
		}
		if err != nil {
			said = sentence(err)
		}
	}
	w, err := s.worker(ctx, st, tax)
	if err != nil {
		return nil, false, err
	}
	w.held = true
	if w.p, err = st.Get(ctx, progress, w.id); err != nil {
		return nil, false, err
	}
	more, err := w.round(ctx, version, until)
	if err != nil {
		return nil, false, err
	}
	stats, err := w.stats(ctx)
	if err != nil {
		return nil, false, err
	}
	if w.said != nil {
		said = sentence(w.said)
	}
	out := store.Row{"state": filing, "note": said, "stats": store.Normalize(stats)}
	if !more {
		out["state"] = ready
	}
	return out, more, nil
}

// round files what waits, and settles the tree once everything is filed. It is true when there is more to do.
func (w *worker) round(ctx context.Context, version string, until time.Time) (bool, error) {
	if err := w.switched(ctx); err != nil {
		return false, err
	}
	if store.Bool(w.p, "relearn") {
		return true, w.relearn(ctx)
	}
	if err := w.reconcile(ctx); err != nil {
		return false, err
	}
	done, err := w.feed(ctx, version, until)
	if err != nil || !done {
		return true, err
	}
	return w.settle(ctx)
}

// sentence is an error as a person reads it, cut when it is long.
func sentence(err error) string {
	r := []rune(strings.Join(strings.Fields(err.Error()), " "))
	if len(r) > 0 && r[0] >= 'a' && r[0] <= 'z' {
		r[0] -= 'a' - 'A'
	}
	return string(r[:min(len(r), 300)])
}

// worker files documents under one tree.
type worker struct {
	s     *Service
	st    *store.Store
	tax   store.Row
	id    string
	t     *Tree
	p     store.Row
	filer Filer
	spec  string  // which algorithm files, with its parameters
	pupil Learner // the filer when it can learn, also while another one stands in for it
	said  error   // what a model did not do
	held  bool    // this job has claimed the taxonomy
	tally *tally  // the filed documents, once counted
}

// worker reads a tree to file documents under it.
func (s *Service) worker(ctx context.Context, st *store.Store, tax store.Row) (*worker, error) {
	t, err := s.load(ctx, st, tax)
	if err != nil {
		return nil, err
	}
	w := &worker{s: s, st: st, tax: tax, id: store.Str(tax, "id"), t: t}
	return w, w.choose(ctx)
}

// current reads those of some documents that hold now, with their texts.
func (s *Service) current(ctx context.Context, ids []string) ([]documents.Document, error) {
	var out []documents.Document
	for some := range slices.Chunk(ids, pageSize) {
		ds, err := s.Docs.List(ctx, documents.Query{IDs: some, Body: true})
		if err != nil {
			return nil, err
		}
		out = append(out, slices.DeleteFunc(ds, func(d documents.Document) bool {
			return d.Superseded || d.Period.Void
		})...)
	}
	return out, nil
}

// textOf is a document as the algorithms take it.
func textOf(d documents.Document) Text {
	return Text{ID: d.ID, Title: d.Title, Body: d.Body}
}

// refile files documents, whatever was known of them. One that is gone has no place any more.
func (w *worker) refile(ctx context.Context, ids []string) (err error) {
	ctx, done := telemetry.Work(ctx, "taxonomies", "file")
	defer func() { done(err) }()
	for some := range slices.Chunk(ids, pageSize) {
		ds, err := w.s.current(ctx, some)
		if err != nil {
			return err
		}
		ts := make([]Text, len(ds))
		for i, d := range ds {
			ts[i] = textOf(d)
		}
		places, err := w.filer.File(ctx, w.t, ts)
		if errors.Is(err, ErrModel) {
			w.said, err = err, nil
		}
		if err == nil && len(places) != len(ts) {
			err = fmt.Errorf("the algorithm that files gave %d answers for %d documents", len(places), len(ts))
		}
		if err != nil {
			return err
		}
		rows, err := w.decided(ctx, ds, ts, places)
		if err != nil {
			return err
		}
		if err := w.replace(ctx, some, rows); err != nil {
			return err
		}
		countFiled(rows)
		if err := w.goesOn(ctx); err != nil {
			return err
		}
	}
	return nil
}

// goesOn says that the job is still at the taxonomy. Work on one that nobody holds, such as filing a single document
// for a person, says nothing.
func (w *worker) goesOn(ctx context.Context) error {
	if !w.held {
		return nil
	}
	return hold(ctx, w.st, w.id)
}

// replace puts new rows in the place of those of some documents. They get the next step, under a lock that is held
// until they are there, so that who reads the steps in their order misses none.
func (w *worker) replace(ctx context.Context, ids []string, rows []store.Row) error {
	w.tally = nil
	severally(rows)
	return w.st.Exclusive(ctx, "filings of "+w.id, func(ctx context.Context) error {
		p, err := w.st.Get(ctx, progress, w.id)
		if err != nil || p == nil {
			return err
		}
		step := store.Int(p, "step") + 1
		for _, r := range rows {
			r["step"] = step
		}
		if _, err := w.st.Delete(ctx, filings, of(w.id, expr.In("doc_id", ids...))); err != nil {
			return err
		}
		if err := w.st.InsertMany(ctx, filings, rows); err != nil {
			return err
		}
		return note(ctx, w.st, w.id, store.Row{"step": step})
	})
}

// decided puts what people decided before what was found, and makes the rows.
func (w *worker) decided(ctx context.Context, ds []documents.Document, ts []Text, places [][]Place) (
	[]store.Row, error) {
	refs := make([]string, len(ds))
	for i, d := range ds {
		refs[i] = d.SourceRef
	}
	got, err := w.st.Rows(ctx, choices, store.Query{Where: of(w.id, expr.In("source_ref", refs...))})
	if err != nil {
		return nil, err
	}
	by := map[string][]store.Row{}
	for _, c := range got {
		by[store.Str(c, "source_ref")] = append(by[store.Str(c, "source_ref")], c)
	}
	var out []store.Row
	for i, d := range ds {
		found := w.checked(places[i], ts[i])
		for _, c := range by[d.SourceRef] {
			sub := store.Str(c, "subject_id")
			found = slices.DeleteFunc(found, func(p Place) bool { return p.Subject == sub })
			if _, there := w.t.Get(sub); there && !store.Bool(c, "keep_out") {
				out = append(out, w.row(d, PlaceIn(w.t, sub, ts[i]), byPerson))
				found = append(found, Place{})
			}
		}
		if len(found) == 0 {
			out = append(out, w.row(d, Opening(ts[i]), byArgus))
		}
		for _, p := range found {
			if p.Subject != "" {
				out = append(out, w.row(d, p, map[bool]string{true: byModel, false: byArgus}[p.ByModel]))
			}
		}
	}
	return out, nil
}

// checked leaves out places under subjects that are not there, and finds a quote for those without one.
func (w *worker) checked(found []Place, x Text) []Place {
	var out []Place
	for _, p := range found {
		if _, ok := w.t.Get(p.Subject); !ok {
			continue
		}
		if p.Quote == "" {
			q := PlaceIn(w.t, p.Subject, x)
			p.Quote, p.Start, p.End = q.Quote, q.Start, q.End
		}
		out = append(out, p)
	}
	return out
}

// Who filed a document, as rows hold it.
const (
	byArgus  = "argus" // without a language model
	byModel  = "model"
	byPerson = "person"
)

// row is a document under a subject, or under none for an empty place.
func (w *worker) row(d documents.Document, p Place, by string) store.Row {
	return store.Row{"taxonomy_id": w.id, "subject_id": p.Subject, "doc_id": d.ID, "day": dayOf(d), "score": p.Score,
		"found_by": by,
		"quote":    p.Quote, "from_at": p.Start, "to_at": p.End}
}

// feed files the documents that changed, by the change feed when the document store keeps one. It is false when the
// time was over before the end. A scope that was copied from another one starts from the beginning, because the feed
// of its documents is another one.
func (w *worker) feed(ctx context.Context, version string, until time.Time) (bool, error) {
	if !w.s.Docs.Store.Capabilities().Feed {
		return true, w.compare(ctx, version)
	}
	at, own := store.Str(w.p, "feed"), w.st.Scope().Key()
	if store.Str(w.p, "scope") != own {
		at = ""
	}
	for {
		got, err := w.s.Docs.Changes(ctx, at, pageSize)
		if err != nil || len(got) == 0 {
			return err == nil, err
		}
		var ids []string
		for _, c := range got {
			for _, id := range []string{c.Previous, c.DocID} {
				if id != "" && !slices.Contains(ids, id) {
					ids = append(ids, id)
				}
			}
		}
		if err := w.refile(ctx, ids); err != nil {
			return false, err
		}
		at = got[len(got)-1].Cursor
		if err := note(ctx, w.st, w.id, store.Row{"feed": at, "scope": own}); err != nil {
			return false, err
		}
		if err := hold(ctx, w.st, w.id); err != nil {
			return false, err
		}
		if time.Now().After(until) {
			return false, nil
		}
	}
}

// compare files the documents that are not filed, and those with another text, for a document store without a feed.
func (w *worker) compare(ctx context.Context, version string) error {
	if version != "" && store.Str(w.p, "version") == version {
		return nil
	}
	have, err := w.st.Rows(ctx, filings, store.Query{Where: of(w.id), Cols: []string{"doc_id", "created_at"}})
	if err != nil {
		return err
	}
	since := map[string]string{}
	for _, r := range have {
		since[store.Str(r, "doc_id")] = store.Str(r, "created_at")
	}
	ds, err := w.s.Docs.List(ctx, documents.Query{Current: true})
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(ds)+len(since))
	for _, d := range ds {
		ids = append(ids, d.ID)
		delete(since, d.ID)
	}
	for id := range since {
		ids = append(ids, id)
	}
	if err := w.refile(ctx, ids); err != nil {
		return err
	}
	return note(ctx, w.st, w.id, store.Row{"version": version, "scope": w.st.Scope().Key()})
}

// sign says what a subject is found by while it has learned nothing: its name, and how it is described. After that it
// is the words it learned, which are others when it absorbed a subject.
func sign(s Subject) string {
	without := strings.Join(append([]string{""}, s.Without...), " -")
	if len(s.Words) > 0 {
		return "learned " + s.WordsID + without
	}
	return s.Label + "\n" + strings.Join(s.Others, "\n") + "\n" + s.Definition + without
}

// reconcile files documents again that a change of the tree touches. All of them are filed again, page by page, when a
// person's new subject at the top may be about any document, or when the filer compares with the whole tree.
func (w *worker) reconcile(ctx context.Context) error {
	now := map[string]any{}
	for _, x := range w.t.Subjects {
		now[x.ID] = sign(x)
	}
	in, again := w.touched(store.Map(w.p, "tree"), now)
	if len(in) == 0 {
		return nil
	}
	if flat, ok := w.filer.(Flat); again || ok && flat.Flat() {
		if err := w.afresh(ctx, nil); err != nil {
			return err
		}
	}
	ids, err := w.docs(ctx, expr.In("subject_id", in...))
	if err != nil {
		return err
	}
	if err := w.refile(ctx, ids); err != nil {
		return err
	}
	return note(ctx, w.st, w.id, store.Row{"tree": now})
}

// touched are the subjects whose documents may belong elsewhere now: those that are gone, and those beside a subject
// that is new or found by other words. It is true when a person made one at the top.
func (w *worker) touched(was, now map[string]any) ([]string, bool) {
	var in []string
	again := false
	for _, x := range w.t.Subjects {
		switch {
		case was[x.ID] == now[x.ID]:
		case x.Parent == "":
			in = append(append(in, w.t.Below(x.ID)...), "")
			again = again || x.ByPerson
		default:
			in = append(in, w.t.Below(x.Parent)...)
		}
	}
	for id := range was {
		if now[id] == nil {
			in = append(in, id)
		}
	}
	return in, again
}

// docs are the documents filed in some places, each once.
func (w *worker) docs(ctx context.Context, where expr.Expr) ([]string, error) {
	rows, err := w.st.Rows(ctx, filings, store.Query{Where: of(w.id, where), Cols: []string{"doc_id"},
		Order: []expr.Order{expr.Asc("doc_id")}})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range rows {
		if id := store.Str(r, "doc_id"); len(out) == 0 || out[len(out)-1] != id {
			out = append(out, id)
		}
	}
	return out, nil
}

const (
	learnFrom = 5   // documents that a subject learns from at least
	learnMost = 500 // and at most
)

// settle does what follows once every document is filed: subjects learn from their documents, changes are looked for
// and the graph is brought in line. It is true when the tree is another one now.
func (w *worker) settle(ctx context.Context) (bool, error) {
	if again, err := w.recount(ctx); err != nil || again {
		return again, err
	}
	learned, err := w.learn(ctx)
	if err != nil {
		return false, err
	}
	taught, err := w.teach(ctx)
	if err != nil {
		return false, err
	}
	learned = learned || taught
	grew, err := w.keep(ctx)
	if err != nil || learned || grew {
		return learned || grew, err
	}
	return false, w.show(ctx)
}

// recount counts anew which words are common once there are four times the documents they were counted in, because a
// few documents say little about that. The subjects learn again then, and every document is filed again.
func (w *worker) recount(ctx context.Context) (bool, error) {
	last := store.Int(w.p, "counted")
	if last >= sample/4 {
		return false, nil
	}
	n, err := w.s.Docs.Count(ctx, documents.Query{Current: true})
	if err != nil || n < fewest || int64(n) < 4*last {
		return false, err
	}
	ts, err := w.s.newest(ctx)
	if err != nil {
		return false, err
	}
	bs := make([]Bag, len(ts))
	for i, t := range ts {
		bs[i] = BagOf(t)
	}
	w.t.Common = CommonOf(bs)
	docs, err := w.counted(ctx)
	if err != nil {
		return false, err
	}
	for _, x := range w.t.Subjects {
		if n := docs.places(w.t.Below(x.ID)); n >= learnFrom {
			if err := w.learnSubject(ctx, x, n); err != nil {
				return false, err
			}
		}
	}
	return true, note(ctx, w.st, w.id, store.Row{"common": store.Normalize(w.t.Common), "counted": len(ts), "feed": "",
		"version": ""})
}

// learnSubject has a subject with n documents learn the words of the last ones.
func (w *worker) learnSubject(ctx context.Context, x Subject, n int) error {
	ids, err := w.latest(ctx, x.ID)
	if err != nil {
		return err
	}
	return w.s.learnOne(ctx, w.st, w.id, x.WordsID, ids, n, w.t.Common)
}

// learn has subjects learn the words of their documents: those that have learned nothing yet, and those that have twice
// the documents they learned from. It is true when a subject is found by other words now.
func (w *worker) learn(ctx context.Context) (bool, error) {
	if len(w.t.Common) == 0 {
		return false, nil
	}
	rows, err := w.st.Rows(ctx, profiles, store.Query{Where: of(w.id), Cols: []string{"id", "docs"}})
	if err != nil {
		return false, err
	}
	from := map[string]int64{}
	for _, r := range rows {
		from[store.Str(r, "id")] = store.Int(r, "docs")
	}
	docs, err := w.counted(ctx)
	if err != nil {
		return false, err
	}
	first := false
	for _, x := range w.t.Subjects {
		n := docs.places(w.t.Below(x.ID))
		if n < learnFrom || from[x.WordsID] > 0 && int64(n) < 2*from[x.WordsID] {
			continue
		}
		if err := w.learnSubject(ctx, x, n); err != nil {
			return false, err
		}
		first = first || len(x.Words) == 0
		if err := w.goesOn(ctx); err != nil {
			return false, err
		}
	}
	return first, nil
}

// relearn has all subjects learn again from the documents they have now, after one they may have learned from was
// purged. Words of subjects that are gone go too. Every document is filed again after that.
func (w *worker) relearn(ctx context.Context) error {
	docs, err := w.counted(ctx)
	if err != nil {
		return err
	}
	for _, t := range []*store.Table{profiles, lessons} {
		if _, err := w.st.Delete(ctx, t, of(w.id)); err != nil {
			return err
		}
	}
	for _, x := range w.t.Subjects {
		if n := docs.places(w.t.Below(x.ID)); n > 0 {
			if err := w.learnSubject(ctx, x, n); err != nil {
				return err
			}
			if err := w.goesOn(ctx); err != nil {
				return err
			}
		}
	}
	return w.afresh(ctx, store.Row{"relearn": false})
}

// learnNew has new subjects learn from the documents they were made with.
func (s *Service) learnNew(ctx context.Context, st *store.Store, tax string, from map[string][]string) error {
	p, err := st.Get(ctx, progress, tax)
	if err != nil {
		return err
	}
	common := Common{}
	for w := range store.Map(p, "common") {
		common[w] = store.Float(store.Map(p, "common"), w)
	}
	for id, docs := range from {
		if len(docs) == 0 {
			continue
		}
		if err := s.learnOne(ctx, st, tax, id, docs, len(docs), common); err != nil {
			return err
		}
	}
	return nil
}

// learnOne writes the words of a subject from its documents. n is how many it has.
func (s *Service) learnOne(ctx context.Context, st *store.Store, tax, id string, docs []string, n int,
	common Common) error {
	if len(docs) > learnMost {
		docs = docs[len(docs)-learnMost:]
	}
	ts, err := s.texts(ctx, docs)
	if err != nil || len(ts) == 0 {
		return err
	}
	bs := make([]Bag, len(ts))
	for i, t := range ts {
		bs[i] = BagOf(t)
	}
	return keepWords(ctx, st, tax, id, ProfileOf(bs, common), n)
}

// keepWords stores the words of a subject.
func keepWords(ctx context.Context, st *store.Store, tax, id string, p Profile, docs int) error {
	return st.InTx(ctx, func(ctx context.Context) error {
		if _, err := st.Delete(ctx, profiles, expr.Eq("id", id)); err != nil {
			return err
		}
		_, err := st.Insert(ctx, profiles, store.Row{"id": id, "taxonomy_id": tax, "words": store.Normalize(p),
			"docs": docs})
		return err
	})
}

// filed are the documents right under each subject, and under an empty id those that fit none.
func (w *worker) filed(ctx context.Context) (map[string][]string, error) {
	rows, err := w.st.Rows(ctx, filings, store.Query{Where: of(w.id), Cols: []string{"subject_id", "doc_id"}})
	if err != nil {
		return nil, err
	}
	docs := map[string][]string{}
	for _, r := range rows {
		id := store.Str(r, "subject_id")
		docs[id] = append(docs[id], store.Str(r, "doc_id"))
	}
	return docs, nil
}

// A taxonomy in the graph, when people want that: every subject is an entity, with a link to the one above it, and the
// documents that say the most about it mention it.

// quoted is how many documents of a subject mention its entity, those that fit it best.
const quoted = 200

// show brings the graph in line with the tree.
func (w *worker) show(ctx context.Context) error {
	if on, err := w.wanted(ctx); err != nil || !on {
		return err
	}
	rows, err := w.st.Rows(ctx, entities, store.Query{Where: of(w.id)})
	if err != nil {
		return err
	}
	have := map[string]store.Row{}
	for _, r := range rows {
		id := store.Str(r, "id")
		if _, ok := w.t.Get(id); ok {
			have[id] = r
			continue
		}
		if err := w.s.hide(ctx, w.st, r); err != nil {
			return err
		}
	}
	if err := w.showUnder(ctx, "", "", have); err != nil {
		return err
	}
	_, err = w.wanted(ctx)
	return err
}

// wanted tells whether people want the taxonomy in the graph. When they do not, nothing of it stays there, also what a
// job added while somebody switched it off.
func (w *worker) wanted(ctx context.Context) (bool, error) {
	now, err := w.st.Get(ctx, trees, w.id)
	if err != nil || store.Bool(now, "in_graph") {
		return true, err
	}
	return false, w.s.hideAll(ctx, w.st, w.id)
}

// showUnder brings the subjects under one in line. entity is that of the one above.
func (w *worker) showUnder(ctx context.Context, parent, entity string, have map[string]store.Row) error {
	for _, x := range w.t.Under(parent) {
		now, err := w.showOne(ctx, x, entity, have[x.ID])
		if err != nil {
			return err
		}
		if err := w.showUnder(ctx, x.ID, now, have); err != nil {
			return err
		}
	}
	return hold(ctx, w.st, w.id)
}

// showOne brings one subject in line.
func (w *worker) showOne(ctx context.Context, x Subject, above string, had store.Row) (string, error) {
	at, err := w.st.Rows(ctx, filings, store.Query{Where: of(w.id, expr.In("subject_id", w.t.Below(x.ID)...)),
		Order: []expr.Order{expr.Desc("score"), expr.Asc("doc_id")}, Limit: quoted})
	if err != nil {
		return "", err
	}
	n := Node{Entity: store.Str(had, "entity_id"), Label: x.Label, Others: x.Others, Taxonomy: w.t.Plan.Name,
		Broader: above}
	seen := map[string]bool{}
	for _, r := range at {
		id := store.Str(r, "doc_id")
		if q := store.Str(r, "quote"); q != "" && !seen[id] {
			seen[id] = true
			n.Quotes = append(n.Quotes, Quote{DocID: id, Start: int(store.Int(r, "from_at")),
				End: int(store.Int(r, "to_at")), Text: q})
		}
	}
	now, err := w.s.Graph.Show(ctx, n)
	if err != nil || now == n.Entity {
		return now, err
	}
	return now, w.st.InTx(ctx, func(ctx context.Context) error {
		if _, err := w.st.Delete(ctx, entities, expr.Eq("id", x.ID)); err != nil {
			return err
		}
		_, err := w.st.Insert(ctx, entities, store.Row{"id": x.ID, "taxonomy_id": w.id, "entity_id": now,
			"label": x.Label, "parent_id": x.Parent})
		return err
	})
}

// hide takes one subject out of the graph.
func (s *Service) hide(ctx context.Context, st *store.Store, r store.Row) error {
	if err := s.Graph.Hide(ctx, store.Str(r, "entity_id")); err != nil {
		return err
	}
	_, err := st.Delete(ctx, entities, expr.Eq("id", store.Str(r, "id")))
	return err
}

// hideAll takes a taxonomy out of the graph.
func (s *Service) hideAll(ctx context.Context, st *store.Store, tax string) error {
	rows, err := st.Rows(ctx, entities, store.Query{Where: of(tax)})
	if err != nil {
		return err
	}
	for _, r := range rows {
		if err := s.hide(ctx, st, r); err != nil {
			return err
		}
	}
	return nil
}

// TaxonomiesService over the domain.

// Handler serves the domain.
type Handler struct {
	S *Service
}

var _ taxonomiesv1connect.TaxonomiesServiceHandler = (*Handler)(nil)

// Mount returns the service's route for rpc.Server.
func (h *Handler) Mount(opts ...connect.HandlerOption) (string, http.Handler) {
	return taxonomiesv1connect.NewTaxonomiesServiceHandler(h, opts...)
}

// ListTaxonomies lists the taxonomies.
func (h *Handler) ListTaxonomies(ctx context.Context, r *connect.Request[pb.ListTaxonomiesRequest]) (
	*connect.Response[pb.ListTaxonomiesResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope,
		m *pb.ListTaxonomiesRequest) (*pb.ListTaxonomiesResponse,
		error) {
		return h.S.All(ctx, sc)
	})
}

// CreateTaxonomy starts a taxonomy.
func (h *Handler) CreateTaxonomy(ctx context.Context, r *connect.Request[pb.CreateTaxonomyRequest]) (
	*connect.Response[pb.Taxonomy], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.CreateTaxonomyRequest) (*pb.Taxonomy, error) {
		return h.S.Create(ctx, sc, m, rpc.By(ctx, m.Author))
	})
}

// GetTaxonomy reads a taxonomy.
func (h *Handler) GetTaxonomy(ctx context.Context, r *connect.Request[pb.GetTaxonomyRequest]) (
	*connect.Response[pb.Taxonomy], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetTaxonomyRequest) (*pb.Taxonomy, error) {
		return h.S.One(ctx, sc, m.Id)
	})
}

// UpdateTaxonomy changes how a taxonomy is kept.
func (h *Handler) UpdateTaxonomy(ctx context.Context, r *connect.Request[pb.UpdateTaxonomyRequest]) (
	*connect.Response[pb.Taxonomy], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.UpdateTaxonomyRequest) (*pb.Taxonomy, error) {
		return h.S.Update(ctx, sc, m, rpc.By(ctx, m.Author))
	})
}

// DeleteTaxonomy removes a taxonomy.
func (h *Handler) DeleteTaxonomy(ctx context.Context, r *connect.Request[pb.DeleteTaxonomyRequest]) (
	*connect.Response[pb.DeleteTaxonomyResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope,
		m *pb.DeleteTaxonomyRequest) (*pb.DeleteTaxonomyResponse,
		error) {
		return &pb.DeleteTaxonomyResponse{}, h.S.Delete(ctx, sc, m.Id, rpc.By(ctx, m.Author))
	})
}

// GetSubject reads a subject.
func (h *Handler) GetSubject(ctx context.Context, r *connect.Request[pb.GetSubjectRequest]) (
	*connect.Response[pb.GetSubjectResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetSubjectRequest) (*pb.GetSubjectResponse,
		error) {
		return h.S.Subject(ctx, sc, m)
	})
}

// GetDocumentSubjects lists the subjects of a document.
func (h *Handler) GetDocumentSubjects(ctx context.Context, r *connect.Request[pb.GetDocumentSubjectsRequest]) (
	*connect.Response[pb.GetDocumentSubjectsResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope,
		m *pb.GetDocumentSubjectsRequest) (*pb.GetDocumentSubjectsResponse, error) {
		return h.S.OfDocument(ctx, sc, m.DocumentId)
	})
}

// ChangeTaxonomy changes a tree.
func (h *Handler) ChangeTaxonomy(ctx context.Context, r *connect.Request[pb.ChangeTaxonomyRequest]) (
	*connect.Response[pb.ChangeTaxonomyResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope,
		m *pb.ChangeTaxonomyRequest) (*pb.ChangeTaxonomyResponse,
		error) {
		return h.S.Change(ctx, sc, m, rpc.By(ctx, m.Author))
	})
}

// PlaceDocument decides about one document.
func (h *Handler) PlaceDocument(ctx context.Context, r *connect.Request[pb.PlaceDocumentRequest]) (
	*connect.Response[pb.PlaceDocumentResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.PlaceDocumentRequest) (*pb.PlaceDocumentResponse,
		error) {
		id, err := h.S.Place(ctx, sc, m, rpc.By(ctx, m.Author))
		return &pb.PlaceDocumentResponse{ChangeId: id}, err
	})
}

// ListSuggestions lists suggestions.
func (h *Handler) ListSuggestions(ctx context.Context, r *connect.Request[pb.ListSuggestionsRequest]) (
	*connect.Response[pb.ListSuggestionsResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope,
		m *pb.ListSuggestionsRequest) (*pb.ListSuggestionsResponse, error) {
		got, err := h.S.Suggestions(ctx, sc, m.TaxonomyId, m.Decided)
		return &pb.ListSuggestionsResponse{Suggestions: got}, err
	})
}

// DecideSuggestion makes a suggested change or turns it down.
func (h *Handler) DecideSuggestion(ctx context.Context, r *connect.Request[pb.DecideSuggestionRequest]) (
	*connect.Response[pb.DecideSuggestionResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope,
		m *pb.DecideSuggestionRequest) (*pb.DecideSuggestionResponse, error) {
		id, err := h.S.Decide(ctx, sc, m.Id, m.Accept, rpc.By(ctx, m.Author))
		return &pb.DecideSuggestionResponse{ChangeId: id}, err
	})
}

// AskForChanges looks for changes now.
func (h *Handler) AskForChanges(ctx context.Context, r *connect.Request[pb.AskForChangesRequest]) (
	*connect.Response[pb.ListSuggestionsResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope,
		m *pb.AskForChangesRequest) (*pb.ListSuggestionsResponse,
		error) {
		got, err := h.S.Look(ctx, sc, m)
		return &pb.ListSuggestionsResponse{Suggestions: got}, err
	})
}

// ListChanges lists what was done.
func (h *Handler) ListChanges(ctx context.Context, r *connect.Request[pb.ListChangesRequest]) (
	*connect.Response[pb.ListChangesResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.ListChangesRequest) (*pb.ListChangesResponse,
		error) {
		got, err := h.S.Changes(ctx, sc, m.TaxonomyId, int(m.Limit))
		return &pb.ListChangesResponse{Changes: got}, err
	})
}

// UndoChange takes a change back.
func (h *Handler) UndoChange(ctx context.Context, r *connect.Request[pb.UndoChangeRequest]) (
	*connect.Response[pb.UndoChangeResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.UndoChangeRequest) (*pb.UndoChangeResponse,
		error) {
		return &pb.UndoChangeResponse{}, h.S.Undo(ctx, sc, m.Id, rpc.By(ctx, m.Author))
	})
}

// ExportTaxonomy writes a taxonomy as a file.
func (h *Handler) ExportTaxonomy(ctx context.Context, r *connect.Request[pb.ExportTaxonomyRequest]) (
	*connect.Response[pb.ExportTaxonomyResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope,
		m *pb.ExportTaxonomyRequest) (*pb.ExportTaxonomyResponse,
		error) {
		return h.S.Export(ctx, sc, m.Id, m.Format)
	})
}

// Upkeep: what the documents say about the tree. Ideas come from the stage taxonomy_upkeep. Argus makes a change by
// itself where no person has touched the subjects, and everything else waits as a suggestion.

const (
	open     = "open"
	accepted = "accepted"
	rejected = "rejected"

	enoughNew = 20 // new documents before changes are looked for again, or a twentieth of all when that is more
	learnKept = 200
)

// idea is a change with what speaks for it, ready to be made or suggested.
type idea struct {
	key, title, reason string
	steps              []*pb.Step
	byModel            bool
}

// findings is the tree with its documents.
func (w *worker) findings(ctx context.Context) (*Findings, error) {
	docs, err := w.filed(ctx)
	if err != nil {
		return nil, err
	}
	namer, err := Namers.Build(w.tools(ctx), kset.Algorithm(ctx, Namers.Name()), nil)
	if err != nil {
		return nil, err
	}
	in := map[string]bool{}
	for _, ids := range docs {
		for _, id := range ids {
			in[id] = true
		}
	}
	f := &Findings{Tree: w.t, Docs: docs, Unfiled: docs[""], All: len(in), Read: w.s.texts,
		Names: named{namer, w}, Seen: map[string]int{}}
	delete(docs, "")
	for id := range store.Map(w.p, "seen") {
		f.Seen[id] = int(store.Int(store.Map(w.p, "seen"), id))
	}
	return f, nil
}

// named is a namer whose model may fail without stopping the work.
type named struct {
	Namer
	w *worker
}

// Name names subjects.
func (n named) Name(ctx context.Context, c *Corpus, p Plan, top []*Branch) error {
	err := n.Namer.Name(ctx, c, p, top)
	if errors.Is(err, ErrModel) {
		n.w.said = err
		return nil
	}
	return err
}

// keep looks for changes when enough documents are new, makes those it may make and suggests the others. It is true
// when the tree changed.
func (w *worker) keep(ctx context.Context) (_ bool, err error) {
	ctx, done := telemetry.Work(ctx, "taxonomies", "keep")
	defer func() { done(err) }()
	docs, err := w.counted(ctx)
	if err != nil {
		return false, err
	}
	all := total(docs.byDay(docs.everywhere(true)))
	last := store.Int(w.p, "looked")
	if store.Str(w.tax, "upkeep") == "off" || last > 0 && int64(all)-last < int64(max(enoughNew, all/20)) {
		return false, nil
	}
	f, err := w.findings(ctx)
	if err != nil {
		return false, err
	}
	ideas, err := w.look(ctx, f)
	if err != nil {
		return false, err
	}
	if err := note(ctx, w.st, w.id, store.Row{"looked": max(1, all),
		"seen": store.Normalize(f.Seen)}); err != nil {
		return false, err
	}
	changed := false
	for _, x := range ideas {
		made, err := w.offer(ctx, x)
		if err != nil {
			return false, err
		}
		changed = changed || made
	}
	return changed, nil
}

// look runs the stage and turns its ideas into steps. Those that were brought up before are left out.
func (w *worker) look(ctx context.Context, f *Findings) ([]idea, error) {
	keeper, err := Keepers.Build(w.tools(ctx), kset.Algorithm(ctx, Keepers.Name()), nil)
	if err != nil {
		return nil, err
	}
	found, err := keeper.Look(ctx, f)
	if errors.Is(err, ErrModel) {
		w.said, err = err, nil
	}
	if err != nil {
		return nil, err
	}
	had, err := w.st.Distinct(ctx, suggestions, of(w.id), "key")
	if err != nil {
		return nil, err
	}
	var out []idea
	for _, x := range found {
		i := idea{key: x.Key, title: x.Title, reason: x.Reason, steps: stepsOf(x), byModel: x.ByModel}
		if i.key == "" {
			i.key = keyOfSteps(i.steps)
		}
		if !had[i.key] {
			out = append(out, i)
		}
	}
	return out, nil
}

// stepsOf are the steps of an idea.
func stepsOf(x Idea) []*pb.Step {
	var out []*pb.Step
	switch x.Kind {
	case Merge:
		out = append(out, stepOf(Move{Op: "merge", Subject: x.Subject, Into: x.Into}))
	case Drop:
		out = append(out, stepOf(Move{Op: "remove", Subject: x.Subject}))
	}
	for _, n := range x.New {
		out = append(out, &pb.Step{Step: &pb.Step_Add{Add: &pb.AddSubject{Label: n.Label, ParentId: x.Parent,
			Definition: n.Definition, OtherNames: n.Others, LearnFrom: n.Docs[:min(len(n.Docs), learnKept)]}}})
	}
	for _, m := range x.Moves {
		out = append(out, stepOf(m))
	}
	return out
}

// offer makes a change where argus may, and else suggests it. One that does not fit the tree any more, because of one
// made before it, is passed over.
func (w *worker) offer(ctx context.Context, x idea) (bool, error) {
	e, err := begin(ctx, w.st, w.id, argus)
	if err != nil {
		return false, err
	}
	if err := e.steps(ctx, x.steps); err != nil {
		return false, unfit(err)
	}
	theirs, err := e.people(ctx, w.st)
	if err != nil {
		return false, err
	}
	if theirs || store.Str(w.tax, "upkeep") != "auto" {
		if err := w.s.suggest(ctx, w.st, w.id, x, open); err != nil {
			return false, err
		}
		countIdea(wasSuggested)
		return false, nil
	}
	if _, _, err := w.s.change(ctx, w.st, w.id, x.steps, x.reason, argus); err != nil {
		return false, err
	}
	countIdea(wasMade)
	return true, w.s.suggest(ctx, w.st, w.id, x, accepted)
}

// unfit drops an error that says that a change does not fit.
func unfit(err error) error {
	if errors.Is(err, fault.ErrNotFound) || errors.Is(err, fault.ErrInvalid) {
		return nil
	}
	return err
}

// suggest stores a suggestion.
func (*Service) suggest(ctx context.Context, st *store.Store, tax string, x idea, status string) error {
	steps, err := packed(x.steps)
	if err != nil {
		return err
	}
	r := store.Row{"taxonomy_id": tax, "key": x.key, "title": x.title, "reason": x.reason, "steps": steps,
		"status": status, "by_model": x.byModel}
	if status != open {
		r["decided_by"] = argus.Id
	}
	_, err = st.Insert(ctx, suggestions, r)
	return err
}

// packed are steps as a JSON column takes them.
func packed(steps []*pb.Step) ([]any, error) {
	out := make([]any, len(steps))
	for i, x := range steps {
		raw, err := protojson.Marshal(x)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// unpacked reads steps back.
func unpacked(r store.Row) ([]*pb.Step, error) {
	var out []*pb.Step
	for _, x := range store.List(r, "steps") {
		raw, err := json.Marshal(x)
		if err != nil {
			return nil, err
		}
		step := &pb.Step{}
		if err := protojson.Unmarshal(raw, step); err != nil {
			return nil, err
		}
		out = append(out, step)
	}
	return out, nil
}

// Suggestions lists the open suggestions of a taxonomy, or the decided ones, the newest first.
func (s *Service) Suggestions(ctx context.Context, sc scope.Scope, tax string, decided bool) ([]*pb.Suggestion, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	where := expr.Eq("status", open)
	if decided {
		where = expr.Ne("status", open)
	}
	rows, err := st.Rows(ctx, suggestions, store.Query{Where: of(tax, where), Limit: 200,
		Order: []expr.Order{expr.Desc("created_at"), expr.Desc("id")}})
	if err != nil {
		return nil, err
	}
	out := make([]*pb.Suggestion, len(rows))
	for i, r := range rows {
		steps, err := unpacked(r)
		if err != nil {
			return nil, err
		}
		out[i] = &pb.Suggestion{Id: store.Str(r, "id"), TaxonomyId: tax, Title: store.Str(r, "title"),
			Reason: store.Str(r, "reason"), Steps: steps, Status: store.Str(r, "status"),
			ByModel: store.Bool(r, "by_model"), CreatedAt: bitemporal.Stamp(store.Str(r, "created_at")),
			DecidedBy: store.Str(r, "decided_by")}
	}
	return out, nil
}

// Decide makes a suggested change, or turns it down. It returns the change it made.
func (s *Service) Decide(ctx context.Context, sc scope.Scope, id string, accept bool, by *commonv1.Author) (string,
	error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return "", err
	}
	r, err := st.Get(ctx, suggestions, id)
	if err != nil {
		return "", err
	}
	if r == nil {
		return "", fault.NotFound("There is no suggestion %s", id)
	}
	if store.Str(r, "status") != open {
		return "", fault.Invalid("This suggestion was decided already, by %s", store.Str(r, "decided_by"))
	}
	status, change := rejected, ""
	if accept {
		steps, err := unpacked(r)
		if err != nil {
			return "", err
		}
		if change, _, err = s.change(ctx, st, store.Str(r, "taxonomy_id"), steps, store.Str(r, "reason"),
			by); err != nil {
			return "", err
		}
		status = accepted
	}
	_, err = st.Update(ctx, suggestions, expr.Eq("id", id), "", store.Row{"status": status,
		"decided_by": cmp.Or(by.GetId(), "somebody")})
	if err == nil {
		countIdea(status)
	}
	return change, err
}

// keyOfSteps names a change of a model, so that it is not brought up twice.
func keyOfSteps(steps []*pb.Step) string {
	out := "steps"
	for _, x := range steps {
		out += " " + textutil.Fold(protojson.MarshalOptions{}.Format(x))
	}
	return out
}

// What the domain reports about its work, besides the requests, jobs and model calls that are measured elsewhere.

// Who found the place of a document that is under no subject, as the metric says it.
const byNobody = "none"

// What became of an idea to change a tree, besides those that people accepted or rejected.
const (
	wasMade      = "made" // by argus itself
	wasSuggested = "suggested"
)

// countFiled reports the documents that were filed, each once, by the best that found a place for it: a person before
// a model, and a model before argus without one.
func countFiled(rows []store.Row) {
	rank := map[string]int{byNobody: 0, byArgus: 1, byModel: 2, byPerson: 3}
	best := map[string]string{}
	for _, r := range rows {
		by, doc := store.Str(r, "found_by"), store.Str(r, "doc_id")
		if store.Str(r, "subject_id") == "" {
			by = byNobody
		}
		if was, met := best[doc]; !met || rank[by] > rank[was] {
			best[doc] = by
		}
	}
	n := map[string]int{}
	for _, by := range best {
		n[by]++
	}
	for by, docs := range n {
		telemetry.Count("argus.taxonomies.documents", float64(docs), map[string]string{"found_by": by})
	}
}

// countIdea reports what became of an idea to change a tree.
func countIdea(outcome string) {
	telemetry.Count("argus.taxonomies.changes", 1, map[string]string{"outcome": outcome})
}

// What the pictures of a tree are drawn from: how many documents of each subject are about which time, which subjects
// beside each other share documents, and how much the words of a subject say.

const (
	mostPeriods = 24  // of a picture over time
	mostShared  = 500 // the pairs of subjects that are kept
	// The length of a day as dates have it.
	dayLong = len(time.DateOnly)
)

// dayOf is the day a document is about, or the one it came in on. It is empty when neither can be read.
func dayOf(d documents.Document) string {
	for _, s := range []string{d.Date, d.CreatedAt} {
		if len(s) >= dayLong {
			if _, err := time.Parse(time.DateOnly, s[:dayLong]); err == nil {
				return s[:dayLong]
			}
		}
	}
	return ""
}

// lengths are the lengths of a period as stats hold them.
var lengths = map[string]pb.Every{"day": pb.Every_EVERY_DAY, "week": pb.Every_EVERY_WEEK,
	"month": pb.Every_EVERY_MONTH, "quarter": pb.Every_EVERY_QUARTER, "year": pb.Every_EVERY_YEAR}

// starting is the first day of the period that a day is in.
func starting(every string, t time.Time) time.Time {
	y, m, d := t.Date()
	switch every {
	case "week":
		d -= (int(t.Weekday()) + 6) % 7
	case "month":
		d = 1
	case "quarter":
		m, d = (m-1)/3*3+1, 1
	case "year":
		m, d = 1, 1
	}
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// after is the first day of the next period.
func after(every string, t time.Time) time.Time {
	switch every {
	case "week":
		return t.AddDate(0, 0, 7)
	case "month":
		return t.AddDate(0, 1, 0)
	case "quarter":
		return t.AddDate(0, 3, 0)
	case "year":
		return t.AddDate(1, 0, 0)
	}
	return t.AddDate(0, 0, 1)
}

// calendar is a time in periods of one length.
type calendar struct {
	every string
	days  []string // the first one of each period
}

// calendarOf takes the shortest periods that are few enough for the days of some documents. When even years are too
// many, the last ones are kept and what came before counts to the first of them.
func calendarOf(days map[string]int) calendar {
	first, last := "", ""
	for d := range days {
		if d != "" && (first == "" || d < first) {
			first = d
		}
		last = max(last, d)
	}
	if first == "" {
		return calendar{}
	}
	from, _ := time.Parse(time.DateOnly, first)
	to, _ := time.Parse(time.DateOnly, last)
	for _, every := range []string{"day", "week", "month", "quarter", "year"} {
		c := calendar{every: every}
		if to.Sub(from).Hours()/24 > mostPeriods*400 && every != "year" {
			continue
		}
		for t := starting(every, from); !t.After(to); t = after(every, t) {
			c.days = append(c.days, t.Format(time.DateOnly))
		}
		if len(c.days) <= mostPeriods || every == "year" {
			c.days = c.days[max(0, len(c.days)-mostPeriods):]
			return c
		}
	}
	return calendar{}
}

// starts are the first days of the periods.
func (c calendar) starts() []string { return c.days }

// count adds up the documents of each day by period. Those without a day count to none.
func (c calendar) count(days map[string]int) []int {
	out := make([]int, len(c.days))
	for day, n := range days {
		if day == "" || len(out) == 0 {
			continue
		}
		i, exact := slices.BinarySearch(c.days, day)
		if !exact {
			i--
		}
		out[max(i, 0)] += n
	}
	return out
}

// shared is two subjects with the same parent and the documents that both have.
type shared struct {
	A string `json:"a"`
	B string `json:"b"`
	N int    `json:"n"`
}

// lineage is a subject with those above it, from the top down.
func lineage(t *Tree, id string) []string {
	var out []string
	for s, ok := t.Get(id); ok; s, ok = t.Get(s.Parent) {
		out = append(out, s.ID)
	}
	slices.Reverse(out)
	return out
}

// sharedIn counts the documents that subjects beside each other share. Two places of a document count where their ways
// from the top part, once for each document.
func sharedIn(t *Tree, docs map[string][]string) []shared {
	in, lines := map[string][]string{}, map[string][]string{}
	for id, ds := range docs {
		if id == "" {
			continue
		}
		lines[id] = lineage(t, id)
		for _, d := range ds {
			in[d] = append(in[d], id)
		}
	}
	n := map[[2]string]int{}
	for _, ids := range in {
		pairs := map[[2]string]bool{}
		for i, a := range ids {
			for _, b := range ids[i+1:] {
				if p, ok := parting(lines[a], lines[b]); ok {
					pairs[p] = true
				}
			}
		}
		for p := range pairs {
			n[p]++
		}
	}
	out := make([]shared, 0, len(n))
	for p, k := range n {
		out = append(out, shared{p[0], p[1], k})
	}
	slices.SortFunc(out, func(a, b shared) int {
		return cmp.Or(cmp.Compare(b.N, a.N), cmp.Compare(a.A, b.A), cmp.Compare(a.B, b.B))
	})
	return out[:min(len(out), mostShared)]
}

// parting are the two subjects at which two ways from the top part, false when one is on the way to the other.
func parting(a, b []string) ([2]string, bool) {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return [2]string{min(a[i], b[i]), max(a[i], b[i])}, true
		}
	}
	return [2]string{}, false
}

// overlaps reads the pairs from stats, without those of a subject that is gone.
func overlaps(from map[string]any, there map[string]bool) []*pb.Overlap {
	var out []*pb.Overlap
	list, _ := from["shared"].([]any)
	for _, x := range list {
		r, _ := x.(map[string]any)
		a, b := store.Str(r, "a"), store.Str(r, "b")
		if there[a] && there[b] {
			out = append(out, &pb.Overlap{A: a, B: b, Documents: basic.Int32(int(store.Int(r, "n")))})
		}
	}
	return out
}

// counts reads a list of numbers from stats.
func counts(v any) []int32 {
	list, _ := v.([]any)
	out := make([]int32, len(list))
	for i, x := range list {
		out[i] = basic.Int32(int(store.Int(store.Row{"n": x}, "n")))
	}
	return out
}

// spoken are the words that say most, without those that people took away.
func spoken(p Profile, without []string) []*pb.Word {
	var out []*pb.Word
	for _, w := range p.Top(shownWords + len(without)) {
		if len(out) < shownWords && !slices.Contains(without, w) {
			out = append(out, &pb.Word{Text: w, Weight: p[w]})
		}
	}
	for i := range out {
		out[len(out)-1-i].Weight = math.Round(out[len(out)-1-i].Weight/out[0].Weight*100) / 100
	}
	return out
}

// Reading taxonomies: the list, a tree with its counts and measures, the documents of a subject, and the subjects of a
// document. Counts and measures are worked out by the job after it filed documents, and only read here.

// stats are the counts and measures of a tree.
type stats struct {
	Documents int              `json:"documents"`
	Filed     int              `json:"filed"`
	Here      map[string]int   `json:"here"`  // right under each subject
	Below     map[string]int   `json:"below"` // there or further down
	Measures  Measures         `json:"measures"`
	Every     string           `json:"every"`   // how long a period is
	Periods   []string         `json:"periods"` // the first day of each
	Growth    map[string][]int `json:"growth"`  // Below by period
	Shared    []shared         `json:"shared"`
}

// stats counts the documents of a tree and measures it.
func (w *worker) stats(ctx context.Context) (stats, error) {
	docs, err := w.counted(ctx)
	if err != nil {
		return stats{}, err
	}
	all, one := docs.byDay(docs.everywhere(true)), map[string]int{}
	out := stats{Here: map[string]int{}, Below: map[string]int{}, Growth: map[string][]int{}}
	c := calendarOf(all)
	out.Every, out.Periods = c.every, c.starts()
	for _, x := range w.t.Subjects {
		one[x.ID] = total(docs.one[x.ID])
		if n := docs.here(x.ID); n > 0 {
			out.Here[x.ID] = n
		}
		if in := docs.byDay(w.t.Below(x.ID)); len(in) > 0 {
			out.Below[x.ID] = total(in)
			out.Growth[x.ID] = c.count(in)
		}
	}
	out.Documents, out.Filed = total(all), total(docs.byDay(docs.everywhere(false)))
	out.Measures = Measure(w.t, docs.docs, one, out.Documents)
	out.Shared = sharedIn(w.t, docs.docs)
	return out, nil
}

// head is a taxonomy without its subjects.
func (s *Service) head(ctx context.Context, st *store.Store, tax store.Row) (*pb.Taxonomy, store.Row, error) {
	id := store.Str(tax, "id")
	p, err := st.Get(ctx, progress, id)
	if err != nil {
		return nil, nil, err
	}
	waiting, err := st.Count(ctx, suggestions, of(id, expr.Eq("status", open)))
	if err != nil {
		return nil, nil, err
	}
	n, err := st.Count(ctx, subjects, of(id))
	if err != nil {
		return nil, nil, err
	}
	counted := store.Map(p, "stats")
	m := store.Map(counted, "measures")
	out := &pb.Taxonomy{Id: id, Name: store.Str(tax, "name"), Purpose: store.Str(tax, "purpose"),
		Depth: basic.Int32(int(store.Int(tax, "depth"))), InGraph: store.Bool(tax, "in_graph"),
		State: states[store.Str(p, "state")], Note: store.Str(p, "note"), Author: store.AuthorOf(tax),
		CreatedAt: bitemporal.Stamp(store.Str(tax, "created_at")), Suggestions: basic.Int32(waiting),
		SubjectCount: basic.Int32(n),
		Documents:    basic.Int32(int(store.Int(counted, "documents"))),
		Filed:        basic.Int32(int(store.Int(counted, "filed"))),
		Measures: &pb.Measures{Filed: store.Float(m, "filed"), InMany: store.Float(m, "in_many"),
			Repeats: store.Float(m, "repeats"), SingleChild: store.Float(m, "single"),
			Largest: store.Float(m, "largest"), Levels: basic.Int32(int(store.Int(m, "levels")))},
		Periods: store.Strings(counted, "periods"), Every: lengths[store.Str(counted, "every")]}
	for k, v := range upkeeps {
		if v == store.Str(tax, "upkeep") {
			out.Upkeep = k
		}
	}
	return out, p, nil
}

//nolint:gosec // it is cut to fit

// All lists the taxonomies of a scope.
func (s *Service) All(ctx context.Context, sc scope.Scope) (*pb.ListTaxonomiesResponse, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	rows, err := st.Rows(ctx, trees, store.Query{Order: byAge})
	if err != nil {
		return nil, err
	}
	why := s.whyNot(ctx, Step)
	out := &pb.ListTaxonomiesResponse{Model: why == "", WhyNoModel: why}
	for _, r := range rows {
		t, _, err := s.head(ctx, st, r)
		if err != nil {
			return nil, err
		}
		out.Taxonomies = append(out.Taxonomies, t)
	}
	return out, nil
}

// One reads a taxonomy with its subjects.
func (s *Service) One(ctx context.Context, sc scope.Scope, id string) (*pb.Taxonomy, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	tax, err := tree(ctx, st, id)
	if err != nil {
		return nil, err
	}
	rows, err := st.Rows(ctx, subjects, store.Query{Where: of(id), Order: byAge})
	if err != nil {
		return nil, err
	}
	return s.shown(ctx, st, tax, rows)
}

// shown is a taxonomy with some subjects, every parent before those under it and beside each other by name.
func (s *Service) shown(ctx context.Context, st *store.Store, tax store.Row, rows []store.Row) (*pb.Taxonomy, error) {
	out, p, err := s.head(ctx, st, tax)
	if err != nil {
		return nil, err
	}
	top, err := topWords(ctx, st, out.Id)
	if err != nil {
		return nil, err
	}
	shows, err := st.Rows(ctx, entities, store.Query{Where: of(out.Id), Cols: []string{"id", "entity_id"}})
	if err != nil {
		return nil, err
	}
	entity := map[string]string{}
	for _, r := range shows {
		entity[store.Str(r, "id")] = store.Str(r, "entity_id")
	}
	here, below := store.Map(store.Map(p, "stats"), "here"), store.Map(store.Map(p, "stats"), "below")
	growth, there := store.Map(store.Map(p, "stats"), "growth"), map[string]bool{}
	for _, r := range rows {
		there[store.Str(r, "id")] = true
	}
	kids := map[string][]*pb.Subject{}
	for _, r := range rows {
		id := store.Str(r, "id")
		if len(top[wordsID(r)]) == 0 {
			top[wordsID(r)] = top[id]
		}
		x := &pb.Subject{Id: id, ParentId: store.Str(r, "parent_id"), Label: store.Str(r, "label"),
			OtherNames: store.Strings(r, "other_names"), Definition: store.Str(r, "definition"),
			Words:        spoken(top[wordsID(r)], store.Strings(r, "without")),
			WithoutWords: store.Strings(r, "without"), PerPeriod: counts(growth[id]),
			Documents: basic.Int32(int(store.Int(here, id))), DocumentsBelow: basic.Int32(int(store.Int(below, id))),
			ByPerson: store.Bool(r, "by_person"), Author: store.AuthorOf(r), EntityId: entity[id]}
		if !there[x.ParentId] {
			x.ParentId = ""
		}
		kids[x.ParentId] = append(kids[x.ParentId], x)
	}
	out.SubjectCount = basic.Int32(len(rows))
	out.Subjects = inOrder(kids, "")
	out.Overlaps = overlaps(store.Map(p, "stats"), there)
	return out, nil
}

// inOrder lists subjects from one down.
func inOrder(kids map[string][]*pb.Subject, from string) []*pb.Subject {
	ks := kids[from]
	slices.SortStableFunc(ks, func(a, b *pb.Subject) int {
		return cmp.Or(cmp.Compare(b.DocumentsBelow, a.DocumentsBelow),
			strings.Compare(strings.ToLower(a.Label), strings.ToLower(b.Label)))
	})
	var out []*pb.Subject
	for _, k := range ks {
		out = append(append(out, k), inOrder(kids, k.Id)...)
	}
	return out
}

// shownWords is how many words of a subject are shown.
const shownWords = 8

// topWords are the words of each subject with how much they say.
func topWords(ctx context.Context, st *store.Store, tax string) (map[string]Profile, error) {
	rows, err := st.Rows(ctx, profiles, store.Query{Where: of(tax)})
	if err != nil {
		return nil, err
	}
	out := map[string]Profile{}
	for _, r := range rows {
		p := Profile{}
		for w := range store.Map(r, "words") {
			p[w] = store.Float(store.Map(r, "words"), w)
		}
		out[store.Str(r, "id")] = p
	}
	return out, nil
}

// Subject reads a subject with a page of its documents, those that fit it best first. An empty id is for what fits
// none.
func (s *Service) Subject(ctx context.Context, sc scope.Scope, m *pb.GetSubjectRequest) (*pb.GetSubjectResponse,
	error) {
	t, err := s.One(ctx, sc, m.GetTaxonomyId())
	if err != nil {
		return nil, err
	}
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	out := &pb.GetSubjectResponse{}
	in := []string{m.GetSubjectId()}
	if m.GetSubjectId() != "" {
		i := slices.IndexFunc(t.Subjects, func(x *pb.Subject) bool { return x.Id == m.GetSubjectId() })
		if i < 0 {
			return nil, fault.NotFound("There is no subject %s in this taxonomy", m.GetSubjectId())
		}
		out.Subject = t.Subjects[i]
		for _, x := range t.Subjects[i+1:] {
			if m.GetBelow() && slices.Contains(in, x.ParentId) {
				in = append(in, x.Id)
			}
		}
	}
	where := of(t.Id, expr.In("subject_id", in...))
	total, err := different(ctx, st, where)
	if err != nil {
		return nil, err
	}
	out.Total = basic.Int32(total)
	from := min(int(max(m.GetOffset(), 0)), total)
	limit := min(cmp.Or(int(max(m.GetLimit(), 0)), 50), 200)
	rows, err := best(ctx, st, where, min(from+limit, total))
	if err != nil {
		return nil, err
	}
	out.Documents, err = s.listed(ctx, st, rows[min(from, len(rows)):])
	return out, err
}

// different is how many documents some filings are about.
func different(ctx context.Context, st *store.Store, where expr.Expr) (int, error) {
	n, err := st.Count(ctx, filings, expr.And(where, expr.Eq("several", false)))
	if err != nil {
		return 0, err
	}
	more, err := st.Distinct(ctx, filings, expr.And(where, expr.Eq("several", true)), "doc_id")
	return n + len(more), err
}

// best are the first n documents of some filings, those that fit best first. One that is there more than once counts
// once, so more rows are read when some of them repeat a document.
func best(ctx context.Context, st *store.Store, where expr.Expr, n int) ([]store.Row, error) {
	for limit := n + 1; ; limit *= 2 {
		rows, err := st.Rows(ctx, filings, store.Query{Where: where, Cols: []string{"id", "doc_id", "score"},
			Order: []expr.Order{expr.Desc("score"), expr.Asc("doc_id")}, Limit: limit})
		if err != nil {
			return nil, err
		}
		end := len(rows) < limit
		seen := map[string]bool{}
		rows = slices.DeleteFunc(rows, func(r store.Row) bool {
			id := store.Str(r, "doc_id")
			again := seen[id]
			seen[id] = true
			return again
		})
		if end || len(rows) >= n {
			return rows[:min(n, len(rows))], nil
		}
	}
}

// listed reads the documents of some filings, in their order.
func (s *Service) listed(ctx context.Context, st *store.Store, rows []store.Row) ([]*pb.Document, error) {
	ids, docIDs := make([]string, len(rows)), make([]string, len(rows))
	for i, r := range rows {
		ids[i], docIDs[i] = store.Str(r, "id"), store.Str(r, "doc_id")
	}
	full, err := st.Rows(ctx, filings, store.Query{Where: expr.In("id", ids...)})
	if err != nil {
		return nil, err
	}
	by := map[string]store.Row{}
	for _, r := range full {
		by[store.Str(r, "id")] = r
	}
	ds, err := s.Docs.List(ctx, documents.Query{IDs: docIDs})
	if err != nil {
		return nil, err
	}
	doc := map[string]documents.Document{}
	for _, d := range ds {
		doc[d.ID] = d
	}
	who := map[string]pb.By{byArgus: pb.By_BY_ARGUS, byModel: pb.By_BY_MODEL, byPerson: pb.By_BY_PERSON}
	out := []*pb.Document{}
	for i, id := range ids {
		d, r := doc[docIDs[i]], by[id]
		if d.ID == "" || r == nil {
			continue
		}
		out = append(out, &pb.Document{Id: d.ID, Title: d.Name(), Date: d.Date, Quote: store.Str(r, "quote"),
			Start: basic.Int32(int(store.Int(r, "from_at"))), End: basic.Int32(int(store.Int(r, "to_at"))),
			Score: store.Float(r, "score"), By: who[store.Str(r, "found_by")]})
	}
	return out, nil
}

// OfDocument lists the subjects of a document in every taxonomy.
func (s *Service) OfDocument(ctx context.Context, sc scope.Scope, doc string) (*pb.GetDocumentSubjectsResponse, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	rows, err := st.Rows(ctx, filings, store.Query{Where: expr.And(expr.Eq("doc_id", doc), expr.Ne("subject_id", "")),
		Order: []expr.Order{expr.Asc("taxonomy_id"), expr.Desc("score")}})
	if err != nil {
		return nil, err
	}
	out := &pb.GetDocumentSubjectsResponse{}
	held := map[string]*Tree{}
	who := map[string]pb.By{byArgus: pb.By_BY_ARGUS, byModel: pb.By_BY_MODEL, byPerson: pb.By_BY_PERSON}
	for _, r := range rows {
		id := store.Str(r, "taxonomy_id")
		if held[id] == nil {
			tax, err := tree(ctx, st, id)
			if err != nil {
				return nil, err
			}
			if held[id], err = s.load(ctx, st, tax); err != nil {
				return nil, err
			}
		}
		if path := held[id].Path(store.Str(r, "subject_id")); len(path) > 0 {
			out.Filed = append(out.Filed, &pb.GetDocumentSubjectsResponse_Filed{TaxonomyId: id,
				Taxonomy: held[id].Plan.Name, SubjectId: store.Str(r, "subject_id"), Path: path,
				By: who[store.Str(r, "found_by")]})
		}
	}
	return out, nil
}

// Create starts a taxonomy.
func (s *Service) Create(ctx context.Context, sc scope.Scope, m *pb.CreateTaxonomyRequest, by *commonv1.Author) (
	*pb.Taxonomy, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	name, err := s.freeName(ctx, st, m.GetName(), "")
	if err != nil {
		return nil, err
	}
	depth, err := depthOf(int(cmp.Or(m.GetDepth(), 3)))
	if err != nil {
		return nil, err
	}
	var steps []*pb.Step
	if m.GetContent() != "" {
		if steps, err = read(m.GetContent(), m.GetFormat()); err != nil {
			return nil, err
		}
	}
	state := drafting
	if m.GetEmpty() || len(steps) > 0 {
		state = filing
	}
	id := ""
	err = st.InTx(st.Acting(ctx, kindOf(by), by.GetId(), "new taxonomy", true), func(ctx context.Context) error {
		if id, err = st.Insert(ctx, trees, store.Row{"name": name, "purpose": strings.TrimSpace(m.GetPurpose()),
			"depth": depth, "upkeep": cmp.Or(upkeeps[m.GetUpkeep()], "auto"), "in_graph": false,
			"author_kind": kindOf(by), "author": by.GetId()}); err != nil {
			return err
		}
		_, err = st.Insert(ctx, progress, store.Row{"id": id, "state": state, "note": "", "floor": 0.0,
			"common": map[string]any{}, "scope": "", "feed": "", "version": "", "tree": map[string]any{},
			"looked": 0, "counted": 0, "filer": "", "step": 0,
			"seen": map[string]any{}, "stats": map[string]any{}, "asked": 0, "relearn": false})
		return err
	})
	if err != nil {
		return nil, err
	}
	if len(steps) > 0 {
		if _, _, err := s.change(ctx, st, id, steps, "", by); err != nil {
			_ = s.erase(ctx, st, id)
			return nil, err
		}
	}
	if err := s.soon(ctx, sc); err != nil {
		return nil, err
	}
	return s.One(ctx, sc, id)
}

// depthOf checks the number of levels.
func depthOf(n int) (int, error) {
	if n < 1 || n > 6 {
		return 0, fault.Invalid("A taxonomy has 1 to 6 levels")
	}
	return n, nil
}

// freeName checks the name of a taxonomy.
func (*Service) freeName(ctx context.Context, st *store.Store, name, self string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || len([]rune(name)) > labelLong {
		return "", fault.Invalid("A taxonomy needs a name of at most %d characters", labelLong)
	}
	rows, err := st.Rows(ctx, trees, store.Query{})
	if err != nil {
		return "", err
	}
	for _, r := range rows {
		if store.Str(r, "id") != self && strings.EqualFold(store.Str(r, "name"), name) {
			return "", fault.Invalid("There is a taxonomy %s already", name)
		}
	}
	return name, nil
}

// updated checks the fields that an update sets.
func (s *Service) updated(ctx context.Context, st *store.Store, m *pb.UpdateTaxonomyRequest) (vals store.Row,
	err error) {
	vals = store.Row{}
	if m.Name != nil {
		if vals["name"], err = s.freeName(ctx, st, m.GetName(), m.GetId()); err != nil {
			return nil, err
		}
	}
	if m.Purpose != nil {
		vals["purpose"] = strings.TrimSpace(m.GetPurpose())
	}
	if m.Depth != nil {
		if vals["depth"], err = depthOf(int(m.GetDepth())); err != nil {
			return nil, err
		}
	}
	if u := upkeeps[m.GetUpkeep()]; u != "" {
		vals["upkeep"] = u
	}
	if m.InGraph != nil {
		vals["in_graph"] = m.GetInGraph()
	}
	return vals, nil
}

// Update changes what a taxonomy is called and how it is kept.
func (s *Service) Update(ctx context.Context, sc scope.Scope, m *pb.UpdateTaxonomyRequest, by *commonv1.Author) (
	*pb.Taxonomy, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	if _, err := tree(ctx, st, m.GetId()); err != nil {
		return nil, err
	}
	vals, err := s.updated(ctx, st, m)
	if err != nil {
		return nil, err
	}
	if len(vals) > 0 {
		if _, err := st.Update(st.Acting(ctx, kindOf(by), by.GetId(), "", false), trees, expr.Eq("id", m.GetId()), "",
			vals); err != nil {
			return nil, err
		}
	}
	if m.InGraph != nil && !m.GetInGraph() {
		if err := s.hideAll(ctx, st, m.GetId()); err != nil {
			return nil, err
		}
	}
	if err := s.soon(ctx, sc); err != nil {
		return nil, err
	}
	return s.One(ctx, sc, m.GetId())
}

// Delete removes a taxonomy.
func (s *Service) Delete(ctx context.Context, sc scope.Scope, id string, by *commonv1.Author) error {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return err
	}
	if _, err := tree(ctx, st, id); err != nil {
		return err
	}
	if err := s.hideAll(ctx, st, id); err != nil {
		return err
	}
	return s.erase(st.Acting(ctx, kindOf(by), by.GetId(), "taxonomy deleted", true), st, id)
}

// erase deletes the rows of a taxonomy.
func (*Service) erase(ctx context.Context, st *store.Store, id string) error {
	return st.InTx(ctx, func(ctx context.Context) error {
		for _, t := range ofTaxonomy {
			if _, err := st.Delete(ctx, t, of(id)); err != nil {
				return err
			}
		}
		if _, err := st.Delete(ctx, progress, expr.Eq("id", id)); err != nil {
			return err
		}
		_, err := st.Delete(ctx, trees, expr.Eq("id", id))
		return err
	})
}

// Gone drops the documents that were deleted, at once and in every taxonomy. After a purge none of their words stay:
// their names go from the history, and the next job has the subjects learn again without them.
func (s *Service) Gone(ctx context.Context, sc scope.Scope, ids []string, purged bool) error {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return err
	}
	if _, err = st.Delete(ctx, filings, expr.In("doc_id", ids...)); err != nil || !purged {
		return err
	}
	all, err := st.Rows(ctx, trees, store.Query{Cols: []string{"id"}})
	if err != nil || len(all) == 0 {
		return err
	}
	if err := unnamed(ctx, st, ids); err != nil {
		return err
	}
	for _, r := range all {
		if err := ask(ctx, st, store.Str(r, "id"), store.Row{"relearn": true}); err != nil {
			return err
		}
	}
	return s.soon(ctx, sc)
}

// unnamed takes the names of purged documents out of what was decided about them, in every version of it.
func unnamed(ctx context.Context, st *store.Store, ids []string) error {
	if _, err := st.Delete(ctx, choices, expr.In("doc_id", ids...)); err != nil {
		return err
	}
	if _, err := st.Update(ctx, changes, expr.In("doc_id", ids...), "", store.Row{
		"title": "Decide about a document that was purged", "reason": ""}); err != nil {
		return err
	}
	_, err := st.Redact(ctx, expr.And(expr.Eq("kind", choices.Name), expr.InField("data", "doc_id", ids...)),
		func(_ string, data map[string]any) (map[string]any, []string) {
			data["source_ref"] = "[purged]"
			return data, nil
		})
	return err
}

// The tables of the taxonomies schema, as the store reads them. The trees and what people decided keep versions, which
// undoing a change puts back. The rest is worked out from the documents.

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Schema is the Postgres schema of the domain.
const Schema = "taxonomies"

// Migrations returns what makes the tables of the schema.
func Migrations() []fs.FS {
	return store.Migrations(migrationFiles, Tables...)
}

// trees are the taxonomies.
var trees = &store.Table{Name: "taxonomies", IDPrefix: "tax", Columns: store.Cols("id", store.Text,
	"name", store.Text, "purpose", store.Text, "depth", store.Integer, "upkeep", store.Text,
	"in_graph", store.Boolean, "author_kind", store.Text, "author", store.Text, "created_at", store.Stamp)}

// subjects are the nodes of the trees.
var subjects = &store.Table{Name: "subjects", IDPrefix: "sbj", Index: []string{"taxonomy_id"},
	Columns: store.Cols("id", store.Text, "taxonomy_id", store.Text, "parent_id", store.Text, "label", store.Text,
		"other_names", store.JSON, "definition", store.Text, "absorbed", store.JSON, "without", store.JSON,
		"by_person", store.Boolean, "author_kind", store.Text, "author", store.Text, "created_at", store.Stamp)}

// choices are what people decided about single documents.
var choices = &store.Table{Name: "choices", IDPrefix: "cho", Index: []string{"source_ref"},
	Columns: store.Cols("id", store.Text, "taxonomy_id", store.Text, "subject_id", store.Text,
		"source_ref", store.Text, "keep_out", store.Boolean, "author_kind", store.Text, "author", store.Text,
		"created_at", store.Stamp, "doc_id", store.Text)}

// profiles are the words of the subjects.
var profiles = &store.Table{Name: "profiles", Unversioned: true, Index: []string{"taxonomy_id"},
	Columns: store.Cols("id", store.Text, "taxonomy_id", store.Text, "words", store.JSON, "docs", store.Integer,
		"created_at", store.Stamp)}

// filings are the documents of the subjects.
var filings = &store.Table{Name: "filings", IDPrefix: "fil", Unversioned: true,
	Index: []string{"subject_id", "doc_id"}, Columns: store.Cols("id", store.Text, "taxonomy_id", store.Text,
		"subject_id", store.Text, "doc_id", store.Text, "score", store.Real, "found_by", store.Text,
		"quote", store.Text, "from_at", store.Integer, "to_at", store.Integer, "day", store.Text, "step", store.Integer,
		"created_at", store.Stamp, "several", store.Boolean)}

// suggestions are changes that wait for a person, and those that were decided.
var suggestions = &store.Table{Name: "suggestions", IDPrefix: "sug", Unversioned: true,
	Columns: store.Cols("id", store.Text, "taxonomy_id", store.Text, "key", store.Text, "title", store.Text,
		"reason", store.Text, "steps", store.JSON, "status", store.Text, "by_model", store.Boolean,
		"decided_by", store.Text, "created_at", store.Stamp)}

// changes are what was done to the trees.
var changes = &store.Table{Name: "changes", IDPrefix: "txc", Unversioned: true, Columns: store.Cols("id", store.Text,
	"taxonomy_id", store.Text, "title", store.Text, "reason", store.Text, "things", store.JSON,
	"author_kind", store.Text, "author", store.Text, "undone_by", store.Text, "created_at", store.Stamp,
	"doc_id", store.Text)}

// lessons are what the algorithm that files has learned, for one that learns.
var lessons = &store.Table{Name: "lessons", Unversioned: true, Columns: store.Cols("id", store.Text,
	"taxonomy_id", store.Text, "filer", store.Text, "tree", store.Text, "docs", store.Integer, "sure", store.Integer,
	"learned", store.Text, "created_at", store.Stamp)}

// progress is how far the work on each taxonomy is.
var progress = &store.Table{Name: "progress", Unversioned: true, Columns: store.Cols("id", store.Text,
	"state", store.Text, "note", store.Text, "held_until", store.Stamp, "floor", store.Real, "common", store.JSON,
	"scope", store.Text, "feed", store.Text, "version", store.Text, "tree", store.JSON, "looked", store.Integer,
	"counted", store.Integer, "filer", store.Text, "step", store.Integer,
	"seen", store.JSON, "stats", store.JSON, "created_at", store.Stamp, "asked", store.Integer,
	"relearn", store.Boolean)}

// entities are the subjects that are in the graph.
var entities = &store.Table{Name: "entities", Unversioned: true, Columns: store.Cols("id", store.Text,
	"taxonomy_id", store.Text, "entity_id", store.Text, "label", store.Text, "parent_id", store.Text,
	"created_at", store.Stamp)}

// Tables lists every table of the schema.
var Tables = []*store.Table{trees, subjects, choices, profiles, filings, suggestions, changes, progress, entities,
	lessons}

// ofTaxonomy are the tables whose rows go with a taxonomy.
var ofTaxonomy = []*store.Table{subjects, choices, profiles, filings, suggestions, changes, entities, lessons}

// Counting the filed documents. Most documents have one place in a tree, and the database counts those by subject and
// day. Only the few in more than one place are read, because each counts once above two subjects that both have it.

// tally is how many documents are filed where. An empty subject is for those that fit none.
type tally struct {
	t    *Tree
	one  map[string]map[string]int // those with one place, by subject and day
	docs map[string][]string       // those with several, under each subject
	days map[string]string         // of those with several
}

// counted counts the filed documents, once until some are filed again.
func (w *worker) counted(ctx context.Context) (*tally, error) {
	if w.tally != nil {
		return w.tally, nil
	}
	c := &tally{t: w.t, one: map[string]map[string]int{}, docs: map[string][]string{}, days: map[string]string{}}
	groups, err := w.st.GroupBy(ctx, filings, of(w.id, expr.Eq("several", false)), "subject_id", "day")
	if err != nil {
		return nil, err
	}
	for _, g := range groups {
		id, _ := g.Keys[0].(string)
		day, _ := g.Keys[1].(string)
		if c.one[id] == nil {
			c.one[id] = map[string]int{}
		}
		c.one[id][day] += int(g.N)
	}
	rows, err := w.st.Rows(ctx, filings, store.Query{Where: of(w.id, expr.Eq("several", true)),
		Cols: []string{"subject_id", "doc_id", "day"}})
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		id, doc := store.Str(r, "subject_id"), store.Str(r, "doc_id")
		c.docs[id] = append(c.docs[id], doc)
		c.days[doc] = store.Str(r, "day")
	}
	w.tally = c
	return c, nil
}

// here is how many documents are right under a subject.
func (c *tally) here(id string) int {
	n := len(c.docs[id])
	for _, k := range c.one[id] {
		n += k
	}
	return n
}

// places is how many places there are in some subjects, the same document counted again for each.
func (c *tally) places(ids []string) int {
	n := 0
	for _, id := range ids {
		n += c.here(id)
	}
	return n
}

// byDay counts the documents in some subjects by their day, each once.
func (c *tally) byDay(ids []string) map[string]int {
	out, seen := map[string]int{}, map[string]bool{}
	for _, id := range ids {
		for day, n := range c.one[id] {
			out[day] += n
		}
		for _, d := range c.docs[id] {
			if !seen[d] {
				seen[d] = true
				out[c.days[d]]++
			}
		}
	}
	return out
}

// everywhere are the ids of all places, the empty one among them when that is asked for.
func (c *tally) everywhere(unfiled bool) []string {
	var out []string
	for id := range c.one {
		out = append(out, id)
	}
	for id := range c.docs {
		if c.one[id] == nil {
			out = append(out, id)
		}
	}
	return slices.DeleteFunc(out, func(id string) bool { return id == "" && !unfiled })
}

// total adds up counts.
func total(of map[string]int) int {
	n := 0
	for _, k := range of {
		n += k
	}
	return n
}

// latest are the documents of a subject and of those under it that were filed last, as many as a subject learns from.
func (w *worker) latest(ctx context.Context, id string) ([]string, error) {
	rows, err := w.st.Rows(ctx, filings, store.Query{Where: of(w.id, expr.In("subject_id", w.t.Below(id)...)),
		Cols: []string{"doc_id"}, Order: []expr.Order{expr.Desc("step"), expr.Asc("doc_id")}, Limit: learnMost})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range rows {
		if doc := store.Str(r, "doc_id"); !slices.Contains(out, doc) {
			out = append(out, doc)
		}
	}
	return out, nil
}

// severally marks the rows of documents that have more than one place in a tree.
func severally(rows []store.Row) {
	n := map[string]int{}
	for _, r := range rows {
		n[store.Str(r, "doc_id")]++
	}
	for _, r := range rows {
		r["several"] = n[store.Str(r, "doc_id")] > 1
	}
}

// Which algorithm files the documents of a tree, and what it has learned. When the settings name another one every
// document is filed again. One that learns, such as a classifier, is taught here with the documents that are filed.

// moreDecided is how many documents people must have decided about before a filer learns from that alone.
const moreDecided = 10

// choose builds the filer that the settings name. The standard one stands in for a learner that has learned nothing.
func (w *worker) choose(ctx context.Context) error {
	tools, spec := w.s.tools(ctx), kset.Algorithm(ctx, Filers.Name())
	filer, err := Filers.Build(tools, spec, nil)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(algo.Spec{Name: Filers.Known(spec.Name), Params: spec.Params})
	if err != nil {
		return err
	}
	w.filer, w.spec = filer, string(raw)
	pupil, ok := filer.(Learner)
	if !ok {
		return nil
	}
	w.pupil = pupil
	r, err := w.st.Get(ctx, lessons, w.id)
	if err != nil {
		return err
	}
	if r != nil && store.Str(r, "filer") == w.spec {
		return pupil.Recall(json.RawMessage(store.Str(r, "learned")))
	}
	w.filer, err = Filers.Build(tools, algo.Spec{}, nil)
	return err
}

// afresh has every document filed again, page by page, and notes some values with that.
func (w *worker) afresh(ctx context.Context, vals store.Row) error {
	out := store.Row{"feed": "", "version": ""}
	for k, v := range vals {
		out[k] = v
	}
	for k, v := range out {
		w.p[k] = v
	}
	return note(ctx, w.st, w.id, out)
}

// switched has every document filed again when another algorithm files now, or the same one with other parameters.
func (w *worker) switched(ctx context.Context) error {
	if store.Str(w.p, "filer") == w.spec {
		return nil
	}
	return w.afresh(ctx, store.Row{"filer": w.spec})
}

// teach has the filer learn when it can and there is enough that is new. It is true when it did.
func (w *worker) teach(ctx context.Context) (bool, error) {
	if w.pupil == nil {
		return false, nil
	}
	docs, err := w.counted(ctx)
	if err != nil {
		return false, err
	}
	sure, err := w.st.Count(ctx, filings, of(w.id, expr.Ne("subject_id", ""), expr.Eq("found_by", byPerson)))
	if err != nil {
		return false, err
	}
	tree, err := json.Marshal(treeOf(w.t))
	if err != nil {
		return false, err
	}
	now := store.Row{"id": w.id, "taxonomy_id": w.id, "filer": w.spec, "tree": string(tree),
		"docs": docs.places(docs.everywhere(false)), "sure": sure}
	was, err := w.st.Get(ctx, lessons, w.id)
	if err != nil || !worth(was, now) {
		return false, err
	}
	from, err := w.lessons(ctx)
	if err != nil {
		return false, err
	}
	learned, err := w.pupil.Learn(ctx, w.t, from)
	if errors.Is(err, ErrModel) {
		w.said = err
		return false, nil
	}
	if err != nil {
		return false, err
	}
	now["learned"] = string(learned)
	return true, w.st.InTx(ctx, func(ctx context.Context) error {
		if _, err := w.st.Delete(ctx, lessons, expr.Eq("id", w.id)); err != nil {
			return err
		}
		if _, err := w.st.Insert(ctx, lessons, now); err != nil {
			return err
		}
		return w.afresh(ctx, nil)
	})
}

// worth is true when there is enough to learn from, and enough of it is new. was is nil when nothing was learned.
func worth(was, now store.Row) bool {
	docs, sure := store.Int(now, "docs"), store.Int(now, "sure")
	if docs < learnFrom {
		return false
	}
	return was == nil || was["filer"] != now["filer"] || was["tree"] != now["tree"] ||
		docs >= 2*store.Int(was, "docs") || sure >= 2*store.Int(was, "sure")+moreDecided
}

// lessons are the documents with their subjects.
func (w *worker) lessons(ctx context.Context) (Lessons, error) {
	out := Lessons{Sure: map[string][]string{}, Filed: map[string][]string{}, Read: w.s.texts}
	rows, err := w.st.Rows(ctx, filings, store.Query{Where: of(w.id, expr.Ne("subject_id", "")),
		Cols: []string{"doc_id", "subject_id", "found_by"}, Order: []expr.Order{expr.Asc("doc_id")}})
	if err != nil {
		return out, err
	}
	for _, r := range rows {
		sub, id := store.Str(r, "subject_id"), store.Str(r, "doc_id")
		out.Filed[sub] = append(out.Filed[sub], id)
		if store.Str(r, "found_by") == byPerson {
			out.Sure[sub] = append(out.Sure[sub], id)
		}
	}
	return out, nil
}

// treeOf is what a filer that learned knows of a tree: the subjects, and which one each is under.
func treeOf(t *Tree) map[string]string {
	out := map[string]string{}
	for _, s := range t.Subjects {
		out[s.ID] = s.Parent
	}
	return out
}
