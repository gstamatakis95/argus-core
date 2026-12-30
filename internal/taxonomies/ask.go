// What a language model adds. The algorithms ask it through shape.Asker, and a person asks it to check a tree, to write
// better names or to change the tree in the way a request says. What it answers is only ever a suggestion.

package taxonomies

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies/shape"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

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
	shape.Asker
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
func AskerOf(gen port.Generator) shape.Asker { return asker{s: &Service{Gen: gen}} }

// tools are what the algorithms work with in the context's scope.
func (s *Service) tools(ctx context.Context) shape.Tools {
	t := shape.Tools{Group: s.Group}
	if s.whyNot(ctx, Step) == "" || s.whyNot(ctx, FileStep) == "" {
		t.Ask = asker{s: s}
	}
	return t
}

// tools are the same for a job at a taxonomy, which says before each call that it goes on.
func (w *worker) tools(ctx context.Context) shape.Tools {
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

// Ask sends a prompt with its data and reads the answer into out. Any failure is a shape.ErrModel.
func (a asker) Ask(ctx context.Context, prompt string, in any, form map[string]any, out any) error {
	step := Step
	if prompt == filePrompt {
		step = FileStep
	}
	if why := a.s.whyNot(ctx, step); why != "" {
		return fmt.Errorf("%w: %s", shape.ErrModel, why)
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
		return fmt.Errorf("%w: %s", shape.ErrModel, err.Error())
	}
	raw, err := answered(resp)
	if err == nil {
		err = json.Unmarshal(raw, out)
	}
	if err != nil {
		telemetry.Count("argus.llm.unusable", 1, map[string]string{"step": step})
		return fmt.Errorf("%w in a form that can be read: %s", shape.ErrModel, err.Error())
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
func (w *worker) asked(ctx context.Context, f *shape.Findings, m *pb.AskForChangesRequest) ([]idea, error) {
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
	got, err := shape.Consult(ctx, ask, f, request)
	if errors.Is(err, shape.ErrModel) || errors.Is(err, shape.ErrTooMany) {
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
func stepOf(m shape.Move) *pb.Step {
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
	f     *shape.Findings
	docs  []string
	at    map[string]int // the place of a document
	nodes map[string]*shape.Node
	order []string
}

// names has a model name the subjects that no person named. Each new name is a suggestion of its own.
func (w *worker) names(ctx context.Context, ask shape.Asker, f *shape.Findings) ([]idea, error) {
	r := &renaming{f: f, at: map[string]int{}, nodes: map[string]*shape.Node{}}
	var top []*shape.Node
	above := []string{}
	if x, ok := f.Tree.Get(f.Within); ok {
		top, above = []*shape.Node{r.node(x)}, f.Tree.Path(x.Parent)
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
	c := shape.NewCorpus(ts, f.Tree.Common, w.s.Group)
	err = shape.BetterNames(ctx, ask, c, f.Tree.Plan, above, top)
	if errors.Is(err, shape.ErrModel) {
		return nil, fault.Invalid("%s", sentence(err))
	}
	if err != nil {
		return nil, err
	}
	return w.unseen(ctx, r.ideas())
}

// node is a subject without its name when argus named it, and with it when a person did.
func (r *renaming) node(x shape.Subject) *shape.Node {
	n := &shape.Node{}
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
func (r *renaming) under(id string) []*shape.Node {
	var out []*shape.Node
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
