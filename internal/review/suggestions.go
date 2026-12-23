// The suggestions of agents as a person sees them, and what a person's decision does. Accepting is the only way a
// suggestion reaches the graph: it adds, corrects, ends or removes a fact under the person's name. Rejecting changes no
// fact, and the same suggestion does not come back.

package review

import (
	"context"
	"errors"
	"slices"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/ports/telemetry"
)

// suggestionsLink is where the workbench shows the suggestions.
const suggestionsLink = "#/review?tab=suggestions"

// suggestionStates are the states of a suggestion.
var suggestionStates = []string{"open", "accepted", "rejected"}

// SuggestionList is a page of suggestions with how many there are in each state.
type SuggestionList struct {
	Items  []map[string]any
	Total  int
	Counts map[string]int
}

// OpenSuggestions counts the suggestions that wait for a person.
func (r *Review) OpenSuggestions(ctx context.Context) (int, error) {
	if err := r.Reopen(ctx); err != nil {
		return 0, err
	}
	return r.st.Count(ctx, Suggestions, expr.In("status", "open", deciding))
}

// SuggestionsList reads the suggestions in a state (every state when empty), those made most often first while they are
// open and the latest decision first after that.
func (r *Review) SuggestionsList(ctx context.Context, state string, offset, limit int) (*SuggestionList, error) {
	if state != "" && !slices.Contains(suggestionStates, state) {
		return nil, invalid("unknown state %s", state)
	}
	ctx = r.bound(ctx)
	if err := r.reopen(ctx, Suggestions); err != nil {
		return nil, err
	}
	all, err := r.rows(ctx, Suggestions, nil)
	if err != nil {
		return nil, err
	}
	out := &SuggestionList{Items: []map[string]any{}, Counts: map[string]int{}}
	var rows []store.Row
	for _, s := range shownAll(all) {
		st := store.Str(s, "status")
		out.Counts[st]++
		if state == "" || st == state {
			rows = append(rows, s)
		}
	}
	slices.Reverse(rows)
	slices.SortStableFunc(rows, func(a, b store.Row) int {
		if state == "open" {
			return int(store.Int(b, "times") - store.Int(a, "times"))
		}
		return -compareStr(store.Str(a, "decided_at"), store.Str(b, "decided_at"))
	})
	out.Total = len(rows)
	lo := min(max(offset, 0), len(rows))
	page := rows[lo:min(lo+max(limit, 0), len(rows))]
	if len(page) == 0 {
		return out, nil
	}
	v, err := r.look(ctx)
	if err != nil {
		return nil, err
	}
	_, facts, err := r.liveFacts(ctx)
	if err != nil {
		return nil, err
	}
	for _, s := range page {
		m, err := r.suggestionView(ctx, v, s, facts)
		if err != nil {
			return nil, err
		}
		out.Items = append(out.Items, m)
	}
	return out, nil
}

// compareStr orders two strings.
func compareStr(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// suggestionView is a suggestion as a person reads it: what is proposed, the fact it is about, and the live facts it
// would replace.
func (r *Review) suggestionView(ctx context.Context, v *view, s store.Row, facts []store.Row) (
	map[string]any, error) {
	pl := store.Map(s, "payload")
	out := map[string]any{"proposed": nil, "fact": nil, "replaces": []any{}, "followed_by": nil, "evidence": nil}
	for _, k := range []string{"id", "kind", "status", "agent", "why", "times", "fact_id", "result_id", "decided_by",
		"note", "created_at", "decided_at"} {
		out[k] = s[k]
	}
	for _, k := range []string{"question", "answer", "ended_on", "source"} {
		out[k] = store.Str(pl, k)
	}
	if q := store.Str(pl, "quote"); q != "" {
		out["evidence"] = map[string]any{"quote": q, "doc_id": pl["doc_id"], "doc_title": pl["doc_title"],
			"start": pl["start"], "end": pl["end"], "checked": store.Bool(pl, "checked")}
	}
	if len(store.Map(pl, "subject")) > 0 {
		out["proposed"] = v.proposed(pl)
	}
	if id := store.Str(s, "fact_id"); id != "" && r.graph != nil {
		a, err := r.graph.Fact(ctx, id)
		if err != nil {
			return nil, err
		}
		if a != nil {
			ev, err := r.graph.Evidence(ctx, []string{id})
			if err != nil {
				return nil, err
			}
			out["fact"] = v.fact(a, append([]store.Row{}, ev[id]...))
		}
	}
	if store.Str(s, "status") == "open" && store.Str(s, "kind") == suggestAdd {
		out["replaces"], out["followed_by"] = v.neighbours(facts, pl)
	}
	return out, nil
}

// proposed is the statement of a payload in the shape of a fact.
func (v *view) proposed(pl map[string]any) map[string]any {
	end := func(k string) any {
		m := store.Map(pl, k)
		if len(m) == 0 {
			return nil
		}
		if e := v.resolve(store.Str(m, "id")); e != nil {
			return v.ent(e)
		}
		return map[string]any{"id": m["id"], "name": m["name"], "class_id": m["class_id"],
			"class": v.classLabel(store.Str(m, "class_id")), "new": store.Bool(m, "new")}
	}
	pid := store.Str(pl, "property_id")
	label := pid
	if p, ok := v.o.Properties[pid]; ok {
		label = p.Label
	}
	return map[string]any{"subject": end("subject"), "property": map[string]any{"id": pid, "label": label},
		"object": end("object"), "value": pl["value"], "assertion_status": stanceOf(pl),
		"valid_from": nullable(store.Str(pl, "valid_from")), "valid_to": nullable(store.Str(pl, "valid_to"))}
}

// neighbours are the live values around a suggested value of a single-valued property: those it would take the place
// of, and the one that starts later and so ends it (nil when there is none). A value that is over already
// replaces nothing.
func (v *view) neighbours(facts []store.Row, pl map[string]any) ([]any, any) {
	out := []any{}
	from, to := store.Str(pl, "valid_from"), store.Str(pl, "valid_to")
	over := to != "" && to <= bitemporal.Today()
	var next store.Row
	for _, a := range v.rivals(facts, pl) {
		start := store.Str(a, "valid_from")
		switch later := from != "" && start > from; {
		case later && (next == nil || start < store.Str(next, "valid_from")):
			next = a
		case !later && !over:
			out = append(out, v.fact(a, nil))
		}
	}
	if next == nil || to != "" && to <= store.Str(next, "valid_from") {
		return out, nil
	}
	return out, v.fact(next, nil)
}

// rivals lists the live values that cannot be true at the same time as a suggested one.
func (v *view) rivals(facts []store.Row, pl map[string]any) []store.Row {
	p, ok := v.o.Properties[store.Str(pl, "property_id")]
	if !ok || p.Cardinality != "one" || store.Bool(pl, "negated") {
		return nil
	}
	return slices.DeleteFunc(v.sameSlot(facts, pl), func(a store.Row) bool {
		return store.Str(a, "assertion_status") != "asserted" || store.Str(a, "valid_to") != "" || v.sameObject(a, pl)
	})
}

// DecideSuggestion carries out a person's decision: accept or reject. A rejected suggestion can still be accepted. It
// returns the suggestion's new state and the id of the fact that came of it.
func (r *Review) DecideSuggestion(ctx context.Context, id, action, note, reviewer string) (string, string, error) {
	if action != "accept" && action != "reject" {
		return "", "", invalid("unknown action %s", action)
	}
	ctx = r.bound(ctx)
	s, err := r.undecided(ctx, id, action)
	if err != nil {
		return "", "", err
	}
	ctx = r.acting(ctx, reviewer, "decide suggestion")
	status, result := "rejected", ""
	vals := store.Row{"status": status, "decided_by": reviewer, "decided_at": store.Now(), "note": nullable(note)}
	if action == "accept" {
		status, vals["status"] = "accepted", deciding
	}
	if won, err := r.claim(ctx, Suggestions, s, vals); err != nil || !won {
		return "", "", firstErr(err, invalid("someone else decided this suggestion just now"))
	}
	if action == "accept" {
		if result, err = r.carryOut(ctx, s, reviewer); err != nil {
			return "", "", r.release(ctx, Suggestions, s, vals, err)
		}
		if err := r.finish(ctx, Suggestions, s, vals,
			store.Row{"status": status, "result_id": nullable(result)}); err != nil {
			return "", "", err
		}
	}
	telemetry.Count("argus.review.decisions", 1, map[string]string{"kind": "suggestion", "action": action})
	return status, result, r.event(ctx, "suggestion", reviewer, status+" a suggestion by "+store.Str(s, "agent"),
		suggestionsLink, id)
}

// undecided reads a suggestion that an action can still decide.
func (r *Review) undecided(ctx context.Context, id, action string) (store.Row, error) {
	if err := r.reopen(ctx, Suggestions); err != nil {
		return nil, err
	}
	s, err := r.st.Get(ctx, Suggestions, id)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, notFound(id)
	}
	was := store.Str(s, "status")
	if was == "accepted" || was == deciding || was == "rejected" && action == "reject" {
		return nil, takenError("this suggestion", was)
	}
	return s, nil
}

// carryOut does what an accepted suggestion asks for and returns the id of the fact it made or changed.
func (r *Review) carryOut(ctx context.Context, s store.Row, reviewer string) (string, error) {
	if err := r.needGraph(); err != nil {
		return "", err
	}
	pl, factID := store.Map(s, "payload"), store.Str(s, "fact_id")
	by := knowledge.Suggested{ID: store.Str(s, "id"), By: store.Str(s, "agent")}
	switch store.Str(s, "kind") {
	case suggestAdd:
		in, err := r.factOf(ctx, pl)
		if err != nil {
			return "", err
		}
		return r.graph.AddSuggested(ctx, by, in, reviewer)
	case suggestCorrect:
		return r.correct(ctx, by, factID, pl, reviewer)
	case suggestEnd:
		return factID, r.graph.EndSuggested(ctx, by, factID, store.Str(pl, "ended_on"), reviewer)
	case suggestRemove:
		if err := r.graph.RejectFact(ctx, factID, reviewer, "other", "reported by "+by.By); err != nil {
			return "", err
		}
		return factID, r.SupersedeOpen(ctx, factID)
	}
	return "", nil
}

// correct replaces a fact by the suggested object or value and adds the suggestion's quote to it.
func (r *Review) correct(ctx context.Context, by knowledge.Suggested, factID string, pl map[string]any,
	reviewer string) (string, error) {
	in, err := r.factOf(ctx, pl)
	if err != nil {
		return "", err
	}
	e := knowledge.FactEdit{ObjectID: in.Fact.ObjectID}
	if e.ObjectID == "" {
		e.Value, e.HasValue = pl["value"], true
	}
	return r.graph.CorrectSuggested(ctx, by, factID, e, in.Fact.Evidence, reviewer)
}

// factOf is the fact a payload describes, with its quote as evidence when the source holds it now.
func (r *Review) factOf(ctx context.Context, pl map[string]any) (knowledge.SuggestedFact, error) {
	s, ob := store.Map(pl, "subject"), store.Map(pl, "object")
	in := knowledge.SuggestedFact{Subject: newEntity(s), Object: newEntity(ob), Fact: knowledge.FactIn{
		SubjectID: store.Str(s, "id"), ObjectID: store.Str(ob, "id"), PropertyID: store.Str(pl, "property_id"),
		Value: pl["value"], AssertionStatus: stanceOf(pl), ValidFrom: store.Str(pl, "valid_from"),
		ValidTo: store.Str(pl, "valid_to")}}
	for _, id := range []*string{&in.Fact.SubjectID, &in.Fact.ObjectID} {
		if *id == "" {
			continue
		}
		e, err := r.graph.Entity(ctx, *id)
		if err != nil {
			return in, err
		}
		if e == nil {
			return in, invalid("an entity this suggestion names is gone")
		}
		*id = store.Str(e, "id")
	}
	doc := store.Str(pl, "doc_id")
	if doc == "" {
		return in, nil
	}
	sp, _, err := r.find(ctx, doc, store.Str(pl, "quote"))
	if err != nil && !errors.Is(err, ErrNoText) && !errors.Is(err, ErrNotFound) {
		return in, err
	}
	if sp != nil {
		in.Fact.Evidence = []knowledge.Span{*sp}
	}
	return in, nil
}

// newEntity is the entity a payload asks to make, nil when it names one that exists.
func newEntity(m map[string]any) *knowledge.NewEntity {
	if !store.Bool(m, "new") {
		return nil
	}
	return &knowledge.NewEntity{Name: store.Str(m, "name"), ClassID: store.Str(m, "class_id")}
}
