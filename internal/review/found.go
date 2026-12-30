// Facts an agent read in a document itself and adds, many at once. They count at once, like what argus reads, and
// nobody has reviewed them yet. Each needs its quote, which is looked up in the document. One that does not hold up is
// refused alone, with what to change.

package review

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// maxFound is how many facts one call may add.
const maxFound = 100

// FoundFact is a fact an agent read in a document. Confidence is between 0 and 1, and 0 leaves it to the graph.
type FoundFact struct {
	Subject      string  `json:"subject"`
	SubjectClass string  `json:"subject_class"`
	Property     string  `json:"property"`
	Object       any     `json:"object"`
	ObjectClass  string  `json:"object_class"`
	ValidFrom    string  `json:"valid_from"`
	ValidTo      string  `json:"valid_to"`
	Negated      bool    `json:"negated"`
	Quote        string  `json:"quote"`
	DocID        string  `json:"doc_id"`
	Confidence   float64 `json:"confidence"`
}

// Added is what became of one fact. Status is added, already_known, waiting or refused. SubjectID and ObjectID are the
// entities the fact is about, and Similar names those that a new one may be the same as.
type Added struct {
	Status    string     `json:"status"`
	FactID    loose.Text `json:"fact_id"`
	SubjectID loose.Text `json:"subject_id"`
	ObjectID  loose.Text `json:"object_id"`
	Note      string     `json:"note"`
	Similar   string     `json:"similar"`
}

// AddedFacts is what became of the facts of a call, in their order, with how many there are of each status.
type AddedFacts struct {
	Facts  []*Added       `json:"facts"`
	Counts map[string]int `json:"counts"`
}

// AddFacts adds facts that somebody read in documents of the knowledge base.
func (r *Review) AddFacts(ctx context.Context, facts []FoundFact, by string) (*AddedFacts, error) {
	if len(facts) == 0 || len(facts) > maxFound {
		return nil, fault.Invalid("give between 1 and %d facts", maxFound)
	}
	ctx, v, err := r.suggesting(ctx)
	if err != nil {
		return nil, err
	}
	ctx = r.st.Acting(ctx, "agent", by, "add facts", false)
	f := &finder{r: r, v: v, by: by, docs: map[string]Source{}, naming: map[string]*knowledge.Naming{},
		forbidden: map[string]bool{}}
	rules, err := r.ActiveRules(ctx, "forbid_entity")
	if err != nil {
		return nil, err
	}
	for _, x := range rules {
		f.forbidden[textutil.EntityKey(store.Str(x.Payload, "name"))] = true
	}
	out := &AddedFacts{Facts: make([]*Added, len(facts)), Counts: map[string]int{}}
	for i, x := range facts {
		a, err := f.add(ctx, x)
		if err != nil && fault.KindOf(err) == nil {
			return nil, err
		}
		if err != nil {
			a = &Added{Status: "refused", Note: err.Error()}
		}
		out.Facts[i] = a
		out.Counts[a.Status]++
	}
	return out, nil
}

// finder adds the facts of one call.
type finder struct {
	r         *Review
	v         *view
	by        string
	docs      map[string]Source
	naming    map[string]*knowledge.Naming
	forbidden map[string]bool
}

// add checks one fact and writes it.
func (f *finder) add(ctx context.Context, x FoundFact) (*Added, error) {
	sp, err := f.span(ctx, strings.TrimSpace(x.DocID), strings.TrimSpace(x.Quote))
	if err != nil {
		return nil, err
	}
	if x.Confidence < 0 || x.Confidence > 1 {
		return nil, fault.Invalid("confidence is between 0 and 1")
	}
	pl, err := f.statement(x)
	if err != nil {
		return nil, err
	}
	in := knowledge.SuggestedFact{Subject: newEntity(store.Map(pl, "subject")),
		Object: newEntity(store.Map(pl, "object")), Fact: knowledge.FactIn{
			SubjectID: store.Str(store.Map(pl, "subject"), "id"), ObjectID: store.Str(store.Map(pl, "object"), "id"),
			PropertyID: store.Str(pl, "property_id"), Value: pl["value"], AssertionStatus: stanceOf(pl),
			ValidFrom: store.Str(pl, "valid_from"), ValidTo: store.Str(pl, "valid_to"), Confidence: x.Confidence,
			Evidence: []knowledge.Span{*sp}}}
	if in.Fact.Confidence == 0 {
		in.Fact.Confidence = knowledge.AgentConfidence
	}
	if gated, least := Mode(ctx); gated && in.Fact.Confidence < least {
		in.Fact.Status = "pending"
	}
	unnamed := f.unnamed(sp.DocID, x.Subject, store.Map(pl, "subject"))
	if unnamed != "" {
		in.Fact.Doubts = []string{knowledge.NeverNamed(unnamed)}
	}
	got, err := f.r.graph.AddFound(ctx, in, f.by)
	if err != nil {
		return nil, err
	}
	out := &Added{FactID: loose.Text(got.FactID), SubjectID: loose.Text(got.SubjectID),
		ObjectID: loose.Text(got.ObjectID)}
	out.Status, out.Note = outcome(got.Stats)
	if unnamed != "" && out.Status == "waiting" {
		out.Note = "it does not count yet: that document never names " + unnamed + ", so a person decides whether it " +
			"is meant. The fact counts at once when you add it from a document that does"
	}
	out.Similar = f.remember(in, got)
	return out, nil
}

// span finds a quote in its document. Every document is read once.
func (f *finder) span(ctx context.Context, docID, quote string) (*knowledge.Span, error) {
	if docID == "" || quote == "" {
		return nil, fault.Invalid("give the quote and the doc_id of the document that holds it. " +
			"add_document adds a source " +
			"that is not there yet")
	}
	d, ok := f.docs[docID]
	if !ok {
		if f.r.sources == nil {
			return nil, fault.Invalid("the text of this document cannot be read now")
		}
		var err error
		d, err = f.r.sources.Source(ctx, docID)
		switch {
		case errors.Is(err, ErrNoText):
			return nil, fault.Invalid("the text of this document cannot be read now")
		case errors.Is(err, fault.ErrNotFound):
			return nil, fault.Invalid("no document has the id %q", docID)
		case err != nil:
			return nil, err
		}
		f.docs[docID] = d
	}
	at := strings.Index(d.Body, quote)
	if at < 0 {
		return nil, fault.Invalid("the quote is not in that document. Copy it word for word from what get_document " +
			"gives")
	}
	start := utf8.RuneCountInString(d.Body[:at])
	return &knowledge.Span{DocID: docID, Revision: d.Revision, Start: start, Quote: quote,
		End: start + utf8.RuneCountInString(quote)}, nil
}

// unnamed is the name of the subject when the document says nothing that could mean it, and empty otherwise. given is
// what the agent called it.
func (f *finder) unnamed(docID, given string, subject map[string]any) string {
	n := f.naming[docID]
	if n == nil {
		n = knowledge.NamingOf(f.docs[docID].Body, f.docs[docID].About)
		f.naming[docID] = n
	}
	e := f.v.Entities[store.Str(subject, "id")]
	name := cmp.Or(store.Str(e, "name"), store.Str(subject, "name"), given)
	if n.Has(append([]string{name, given}, store.Strings(e, "aliases")...)...) {
		return ""
	}
	return name
}

// statement checks what a fact says against the ontology and the graph.
func (f *finder) statement(x FoundFact) (map[string]any, error) {
	s, err := f.v.entityFor("subject", x.Subject, x.SubjectClass, nil)
	if err != nil {
		return nil, err
	}
	p, err := f.v.propertyFor(x.Property, s)
	if err != nil {
		return nil, err
	}
	pl := map[string]any{"subject": s, "property_id": p.ID, "negated": x.Negated}
	if err := f.v.setObject(pl, p, x.Object, x.ObjectClass); err != nil {
		return nil, err
	}
	for _, e := range []map[string]any{s, store.Map(pl, "object")} {
		if n := store.Str(e, "name"); store.Bool(e, "new") && f.forbidden[textutil.EntityKey(n)] {
			return nil, fault.Invalid("a person said that %q is not something to keep", n)
		}
	}
	return pl, setPeriod(pl, x.ValidFrom, x.ValidTo)
}

// outcome says what the graph did with a fact.
func outcome(s knowledge.WriteStats) (string, string) {
	switch {
	case s["rule_blocked"] > 0:
		return "refused", "this fact was rejected before. If that was wrong, suggest it with suggest_fact"
	case s["support_added"] > 0:
		return "already_known", "the graph has this fact, and your quote now backs it too"
	case s["queued"] > 0:
		return "waiting", "it does not count yet: it is at odds with what the graph holds, or not sure enough for " +
			"the rules here. A person decides"
	}
	return "added", ""
}

// remember makes the entities a fact added known to the facts after it, and lists those with a similar name.
func (f *finder) remember(in knowledge.SuggestedFact, got knowledge.Found) string {
	var like []string
	for _, e := range []struct {
		made *knowledge.NewEntity
		id   string
	}{{in.Subject, got.SubjectID}, {in.Object, got.ObjectID}} {
		if e.made == nil || f.v.Entities[e.id] != nil {
			continue
		}
		if near := f.v.near(e.made.Name); len(near) > 0 {
			like = append(like, e.made.Name+" is new, and these are named alike: "+f.v.offer(near)+
				". Merge them with merge_entities if they are one")
		}
		f.v.Entities[e.id] = store.Row{"id": e.id, "name": e.made.Name, "class_id": e.made.ClassID, "status": "active"}
		f.v.order = append(f.v.order, e.id)
	}
	return strings.Join(like, ". ")
}
