// What agents tell us over the agent tools: a fact that is missing, or a fact or answer that is wrong. This file checks
// what an agent says against the ontology and the graph and keeps it as an open suggestion. It never changes a fact.
// suggestions.go lists the suggestions and carries out a person's decision.

package review

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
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
	Subject         string `json:"subject"`
	SubjectClass    string `json:"subject_class"`
	Property        string `json:"property"`
	Object          any    `json:"object"`
	ObjectClass     string `json:"object_class"`
	ValidFrom       string `json:"valid_from"`
	ValidTo         string `json:"valid_to"`
	AssertionStatus string `json:"assertion_status"`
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
		return basic.Show(x), true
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
	pl := map[string]any{"subject": s, "property_id": p.ID}
	if err := setStance(pl, c.AssertionStatus); err != nil {
		return nil, err
	}
	if err := v.setObject(pl, p, c.Object, c.ObjectClass); err != nil {
		return nil, err
	}
	if err := v.stays(pl); err != nil {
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
	pl["assertion_status"] = store.Str(a, "assertion_status")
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
	if e := v.Resolve(name); e != nil && knowledge.IsPresent(e) {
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

// stays refuses an agent's fact that would file something new under a class or property that is being phased out. What
// is there already may still be linked to.
func (v *view) stays(pl map[string]any) error {
	ids := []string{store.Str(pl, "property_id")}
	for _, end := range []string{"subject", "object"} {
		if e := store.Map(pl, end); store.Bool(e, "new") {
			ids = append(ids, store.Str(e, "class_id"))
		}
	}
	for _, id := range ids {
		if why := v.o.Instead(id); why != "" {
			return fault.Invalid("%s", why)
		}
	}
	return nil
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
	if !registry.Allows(p.Range, p.EnumValues, norm) {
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

// setStance keeps in a payload how its fact is put, asserted when nobody says.
func setStance(pl map[string]any, status string) error {
	pl["assertion_status"] = cmp.Or(status, "asserted")
	return knowledge.CheckStance(store.Str(pl, "assertion_status"))
}

// stanceOf is how a payload puts its fact. One that was kept before v0.4.0 only tells whether it is denied.
func stanceOf(pl map[string]any) string {
	if store.Bool(pl, "negated") {
		return "negated"
	}
	return cmp.Or(store.Str(pl, "assertion_status"), "asserted")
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

// signedStance is how a payload puts its fact, in the words that the signatures of kept claims were made with.
func signedStance(pl map[string]any) string {
	switch s := stanceOf(pl); s {
	case "asserted":
		return "false"
	case "negated":
		return "true"
	default:
		return s
	}
}

// claimSignature is the same for claims that ask for the same thing, whoever makes them.
func claimSignature(kind, factID string, pl map[string]any) string {
	s := store.Map(pl, "subject")
	subject := store.Str(s, "id")
	if subject == "" && len(s) > 0 {
		subject = "new:" + store.Str(s, "class_id") + ":" + textutil.EntityKey(store.Str(s, "name"))
	}
	parts := []string{kind, factID, subject, store.Str(pl, "property_id"), objectKey(pl),
		signedStance(pl), store.Str(pl, "valid_from"), store.Str(pl, "valid_to"),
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
		"payload": pl, "fact_id": basic.NilIfBlank(factID), "signature": sig, "times": 1})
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

// The suggestions of agents as a person sees them, and what a person's decision does. Accepting is the only way a
// suggestion reaches the graph: it adds, corrects, ends or removes a fact under the person's name. Rejecting changes no
// fact, and the same suggestion does not come back.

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
	ID         string               `json:"id"`
	Kind       string               `json:"kind"`
	Status     string               `json:"status"`
	Agent      basic.Text           `json:"agent"`
	Why        basic.Text           `json:"why"`
	Times      int                  `json:"times"`
	FactID     basic.Text           `json:"fact_id"`
	ResultID   basic.Text           `json:"result_id"`
	DecidedBy  basic.Text           `json:"decided_by"`
	Note       basic.Text           `json:"note"`
	CreatedAt  string               `json:"created_at"`
	DecidedAt  basic.Text           `json:"decided_at"`
	Question   string               `json:"question"`
	Answer     string               `json:"answer"`
	EndedOn    string               `json:"ended_on"`
	Source     string               `json:"source"`
	Evidence   *SaidIn              `json:"evidence"`
	Proposed   *Statement           `json:"proposed"`
	Fact       *knowledge.Cited     `json:"fact"`
	Replaces   []knowledge.FactView `json:"replaces"`
	FollowedBy *knowledge.FactView  `json:"followed_by"`
}

// SaidIn is the passage an agent gives for its suggestion, and whether the document really says it.
type SaidIn struct {
	Quote    string     `json:"quote"`
	DocID    basic.Text `json:"doc_id"`
	DocTitle basic.Text `json:"doc_title"`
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
	ValidFrom       basic.Text    `json:"valid_from"`
	ValidTo         basic.Text    `json:"valid_to"`
}

// StatementEnd is an entity of a proposed statement. A new one is made when a person accepts the suggestion.
type StatementEnd struct {
	knowledge.EntityView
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
	text := func(k string) basic.Text { return basic.Text(store.Str(s, k)) }
	out := &Suggestion{ID: store.Str(s, "id"), Kind: store.Str(s, "kind"), Status: store.Str(s, "status"),
		Agent: text("agent"), Why: text("why"), Times: int(store.Int(s, "times")), FactID: text("fact_id"),
		ResultID: text("result_id"), DecidedBy: text("decided_by"), Note: text("note"),
		CreatedAt: store.Str(s, "created_at"), DecidedAt: text("decided_at"), Question: store.Str(pl, "question"),
		Answer: store.Str(pl, "answer"), EndedOn: store.Str(pl, "ended_on"), Source: store.Str(pl, "source"),
		Replaces: []knowledge.FactView{}}
	if q := store.Str(pl, "quote"); q != "" {
		out.Evidence = &SaidIn{Quote: q, DocID: basic.Text(store.Str(pl, "doc_id")),
			DocTitle: basic.Text(store.Str(pl, "doc_title")), Start: int(store.Int(pl, "start")),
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
func (r *Review) citedFact(ctx context.Context, v *view, id string) (*knowledge.Cited, error) {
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
		Value: pl["value"], AssertionStatus: stanceOf(pl), ValidFrom: basic.Text(store.Str(pl, "valid_from")),
		ValidTo: basic.Text(store.Str(pl, "valid_to"))}
}

// statementEnd is one end of a proposed statement: the entity it names, else the one it would make.
func (v *view) statementEnd(m map[string]any) *StatementEnd {
	if len(m) == 0 {
		return nil
	}
	if e := v.Resolve(store.Str(m, "id")); e != nil {
		return &StatementEnd{EntityView: *v.Entity(e)}
	}
	cid := store.Str(m, "class_id")
	return &StatementEnd{EntityView: knowledge.EntityView{ID: store.Str(m, "id"), Name: store.Str(m, "name"),
		ClassID: cid,
		Class:   basic.Text(v.classLabel(cid))}, New: store.Bool(m, "new")}
}

// neighbours are the live values around a suggested value of a single-valued property: those it would take the place
// of, and the one that starts later and so ends it (nil when there is none). A value that is over already
// replaces nothing.
func (v *view) neighbours(facts []store.Row, pl map[string]any) ([]knowledge.FactView, *knowledge.FactView) {
	out := []knowledge.FactView{}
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
	if !ok || p.Cardinality != "one" || stanceOf(pl) != "asserted" {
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
		"note": basic.NilIfBlank(note)}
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
			store.Row{"status": status, "result_id": basic.NilIfBlank(result)}); err != nil {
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

// Facts an agent read in a document itself and adds, many at once. They count at once, like what argus reads, and
// nobody has reviewed them yet. Each needs its quote, which is looked up in the document. One that does not hold up is
// refused alone, with what to change.

// maxFound is how many facts one call may add.
const maxFound = 100

// FoundFact is a fact an agent read in a document. Confidence is between 0 and 1, and 0 leaves it to the graph.
type FoundFact struct {
	Subject         string  `json:"subject"`
	SubjectClass    string  `json:"subject_class"`
	Property        string  `json:"property"`
	Object          any     `json:"object"`
	ObjectClass     string  `json:"object_class"`
	ValidFrom       string  `json:"valid_from"`
	ValidTo         string  `json:"valid_to"`
	AssertionStatus string  `json:"assertion_status"`
	Quote           string  `json:"quote"`
	DocID           string  `json:"doc_id"`
	Confidence      float64 `json:"confidence"`
}

// Added is what became of one fact. Status is added, already_known, waiting or refused. SubjectID and ObjectID are the
// entities the fact is about, and Similar names those that a new one may be the same as.
type Added struct {
	Status    string     `json:"status"`
	FactID    basic.Text `json:"fact_id"`
	SubjectID basic.Text `json:"subject_id"`
	ObjectID  basic.Text `json:"object_id"`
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
	out := &Added{FactID: basic.Text(got.FactID), SubjectID: basic.Text(got.SubjectID),
		ObjectID: basic.Text(got.ObjectID)}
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
	pl := map[string]any{"subject": s, "property_id": p.ID}
	if err := setStance(pl, x.AssertionStatus); err != nil {
		return nil, err
	}
	if err := f.v.setObject(pl, p, x.Object, x.ObjectClass); err != nil {
		return nil, err
	}
	for _, e := range []map[string]any{s, store.Map(pl, "object")} {
		if n := store.Str(e, "name"); store.Bool(e, "new") && f.forbidden[textutil.EntityKey(n)] {
			return nil, fault.Invalid("a person said that %q is not something to keep", n)
		}
	}
	if err := f.v.stays(pl); err != nil {
		return nil, err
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
	case s["unlisted"] > 0:
		return "waiting", "it does not count yet: it names something that is not on the fixed list of its class. A " +
			"person decides whether it belongs there. If it is another name of something on the list, use that name"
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

// Schema change proposals (team.propose, vote and decide): a person proposes ops by label or id, the team votes,
// and a steward applies them as a person's edit (so they lock what they touch) or declines them. The author may
// withdraw.

// deepCopy copies ops through JSON.
func deepCopy(ops []registry.Op) []registry.Op {
	b, _ := json.Marshal(ops)
	var out []registry.Op
	_ = json.Unmarshal(b, &out)
	return out
}

// resolveRefs turns the labels an op names into ids. It returns the problem when a label names nothing.
func resolveRefs(op registry.Op, o *registry.Ontology) string {
	for _, f := range []string{"target", "source", "parent", "a", "b", "domain", "range", "use"} {
		v, ok := op[f].(string)
		if !ok || o.Get(v) != nil || (f == "range" && op["kind"] == "data") {
			continue
		}
		var id string
		ofProperty := f == "use" && o.Properties[store.Str(op, "target")] != nil
		if c := o.FindClass(v); c != nil && !ofProperty {
			id = c.ID
		} else if f != "range" {
			if p := o.FindProperty(v, ""); p != nil {
				id = p.ID
			}
		}
		if id == "" {
			if f == "range" && registry.Kind(op) == "set_domain_range" {
				continue
			}
			return "nothing in the ontology is called “" + v + "”"
		}
		op[f] = id
	}
	return ""
}

// fixIDs gives a new class or property, and the parts of a split, the ids they will keep.
func fixIDs(op registry.Op) {
	k := registry.Kind(op)
	if _, ok := op["id"]; !ok && (k == "add_class" || k == "add_property") {
		prefix := "prp"
		if k == "add_class" {
			prefix = "cls"
		}
		op["id"] = textutil.NewID(prefix)
	}
	if parts, ok := op["into"].([]any); ok {
		for _, part := range parts {
			if pm, ok := part.(map[string]any); ok && pm["id"] == nil {
				pm["id"] = textutil.NewID("cls")
			}
		}
	}
}

// ResolveOps turns labels into ids, gives new elements ids and dry-runs the ops: it returns the ops that would
// apply and the problems of the rest.
func (r *Review) ResolveOps(ctx context.Context, ops []registry.Op) ([]registry.Op, []string, error) {
	if err := r.needSchema(); err != nil {
		return nil, nil, err
	}
	o, err := r.schema.Ontology(ctx)
	if err != nil {
		return nil, nil, err
	}
	problems := []string{}
	var ready []registry.Op
	for _, op := range deepCopy(ops) {
		if p := resolveRefs(op, o); p != "" {
			problems = append(problems, p)
			continue
		}
		if err := MovesLater(op); err != nil {
			problems = append(problems, err.Error())
			continue
		}
		fixIDs(op)
		ready = append(ready, op)
	}
	applied, failed, err := r.schema.DryRun(ctx, deepCopy(ready))
	if err != nil {
		return nil, nil, err
	}
	bad := map[int]bool{}
	for _, f := range failed {
		bad[f.Index] = true
		problems = append(problems, f.Err)
	}
	valid := make([]registry.Op, 0, len(applied))
	for i, op := range ready {
		if !bad[i] {
			valid = append(valid, op)
		}
	}
	return valid, problems, nil
}

// Propose opens a proposal. It needs a title and at least one op that applies.
func (r *Review) Propose(ctx context.Context, title, rationale string, ops []registry.Op, actor string) (
	store.Row, []string, error) {
	valid, problems, err := r.ResolveOps(ctx, ops)
	if err != nil {
		return nil, nil, err
	}
	title = strings.TrimSpace(title)
	if title == "" || len(valid) == 0 {
		if len(problems) > 0 {
			return nil, nil, fault.Invalid("%s", problems[0])
		}
		return nil, nil, fault.Invalid("a proposal needs a title and at least one change")
	}
	o, err := r.schema.Ontology(ctx)
	if err != nil {
		return nil, nil, err
	}
	if actor, err = r.teamName(ctx, actor); err != nil {
		return nil, nil, err
	}
	ctx = r.acting(ctx, actor, "propose")
	pid, err := r.st.Insert(ctx, Proposals, store.Row{"id": textutil.NewID("tea"), "title": title,
		"rationale": strings.TrimSpace(rationale), "ops": valid, "status": "open", "author": actor,
		"base_version": o.VersionString(), "votes": map[string]any{}})
	if err != nil {
		return nil, nil, err
	}
	link := "#/proposals/" + pid
	if err := r.event(ctx, "proposal", actor, "proposed “"+title+"”", link, pid); err != nil {
		return nil, nil, err
	}
	if err := r.tellProposal(ctx, o, valid, title, link, actor); err != nil {
		return nil, nil, err
	}
	p, err := r.st.Get(ctx, Proposals, pid)
	return p, problems, err
}

// tellProposal tells the owners of what a proposal touches and every steward and admin.
func (r *Review) tellProposal(ctx context.Context, o *registry.Ontology, ops []registry.Op, title, link,
	actor string) error {
	own, err := r.OwnerMap(ctx, o)
	if err != nil {
		return err
	}
	var tell []string
	add := func(m string) {
		if !slices.Contains(tell, m) {
			tell = append(tell, m)
		}
	}
	for _, op := range ops {
		for _, id := range registry.Touched(op) {
			if w := own[id]; w != "" {
				add(w)
			}
		}
	}
	ms, err := r.Members(ctx)
	if err != nil {
		return err
	}
	for _, m := range ms {
		if m.Can(access.OntologyEdit) {
			add(m.Name)
		}
	}
	for _, m := range tell {
		if err := r.notify(ctx, m, "proposal", actor+" proposed “"+title+"”", link, actor); err != nil {
			return err
		}
	}
	return nil
}

// ProposalsList lists the proposals in a state (every state when empty), newest first, at most 200.
func (r *Review) ProposalsList(ctx context.Context, state string) ([]store.Row, error) {
	if err := r.reopen(ctx, Proposals); err != nil {
		return nil, err
	}
	var where expr.Expr
	if state != "" {
		where = InState(state)
	}
	rows, err := r.rows(ctx, Proposals, where)
	if err != nil {
		return nil, err
	}
	slices.Reverse(rows)
	return shownAll(rows[:min(200, len(rows))]), nil
}

// Proposal reads one proposal, nil when there is none.
func (r *Review) Proposal(ctx context.Context, id string) (store.Row, error) {
	if err := r.reopen(ctx, Proposals); err != nil {
		return nil, err
	}
	p, err := r.st.Get(ctx, Proposals, id)
	if err != nil || p == nil {
		return nil, err
	}
	return Shown(p), nil
}

// castVote puts a vote among the others of an open proposal and returns the proposal as it was. Votes on one
// proposal are taken one at a time, since they are kept in one row.
func (r *Review) castVote(ctx context.Context, pid, vote, actor string) (store.Row, error) {
	var p store.Row
	err := r.st.Exclusive(ctx, "vote:"+pid, func(ctx context.Context) error {
		var err error
		if p, err = r.st.Get(ctx, Proposals, pid); err != nil {
			return err
		}
		if p == nil {
			return fault.Missing(pid)
		}
		votes := map[string]any{}
		for k, v := range store.Map(p, "votes") {
			if !textutil.SameName(k, actor) {
				votes[k] = v
			}
		}
		if vote != "none" {
			votes[actor] = vote
		}
		n, err := r.update(ctx, Proposals, expr.And(expr.Eq("id", pid), expr.Eq("status", "open")),
			store.Row{"votes": votes})
		if err == nil && n == 0 {
			return fault.Invalid("this proposal is closed")
		}
		return err
	})
	return p, err
}

// Vote records a member's vote on an open proposal: approve, changes or none (taking a vote back).
func (r *Review) Vote(ctx context.Context, pid, vote, actor string) (store.Row, error) {
	if vote != "approve" && vote != "changes" && vote != "none" {
		return nil, fault.Invalid("vote approve, changes or none")
	}
	actor, err := r.teamName(ctx, actor)
	if err != nil {
		return nil, err
	}
	ctx = r.acting(ctx, actor, "vote")
	p, err := r.castVote(ctx, pid, vote, actor)
	if err != nil {
		return nil, err
	}
	if vote != "none" {
		say := "asked for changes to"
		if vote == "approve" {
			say = "approved"
		}
		title, link := store.Str(p, "title"), "#/proposals/"+pid
		if err := r.event(ctx, "vote", actor, say+" “"+title+"”", link, pid); err != nil {
			return nil, err
		}
		if err := r.notify(ctx, store.Str(p, "author"), "vote", actor+" "+say+" your proposal “"+title+"”", link,
			actor); err != nil {
			return nil, err
		}
	}
	return r.st.Get(ctx, Proposals, pid)
}

// DecideProposal applies, declines or withdraws an open proposal. Only its author may withdraw it. Applying it
// fails when none of its ops apply any more. It returns the proposal and, when it was applied, what that did.
func (r *Review) DecideProposal(ctx context.Context, pid, action, note, actor string) (store.Row, *Edited, error) {
	if err := r.reopen(ctx, Proposals); err != nil {
		return nil, nil, err
	}
	p, err := r.st.Get(ctx, Proposals, pid)
	if err != nil {
		return nil, nil, err
	}
	if p == nil {
		return nil, nil, fault.Missing(pid)
	}
	if s := store.Str(p, "status"); s != "open" {
		return nil, nil, takenError("this proposal", s)
	}
	if actor, err = r.teamName(ctx, actor); err != nil {
		return nil, nil, err
	}
	if action != "withdraw" {
		if err := knowledge.OnlyPerson(ctx); err != nil {
			return nil, nil, err
		}
	}
	ctx = r.acting(ctx, actor, "decide proposal")
	switch action {
	case "withdraw", "decline":
		p, err = r.closeProposal(ctx, p, action, note, actor)
		return p, nil, err
	case "apply":
		return r.applyProposal(ctx, p, note, actor)
	}
	return nil, nil, fault.Invalid("unknown action %s", action)
}

// claimProposal gives an open proposal its next status, unless someone else decided it first. It returns what it set.
func (r *Review) claimProposal(ctx context.Context, p store.Row, status, note, actor string) (store.Row, error) {
	vals := store.Row{"status": status, "decided_by": actor, "decided_at": store.Now(), "decision_note": note}
	won, err := r.claim(ctx, Proposals, p, vals)
	if err != nil || won {
		return vals, err
	}
	now, err := r.st.Get(ctx, Proposals, store.Str(p, "id"))
	if err != nil {
		return nil, err
	}
	return nil, takenError("this proposal", store.Str(now, "status"))
}

// applyProposal applies a proposal's ops as a person's edit, and tells its author what was refused. When none applies
// the proposal stays open.
func (r *Review) applyProposal(ctx context.Context, p store.Row, note, actor string) (store.Row, *Edited, error) {
	pid, title, author := store.Str(p, "id"), store.Str(p, "title"), store.Str(p, "author")
	link := "#/proposals/" + pid
	claimed, err := r.claimProposal(ctx, p, deciding, note, actor)
	if err != nil {
		return nil, nil, err
	}
	res, err := r.proposedOps(ctx, p, actor)
	if err != nil {
		return nil, nil, r.release(ctx, Proposals, p, claimed, err)
	}
	if err := r.finish(ctx, Proposals, p, claimed, store.Row{"status": "applied",
		"changeset_id": res.ChangesetID, "version_after": res.Version}); err != nil {
		return nil, nil, err
	}
	left := ""
	if n := len(res.Failed); n > 0 {
		left = fmt.Sprintf(". %d of %d changes were refused: %s", n, n+res.Applied, reasons(res.Failed))
	}
	if err := r.event(ctx, "proposal", actor, "applied “"+title+"” as version "+res.Version+left, link,
		pid); err != nil {
		return nil, nil, err
	}
	if err := r.notify(ctx, author, "proposal", actor+" applied your proposal “"+title+
		"”. The ontology is now version "+res.Version+left, link, actor); err != nil {
		return nil, nil, err
	}
	p, err = r.st.Get(ctx, Proposals, pid)
	return p, res, err
}

// reasons says why ops were refused.
func reasons(failed []Refused) string {
	out := make([]string, len(failed))
	for i, f := range failed {
		out[i] = f.Error
	}
	return strings.Join(out, ", ")
}

// proposedOps carries out the ops of a proposal and returns what they did. It fails when none applies.
func (r *Review) proposedOps(ctx context.Context, p store.Row, actor string) (*Edited, error) {
	var ops []registry.Op
	for _, op := range store.List(p, "ops") {
		if m, ok := op.(map[string]any); ok {
			ops = append(ops, m)
		}
	}
	res, err := r.HumanOps(ctx, deepCopy(ops), actor, "Proposal “"+store.Str(p, "title")+"” by "+
		store.Str(p, "author"))
	if err == nil && res.Applied == 0 {
		err = fault.Invalid("none of the changes apply any more: %s", reasons(res.Failed))
	}
	return res, err
}

// closeProposal withdraws or declines a proposal.
func (r *Review) closeProposal(ctx context.Context, p store.Row, action, note, actor string) (store.Row, error) {
	pid, title, author := store.Str(p, "id"), store.Str(p, "title"), store.Str(p, "author")
	link := "#/proposals/" + pid
	status := "declined"
	if action == "withdraw" {
		if !textutil.SameName(author, actor) {
			return nil, fault.Forbidden("only its author can withdraw a proposal")
		}
		status = "withdrawn"
	}
	if _, err := r.claimProposal(ctx, p, status, note, actor); err != nil {
		return nil, err
	}
	verb := map[string]string{"withdrawn": "withdrew", "declined": "declined"}[status]
	if err := r.event(ctx, "proposal", actor, verb+" “"+title+"”", link, pid); err != nil {
		return nil, err
	}
	if status == "declined" {
		text := actor + " declined your proposal “" + title + "”"
		if note != "" {
			text += ": " + note
		}
		if err := r.notify(ctx, author, "proposal", text, link, actor); err != nil {
			return nil, err
		}
	}
	return r.st.Get(ctx, Proposals, pid)
}

// Review of a change set that discovery already applied. Accept confirms an op. Edit and reject become a person's ops
// on top of the applied ones, so they lock what they touch. A decision teaches the agents a rule, tags the element,
// and brings the entities and facts in line with the corrected ontology.

// OpDecision is a reviewer's decision on one op of a change set: accept, edit (with the changed fields) or
// reject (with a reason, and for a duplicate element the element it should be merged into).
type OpDecision struct {
	OpID      string         `json:"op_id"`
	Action    string         `json:"action"`
	Op        map[string]any `json:"op"`
	Reason    string         `json:"reason"`
	Note      string         `json:"note"`
	MergeInto string         `json:"merge_into"`
}

// Decided is what the review of a change set did.
type Decided struct {
	ChangesetID  string         `json:"changeset_id"`
	Status       string         `json:"status"`
	Applied      int            `json:"applied"`
	Version      string         `json:"version"`
	Failed       []Refused      `json:"failed"`
	Migration    Migration      `json:"migration"`
	Revalidation map[string]int `json:"revalidation"`
}

// fix is one correction and the change op it corrects.
type fix struct {
	op    registry.Op
	owner string
}

// csReview is the state of one change set review. outcome has the new status of each decided op by its id.
type csReview struct {
	r        *Review
	reg      *registry.Store
	cs       string
	reviewer string
	onto     *registry.Ontology
	rows     []store.Row
	log      []store.Row
	by       map[string]OpDecision
	rest     bool
	outcome  map[string]string
	fixes    []fix
}

// DecideChangeset reviews a change set discovery applied. Ops without a decision are accepted with acceptRest
// and left alone otherwise. All of it is kept or nothing, and two people cannot decide one change set at once.
func (r *Review) DecideChangeset(ctx context.Context, reg *registry.Store, csID string, decisions []OpDecision,
	reviewer string, acceptRest bool) (
	_ *Decided, err error) {
	ctx, done := telemetry.Work(ctx, "review", "decide_changeset")
	defer func() { done(err) }()
	if err := knowledge.OnlyPerson(ctx); err != nil {
		return nil, err
	}
	by := map[string]OpDecision{}
	for _, d := range decisions {
		if !slices.Contains([]string{"accept", "edit", "reject"}, d.Action) {
			return nil, fault.Invalid("unknown action %s", d.Action)
		}
		by[d.OpID] = d
	}
	var out *Decided
	err = r.whole(ctx, func(ctx context.Context) error {
		return reg.St.Exclusive(ctx, "changeset:"+csID, func(ctx context.Context) error {
			c := &csReview{r: r, reg: reg, cs: csID, reviewer: reviewer, rest: acceptRest, by: by,
				outcome: map[string]string{}}
			var err error
			out, err = c.run(r.acting(ctx, reviewer, "review of change set "+csID))
			return err
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// run decides the ops, applies the corrections and records what came of them.
func (c *csReview) run(ctx context.Context) (*Decided, error) {
	if err := c.load(ctx); err != nil {
		return nil, err
	}
	rejected := c.rejectedIDs()
	for _, row := range c.rows {
		d, ok := c.by[store.Str(row, "id")]
		if store.Str(row, "status") != "applied" || !ok && !c.rest {
			continue
		}
		if !ok {
			d.Action = "accept"
		}
		if err := c.decide(ctx, row, d, rejected); err != nil {
			return nil, err
		}
	}
	slices.SortStableFunc(c.fixes, func(a, b fix) int { return cmp.Compare(c.rank(a.op), c.rank(b.op)) })
	res, err := c.correct(ctx)
	if err != nil {
		return nil, err
	}
	if err := c.record(ctx, res.Failed); err != nil {
		return nil, err
	}
	return c.finish(ctx, res)
}

// load reads the change set, which must be live and not fully decided yet, with its ops and its part of the log.
func (c *csReview) load(ctx context.Context) error {
	cs, err := c.reg.St.Get(ctx, registry.ChangeSets, c.cs)
	if err != nil {
		return err
	}
	if cs == nil {
		return fault.Missing(c.cs)
	}
	switch s := store.Str(cs, "status"); s {
	case "applied", "partially_reviewed":
	case "proposed":
		return fault.Invalid("change set is only proposed, apply it first")
	default:
		return fault.Invalid("change set is already %s", s)
	}
	if c.onto, err = c.reg.Ontology(ctx, ""); err != nil {
		return err
	}
	if c.rows, err = c.reg.St.Rows(ctx, registry.ChangeOps, store.Query{Where: expr.Eq("changeset_id", c.cs),
		Order: []expr.Order{expr.Asc("idx")}}); err != nil {
		return err
	}
	c.log, err = c.reg.St.Rows(ctx, registry.OpLog, store.Query{Where: expr.Eq("changeset_id", c.cs),
		Order: []expr.Order{expr.Asc("seq")}})
	return err
}

// adds tells whether an op adds a class or a property.
func adds(op registry.Op) bool {
	k := registry.Kind(op)
	return k == "add_class" || k == "add_property"
}

// rejectedIDs are the elements that the change set added and that are being rejected.
func (c *csReview) rejectedIDs() map[string]bool {
	out := map[string]bool{}
	for _, row := range c.rows {
		op := store.Map(row, "op")
		if store.Str(row, "status") == "applied" && c.by[store.Str(row, "id")].Action == "reject" && adds(op) {
			out[store.Str(op, "id")] = true
		}
	}
	return out
}

// decide handles one op.
func (c *csReview) decide(ctx context.Context, row store.Row, d OpDecision, rejected map[string]bool) error {
	id, op := store.Str(row, "id"), store.Map(row, "op")
	var fixes []registry.Op
	switch d.Action {
	case "accept":
		c.outcome[id] = "accepted"
		return nil
	case "edit":
		edited := with(op, d.Op)
		if err := MovesLater(edited); err != nil {
			return err
		}
		if err := c.rulesFromEdit(ctx, op, edited); err != nil {
			return err
		}
		fixes = editOps(ctx, op, edited)
		if err := c.update(ctx, id, store.Row{"note": basic.NilIfBlank(d.Note), "op": edited,
			"reason": editKind(op, edited)}); err != nil {
			return err
		}
		c.outcome[id] = "edited"
	case "reject":
		reason := cmp.Or(d.Reason, "other")
		if err := c.update(ctx, id, store.Row{"reason": reason, "note": basic.NilIfBlank(d.Note)}); err != nil {
			return err
		}
		if err := c.r.rulesFromReject(ctx, op, c.onto, c.reviewer, reason); err != nil {
			return err
		}
		fixes = undoOps(op, c.inverseOf(op), c.onto, d.MergeInto, rejected)
		c.outcome[id] = "rejected"
	}
	for _, f := range fixes {
		c.fixes = append(c.fixes, fix{op: f, owner: id})
	}
	return nil
}

// update changes the row of a change op.
func (c *csReview) update(ctx context.Context, id string, vals store.Row) error {
	_, err := c.reg.St.Update(ctx, registry.ChangeOps, expr.Eq("id", id), "", vals)
	return err
}

// with is an op with some fields changed.
func with(op registry.Op, fields map[string]any) registry.Op {
	out := maps.Clone(op)
	maps.Copy(out, fields)
	return out
}

// inverseOf is what the log recorded the op replaced.
func (c *csReview) inverseOf(op registry.Op) map[string]any {
	want := store.Normalize(op)
	for _, x := range c.log {
		if reflect.DeepEqual(store.Normalize(store.Map(x, "op")), want) {
			return store.Map(x, "inverse")
		}
	}
	return nil
}

// rank orders the corrections: properties are retired before the classes they use.
func (c *csReview) rank(op registry.Op) int {
	if registry.Kind(op) != "deprecate" {
		return 0
	}
	if _, ok := c.onto.Properties[store.Str(op, "target")]; ok {
		return 1
	}
	return 2
}

// correct applies the corrections as a person's change set.
func (c *csReview) correct(ctx context.Context) (*registry.Result, error) {
	out := &registry.Result{Version: c.onto.VersionString()}
	if len(c.fixes) == 0 {
		return out, nil
	}
	st := c.reg.St
	fcs, err := st.Insert(ctx, registry.ChangeSets, store.Row{"status": "accepted", "kind": "correction",
		"author": c.reviewer, "base_version": out.Version,
		"rationale": "Review of applied change set " + c.cs, "decided_at": store.Now()})
	if err != nil {
		return nil, err
	}
	ops, rows := make([]registry.Op, len(c.fixes)), make([]store.Row, len(c.fixes))
	for i, f := range c.fixes {
		ops[i] = f.op
		rows[i] = store.Row{"changeset_id": fcs, "idx": i, "op": f.op, "confidence": 1.0, "support": 0,
			"evidence": []any{}, "status": "accepted", "note": nil}
	}
	applied, failed, version, err := c.reg.ApplyOps(ctx, ops, "human", c.reviewer, fcs)
	if err != nil {
		return nil, err
	}
	for _, f := range failed {
		rows[f.Index]["status"], rows[f.Index]["note"] = "skipped", f.Err
	}
	if err := st.InsertMany(ctx, registry.ChangeOps, rows); err != nil {
		return nil, err
	}
	out.Applied, out.Failed = applied, failed
	if len(applied) == 0 {
		return out, nil
	}
	out.Version = version
	_, err = st.Update(ctx, registry.ChangeSets, expr.Eq("id", fcs), "", store.Row{"version_after": version})
	return out, err
}

// record writes each op's outcome and tag, and the notes of corrections that failed.
func (c *csReview) record(ctx context.Context, failed []registry.Failed) error {
	o, err := c.reg.Ontology(ctx, "")
	if err != nil {
		return err
	}
	for _, row := range c.rows {
		id := store.Str(row, "id")
		status, ok := c.outcome[id]
		if !ok {
			continue
		}
		if err := c.update(ctx, id, store.Row{"status": status}); err != nil {
			return err
		}
		if err := c.r.tagOp(ctx, o, store.Map(row, "op"), status, c.reviewer); err != nil {
			return err
		}
	}
	for _, f := range failed {
		if err := c.update(ctx, c.fixes[f.Index].owner, store.Row{"note": "correction failed: " + f.Err}); err != nil {
			return err
		}
	}
	return nil
}

// finish sets the change set's status and brings the graph in line with the corrections.
func (c *csReview) finish(ctx context.Context, res *registry.Result) (*Decided, error) {
	st := c.reg.St
	left, err := st.Count(ctx, registry.ChangeOps, expr.And(expr.Eq("changeset_id", c.cs),
		expr.Eq("status", "applied")))
	if err != nil {
		return nil, err
	}
	out := &Decided{ChangesetID: c.cs, Status: "reviewed", Applied: len(res.Applied), Version: res.Version,
		Failed: Refusals(res.Failed), Revalidation: map[string]int{}}
	if left > 0 {
		out.Status = "partially_reviewed"
	}
	if _, err := st.Update(ctx, registry.ChangeSets, expr.Eq("id", c.cs), "",
		store.Row{"status": out.Status}); err != nil {
		return nil, err
	}
	if len(res.Applied) == 0 || c.r.graph == nil {
		return out, nil
	}
	if out.Migration, err = c.r.migrate(ctx, res.Applied); err != nil {
		return nil, err
	}
	out.Revalidation, err = c.r.graph.Revalidate(ctx, knowledge.Part{})
	return out, err
}

// rulesFromEdit records what an edit teaches discovery: a renamed class keeps its old label as an alias, and a
// moved class gets a force_parent rule.
func (c *csReview) rulesFromEdit(ctx context.Context, before, after registry.Op) error {
	k, moved := registry.Kind(before), !same(before, after, "parent")
	child, childLabel, _ := elementOf(c.onto, store.Str(after, "target"))
	if k == "add_class" {
		keepOldLabel(before, after)
		child, childLabel = "class", store.Str(after, "label")
	}
	parent, parentLabel, _ := elementOf(c.onto, store.Str(after, "parent"))
	if !moved || child == "" || parent == "" || k != "add_class" && k != "set_parent" {
		return nil
	}
	_, err := c.r.AddRule(ctx, "force_parent", map[string]any{"child": childLabel, "parent": parentLabel}, c.reviewer,
		"changeset")
	return err
}

// keepOldLabel adds the label that an edit replaces to the aliases of the class.
func keepOldLabel(before, after registry.Op) {
	old := store.Str(before, "label")
	if textutil.NormLabel(old) == textutil.NormLabel(store.Str(after, "label")) {
		return
	}
	al := store.List(after, "aliases")
	if !slices.Contains(al, any(old)) {
		after["aliases"] = append(slices.Clone(al), old)
	}
}

// rulesFromReject records what a rejection teaches: the op's signature, and a forbidden type, property or merge.
func (r *Review) rulesFromReject(ctx context.Context, op registry.Op, o *registry.Ontology, reviewer,
	reason string) error {
	if _, err := r.AddRule(ctx, "rejected_op", map[string]any{"signature": OpSignature(op, o), "reason": reason},
		reviewer, "changeset"); err != nil {
		return err
	}
	var err error
	switch registry.Kind(op) {
	case "add_class":
		_, err = r.AddRule(ctx, "forbid_type", map[string]any{"label": op["label"]}, reviewer, "changeset")
	case "add_property":
		_, err = r.AddRule(ctx, "forbid_property", map[string]any{"label": op["label"]}, reviewer, "changeset")
	case "add_alias":
		if _, label, ok := elementOf(o, store.Str(op, "target")); ok {
			_, err = r.AddRule(ctx, "cannot_merge", map[string]any{"a": op["alias"], "b": label}, reviewer,
				"changeset")
		}
	}
	return err
}

// same tells whether two ops say the same in some fields.
func same(a, b registry.Op, fields ...string) bool {
	return !slices.ContainsFunc(fields, func(f string) bool {
		return !reflect.DeepEqual(store.Normalize(a[f]), store.Normalize(b[f]))
	})
}

// editKind classifies an edit into a tier 5 operation type.
func editKind(before, after registry.Op) string {
	switch {
	case !same(before, after, "label"):
		return "rename"
	case !same(before, after, "parent"):
		return "move"
	case !same(before, after, "domain", "range"):
		return "redomain"
	}
	return "edit_definition"
}

// editOps are the person's ops that turn an applied agent op into its edited form. An added element keeps its id, and
// any other op is made again as it was edited.
func editOps(ctx context.Context, before, after registry.Op) []registry.Op {
	if !adds(before) {
		return []registry.Op{after}
	}
	t, isProperty := store.Str(before, "id"), registry.Kind(before) == "add_property"
	if isProperty && basic.Present(after["kind"]) && !same(before, after, "kind") {
		return []registry.Op{{"op": "deprecate", "target": t},
			with(after, registry.Op{"id": textutil.NewIDIn(ctx, "prp")})}
	}
	var out []registry.Op
	if !same(before, after, "label") {
		out = append(out, registry.Op{"op": "rename", "target": t, "label": after["label"]})
	}
	if !same(before, after, "definition") {
		out = append(out, registry.Op{"op": "set_definition", "target": t,
			"definition": store.Str(after, "definition")})
	}
	if !isProperty && !same(before, after, "parent") {
		out = append(out, registry.Op{"op": "set_parent", "target": t, "parent": after["parent"]})
	}
	if isProperty {
		out = append(out, propertyEdits(before, after, t)...)
	}
	if len(out) == 0 {
		return []registry.Op{{"op": "lock", "target": t}}
	}
	return out
}

// cardinality is how many values an op or a property allows.
func cardinality(m map[string]any) string {
	return cmp.Or(store.Str(m, "cardinality"), "many")
}

// propertyEdits are the domain, range and cardinality edits of a property.
func propertyEdits(before, after registry.Op, t string) []registry.Op {
	var out []registry.Op
	if !same(before, after, "domain", "range", "enum_values") {
		op := registry.Op{"op": "set_domain_range", "target": t, "domain": after["domain"], "range": after["range"]}
		if ev, ok := after["enum_values"]; ok {
			op["enum_values"] = ev
		}
		out = append(out, op)
	}
	if cardinality(before) != cardinality(after) {
		out = append(out, registry.Op{"op": "set_cardinality", "target": t, "cardinality": cardinality(after)})
	}
	return out
}

// setters has the ops that set fields of an element: the field of the op and the field of the element, which are named
// alike but for the key.
var setters = map[string]map[string]string{
	"set_parent":       {"parent": "parent"},
	"set_key":          {"property": "key"},
	"rename":           {"label": "label"},
	"set_definition":   {"definition": "definition"},
	"set_cardinality":  {"cardinality": "cardinality"},
	"set_domain_range": {"domain": "domain", "range": "range", "enum_values": "enum_values"},
	"set_good_for":     {"days": "good_for"},
}

// undoOps are the person's ops that take back an applied agent op without disturbing anything applied after it.
func undoOps(op registry.Op, inverse map[string]any, o *registry.Ontology, mergeInto string,
	rejected map[string]bool) []registry.Op {
	switch registry.Kind(op) {
	case "add_class", "add_property":
		return undoAdd(op, o, mergeInto, rejected)
	case "add_alias":
		return []registry.Op{{"op": "remove_alias", "target": op["target"], "alias": op["alias"]}}
	case "set_disjoint":
		return []registry.Op{with(op, registry.Op{"value": false})}
	case "phase_out":
		if o.Leaving(store.Str(op, "target")) == nil {
			return nil
		}
		return []registry.Op{{"op": "phase_out", "target": op["target"], "value": false}}
	case "set_fixed":
		if c := o.Classes[store.Str(op, "target")]; c == nil || c.Fixed != registry.ValueOf(op) {
			return nil
		}
		return []registry.Op{with(op, registry.Op{"value": !registry.ValueOf(op)})}
	}
	return undoSet(op, inverse, o)
}

// undoSet gives an element back what an op replaced. A field that somebody changed since keeps its value.
func undoSet(op registry.Op, inverse map[string]any, o *registry.Ontology) []registry.Op {
	t := store.Str(op, "target")
	now, _ := store.Normalize(o.Get(t)).(map[string]any)
	i := slices.IndexFunc(store.List(inverse, "elements"), func(e any) bool {
		m, _ := e.(map[string]any)
		return store.Str(m, "id") == t
	})
	if now == nil || i < 0 {
		return nil
	}
	was, _ := store.List(inverse, "elements")[i].(map[string]any)
	out := registry.Op{"op": op["op"], "target": t}
	for field, of := range setters[registry.Kind(op)] {
		_, said := op[field]
		said = said || registry.Kind(op) != "set_domain_range"
		if said && reflect.DeepEqual(basic.OrNil(store.Normalize(op[field])), basic.OrNil(now[of])) {
			out[field] = was[of]
		}
	}
	if len(out) == 2 {
		return nil
	}
	return []registry.Op{out}
}

// undoAdd takes back an added element: a merge into the element it duplicates, else a deprecation (a rejected
// class takes with it the properties that only exist because of it).
func undoAdd(op registry.Op, o *registry.Ontology, mergeInto string, rejected map[string]bool) []registry.Op {
	t := store.Str(op, "id")
	into, _, _ := elementOf(o, mergeInto)
	if kind, _, ok := elementOf(o, t); ok && kind == into {
		return []registry.Op{{"op": "merge", "source": t, "target": mergeInto}}
	}
	var out []registry.Op
	if registry.Kind(op) == "add_class" {
		for _, p := range o.ActiveProperties("") {
			if (p.Domain == t || (p.Kind == "object" && p.Range == t)) && !rejected[p.ID] {
				out = append(out, registry.Op{"op": "deprecate", "target": p.ID})
			}
		}
	}
	return append(out, registry.Op{"op": "deprecate", "target": t})
}

// Classes and properties that may be one: pairs that share a name, hold the same things, have the same properties, are
// described in the same words or say the same facts. Each sign is counted from the ontology and the graph, without a
// model, and a person decides. A pair that a person kept apart is not shown again.

// The bars a sign has to reach, and how many pairs a list shows.
const (
	nearName      = 0.84
	sameThings    = 0.5
	sameShape     = 0.5
	sameWords     = 0.7
	leastShared   = 2
	tooCommon     = 40
	maxSchemaPair = 30
)

// madeUp starts the definition that reading without a model gives a property. It quotes a source and defines nothing.
const madeUp = "Relates things as in:"

// SchemaSide is one class or property of a pair.
type SchemaSide struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Definition string `json:"definition"`
	Uses       int    `json:"uses"`
}

// SchemaPair is two classes, or two properties, that may be one. A is the one to keep: more of the graph uses it.
type SchemaPair struct {
	Kind    string     `json:"kind"`
	Score   float64    `json:"score"`
	Why     string     `json:"why"`
	Reasons []string   `json:"reasons"`
	A       SchemaSide `json:"a"`
	B       SchemaSide `json:"b"`
}

// sign is one reason to think that two elements are one.
type sign struct {
	score float64
	text  string
}

// schemaEl is a class or property as the search for pairs reads it.
type schemaEl struct {
	SchemaSide
	kind, value, class, root string
	names                    []string
	holds, shape, about      words
}

// words is a list of keys without repeats, with how each reads.
type words struct {
	keys  []string
	shown map[string]string
}

// note adds a key once, and keeps how it reads.
func (w *words) note(key, shown string) {
	if _, ok := w.shown[key]; ok || key == "" {
		return
	}
	if w.shown == nil {
		w.shown = map[string]string{}
	}
	w.keys, w.shown[key] = append(w.keys, key), shown
}

// pairFinder collects the signs of each pair.
type pairFinder struct {
	o     *registry.Ontology
	els   []*schemaEl
	by    map[string]*schemaEl
	signs map[[2]string][]sign
	apart map[[2]string]bool
}

// SchemaPairs lists the classes and properties that may be one, the surest first.
func (r *Review) SchemaPairs(ctx context.Context) ([]SchemaPair, error) {
	ctx = r.bound(ctx)
	v, err := r.look(ctx)
	if err != nil {
		return nil, err
	}
	_, facts, err := r.liveFacts(ctx)
	if err != nil {
		return nil, err
	}
	return r.schemaPairs(ctx, v, facts)
}

// schemaPairs is SchemaPairs over a graph that was read already.
func (r *Review) schemaPairs(ctx context.Context, v *view, facts []store.Row) ([]SchemaPair, error) {
	rules, err := r.ActiveRules(ctx, "cannot_merge")
	if err != nil {
		return nil, err
	}
	f := &pairFinder{o: v.o, by: map[string]*schemaEl{}, signs: map[[2]string][]sign{},
		apart: map[[2]string]bool{}}
	f.read(v, facts)
	f.keepApart(rules)
	f.byName()
	f.together(func(e *schemaEl) *words { return &e.holds }, sameThings, 0.6, overlapOf, holdsText)
	f.together(func(e *schemaEl) *words { return &e.shape }, sameShape, 0.5, jaccardOf, shapeText)
	f.together(func(e *schemaEl) *words { return &e.about }, sameWords, 0.5, diceOf, aboutText)
	return f.pairs(), nil
}

// read turns the ontology and what is filed under it into elements to compare.
func (f *pairFinder) read(v *view, facts []store.Row) {
	for _, c := range f.o.ActiveClasses() {
		f.put(&schemaEl{SchemaSide: SchemaSide{ID: c.ID, Label: c.Label, Definition: c.Definition}, kind: "class",
			class: c.ID, names: append([]string{c.Label}, c.Aliases...)})
	}
	for _, p := range f.o.ActiveProperties("") {
		line := append([]string{p.Domain}, f.o.Ancestors(p.Domain)...)
		f.put(&schemaEl{SchemaSide: SchemaSide{ID: p.ID, Label: p.Label, Definition: p.Definition}, kind: "property",
			value: p.Kind, class: p.Domain, root: line[len(line)-1], names: append([]string{p.Label}, p.Aliases...)})
		if c := f.by[p.Domain]; c != nil {
			c.shape.note(textutil.NormLabel(p.Label), p.Label)
		}
	}
	for _, id := range v.order {
		e := v.Entities[id]
		c := f.by[store.Str(e, "class_id")]
		if c == nil || store.Str(e, "status") != "active" {
			continue
		}
		c.Uses++
		c.holds.note(textutil.NameKey(store.Str(e, "name")), store.Str(e, "name"))
	}
	for _, a := range facts {
		if p := f.by[store.Str(a, "property_id")]; p != nil {
			p.Uses++
			p.holds.note(store.Str(a, "subject_id")+"\x00"+valueKey(a), "")
		}
	}
}

// put adds an element with the longer words of its definition.
func (f *pairFinder) put(e *schemaEl) {
	f.els, f.by[e.ID] = append(f.els, e), e
	if strings.HasPrefix(e.Definition, madeUp) {
		return
	}
	for _, w := range textutil.Tokens(e.Definition) {
		if utf8.RuneCountInString(w) > 3 {
			e.about.note(w, w)
		}
	}
}

// keepApart reads the pairs that people decided on. An older rule names two classes by their words only.
func (f *pairFinder) keepApart(rules []knowledge.Rule) {
	word := map[string][]string{}
	for _, e := range f.els {
		for _, n := range e.names {
			if k := textutil.NormLabel(n); e.kind == "class" {
				word[k] = append(word[k], e.ID)
			}
		}
	}
	for _, ru := range rules {
		a, b := store.Str(ru.Payload, "a_id"), store.Str(ru.Payload, "b_id")
		if a != "" && b != "" {
			f.apart[pairKey(a, b)] = true
			continue
		}
		for _, x := range word[textutil.NormLabel(store.Str(ru.Payload, "a"))] {
			for _, y := range word[textutil.NormLabel(store.Str(ru.Payload, "b"))] {
				f.apart[pairKey(x, y)] = true
			}
		}
	}
}

// pairKey is a pair in one order.
func pairKey(a, b string) [2]string {
	return [2]string{min(a, b), max(a, b)}
}

// comparable tells whether two elements could be one at all: of one kind, and for properties both a link or both a
// value, on classes of which one is the other or above it.
func (f *pairFinder) comparable(a, b *schemaEl) bool {
	if a.kind != b.kind || a.value != b.value || a.root != b.root || f.apart[pairKey(a.ID, b.ID)] {
		return false
	}
	return a.kind == "class" || f.o.IsA(a.class, b.class) || f.o.IsA(b.class, a.class)
}

// byName finds the pairs that share a name or nearly share one.
func (f *pairFinder) byName() {
	for i, a := range f.els {
		for _, b := range f.els[i+1:] {
			if a.kind != b.kind || a.root != b.root {
				continue
			}
			if s, ok := sameName(a, b); ok && f.comparable(a, b) {
				f.add(a, b, s)
			}
		}
	}
}

// sameName compares the names of two elements.
func sameName(a, b *schemaEl) (sign, bool) {
	for _, x := range a.names {
		for _, y := range b.names {
			if k := textutil.NormLabel(x); k != "" && k == textutil.NormLabel(y) {
				return sign{1, "share the name “" + y + "”"}, true
			}
		}
	}
	x, y := strings.ToLower(a.Label), strings.ToLower(b.Label)
	if n, m := utf8.RuneCountInString(x), utf8.RuneCountInString(y); float64(2*min(n, m)) < nearName*float64(n+m) {
		return sign{}, false
	}
	s := textutil.Similarity(x, y)
	return sign{s, "have nearly the same name"}, s >= nearName
}

// overlapOf is how much of the smaller list is in the other.
func overlapOf(shared, a, b int) float64 {
	return float64(shared) / float64(min(a, b))
}

// jaccardOf is how much of all that either has, both have.
func jaccardOf(shared, a, b int) float64 {
	return float64(shared) / float64(a+b-shared)
}

// diceOf is how much of the two lists is shared.
func diceOf(shared, a, b int) float64 {
	return float64(2*shared) / float64(a+b)
}

// holdsText says that two classes hold the same things, or that two properties say the same.
func holdsText(kind string, names []string) string {
	if kind == "property" {
		return fmt.Sprintf("say the same in %d facts", len(names))
	}
	return "both hold " + someOf(names)
}

// shapeText names the properties that two classes both have.
func shapeText(_ string, names []string) string {
	return "both have " + someOf(names)
}

// aboutText says that two definitions are alike.
func aboutText(string, []string) string {
	return "are described in nearly the same words"
}

// someOf lists the first names and how many more there are.
func someOf(names []string) string {
	if n := len(names); n > 3 {
		return fmt.Sprintf("%s and %d more", strings.Join(names[:2], ", "), n-2)
	}
	last := len(names) - 1
	return strings.Join(names[:last], ", ") + " and " + names[last]
}

// together finds the pairs whose lists have much in common. A word that many elements have says nothing about two of
// them, and a class shares its things and properties with the classes above it by nature.
func (f *pairFinder) together(list func(*schemaEl) *words, bar, base float64, part func(shared, a, b int) float64,
	text func(kind string, names []string) string) {
	where := map[string][]*schemaEl{}
	for _, e := range f.els {
		for _, w := range list(e).keys {
			where[w] = append(where[w], e)
		}
	}
	shared := map[[2]string][]string{}
	for _, a := range f.els {
		for _, w := range list(a).keys {
			if len(where[w]) > tooCommon {
				continue
			}
			for _, b := range where[w] {
				if a.ID < b.ID {
					k := pairKey(a.ID, b.ID)
					shared[k] = append(shared[k], list(a).shown[w])
				}
			}
		}
	}
	for k, both := range shared {
		a, b := f.by[k[0]], f.by[k[1]]
		s := part(len(both), len(list(a).keys), len(list(b).keys))
		if len(both) < leastShared || s < bar || !f.comparable(a, b) || a.kind == "class" && f.inLine(a, b) {
			continue
		}
		f.add(a, b, sign{base + (1-base)*s, text(a.kind, both)})
	}
}

// inLine tells whether one class is above the other.
func (f *pairFinder) inLine(a, b *schemaEl) bool {
	return f.o.IsA(a.ID, b.ID) || f.o.IsA(b.ID, a.ID)
}

// add notes a sign of a pair.
func (f *pairFinder) add(a, b *schemaEl, s sign) {
	k := pairKey(a.ID, b.ID)
	f.signs[k] = append(f.signs[k], s)
}

// pairs scores every pair by its best sign, and a little more for each further one.
func (f *pairFinder) pairs() []SchemaPair {
	out := make([]SchemaPair, 0, len(f.signs))
	for k, signs := range f.signs {
		a, b := f.by[k[0]], f.by[k[1]]
		if c := cmp.Or(cmp.Compare(b.Uses, a.Uses), cmp.Compare(a.Label, b.Label), cmp.Compare(a.ID, b.ID)); c > 0 {
			a, b = b, a
		}
		p := SchemaPair{Kind: a.kind, Why: signs[0].text, A: a.SchemaSide, B: b.SchemaSide}
		for _, s := range signs {
			p.Score = max(p.Score, s.score)
			p.Reasons = append(p.Reasons, s.text)
		}
		p.Score = basic.Round(min(1, p.Score+0.05*float64(len(signs)-1)), 2)
		out = append(out, p)
	}
	slices.SortFunc(out, func(x, y SchemaPair) int {
		return cmp.Or(cmp.Compare(y.Score, x.Score), cmp.Compare(len(y.Reasons), len(x.Reasons)),
			cmp.Compare(x.A.Label, y.A.Label), cmp.Compare(x.A.ID+x.B.ID, y.A.ID+y.B.ID))
	})
	return out[:min(maxSchemaPair, len(out))]
}

// The knowledge graph after a schema change. A merge rewrites entities and facts in place. A split or a deprecation
// gives the entities of the class another one where that is clear, and asks a person about the rest. A retired property
// retracts its facts. When a change is undone, what it moved goes back.

// Migration counts what bringing the graph in line with the ontology changed. Restored counts the facts and entities
// that an undo brought back to life, and Moved the entities that went to another namespace.
type Migration struct {
	Retyped   int `json:"retyped"`
	Repointed int `json:"repointed"`
	Queued    int `json:"queued"`
	Retracted int `json:"retracted"`
	Moved     int `json:"moved,omitempty"`
	Restored  int `json:"restored,omitempty"`
}

// movesData tells whether an op can leave entities or facts without their class or property.
func movesData(op registry.Op) bool {
	return slices.Contains([]string{"merge", "split", "deprecate"}, registry.Kind(op))
}

// retiree is the element that a merge, a split or a deprecation retires.
func retiree(op registry.Op) string {
	if id := store.Str(op, "source"); id != "" {
		return id
	}
	return store.Str(op, "target")
}

// partsOf are the ids of the classes that a split makes.
func partsOf(op registry.Op) []string {
	var out []string
	for _, p := range store.List(op, "into") {
		if m, ok := p.(map[string]any); ok {
			out = append(out, store.Str(m, "id"))
		}
	}
	return out
}

// keptSplit tells whether an op is a split that leaves its source in use.
func keptSplit(op registry.Op) bool {
	return registry.Kind(op) == "split" && store.Bool(op, "keep_source")
}

// inUse tells whether an element is accepted. It is false for one that does not exist.
func inUse(o *registry.Ontology, id string) bool {
	switch el := o.Get(id).(type) {
	case *registry.ClassDef:
		return el.Status == "accepted"
	case *registry.PropertyDef:
		return el.Status == "accepted"
	}
	return false
}

// migrator moves entities and facts under one ontology and counts them.
type migrator struct {
	k   *knowledge.Knowledge
	o   *registry.Ontology
	out Migration
	// back are the entities that got their class back.
	back []string
}

// MigrateSchema brings entities and facts in line with applied ops. What an op did not retire yet, because it is
// planned, keeps its data. A split that keeps its source moves what its parts name.
func (g KnowledgeGraph) MigrateSchema(ctx context.Context, ops []registry.Op, o *registry.Ontology) (Migration, error) {
	k, err := g.k(ctx)
	if err != nil {
		return Migration{}, err
	}
	m := &migrator{k: k, o: o}
	for _, op := range ops {
		id := retiree(op)
		if !movesData(op) || o.Get(id) == nil || inUse(o, id) && !keptSplit(op) {
			continue
		}
		if err := m.migrate(ctx, id, op); err != nil {
			return m.out, err
		}
	}
	return m.out, nil
}

// migrate moves what is filed under an element that an op retired.
func (m *migrator) migrate(ctx context.Context, id string, op registry.Op) (err error) {
	ctx, done := telemetry.Work(ctx, "review", "migrate")
	defer func() { done(err) }()
	c, isClass := m.o.Classes[id]
	merge := registry.Kind(op) == "merge"
	switch {
	case isClass && merge:
		return m.set(ctx, knowledge.Entities, expr.Eq("class_id", id), store.Row{"class_id": op["target"]},
			&m.out.Retyped)
	case merge:
		return m.set(ctx, knowledge.Assertions, expr.Eq("property_id", id), store.Row{"property_id": op["target"]},
			&m.out.Repointed)
	case registry.Kind(op) == "split":
		return m.split(ctx, op, id, isClass)
	case !isClass:
		return m.retract(ctx, expr.Eq("property_id", id))
	case store.Str(op, "moved_to") != "":
		return m.leave(ctx, id)
	}
	return m.retypeAll(ctx, c, nil)
}

// retract takes back the facts that a filter matches, as far as they count or wait.
func (m *migrator) retract(ctx context.Context, where expr.Expr) error {
	return m.set(ctx, knowledge.Assertions, expr.And(where, expr.In("status", "committed", "pending")),
		store.Row{"status": "retracted"}, &m.out.Retracted)
}

// leave sets aside the entities of a class that another namespace has now, with what is said about them.
func (m *migrator) leave(ctx context.Context, class string) error {
	ents, err := m.k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.And(expr.Eq("class_id", class),
		knowledge.Present), Cols: []string{"id"}})
	if err != nil {
		return err
	}
	for some := range slices.Chunk(ents, 500) {
		ids := make([]string, len(some))
		for i, e := range some {
			ids[i] = store.Str(e, "id")
		}
		if err := m.retract(ctx, expr.Or(expr.In("subject_id", ids...), expr.In("object_id", ids...))); err != nil {
			return err
		}
		if err := m.set(ctx, knowledge.Entities, expr.In("id", ids...), store.Row{"status": knowledge.Orphaned},
			&m.out.Moved); err != nil {
			return err
		}
	}
	return nil
}

// retypeAll gives every entity of a retired class its new one, or asks.
func (m *migrator) retypeAll(ctx context.Context, c *registry.ClassDef, g *guesser) error {
	ents, err := m.k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.And(expr.Eq("class_id", c.ID),
		knowledge.Present)})
	if err != nil {
		return err
	}
	guesses := map[string]Guess{}
	if g != nil {
		if guesses, err = g.entities(ctx, ents); err != nil {
			return err
		}
	}
	for _, e := range ents {
		if err := m.retype(ctx, c, e, g, guesses[store.Str(e, "id")].Part); err != nil {
			return err
		}
	}
	return nil
}

// split files the entities of a split class, or the facts of a split property, under the parts. What a part names goes
// first, then everything else goes to the part that takes the rest. Without such a part what is left of a class that
// is retired is asked about, with a guess, and what is left of a retired property goes where the guess points, or else
// to the first part.
func (m *migrator) split(ctx context.Context, op registry.Op, id string, isClass bool) error {
	t, col, count := knowledge.Assertions, "property_id", &m.out.Repointed
	if isClass {
		t, col, count = knowledge.Entities, "class_id", &m.out.Retyped
	}
	rest := ""
	for _, p := range store.List(op, "into") {
		part, _ := p.(map[string]any)
		if store.Bool(part, "rest") {
			rest = store.Str(part, "id")
		}
		for some := range slices.Chunk(basic.Strings(part["members"]), 500) {
			if err := m.set(ctx, t, expr.And(expr.Eq(col, id), expr.In("id", some...)),
				store.Row{col: store.Str(part, "id")}, count); err != nil {
				return err
			}
		}
	}
	if rest == "" && keptSplit(op) {
		return nil
	}
	g := &guesser{k: m.k, o: m.o, op: op}
	if rest == "" && isClass {
		return m.retypeAll(ctx, m.o.Classes[id], g)
	}
	if rest == "" {
		if err := m.repointGuessed(ctx, g, id); err != nil {
			return err
		}
		rest = partsOf(op)[0]
	}
	return m.set(ctx, t, expr.Eq(col, id), store.Row{col: rest}, count)
}

// repointGuessed files the facts of a retired property under the parts that they seem to be about.
func (m *migrator) repointGuessed(ctx context.Context, g *guesser, id string) error {
	facts, err := m.k.Store().Rows(ctx, knowledge.Assertions, store.Query{Where: expr.Eq("property_id", id)})
	if err != nil {
		return err
	}
	guesses, err := g.facts(ctx, facts)
	if err != nil {
		return err
	}
	byPart := map[string][]string{}
	for _, f := range facts {
		if part := guesses[store.Str(f, "id")].Part; part != "" {
			byPart[part] = append(byPart[part], store.Str(f, "id"))
		}
	}
	for _, part := range basic.SortedKeys(byPart) {
		for some := range slices.Chunk(byPart[part], 500) {
			if err := m.set(ctx, knowledge.Assertions, expr.In("id", some...), store.Row{"property_id": part},
				&m.out.Repointed); err != nil {
				return err
			}
		}
	}
	return nil
}

// set changes the rows that a filter matches and adds their number to a count.
func (m *migrator) set(ctx context.Context, t *store.Table, where expr.Expr, vals store.Row, count *int) error {
	n, err := m.k.Store().Update(ctx, t, where, "", vals)
	*count += n
	return err
}

// retype gives an entity of a retired class its new one when that is clear, else asks a person. After a split g has the
// parts, and guess is the one that seems right.
func (m *migrator) retype(ctx context.Context, c *registry.ClassDef, e store.Row, g *guesser, guess string) error {
	it, parts := expr.Eq("id", store.Str(e, "id")), []string{}
	if g != nil {
		parts = partsOf(g.op)
	} else if guess = basic.Deref(c.Parent); guess != "" {
		return m.set(ctx, knowledge.Entities, it, store.Row{"class_id": guess}, &m.out.Retyped)
	} else if _, err := m.k.Store().Update(ctx, knowledge.Entities, it, "",
		store.Row{"status": "untyped"}); err != nil {
		return err
	}
	m.out.Queued++
	_, err := m.k.Review().AddItem(ctx, knowledge.Item{Kind: "retype", TargetID: store.Str(e, "id"), Status: "open",
		Priority: 0.8, Payload: map[string]any{"candidates": parts, "suggested": basic.OrNil(guess), "from": c.ID}})
	return err
}

// Guess is the part of a split that an entity or a fact seems to belong to, and why. Both are empty when nothing
// points to one part alone.
type Guess struct {
	Part string `json:"part"`
	Why  string `json:"why"`
}

// guesser finds out which part of a split the entities or facts of its source are about, without a model: from the
// properties that went to one part, from what a property may start from and point to, and from the words of sources.
type guesser struct {
	k  *knowledge.Knowledge
	o  *registry.Ontology // after the split
	op registry.Op
}

// quoteReach is how many rows one read of facts or passages asks for.
const quoteReach = 500

// entities guesses the part of each entity of a split class.
func (g *guesser) entities(ctx context.Context, ents []store.Row) (map[string]Guess, error) {
	takes, _ := given(g.op, "takes")
	pointed, _ := given(g.op, "pointed_to")
	maps.Copy(takes, pointed)
	parts, out := partsOf(g.op), map[string]Guess{}
	for some := range slices.Chunk(ents, quoteReach) {
		ids := make([]string, len(some))
		for i, e := range some {
			ids[i] = store.Str(e, "id")
		}
		facts, err := g.k.Store().Rows(ctx, knowledge.Assertions, store.Query{Where: expr.And(
			expr.Or(expr.In("subject_id", ids...), expr.In("object_id", ids...)),
			expr.Not(expr.Eq("status", "rejected")))})
		if err != nil {
			return nil, err
		}
		about, uses := map[string][]string{}, map[string]map[string]string{}
		for _, id := range ids {
			uses[id] = map[string]string{}
		}
		for _, f := range facts {
			pid := store.Str(f, "property_id")
			for col, class := range g.ends(pid) {
				who := store.Str(f, col)
				about[store.Str(f, "id")] = append(about[store.Str(f, "id")], who)
				if takes[pid] != "" && slices.Contains(parts, class) && uses[who] != nil {
					uses[who][class] = g.use(pid, col)
				}
			}
		}
		if err := g.read(ctx, about, out); err != nil {
			return nil, err
		}
		for _, e := range some {
			g.byName(e, out)
		}
		g.byUse(uses, out)
	}
	return out, nil
}

// byUse guesses the part of an entity from the properties it has, when all of them belong to one part. uses has the
// parts of each entity, with why it may be each one.
func (g *guesser) byUse(uses map[string]map[string]string, out map[string]Guess) {
	for who, parts := range uses {
		for part, why := range parts {
			if len(parts) == 1 {
				out[who] = Guess{Part: part, Why: why}
			} else {
				delete(out, who)
			}
		}
	}
}

// use says how an entity uses a property, from the column of the fact that holds it.
func (g *guesser) use(property, col string) string {
	label := "“" + g.o.LabelOf(property) + "”"
	if col == "object_id" {
		return label + " points to it."
	}
	return "It has " + label + "."
}

// given tells which part of a split was given each id of a list such as takes or members, and which part gets the rest.
func given(op registry.Op, list string) (map[string]string, string) {
	named, rest := map[string]string{}, ""
	for _, p := range store.List(op, "into") {
		part, _ := p.(map[string]any)
		for _, id := range basic.Strings(part[list]) {
			named[id] = store.Str(part, "id")
		}
		if store.Bool(part, "rest") {
			rest = store.Str(part, "id")
		}
	}
	return named, rest
}

// ends are the classes at both ends of a property, by the column of a fact that holds the entity there.
func (g *guesser) ends(property string) map[string]string {
	p := g.o.Properties[property]
	if p == nil {
		return map[string]string{"subject_id": ""}
	}
	out := map[string]string{"subject_id": p.Domain}
	if p.Kind == "object" {
		out["object_id"] = p.Range
	}
	return out
}

// facts guesses the part of each fact of a split property.
func (g *guesser) facts(ctx context.Context, facts []store.Row) (map[string]Guess, error) {
	out := map[string]Guess{}
	for some := range slices.Chunk(facts, quoteReach) {
		about := map[string][]string{}
		var ends []string
		for _, f := range some {
			about[store.Str(f, "id")] = []string{store.Str(f, "id")}
			ends = append(ends, store.Str(f, "subject_id"), store.Str(f, "object_id"))
		}
		if err := g.read(ctx, about, out); err != nil {
			return nil, err
		}
		ents, err := g.k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.In("id", ends...)})
		if err != nil {
			return nil, err
		}
		class := map[string]string{}
		for _, e := range ents {
			class[store.Str(e, "id")] = store.Str(e, "class_id")
		}
		for _, f := range some {
			g.byEnds(f, class, out)
		}
	}
	return out, nil
}

// byEnds guesses the part of a fact from the classes of what it joins, when only one part allows them.
func (g *guesser) byEnds(f store.Row, class map[string]string, out map[string]Guess) {
	var fits []string
	parts := partsOf(g.op)
	for _, id := range parts {
		p := g.o.Properties[id]
		if p != nil && g.o.IsA(class[store.Str(f, "subject_id")], p.Domain) &&
			(p.Kind != "object" || g.o.IsA(class[store.Str(f, "object_id")], p.Range)) {
			fits = append(fits, id)
		}
	}
	id := store.Str(f, "id")
	if len(fits) == 1 && len(parts) > 1 {
		out[id] = Guess{Part: fits[0], Why: "Only this part allows what it joins."}
	} else if was, ok := out[id]; ok && !slices.Contains(fits, was.Part) {
		delete(out, id)
	}
}

// read guesses from the passages behind some facts: a passage that names one part speaks for it. about has what each
// fact says something about.
func (g *guesser) read(ctx context.Context, about map[string][]string, out map[string]Guess) error {
	texts := map[string][]string{}
	for some := range slices.Chunk(basic.SortedKeys(about), quoteReach) {
		evs, err := g.k.Store().Rows(ctx, knowledge.Evidence, store.Query{Where: expr.And(
			expr.Eq("target_kind", "assertion"), expr.In("target_id", some...))})
		if err != nil {
			return err
		}
		for _, ev := range evs {
			for _, id := range about[store.Str(ev, "target_id")] {
				texts[id] = append(texts[id], store.Str(ev, "quote"))
			}
		}
	}
	for id, quotes := range texts {
		text := textutil.NormLabel(strings.ToLower(strings.Join(quotes, " ")))
		hits := slices.DeleteFunc(partsOf(g.op), func(part string) bool { return !g.named(part, text) })
		if len(hits) == 1 {
			out[id] = Guess{Part: hits[0], Why: "Its source says “" + g.label(hits[0]) + "”."}
		}
	}
	return nil
}

// named tells whether a text has the label or an alias of a part.
func (g *guesser) named(part, text string) bool {
	names := []string{g.label(part)}
	if c := g.o.Classes[part]; c != nil {
		names = append(names, c.Aliases...)
	}
	return slices.ContainsFunc(names, func(l string) bool { return strings.Contains(text, textutil.NormLabel(l)) })
}

// label is the name of a part, also of one that the ontology does not have because the split would be refused.
func (g *guesser) label(part string) string {
	for _, p := range store.List(g.op, "into") {
		if m, _ := p.(map[string]any); m != nil && store.Str(m, "id") == part && store.Str(m, "label") != "" {
			return store.Str(m, "label")
		}
	}
	return g.o.LabelOf(part)
}

// byName guesses the part of an entity from its own names, which say more than the passages about it.
func (g *guesser) byName(e store.Row, out map[string]Guess) {
	text := textutil.NormLabel(strings.Join(append(store.Strings(e, "aliases"), store.Str(e, "name")), " "))
	hits := slices.DeleteFunc(partsOf(g.op), func(part string) bool { return !g.named(part, text) })
	if len(hits) == 1 {
		out[store.Str(e, "id")] = Guess{Part: hits[0], Why: "Its name says “" + g.label(hits[0]) + "”."}
	}
}

// Placing is where a split puts one entity or fact. Goes is the id of a part, empty when it stays with the source, and
// "ask" when a person is asked. Part and Why are what seems right.
type Placing struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Goes  string `json:"goes"`
	Part  string `json:"part"`
	Why   string `json:"why"`
	Class string `json:"class,omitempty"` // of the entity a fact is about
}

// mostPlacings is the most entities or facts that a plan lists. Count has all of them.
const mostPlacings = 2000

// SplitPlan says where a split of a class or property puts what is filed under it, and why it would be refused.
type SplitPlan struct {
	Kind    string         `json:"kind"`
	Problem string         `json:"problem"`
	Into    []any          `json:"into"` // the parts, with the ids they were given for the plan
	Items   []Placing      `json:"items"`
	Total   int            `json:"total"`
	Count   map[string]int `json:"count"` // by where they go
}

// PlanSplit says what a split would do and changes nothing. When the split would be refused it still says which part
// each entity or fact seems to belong to.
func (r *Review) PlanSplit(ctx context.Context, op registry.Op) (*SplitPlan, error) {
	if err := r.needGraph(); err != nil {
		return nil, err
	}
	o, err := r.schema.Ontology(ctx)
	if err != nil {
		return nil, err
	}
	kind, label, ok := elementOf(o, store.Str(op, "source"))
	if registry.Kind(op) != "split" || !ok {
		return nil, fault.Invalid("name the class or property to split")
	}
	if !inUse(o, store.Str(op, "source")) {
		return nil, fault.Invalid("“%s” is retired", label)
	}
	out := &SplitPlan{Kind: kind, Into: []any{}, Items: []Placing{}, Count: map[string]int{}}
	for i, p := range store.List(op, "into") {
		if part, ok := p.(map[string]any); ok && store.Str(part, "id") == "" {
			part["id"] = fmt.Sprintf("part-%d", i+1)
		}
		out.Into = append(out.Into, p)
	}
	after := o.Copy()
	if _, err := after.Apply(op, "seed"); err != nil {
		out.Problem = err.Error()
		if bad, ok := errors.AsType[*registry.OpError](err); ok {
			out.Problem = bad.Msg
		}
	}
	return out, r.graph.Place(ctx, op, after, out)
}

// Place fills a plan with the entities of a class or the facts of a property. o is the ontology after the split.
func (g KnowledgeGraph) Place(ctx context.Context, op registry.Op, o *registry.Ontology, plan *SplitPlan) error {
	k, err := g.k(ctx)
	if err != nil {
		return err
	}
	x := &guesser{k: k, o: o, op: op}
	rows, guesses, err := x.filed(ctx, plan.Kind)
	if err != nil {
		return err
	}
	ends, err := x.names(ctx, plan.Kind, rows)
	if err != nil {
		return err
	}
	named, rest := given(op, "members")
	plan.Total = len(rows)
	for _, e := range rows {
		p := Placing{ID: store.Str(e, "id"), Name: store.Str(e, "name")}
		guess := guesses[p.ID]
		p.Part, p.Why, p.Goes = guess.Part, guess.Why, cmp.Or(named[p.ID], rest)
		if plan.Kind == "property" {
			subject, object := ends[store.Str(e, "subject_id")], ends[store.Str(e, "object_id")]
			p.Name = store.Str(subject, "name") + " → " +
				cmp.Or(store.Str(object, "name"), basic.Show(knowledge.FactValue(e)))
			p.Class = store.Str(subject, "class_id")
		}
		if p.Goes == "" && !keptSplit(op) {
			p.Goes = x.unnamed(plan.Kind, guess)
		}
		plan.Count[p.Goes]++
		if len(plan.Items) < mostPlacings {
			plan.Items = append(plan.Items, p)
		}
	}
	return nil
}

// filed reads the entities or facts that the source of a split has, with a guess for each one where there is one.
func (g *guesser) filed(ctx context.Context, kind string) ([]store.Row, map[string]Guess, error) {
	id := store.Str(g.op, "source")
	if kind == "class" {
		rows, err := g.k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.And(expr.Eq("class_id", id),
			knowledge.Present), Order: []expr.Order{expr.Asc("name"), expr.Asc("id")}})
		if err != nil {
			return nil, nil, err
		}
		guesses, err := g.entities(ctx, rows)
		return rows, guesses, err
	}
	rows, err := g.k.Store().Rows(ctx, knowledge.Assertions, store.Query{Where: expr.And(expr.Eq("property_id", id),
		expr.In("status", knowledge.LiveFactStates...)), Order: []expr.Order{expr.Asc("subject_id"), expr.Asc("id")}})
	if err != nil {
		return nil, nil, err
	}
	guesses, err := g.facts(ctx, rows)
	return rows, guesses, err
}

// unnamed is where something goes that nobody named, when the source goes away: a person is asked about an entity, and
// a fact goes to the part that seems right, else to the first.
func (g *guesser) unnamed(kind string, guess Guess) string {
	if kind == "class" {
		return "ask"
	}
	if parts := partsOf(g.op); guess.Part == "" && len(parts) > 0 {
		return parts[0]
	}
	return guess.Part
}

// names reads the entities at the ends of some facts, by id.
func (g *guesser) names(ctx context.Context, kind string, facts []store.Row) (map[string]store.Row, error) {
	out := map[string]store.Row{}
	if kind == "class" {
		return out, nil
	}
	for some := range slices.Chunk(facts, quoteReach) {
		var ids []string
		for _, f := range some {
			ids = append(ids, store.Str(f, "subject_id"), store.Str(f, "object_id"))
		}
		rows, err := g.k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.In("id", ids...)})
		if err != nil {
			return nil, err
		}
		for _, e := range rows {
			out[store.Str(e, "id")] = e
		}
	}
	return out, nil
}

// UndoMigration puts back what some ops moved at a time, now that they are undone. was is the ontology before the undo.
// What somebody moved elsewhere since stays there, and what lost its only source since stays away.
func (g KnowledgeGraph) UndoMigration(ctx context.Context, ops []registry.Op, was *registry.Ontology,
	at string) (Migration, error) {
	k, err := g.k(ctx)
	if err != nil {
		return Migration{}, err
	}
	m := &migrator{k: k, o: was}
	for _, op := range ops {
		id := retiree(op)
		if _, ok := was.Classes[id]; ok {
			err = m.returnEntities(ctx, id, op, at)
		} else {
			err = m.returnFacts(ctx, id, op, at)
		}
		if err != nil {
			return m.out, err
		}
	}
	return m.out, k.SetAside(ctx, m.back)
}

// HoldAgain sets waiting again what counted only while the ontology was let everybody add to a list that is fixed now.
func (g KnowledgeGraph) HoldAgain(ctx context.Context, was *registry.Ontology) error {
	k, err := g.k(ctx)
	if err != nil {
		return err
	}
	return k.HoldAgain(ctx, knowledge.OntologyView{O: was})
}

// returnEntities gives a class the entities back that it had at a time: those that the change filed under another
// class, and those that it left without one.
func (m *migrator) returnEntities(ctx context.Context, id string, op registry.Op, at string) error {
	had, err := m.filed(ctx, knowledge.Entities, "class_id", id, at)
	if err != nil {
		return err
	}
	moved := partsOf(op)
	if into := m.o.Resolve(id); into != id {
		moved = []string{into}
	} else if len(moved) == 0 {
		moved = []string{m.o.Resolve(basic.Deref(m.o.Classes[id].Parent))}
	}
	for status, ids := range had {
		mine := expr.In("id", ids...)
		if err := m.set(ctx, knowledge.Entities, expr.And(mine, expr.In("class_id", moved...)),
			store.Row{"class_id": id}, &m.out.Retyped); err != nil {
			return err
		}
		if status != "active" && status != knowledge.Waiting {
			continue
		}
		m.back = append(m.back, ids...)
		waits := expr.And(mine, expr.Eq("class_id", id), expr.In("status", "untyped", knowledge.Orphaned))
		if err := m.set(ctx, knowledge.Entities, waits, store.Row{"status": status}, &m.out.Restored); err != nil {
			return err
		}
	}
	return m.returnSaid(ctx, slices.Concat(had["active"], had[knowledge.Waiting]), at)
}

// returnSaid brings back what was said about some entities at a time and was retracted with them.
func (m *migrator) returnSaid(ctx context.Context, ids []string, at string) error {
	if len(ids) == 0 {
		return nil
	}
	gone, err := m.k.Store().Rows(ctx, knowledge.Assertions, store.Query{Cols: []string{"id"},
		Where: expr.And(expr.Or(expr.In("subject_id", ids...), expr.In("object_id", ids...)),
			expr.Eq("status", "retracted"))})
	if err != nil || len(gone) == 0 {
		return err
	}
	for _, status := range []string{"committed", "pending"} {
		had, err := m.filed(ctx, knowledge.Assertions, "status", status, at)
		if err != nil {
			return err
		}
		then := basic.SetOf(had[status])
		var back []string
		for _, a := range gone {
			if id := store.Str(a, "id"); then[id] {
				back = append(back, id)
			}
		}
		if err := m.revive(ctx, back, expr.In("id", back...), status); err != nil {
			return err
		}
	}
	return nil
}

// returnFacts gives a property the facts back that it had at a time: those that the change moved to another property,
// and those that it retracted and that did not lose their source since.
func (m *migrator) returnFacts(ctx context.Context, id string, op registry.Op, at string) error {
	had, err := m.filed(ctx, knowledge.Assertions, "property_id", id, at)
	if err != nil {
		return err
	}
	moved := partsOf(op)
	if into := m.o.Resolve(id); into != id {
		moved = []string{into}
	}
	for status, ids := range had {
		mine := expr.In("id", ids...)
		if len(moved) > 0 {
			err = m.set(ctx, knowledge.Assertions, expr.And(mine, expr.In("property_id", moved...)),
				store.Row{"property_id": id}, &m.out.Repointed)
		} else if status == "committed" || status == "pending" {
			err = m.revive(ctx, ids, expr.And(mine, expr.Eq("property_id", id), expr.Eq("status", "retracted")), status)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// revive gives retracted facts their status back, apart from those that lost every source since.
func (m *migrator) revive(ctx context.Context, ids []string, where expr.Expr, status string) error {
	gone, err := m.k.Sourceless(ctx, ids)
	if err != nil {
		return err
	}
	return m.set(ctx, knowledge.Assertions, expr.And(where, expr.Not(expr.In("id", basic.SortedKeys(gone)...))),
		store.Row{"status": status}, &m.out.Restored)
}

// filed are the ids of the rows that had a value in a column at a time, by the status they had then.
func (m *migrator) filed(ctx context.Context, t *store.Table, col, value, at string) (map[string][]string, error) {
	then, err := m.k.Store().Snapshot(ctx, t.Name, "", at, false)
	if err != nil {
		return nil, err
	}
	out, seen := map[string][]string{}, map[string]bool{}
	for _, v := range then {
		id, data := store.Str(v, "id"), store.Map(v, "data")
		if store.Str(data, col) == value && !seen[id] {
			seen[id] = true
			out[store.Str(data, "status")] = append(out[store.Str(data, "status")], id)
		}
	}
	return out, nil
}

// Migrate brings the graph in line with ops that were applied for a person.
func (r *Review) Migrate(ctx context.Context, ops []registry.Op, by string) (Migration, error) {
	return r.migrate(r.acting(ctx, by, "schema migration"), ops)
}

// migrate brings the graph in line with applied schema ops.
func (r *Review) migrate(ctx context.Context, ops []registry.Op) (Migration, error) {
	if r.graph == nil || !slices.ContainsFunc(ops, movesData) {
		return Migration{}, nil
	}
	o, err := r.schema.Ontology(ctx)
	if err != nil {
		return Migration{}, err
	}
	return r.graph.MigrateSchema(ctx, ops, o)
}

// FollowUndo brings the graph in line with the ontology after a change set was undone. was is the ontology before the
// undo. What the change moved goes back, and the questions it raised are closed. The undo of an undo moves it again.
func (r *Review) FollowUndo(ctx context.Context, was *registry.Ontology, changeset, by string) (Migration, error) {
	if err := r.needGraph(); err != nil {
		return Migration{}, err
	}
	ctx = r.acting(ctx, by, "undo schema change")
	now, err := r.schema.Ontology(ctx)
	if err != nil {
		return Migration{}, err
	}
	at, moved, err := r.schema.Moves(ctx, changeset)
	if err != nil {
		return Migration{}, err
	}
	var back, again []registry.Op
	for _, op := range moved {
		switch before, after := moves(was, op), moves(now, op); {
		case before && !after:
			back = append(back, op)
		case after && !before:
			again = append(again, op)
		}
	}
	out, err := r.moveBack(ctx, back, again, was, now, at)
	if err != nil {
		return out, err
	}
	if err := r.graph.HoldAgain(ctx, was); err != nil {
		return out, err
	}
	_, err = r.graph.Revalidate(ctx, knowledge.Part{})
	return out, err
}

// moves tells whether an op that moves data stands in an ontology: its source is retired, or its parts are there when
// it is a split that kept the source.
func moves(o *registry.Ontology, op registry.Op) bool {
	if keptSplit(op) {
		return slices.ContainsFunc(partsOf(op), func(id string) bool { return o.Get(id) != nil })
	}
	return o.Get(retiree(op)) != nil && !inUse(o, retiree(op))
}

// moveBack moves the entities and facts of the elements that an undo brought back or retired again.
func (r *Review) moveBack(ctx context.Context, back, again []registry.Op, was, now *registry.Ontology,
	at string) (Migration, error) {
	out, err := r.graph.MigrateSchema(ctx, again, now)
	if err != nil || len(back) == 0 {
		return out, err
	}
	if err := r.closeRetypes(ctx, back); err != nil {
		return out, err
	}
	put, err := r.graph.UndoMigration(ctx, back, was, at)
	put.Retyped, put.Repointed = put.Retyped+out.Retyped, put.Repointed+out.Repointed
	put.Queued, put.Retracted = out.Queued, out.Retracted
	return put, err
}

// closeRetypes closes the open questions about the entities of classes that are in use again.
func (r *Review) closeRetypes(ctx context.Context, back []registry.Op) error {
	open, err := r.rows(ctx, Items, expr.And(expr.Eq("kind", "retype"), expr.Eq("status", "open")))
	if err != nil {
		return err
	}
	var done []string
	for _, it := range open {
		from := store.Str(store.Map(it, "payload"), "from")
		if slices.ContainsFunc(back, func(op registry.Op) bool { return retiree(op) == from }) {
			done = append(done, store.Str(it, "id"))
		}
	}
	if len(done) == 0 {
		return nil
	}
	_, err = r.update(ctx, Items, expr.In("id", done...), store.Row{"status": "superseded"})
	return err
}

// What a change of the ontology or a merge of entities does to the facts that were there before: which ones fit no
// longer and wait for a person, which ones fit again, and which ones do not go together any more.

// movesFit tells whether an op can change which facts fit the ontology or go together.
func movesFit(op registry.Op) bool {
	return movesData(op) || slices.Contains([]string{"set_parent", "set_domain_range", "set_cardinality",
		"set_fixed"}, registry.Kind(op))
}

// partOfOps is the part of the facts that ops can touch: those of the properties, or all once a class changes.
func partOfOps(ops []registry.Op, o *registry.Ontology) knowledge.Part {
	var p knowledge.Part
	for _, op := range ops {
		if !movesFit(op) {
			continue
		}
		for _, key := range []string{"source", "target"} {
			id := store.Str(op, key)
			if kind, _, ok := elementOf(o, id); ok && kind == "property" {
				p.Properties = append(append(p.Properties, id), partsOf(op)...)
			} else if id != "" {
				return knowledge.Part{}
			}
		}
	}
	return p
}

// standing counts what is wrong with the facts of a part and nobody holds back.
type standing struct {
	misfits, disagree int
}

// standing looks at a part of the facts as they are now.
func (r *Review) standing(ctx context.Context, p knowledge.Part) (standing, error) {
	misfits, err := r.graph.Misfits(ctx, p)
	if err != nil {
		return standing{}, err
	}
	o, err := r.schema.Ontology(ctx)
	if err != nil {
		return standing{}, err
	}
	rows, err := r.graph.PartOf(ctx, p)
	if err != nil {
		return standing{}, err
	}
	many, both := valueConflicts(ctx, rows, o)
	return standing{misfits: misfits, disagree: len(many) + len(both)}, nil
}

// Refit runs a change and brings the part of the facts it touches in line with it. The answer counts the facts that
// are held for a person now, those released and renormalised, those a person confirmed that no longer fit and stay
// (confirmed), and the groups of facts that cannot all be true any more (disagree).
func (r *Review) Refit(ctx context.Context, p knowledge.Part, change func(context.Context) error) (map[string]int,
	error) {
	if r.graph == nil || r.schema == nil {
		return map[string]int{}, change(ctx)
	}
	before, err := r.standing(ctx, p)
	if err != nil {
		return nil, err
	}
	if err := change(ctx); err != nil {
		return nil, err
	}
	out, err := r.graph.Revalidate(ctx, p)
	if err != nil {
		return nil, err
	}
	after, err := r.standing(ctx, p)
	if err != nil {
		return nil, err
	}
	out["confirmed"] = max(0, after.misfits-before.misfits)
	out["disagree"] = max(0, after.disagree-before.disagree)
	return out, nil
}
