// What a person's yes to an agent's suggestion does to the graph. A suggested fact is written like any other fact, so
// it takes its place on the timeline, and is then settled on the person's word. A suggested correction replaces the
// wrong fact, and a suggested end closes it. A fact made this way has the origin "suggested" and names the agent and
// the suggestion in its features.

package knowledge

import (
	"cmp"
	"context"
	"maps"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// originSuggested is the origin of a fact that an agent suggested and a person accepted.
const originSuggested = "suggested"

// Suggested names a suggestion and the agent that made it.
type Suggested struct {
	ID string
	By string
}

// reason is why the versions written for the suggestion exist.
func (s Suggested) reason() string {
	return "suggested by " + s.By
}

// mark adds the suggestion to a fact's features.
func (s Suggested) mark(features map[string]any) map[string]any {
	out := map[string]any{}
	maps.Copy(out, features)
	out["suggestion"], out["suggested_by"] = s.ID, s.By
	return out
}

// SuggestedFact is a fact to add on a person's word. Subject and Object describe an entity the graph may not have yet,
// and are nil when the fact names an entity by id.
type SuggestedFact struct {
	Fact    FactIn
	Subject *NewEntity
	Object  *NewEntity
}

// AddSuggested writes a suggested fact that the reviewer accepted, with the entities it needs, and returns its id.
func (k *Knowledge) AddSuggested(ctx context.Context, s Suggested, in SuggestedFact, reviewer string) (string, error) {
	ctx = k.acting(ctx, "human", reviewer, s.reason(), true)
	var id string
	err := k.st.InTx(ctx, func(ctx context.Context) error {
		f := in.Fact
		if err := k.needed(ctx, in, "human", reviewer, &f.SubjectID, &f.ObjectID); err != nil {
			return err
		}
		f.Origin, f.Locked, f.Confidence, f.Features = originSuggested, true, 1, s.mark(f.Features)
		var err error
		if id, err = k.WriteFact(ctx, f, WriteStats{}); err != nil {
			return err
		}
		return k.settle(ctx, id, f, reviewer)
	})
	return id, err
}

// Found is a fact that was written, with the entities it is about and what writing it did.
type Found struct {
	FactID, SubjectID, ObjectID string
	Stats                       WriteStats
}

// AddFound writes a fact that an agent read in a document, with the entities it needs, as the agent's own work: it
// counts at once, nobody has reviewed it, and it does not go against a locked fact.
func (k *Knowledge) AddFound(ctx context.Context, in SuggestedFact, author string) (Found, error) {
	ctx = k.acting(ctx, access.Agent, author, "add facts", true)
	var out Found
	err := k.st.InTx(ctx, func(ctx context.Context) error {
		f := in.Fact
		out = Found{SubjectID: f.SubjectID, ObjectID: f.ObjectID, Stats: WriteStats{}}
		if err := k.needed(ctx, in, access.Agent, author, &out.SubjectID, &out.ObjectID); err != nil {
			return err
		}
		f.SubjectID, f.ObjectID = out.SubjectID, out.ObjectID
		f.Origin, f.Author = access.Agent, author
		var err error
		out.FactID, err = k.WriteFact(ctx, f, out.Stats)
		return err
	})
	return out, err
}

// needed finds or adds the entities a fact describes and puts their ids where the fact names them.
func (k *Knowledge) needed(ctx context.Context, in SuggestedFact, origin, author string, subject,
	object *string) error {
	for _, e := range []struct {
		entity *NewEntity
		id     *string
	}{{in.Subject, subject}, {in.Object, object}} {
		if e.entity == nil {
			continue
		}
		n := *e.entity
		n.Origin, n.Author = origin, author
		var err error
		if *e.id, _, err = k.ResolveEntity(ctx, n); err != nil {
			return err
		}
	}
	return nil
}

// settle makes the fact a suggestion was written to live on the reviewer's word. The fact may be an older one that
// says the same: a rejected one is taken back, and one that had ended holds again. A fact whose period is over never
// replaces the value that holds now.
func (k *Knowledge) settle(ctx context.Context, id string, f FactIn, reviewer string) error {
	a, err := k.get(ctx, Assertions, id)
	if err != nil {
		return err
	}
	again := f.ValidTo == "" || f.ValidTo > bitemporal.Today()
	mine := store.Str(store.Map(a, "features"), "suggestion") == store.Str(f.Features, "suggestion")
	switch st := store.Str(a, "status"); {
	case st == "rejected":
		err = k.takeBack(ctx, a, f, reviewer)
	case st == "pending" && !again:
		_, err = k.update(ctx, Assertions, expr.Eq("id", id), store.Row{"status": "superseded"})
		err = cmp.Or(err, k.confirm(ctx, id, reviewer))
	case st == "pending":
		err = k.commit(ctx, a, reviewer)
	case st == "superseded" && !mine && again:
		return k.KeepHolding(ctx, id, f.ValidTo, reviewer, store.Str(f.Features, "suggested_by"))
	default:
		err = k.confirm(ctx, id, reviewer)
	}
	if err != nil {
		return err
	}
	return k.review.SupersedeOpen(ctx, id)
}

// takeBack commits a fact a person had rejected, with the period and evidence of the suggestion.
func (k *Knowledge) takeBack(ctx context.Context, a store.Row, f FactIn, reviewer string) error {
	id := store.Str(a, "id")
	if err := k.addMissing(ctx, id, f.Evidence); err != nil {
		return err
	}
	vals := store.Row{"origin": originSuggested, "features": f.Features, "valid_from": loose.NilIfBlank(f.ValidFrom),
		"valid_to": loose.NilIfBlank(f.ValidTo)}
	if _, err := k.update(ctx, Assertions, expr.Eq("id", id), vals); err != nil {
		return err
	}
	a, err := k.get(ctx, Assertions, id)
	if err != nil {
		return err
	}
	return k.commit(ctx, a, reviewer)
}

// addMissing adds the evidence a fact does not have yet.
func (k *Knowledge) addMissing(ctx context.Context, id string, evidence []Span) error {
	have, err := k.EvidenceFor(ctx, id)
	if err != nil {
		return err
	}
	for _, sp := range evidence {
		if hasSpan(have, sp) {
			continue
		}
		if _, err := k.AddEvidence(ctx, "assertion", id, sp); err != nil {
			return err
		}
	}
	return nil
}

// confirm locks a fact as it stands and tags it ACCEPTED.
func (k *Knowledge) confirm(ctx context.Context, id, reviewer string) error {
	set := store.Row{"locked": true, "confidence": 1.0}
	if _, err := k.update(ctx, Assertions, expr.Eq("id", id), set); err != nil {
		return err
	}
	if err := k.review.SetTag(ctx, "fact", id, "ACCEPTED", reviewer); err != nil {
		return err
	}
	return k.logABox(ctx, map[string]any{"op": "approve", "id": id}, "human", reviewer)
}

// CorrectSuggested replaces a wrong fact by the correction an agent suggested, adds the evidence the agent gave and
// returns the new fact's id.
func (k *Knowledge) CorrectSuggested(ctx context.Context, s Suggested, id string, e FactEdit, evidence []Span,
	reviewer string) (string, error) {
	ctx = k.acting(ctx, "human", reviewer, s.reason(), true)
	var out string
	err := k.st.InTx(ctx, func(ctx context.Context) error {
		var err error
		if out, err = k.EditFact(ctx, id, e, reviewer, "wrong_value"); err != nil {
			return err
		}
		a, err := k.get(ctx, Assertions, out)
		if err != nil {
			return err
		}
		if err := k.addMissing(ctx, out, evidence); err != nil {
			return err
		}
		_, err = k.update(ctx, Assertions, expr.Eq("id", out), store.Row{"origin": originSuggested,
			"features": s.mark(store.Map(a, "features"))})
		return err
	})
	return out, err
}

// EndSuggested ends a fact on the day an agent says it stopped being true.
func (k *Knowledge) EndSuggested(ctx context.Context, s Suggested, id, endedOn, reviewer string) error {
	a, err := k.get(ctx, Assertions, id)
	if err != nil {
		return err
	}
	if a == nil {
		return fault.Missing(id)
	}
	if st := store.Str(a, "status"); st != "committed" && st != "pending" {
		return fault.Invalid("this fact is %s and no longer holds", st)
	}
	if vf := store.Str(a, "valid_from"); vf != "" && endedOn <= vf {
		return fault.Invalid("this fact starts on %s, so it cannot end on %s", vf, endedOn)
	}
	ctx = k.acting(ctx, "human", reviewer, s.reason(), true)
	return k.st.InTx(ctx, func(ctx context.Context) error {
		if store.Str(a, "status") == "pending" {
			if err := k.commit(ctx, a, reviewer); err != nil {
				return err
			}
			placed, err := k.get(ctx, Assertions, id)
			if err != nil {
				return err
			}
			if vt := store.Str(placed, "valid_to"); vt != "" && vt < endedOn {
				endedOn = vt
			}
		}
		if _, err := k.closeAt(ctx, id, endedOn, s.reason(), "", endPerson); err != nil {
			return err
		}
		if err := k.confirm(ctx, id, reviewer); err != nil {
			return err
		}
		return k.review.SupersedeOpen(ctx, id)
	})
}
