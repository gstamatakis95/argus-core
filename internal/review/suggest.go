// What agents tell us over the agent tools: a fact that is missing, or a fact or answer that is wrong. This file checks
// what an agent says against the ontology and the graph and keeps it as an open suggestion. It never changes a fact.
// suggestions.go lists the suggestions and carries out a person's decision.

package review

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// The kinds of a suggestion: add a fact, correct the object of one, end one, remove one, or look at an answer.
const (
	suggestAdd     = "add"
	suggestCorrect = "correct"
	suggestEnd     = "end"
	suggestRemove  = "remove"
	suggestAnswer  = "answer"
)

// How much one agent may leave behind.
const (
	maxOpenSuggestions = 500
	maxNote            = 2000
	maxName            = 300
	maxOffers          = 12
)

// Claim is what every suggestion carries: who makes it, why, and where it can be read.
type Claim struct {
	Agent  string `json:"agent"`
	Why    string `json:"why"`
	Quote  string `json:"quote"`
	DocID  string `json:"doc_id"`
	Source string `json:"source"`
}

// FactClaim is a fact an agent suggests. Subject and Object are names or ids, Property a label or an id.
type FactClaim struct {
	Claim
	Subject      string `json:"subject"`
	SubjectClass string `json:"subject_class"`
	Property     string `json:"property"`
	Object       any    `json:"object"`
	ObjectClass  string `json:"object_class"`
	ValidFrom    string `json:"valid_from"`
	ValidTo      string `json:"valid_to"`
	Negated      bool   `json:"negated"`
}

// WrongClaim is a fact or an answer an agent reports as wrong.
type WrongClaim struct {
	Claim
	FactID    string `json:"fact_id"`
	CorrectTo any    `json:"correct_to"`
	EndedOn   string `json:"ended_on"`
	Question  string `json:"question"`
	Answer    string `json:"answer"`
}

// Received is what became of a claim. Status is waiting, already_known or rejected.
type Received struct {
	Status string
	ID     string
	FactID string
	Note   string
}

// check trims a claim and refuses one without a reason or with a text that is too long.
func (c *Claim) check() error {
	for _, s := range []*string{&c.Agent, &c.Why, &c.Quote, &c.DocID, &c.Source} {
		*s = strings.TrimSpace(*s)
		if utf8.RuneCountInString(*s) > maxNote {
			return fault.Invalid("keep every text under %d characters", maxNote)
		}
	}
	if c.Agent == "" {
		c.Agent = "an agent"
	}
	if utf8.RuneCountInString(c.Agent) > maxName {
		return fault.Invalid("keep the agent's name under %d characters", maxName)
	}
	if c.Why == "" {
		return fault.Invalid("say why: a person reads it to decide")
	}
	if c.DocID != "" && c.Quote == "" {
		return fault.Invalid("give the quote from the document, word for word")
	}
	return nil
}

// textOf is a name or value as text. ok is false for anything that is not one value.
func textOf(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x), true
	case float64, bool:
		return loose.Show(x), true
	}
	return "", v == nil
}

// SuggestFact keeps a fact an agent suggests, for a person to accept or reject.
func (r *Review) SuggestFact(ctx context.Context, c FactClaim) (*Received, error) {
	if err := c.check(); err != nil {
		return nil, err
	}
	ctx, v, err := r.suggesting(ctx)
	if err != nil {
		return nil, err
	}
	s, err := v.entityFor("subject", c.Subject, c.SubjectClass, nil)
	if err != nil {
		return nil, err
	}
	p, err := v.propertyFor(c.Property, s)
	if err != nil {
		return nil, err
	}
	pl := map[string]any{"subject": s, "property_id": p.ID, "negated": c.Negated}
	if err := v.setObject(pl, p, c.Object, c.ObjectClass); err != nil {
		return nil, err
	}
	if err := setPeriod(pl, c.ValidFrom, c.ValidTo); err != nil {
		return nil, err
	}
	known, err := r.alreadyKnown(ctx, v, pl)
	if err != nil {
		return nil, err
	}
	if known != "" {
		return &Received{Status: "already_known", FactID: known, Note: "the graph has this fact. If its dates are " +
			"wrong, use report_wrong_answer with its id"}, nil
	}
	return r.keep(ctx, suggestAdd, c.Claim, "", pl)
}

// ReportWrong keeps an agent's report that a fact or an answer is wrong, for a person to accept or reject.
func (r *Review) ReportWrong(ctx context.Context, c WrongClaim) (*Received, error) {
	if err := c.check(); err != nil {
		return nil, err
	}
	c.Question, c.Answer = strings.TrimSpace(c.Question), strings.TrimSpace(c.Answer)
	if utf8.RuneCountInString(c.Question) > maxNote || utf8.RuneCountInString(c.Answer) > 2*maxNote {
		return nil, fault.Invalid("shorten the question or the answer")
	}
	ctx, v, err := r.suggesting(ctx)
	if err != nil {
		return nil, err
	}
	pl := map[string]any{"question": c.Question, "answer": c.Answer}
	if c.FactID == "" {
		if c.Question == "" {
			return nil, fault.Invalid("name the wrong fact with fact_id, or give the question that was answered " +
				"wrongly")
		}
		if c.CorrectTo != nil || c.EndedOn != "" {
			return nil, fault.Invalid("correct_to and ended_on need the fact_id of the wrong fact")
		}
		return r.keep(ctx, suggestAnswer, c.Claim, "", pl)
	}
	a, err := r.graph.Fact(ctx, c.FactID)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, fault.Invalid("no fact has the id %q", c.FactID)
	}
	if !live(a) {
		return nil, fault.Invalid("this fact is %s already and is no longer given as an answer", store.Str(a, "status"))
	}
	kind, err := v.wrongKind(pl, a, c)
	if err != nil {
		return nil, err
	}
	return r.keep(ctx, kind, c.Claim, c.FactID, pl)
}

// wrongKind works out what a report about a fact asks for and fills the payload.
func (v *view) wrongKind(pl map[string]any, a store.Row, c WrongClaim) (string, error) {
	switch {
	case c.CorrectTo != nil && c.EndedOn != "":
		return "", fault.Invalid("give correct_to when the fact was never true, or ended_on when it stopped being true")
	case c.EndedOn != "":
		day, err := bitemporal.NormTime(c.EndedOn)
		if err != nil || day == "" {
			return "", fault.Invalid("ended_on must be a day such as 2026-03-31")
		}
		if vf := store.Str(a, "valid_from"); vf != "" && day <= vf {
			return "", fault.Invalid("this fact starts on %s, so it cannot end on %s", vf, day)
		}
		pl["ended_on"] = day
		return suggestEnd, nil
	case c.CorrectTo == nil:
		return suggestRemove, nil
	}
	p, ok := v.o.Properties[store.Str(a, "property_id")]
	if !ok {
		return "", fault.Invalid("the property of this fact is gone, so it cannot be corrected")
	}
	pl["subject"], pl["property_id"] = v.known(v.Resolve(store.Str(a, "subject_id"))), p.ID
	pl["negated"] = store.Str(a, "assertion_status") == "negated"
	if err := v.setObject(pl, p, c.CorrectTo, ""); err != nil {
		return "", err
	}
	if v.sameObject(a, pl) {
		return "", fault.Invalid("the fact says that already")
	}
	return suggestCorrect, nil
}

// suggesting checks that suggestions can be taken now and looks at the graph.
func (r *Review) suggesting(ctx context.Context) (context.Context, *view, error) {
	ctx = r.bound(ctx)
	if err := r.needGraph(); err != nil {
		return ctx, nil, err
	}
	if store.ViewOf(ctx) != nil {
		return ctx, nil, store.ErrReadOnlyView
	}
	v, err := r.look(ctx)
	return ctx, v, err
}

// known is an entity of the graph as a payload names it.
func (v *view) known(e store.Row) map[string]any {
	return map[string]any{"id": store.Str(e, "id"), "name": store.Str(e, "name"), "class_id": store.Str(e, "class_id")}
}

// entityFor finds the entity an agent means by an id or a name, or describes a new one when the agent names its
// class. fits narrows namesakes to those a property can take.
func (v *view) entityFor(role, name, class string, fits func(class string) bool) (map[string]any, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fault.Invalid("the %s is empty", role)
	}
	if utf8.RuneCountInString(name) > maxName {
		return nil, fault.Invalid("keep the %s under %d characters", role, maxName)
	}
	if e := v.Resolve(name); e != nil && store.Str(e, "status") == "active" {
		return v.known(e), nil
	}
	var cls *registry.ClassDef
	if class != "" {
		if cls = v.classFor(class); cls == nil {
			return nil, fault.Invalid("the ontology has no class %q. %s", class, v.classesLike(class))
		}
	}
	found := v.namesakes(name, func(c string) bool {
		return cls == nil || v.o.IsA(c, cls.ID)
	})
	if fits != nil && len(found) > 1 {
		found = narrowed(found, fits)
	}
	switch {
	case len(found) == 1:
		return v.known(found[0]), nil
	case len(found) > 1:
		return nil, fault.Invalid("several things are called %q, use one of these ids: %s", name, v.offer(found))
	case cls != nil:
		return map[string]any{"name": name, "class_id": cls.ID, "new": true}, nil
	}
	near := ""
	if some := v.near(name); len(some) > 0 {
		near = ". Did you mean " + v.offer(some) + "?"
	}
	return nil, fault.Invalid("nothing is called %q%s To suggest it as something new, name its class in %s_class", name,
		cmp.Or(near, "."), role)
}

// narrowed are the entities of a class that fits, or all of them when none is.
func narrowed(found []store.Row, fits func(class string) bool) []store.Row {
	some := slices.DeleteFunc(slices.Clone(found), func(e store.Row) bool { return !fits(store.Str(e, "class_id")) })
	if len(some) == 0 {
		return found
	}
	return some
}

// classFor finds an active class by id, label or alias.
func (v *view) classFor(name string) *registry.ClassDef {
	if c, ok := v.o.Classes[name]; ok && c.Status == "accepted" {
		return c
	}
	return v.o.FindClass(name)
}

// namesakes are the active entities with a name or alias, of the classes that fit.
func (v *view) namesakes(name string, fits func(class string) bool) []store.Row {
	n := textutil.EntityKey(name)
	return v.active(func(e store.Row) bool {
		if !fits(store.Str(e, "class_id")) {
			return false
		}
		return slices.ContainsFunc(append([]string{store.Str(e, "name")}, store.Strings(e, "aliases")...),
			func(x string) bool { return textutil.EntityKey(x) == n })
	})
}

// classesLike offers active classes to an agent that named one that is not there.
func (v *view) classesLike(name string) string {
	var out []textutil.Option
	for _, id := range basic.SortedKeys(v.o.Classes) {
		if c := v.o.Classes[id]; c.Status == "accepted" {
			out = append(out, textutil.Option{Name: c.Label, ID: id, Aliases: c.Aliases})
		}
	}
	return cmp.Or(textutil.Offer(name, out), "get_ontology lists the classes.")
}

// misspelt is how alike two names are spelled when one is probably the other with a mistake in it.
const misspelt = 0.8

// near are active entities whose name holds the words an agent used, is held by them, or is spelled almost like them.
func (v *view) near(name string) []store.Row {
	n := textutil.NormName(name)
	if n == "" {
		return nil
	}
	return v.active(func(e store.Row) bool {
		x := textutil.NormName(store.Str(e, "name"))
		return x != "" && (strings.Contains(x, n) || strings.Contains(n, x) || textutil.Similarity(x, n) >= misspelt)
	})
}

// active lists the active entities a test keeps, oldest first.
func (v *view) active(keep func(store.Row) bool) []store.Row {
	var out []store.Row
	for _, id := range v.order {
		if e := v.Entities[id]; store.Str(e, "status") == "active" && keep(e) {
			out = append(out, e)
		}
	}
	return out
}

// offer lists entities for an agent to choose from.
func (v *view) offer(es []store.Row) string {
	var out []string
	for _, e := range es[:min(len(es), maxOffers)] {
		label := store.Str(e, "class_id")
		if c, ok := v.o.Classes[label]; ok {
			label = c.Label
		}
		out = append(out, fmt.Sprintf("%s (%s, %s)", store.Str(e, "id"), store.Str(e, "name"), label))
	}
	return strings.Join(out, ", ")
}

// propertyFor finds the property an agent means for a subject by id, label or alias.
func (v *view) propertyFor(name string, subject map[string]any) (*registry.PropertyDef, error) {
	cls := store.Str(subject, "class_id")
	n := textutil.NormLabel(name)
	var named, fit []*registry.PropertyDef
	var offers []string
	for _, p := range v.o.ActiveProperties("") {
		fits := v.o.IsA(cls, p.Domain)
		if fits {
			offers = append(offers, p.Label)
		}
		if p.ID != name && !slices.ContainsFunc(append([]string{p.Label}, p.Aliases...),
			func(x string) bool { return textutil.NormLabel(x) == n }) {
			continue
		}
		named = append(named, p)
		if fits {
			fit = append(fit, p)
		}
	}
	if len(fit) > 0 {
		return fit[0], nil
	}
	label := cls
	if c, ok := v.o.Classes[cls]; ok {
		label = c.Label
	}
	have := "it has none"
	if len(offers) > 0 {
		have = "it has " + strings.Join(offers, ", ")
	}
	if len(named) > 0 {
		return nil, fault.Invalid("the property %q does not belong to the class %s: %s", name, label, have)
	}
	return nil, fault.Invalid("the ontology has no property %q for the class %s: %s", name, label, have)
}

// setObject checks what a fact points to or the value it states, and puts it in the payload.
func (v *view) setObject(pl map[string]any, p *registry.PropertyDef, object any, class string) error {
	text, ok := textOf(object)
	if !ok {
		return fault.Invalid("the object must be one name or one value")
	}
	if text == "" {
		return fault.Invalid("the object is empty")
	}
	if p.Kind == "object" {
		e, err := v.entityFor("object", text, class, func(c string) bool { return v.o.IsA(c, p.Range) })
		if err != nil {
			return err
		}
		if !v.o.IsA(store.Str(e, "class_id"), p.Range) {
			return fault.Invalid("%s points to the class %s, and %s is not one", p.Label, v.classLabel(p.Range), text)
		}
		pl["object"] = e
		return nil
	}
	if utf8.RuneCountInString(text) > maxNote {
		return fault.Invalid("keep the value under %d characters", maxNote)
	}
	rng := p.Range
	if rng == "string" {
		rng = ""
	}
	dtype, norm := knowledge.Normalize(object, rng)
	if p.Range != "string" && !knowledge.Compatible(p.Range, dtype) {
		return fault.Invalid("%s takes a value of type %s, and %q is a %s", p.Label, p.Range, text, dtype)
	}
	if p.Range == "enum" && len(p.EnumValues) > 0 && !slices.Contains(p.EnumValues, norm) {
		return fault.Invalid("%s must be one of %s", p.Label, strings.Join(p.EnumValues, ", "))
	}
	pl["value"], pl["value_norm"] = object, norm
	return nil
}

// classLabel is a class's label, or its id when the ontology does not know it.
func (v *view) classLabel(id string) string {
	if c, ok := v.o.Classes[id]; ok {
		return c.Label
	}
	return id
}

// setPeriod puts the time a fact held in the payload.
func setPeriod(pl map[string]any, from, to string) error {
	vf, err := bitemporal.NormTime(from)
	if err != nil {
		return fault.Invalid("valid_from must be a day such as 2026-03-31")
	}
	vt, err := bitemporal.NormTime(to)
	if err != nil {
		return fault.Invalid("valid_to must be a day such as 2026-03-31")
	}
	if vf != "" && vt != "" && vf >= vt {
		return fault.Invalid("valid_from must be before valid_to")
	}
	pl["valid_from"], pl["valid_to"] = vf, vt
	return nil
}

// objectKey is what a payload points to or states, for comparing it with a fact.
func objectKey(pl map[string]any) string {
	if ob := store.Map(pl, "object"); len(ob) > 0 {
		if id := store.Str(ob, "id"); id != "" {
			return id
		}
		return "new:" + store.Str(ob, "class_id") + ":" + textutil.EntityKey(store.Str(ob, "name"))
	}
	return store.Str(pl, "value_norm")
}

// sameObject tells whether a fact points to or states what a payload does.
func (v *view) sameObject(a store.Row, pl map[string]any) bool {
	if oid := store.Str(a, "object_id"); oid != "" {
		if e := v.Resolve(oid); e != nil {
			oid = store.Str(e, "id")
		}
		return oid == objectKey(pl)
	}
	return store.Str(a, "value_norm") == objectKey(pl)
}

// stanceOf is how a payload states its fact: as true or as not so.
func stanceOf(pl map[string]any) string {
	if store.Bool(pl, "negated") {
		return "negated"
	}
	return "asserted"
}

// alreadyKnown is the id of the live fact that says what a payload says, empty when there is none. A plan or a wish in
// the sources is not a fact yet, so it does not count.
func (r *Review) alreadyKnown(ctx context.Context, v *view, pl map[string]any) (string, error) {
	_, facts, err := r.liveFacts(ctx)
	if err != nil {
		return "", err
	}
	stance := stanceOf(pl)
	for _, a := range v.sameSlot(facts, pl) {
		if v.sameObject(a, pl) && store.Str(a, "assertion_status") == stance {
			return store.Str(a, "id"), nil
		}
	}
	return "", nil
}

// sameSlot lists the facts with the subject and property of a payload.
func (v *view) sameSlot(facts []store.Row, pl map[string]any) []store.Row {
	sid := store.Str(store.Map(pl, "subject"), "id")
	if sid == "" {
		return nil
	}
	var out []store.Row
	for _, a := range facts {
		if store.Str(a, "property_id") != store.Str(pl, "property_id") {
			continue
		}
		if e := v.Resolve(store.Str(a, "subject_id")); e != nil && store.Str(e, "id") == sid {
			out = append(out, a)
		}
	}
	return out
}

// claimSignature is the same for claims that ask for the same thing, whoever makes them.
func claimSignature(kind, factID string, pl map[string]any) string {
	s := store.Map(pl, "subject")
	subject := store.Str(s, "id")
	if subject == "" && len(s) > 0 {
		subject = "new:" + store.Str(s, "class_id") + ":" + textutil.EntityKey(store.Str(s, "name"))
	}
	parts := []string{kind, factID, subject, store.Str(pl, "property_id"), objectKey(pl),
		fmt.Sprint(store.Bool(pl, "negated")), store.Str(pl, "valid_from"), store.Str(pl, "valid_to"),
		store.Str(pl, "ended_on")}
	if kind == suggestAnswer {
		parts = append(parts, textutil.NormText(store.Str(pl, "question")))
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x1f")))
	return hex.EncodeToString(sum[:16])
}

// keep stores a claim as an open suggestion. The same claim again counts on the one that waits, and one a person
// rejected stays rejected.
func (r *Review) keep(ctx context.Context, kind string, c Claim, factID string, pl map[string]any) (*Received, error) {
	if err := r.checkQuote(ctx, c, pl); err != nil {
		return nil, err
	}
	pl["source"] = c.Source
	sig := claimSignature(kind, factID, pl)
	ctx = r.acting(ctx, "mcp:"+c.Agent, "suggest")
	var out *Received
	err := r.st.Exclusive(ctx, "suggestion:"+sig, func(ctx context.Context) error {
		var err error
		out, err = r.keepOne(ctx, kind, c, factID, sig, pl)
		return err
	})
	return out, err
}

// keepOne is the part of keep that is done one at a time for the same claim, so it is stored once and every repeat
// counts.
func (r *Review) keepOne(ctx context.Context, kind string, c Claim, factID, sig string, pl map[string]any) (
	*Received, error) {
	same, err := r.rows(ctx, Suggestions, expr.And(expr.Eq("signature", sig),
		expr.In("status", "open", deciding, "rejected")))
	if err != nil {
		return nil, err
	}
	if len(same) > 0 {
		return r.again(ctx, same[len(same)-1])
	}
	open, err := r.OpenSuggestions(ctx)
	if err != nil {
		return nil, err
	}
	if open >= maxOpenSuggestions {
		return nil, fault.Invalid("%d suggestions wait for a person already. Try again when some are decided", open)
	}
	id, err := r.st.Insert(ctx, Suggestions, store.Row{"kind": kind, "status": "open", "agent": c.Agent, "why": c.Why,
		"payload": pl, "fact_id": loose.NilIfBlank(factID), "signature": sig, "times": 1})
	if err != nil {
		return nil, err
	}
	did := "suggested a fact"
	if kind != suggestAdd {
		did = "reported something wrong"
	}
	return &Received{Status: "waiting", ID: id, Note: "a person accepts or rejects it. Nothing has changed yet"},
		r.event(ctx, "suggestion", c.Agent, did, suggestionsLink, id)
}

// again answers a claim that was made before.
func (r *Review) again(ctx context.Context, s store.Row) (*Received, error) {
	id := store.Str(s, "id")
	if store.Str(s, "status") == "rejected" {
		return &Received{Status: "rejected", ID: id, Note: cmp.Or(store.Str(s, "note"),
			"a person rejected this suggestion before")}, nil
	}
	_, err := r.update(ctx, Suggestions, expr.Eq("id", id), store.Row{"times": store.Int(s, "times") + 1})
	return &Received{Status: "waiting", ID: id, Note: "this was suggested before and waits for a person"}, err
}

// checkQuote puts the quote and its place in the source in the payload. A quote that is not in the named document is
// refused. One whose document cannot be read is kept and marked as not checked.
func (r *Review) checkQuote(ctx context.Context, c Claim, pl map[string]any) error {
	pl["quote"], pl["doc_id"], pl["checked"] = c.Quote, c.DocID, false
	if c.DocID == "" {
		return nil
	}
	sp, title, err := r.find(ctx, c.DocID, c.Quote)
	switch {
	case errors.Is(err, ErrNoText):
		return nil
	case errors.Is(err, fault.ErrNotFound):
		return fault.Invalid("no document has the id %q", c.DocID)
	case err != nil:
		return err
	case sp == nil:
		return fault.Invalid("the quote is not in that document. Copy it word for word, or leave out doc_id")
	}
	pl["checked"], pl["doc_title"], pl["start"], pl["end"] = true, title, sp.Start, sp.End
	return nil
}

// find is the one place that reads a source's text: it looks a quote up and returns its span, nil when the document
// does not hold it, and the document's title.
func (r *Review) find(ctx context.Context, docID, quote string) (*knowledge.Span, string, error) {
	if r.sources == nil {
		return nil, "", ErrNoText
	}
	d, err := r.sources.Source(ctx, docID)
	if err != nil {
		return nil, "", err
	}
	at := strings.Index(d.Body, quote)
	if at < 0 {
		return nil, d.Title, nil
	}
	start := utf8.RuneCountInString(d.Body[:at])
	return &knowledge.Span{DocID: docID, Revision: d.Revision, Start: start, Quote: quote,
		End: start + utf8.RuneCountInString(quote)}, d.Title, nil
}
