// Upkeep: what the documents say about the tree. Ideas come from the stage taxonomy_upkeep. Argus makes a change by
// itself where no person has touched the subjects, and everything else waits as a suggestion.

package taxonomies

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"

	"google.golang.org/protobuf/encoding/protojson"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies/shape"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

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
func (w *worker) findings(ctx context.Context) (*shape.Findings, error) {
	docs, err := w.filed(ctx)
	if err != nil {
		return nil, err
	}
	namer, err := shape.Namers.Build(w.tools(ctx), kset.Algorithm(ctx, shape.Namers.Name()), nil)
	if err != nil {
		return nil, err
	}
	in := map[string]bool{}
	for _, ids := range docs {
		for _, id := range ids {
			in[id] = true
		}
	}
	f := &shape.Findings{Tree: w.t, Docs: docs, Unfiled: docs[""], All: len(in), Read: w.s.texts,
		Names: named{namer, w}, Seen: map[string]int{}}
	delete(docs, "")
	for id := range store.Map(w.p, "seen") {
		f.Seen[id] = int(store.Int(store.Map(w.p, "seen"), id))
	}
	return f, nil
}

// named is a namer whose model may fail without stopping the work.
type named struct {
	shape.Namer
	w *worker
}

// Name names subjects.
func (n named) Name(ctx context.Context, c *shape.Corpus, p shape.Plan, top []*shape.Node) error {
	err := n.Namer.Name(ctx, c, p, top)
	if errors.Is(err, shape.ErrModel) {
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
func (w *worker) look(ctx context.Context, f *shape.Findings) ([]idea, error) {
	keeper, err := shape.Keepers.Build(w.tools(ctx), kset.Algorithm(ctx, shape.Keepers.Name()), nil)
	if err != nil {
		return nil, err
	}
	found, err := keeper.Look(ctx, f)
	if errors.Is(err, shape.ErrModel) {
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
func stepsOf(x shape.Idea) []*pb.Step {
	var out []*pb.Step
	switch x.Kind {
	case shape.Merge:
		out = append(out, stepOf(shape.Move{Op: "merge", Subject: x.Subject, Into: x.Into}))
	case shape.Drop:
		out = append(out, stepOf(shape.Move{Op: "remove", Subject: x.Subject}))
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
