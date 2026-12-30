// The suggestions of agents as a person sees them, and what a person's decision does. Accepting is the only way a
// suggestion reaches the graph: it adds, corrects, ends or removes a fact under the person's name. Rejecting changes no
// fact, and the same suggestion does not come back.

package review

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// suggestionsLink is where the workbench shows the suggestions.
const suggestionsLink = "#/review?tab=suggestions"

// suggestionStates are the states of a suggestion.
var suggestionStates = []string{"open", "accepted", "rejected"}

// SuggestionList is a page of suggestions with how many there are in each state.
type SuggestionList struct {
	Items  []*Suggestion  `json:"items"`
	Total  int            `json:"total"`
	Counts map[string]int `json:"counts"`
}

// OpenSuggestions counts the suggestions that wait for a person.
func (r *Review) OpenSuggestions(ctx context.Context) (int, error) {
	if err := r.Reopen(ctx); err != nil {
		return 0, err
	}
	return r.st.Count(ctx, Suggestions, InState(StateOpen))
}

// SuggestionsList reads the suggestions in a state (every state when empty), those made most often first while they are
// open and the latest decision first after that.
func (r *Review) SuggestionsList(ctx context.Context, state string, offset, limit int) (*SuggestionList, error) {
	if state != "" && !slices.Contains(suggestionStates, state) {
		return nil, fault.Invalid("unknown state %s", state)
	}
	ctx = r.bound(ctx)
	if err := r.reopen(ctx, Suggestions); err != nil {
		return nil, err
	}
	all, err := r.rows(ctx, Suggestions, nil)
	if err != nil {
		return nil, err
	}
	out := &SuggestionList{Items: []*Suggestion{}, Counts: map[string]int{}}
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
		m, err := r.suggestion(ctx, v, s, facts)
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

// Suggestion is a suggestion as a person reads it: what is proposed, the fact it is about, the live facts it would
// replace, and the one that starts later and so ends it.
type Suggestion struct {
	ID         string          `json:"id"`
	Kind       string          `json:"kind"`
	Status     string          `json:"status"`
	Agent      loose.Text      `json:"agent"`
	Why        loose.Text      `json:"why"`
	Times      int             `json:"times"`
	FactID     loose.Text      `json:"fact_id"`
	ResultID   loose.Text      `json:"result_id"`
	DecidedBy  loose.Text      `json:"decided_by"`
	Note       loose.Text      `json:"note"`
	CreatedAt  string          `json:"created_at"`
	DecidedAt  loose.Text      `json:"decided_at"`
	Question   string          `json:"question"`
	Answer     string          `json:"answer"`
	EndedOn    string          `json:"ended_on"`
	Source     string          `json:"source"`
	Evidence   *SaidIn         `json:"evidence"`
	Proposed   *Statement      `json:"proposed"`
	Fact       *factview.Cited `json:"fact"`
	Replaces   []factview.Fact `json:"replaces"`
	FollowedBy *factview.Fact  `json:"followed_by"`
}

// SaidIn is the passage an agent gives for its suggestion, and whether the document really says it.
type SaidIn struct {
	Quote    string     `json:"quote"`
	DocID    loose.Text `json:"doc_id"`
	DocTitle loose.Text `json:"doc_title"`
	Start    int        `json:"start"`
	End      int        `json:"end"`
	Checked  bool       `json:"checked"`
}

// Statement is what an agent proposes, in the shape of a fact.
type Statement struct {
	Subject         *StatementEnd `json:"subject"`
	Property        labelled      `json:"property"`
	Object          *StatementEnd `json:"object"`
	Value           any           `json:"value"`
	AssertionStatus string        `json:"assertion_status"`
	ValidFrom       loose.Text    `json:"valid_from"`
	ValidTo         loose.Text    `json:"valid_to"`
}

// StatementEnd is an entity of a proposed statement. A new one is made when a person accepts the suggestion.
type StatementEnd struct {
	factview.Entity
	New bool `json:"new,omitempty"`
}

// labelled is an id with its label.
type labelled struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// suggestion shows one suggestion among the live facts.
func (r *Review) suggestion(ctx context.Context, v *view, s store.Row, facts []store.Row) (*Suggestion, error) {
	pl := store.Map(s, "payload")
	text := func(k string) loose.Text { return loose.Text(store.Str(s, k)) }
	out := &Suggestion{ID: store.Str(s, "id"), Kind: store.Str(s, "kind"), Status: store.Str(s, "status"),
		Agent: text("agent"), Why: text("why"), Times: int(store.Int(s, "times")), FactID: text("fact_id"),
		ResultID: text("result_id"), DecidedBy: text("decided_by"), Note: text("note"),
		CreatedAt: store.Str(s, "created_at"), DecidedAt: text("decided_at"), Question: store.Str(pl, "question"),
		Answer: store.Str(pl, "answer"), EndedOn: store.Str(pl, "ended_on"), Source: store.Str(pl, "source"),
		Replaces: []factview.Fact{}}
	if q := store.Str(pl, "quote"); q != "" {
		out.Evidence = &SaidIn{Quote: q, DocID: loose.Text(store.Str(pl, "doc_id")),
			DocTitle: loose.Text(store.Str(pl, "doc_title")), Start: int(store.Int(pl, "start")),
			End:     int(store.Int(pl, "end")),
			Checked: store.Bool(pl, "checked")}
	}
	if len(store.Map(pl, "subject")) > 0 {
		out.Proposed = v.proposed(pl)
	}
	var err error
	if out.Fact, err = r.citedFact(ctx, v, store.Str(s, "fact_id")); err != nil {
		return nil, err
	}
	if out.Status == "open" && out.Kind == suggestAdd {
		out.Replaces, out.FollowedBy = v.neighbours(facts, pl)
	}
	return out, nil
}

// citedFact is a fact with its evidence, nil when there is none.
func (r *Review) citedFact(ctx context.Context, v *view, id string) (*factview.Cited, error) {
	if id == "" || r.graph == nil {
		return nil, nil
	}
	row, err := r.graph.Fact(ctx, id)
	if err != nil || row == nil {
		return nil, err
	}
	evidence, err := r.graph.Evidence(ctx, []string{id})
	if err != nil {
		return nil, err
	}
	out := v.Fact(row).Cite(evidence[id])
	return &out, nil
}

// proposed is the statement of a payload in the shape of a fact.
func (v *view) proposed(pl map[string]any) *Statement {
	pid := store.Str(pl, "property_id")
	return &Statement{Subject: v.statementEnd(store.Map(pl, "subject")),
		Property: labelled{ID: pid, Label: v.Property(pid).Label}, Object: v.statementEnd(store.Map(pl, "object")),
		Value: pl["value"], AssertionStatus: stanceOf(pl), ValidFrom: loose.Text(store.Str(pl, "valid_from")),
		ValidTo: loose.Text(store.Str(pl, "valid_to"))}
}

// statementEnd is one end of a proposed statement: the entity it names, else the one it would make.
func (v *view) statementEnd(m map[string]any) *StatementEnd {
	if len(m) == 0 {
		return nil
	}
	if e := v.Resolve(store.Str(m, "id")); e != nil {
		return &StatementEnd{Entity: *v.Entity(e)}
	}
	cid := store.Str(m, "class_id")
	return &StatementEnd{Entity: factview.Entity{ID: store.Str(m, "id"), Name: store.Str(m, "name"), ClassID: cid,
		Class: loose.Text(v.classLabel(cid))}, New: store.Bool(m, "new")}
}

// neighbours are the live values around a suggested value of a single-valued property: those it would take the place
// of, and the one that starts later and so ends it (nil when there is none). A value that is over already
// replaces nothing.
func (v *view) neighbours(facts []store.Row, pl map[string]any) ([]factview.Fact, *factview.Fact) {
	out := []factview.Fact{}
	from, to := store.Str(pl, "valid_from"), store.Str(pl, "valid_to")
	over := to != "" && to <= bitemporal.Today()
	var next store.Row
	for _, a := range v.rivals(facts, pl) {
		start := store.Str(a, "valid_from")
		switch later := from != "" && start > from; {
		case later && (next == nil || start < store.Str(next, "valid_from")):
			next = a
		case !later && !over:
			out = append(out, v.Fact(a))
		}
	}
	if next == nil || to != "" && to <= store.Str(next, "valid_from") {
		return out, nil
	}
	last := v.Fact(next)
	return out, &last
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
		return "", "", fault.Invalid("unknown action %s", action)
	}
	if err := knowledge.OnlyPerson(ctx); err != nil {
		return "", "", err
	}
	ctx = r.bound(ctx)
	s, err := r.undecided(ctx, id, action)
	if err != nil {
		return "", "", err
	}
	ctx = r.acting(ctx, reviewer, "decide suggestion")
	status, result := "rejected", ""
	vals := store.Row{"status": status, "decided_by": reviewer, "decided_at": store.Now(),
		"note": loose.NilIfBlank(note)}
	if action == "accept" {
		status, vals["status"] = "accepted", deciding
	}
	if won, err := r.claim(ctx, Suggestions, s, vals); err != nil || !won {
		return "", "", cmp.Or(err, fault.Invalid("someone else decided this suggestion just now"))
	}
	if action == "accept" {
		if result, err = r.carryOut(ctx, s, reviewer); err != nil {
			return "", "", r.release(ctx, Suggestions, s, vals, err)
		}
		if err := r.finish(ctx, Suggestions, s, vals,
			store.Row{"status": status, "result_id": loose.NilIfBlank(result)}); err != nil {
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
		return nil, fault.Missing(id)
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
			return in, fault.Invalid("an entity this suggestion names is gone")
		}
		*id = store.Str(e, "id")
	}
	if err := r.renamed(ctx, &in); err != nil {
		return in, err
	}
	doc := store.Str(pl, "doc_id")
	if doc == "" {
		return in, nil
	}
	sp, _, err := r.find(ctx, doc, store.Str(pl, "quote"))
	if err != nil && !errors.Is(err, ErrNoText) && !errors.Is(err, fault.ErrNotFound) {
		return in, err
	}
	if sp != nil {
		in.Fact.Evidence = []knowledge.Span{*sp}
	}
	return in, nil
}

// renamed brings a suggested fact in line with the ontology of now, which may have changed since: a property or class
// that was merged is the one it was merged into, and one that was retired cannot be used.
func (r *Review) renamed(ctx context.Context, in *knowledge.SuggestedFact) error {
	if err := r.needSchema(); err != nil {
		return err
	}
	o, err := r.schema.Ontology(ctx)
	if err != nil {
		return err
	}
	ids := []*string{&in.Fact.PropertyID}
	for _, e := range []*knowledge.NewEntity{in.Subject, in.Object} {
		if e != nil {
			ids = append(ids, &e.ClassID)
		}
	}
	for _, id := range ids {
		if *id = o.Resolve(*id); *id != "" && !inUse(o, *id) {
			_, label, _ := elementOf(o, *id)
			return fault.Invalid("“%s” is no longer part of the ontology, so this suggestion cannot be accepted", label)
		}
	}
	return nil
}

// newEntity is the entity a payload asks to make, nil when it names one that exists.
func newEntity(m map[string]any) *knowledge.NewEntity {
	if !store.Bool(m, "new") {
		return nil
	}
	return &knowledge.NewEntity{Name: store.Str(m, "name"), ClassID: store.Str(m, "class_id")}
}
