// merging.go matches the classes and properties of two ontologies, reads one from a file, and cuts a part out of one.

package registry

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// Bringing one ontology into another: a file is read as an ontology, each class and property of it is matched with one
// that is here already, and what is left becomes the ops that add it. The other way around, a part of an ontology is
// cut out with what it needs to stand on its own.

// ReadFile reads an ontology from a file: OWL as Turtle or RDF/XML, or the JSON of an export. The notes say what was
// left out.
func ReadFile(text string) (*Ontology, []string, error) {
	head := strings.TrimSpace(strings.TrimPrefix(text, "\ufeff"))
	switch {
	case head == "":
		return nil, nil, fault.Invalid("the file is empty")
	case strings.HasPrefix(head, "{"):
		o, err := FromDict([]byte(head))
		if err == nil && len(o.Classes) == 0 {
			return nil, nil, fault.Invalid("the file has no class in it")
		}
		if err != nil {
			return nil, nil, fault.Invalid("this JSON is no ontology that argus exported: %v", err)
		}
		return o, nil, nil
	}
	read := rdf.ReadTurtle
	for _, start := range []string{"<?xml", "<!", "<rdf:", "<RDF"} {
		if strings.HasPrefix(head, start) {
			read = rdf.ReadRDFXML
		}
	}
	g, err := read(head, rdf.ONT)
	if err != nil {
		return nil, nil, fault.Invalid("the file is neither Turtle, RDF/XML nor JSON of argus: %v", err)
	}
	o, notes := FromOWL(g)
	if len(o.Classes) == 0 {
		return nil, nil, fault.Invalid("the file has no class in it")
	}
	return o, notes, nil
}

// owlReader makes an ontology of a graph and notes what has no place in one.
type owlReader struct {
	g     *rdf.Graph
	o     *Ontology
	ids   map[rdf.Term]string
	notes []string
}

// FromOWL reads the classes and properties of a graph, as ToOWL writes them and as other tools do. A class keeps one
// class above it, and a property without a class it starts from is left out.
func FromOWL(g *rdf.Graph) (*Ontology, []string) {
	r := &owlReader{g: g, o: New(), ids: map[rdf.Term]string{}}
	thing := rdf.I(rdf.OWL + "Thing")
	var classes []rdf.Term
	for _, kind := range []string{rdf.OWL + "Class", rdf.RDFS + "Class"} {
		for _, s := range g.Subjects(rdfType, rdf.I(kind)) {
			if _, seen := r.ids[s]; !seen && s.Kind == rdf.IRI && s != thing && !notes(s) {
				r.ids[s] = elementIDOf(s, "cls")
				classes = append(classes, s)
			}
		}
	}
	for _, s := range classes {
		r.o.setClass(r.class(s))
	}
	for _, x := range [][2]string{{rdf.OWL + "ObjectProperty", "object"}, {rdf.OWL + "DatatypeProperty", "data"},
		{rdf.RDF + "Property", ""}} {
		for _, s := range g.Subjects(rdfType, rdf.I(x[0])) {
			if _, seen := r.ids[s]; !seen && s.Kind == rdf.IRI && !notes(s) {
				r.ids[s] = elementIDOf(s, "prp")
				r.property(s, x[1])
			}
		}
	}
	r.keys(classes)
	return r.o, r.notes
}

// keys reads which property tells the entities of each class apart.
func (r *owlReader) keys(classes []rdf.Term) {
	for _, s := range classes {
		keys, ok := r.g.Value(s, rdf.I(rdf.OWL+"hasKey"))
		if !ok {
			continue
		}
		for _, k := range r.g.ReadList(keys) {
			if p := r.o.Properties[r.ids[k]]; p != nil && p.Kind == "data" {
				r.o.Classes[r.ids[s]].Key = new(p.ID)
			}
		}
	}
}

// notes tells whether a term is one that argus writes its own notes with, such as who reviewed a class.
func notes(t rdf.Term) bool {
	return strings.HasPrefix(t.Value, rdf.REV) || strings.HasPrefix(t.Value, rdf.BT)
}

// elementIDOf is the id of an element: the one argus gave it, else one made from its IRI, the same each time.
func elementIDOf(t rdf.Term, prefix string) string {
	if name, ours := strings.CutPrefix(t.Value, rdf.ONT); ours && name != "" {
		return rdf.ElementID(name)
	}
	sum := sha256.Sum256([]byte(t.Value))
	return prefix + "_" + hex.EncodeToString(sum[:8])
}

// text is the first text of some properties, English or without a language before any other.
func (r *owlReader) text(s rdf.Term, preds ...string) string {
	for _, p := range preds {
		best := ""
		for _, t := range r.g.Objects(s, rdf.I(p)) {
			if t.Kind == rdf.Literal && (best == "" || t.Lang == "" || strings.HasPrefix(t.Lang, "en")) {
				best = strings.TrimSpace(t.Value)
			}
		}
		if best != "" {
			return best
		}
	}
	return ""
}

// labelOf is the label of an element, else the end of its IRI in words.
func (r *owlReader) labelOf(s rdf.Term) string {
	if l := r.text(s, rdf.RDFS+"label", rdf.SKOS+"prefLabel"); l != "" {
		return l
	}
	name := s.Value[strings.LastIndexAny(strings.TrimRight(s.Value, "/#"), "/#")+1:]
	var b strings.Builder
	last := ' '
	for _, c := range strings.TrimRight(name, "/#") {
		if unicode.IsUpper(c) && unicode.IsLower(last) {
			b.WriteRune(' ')
		}
		if c == '_' || c == '-' {
			c = ' '
		}
		b.WriteRune(unicode.ToLower(c))
		last = c
	}
	return cmp.Or(strings.TrimSpace(b.String()), s.Value)
}

// aliases are the other names of an element.
func (r *owlReader) aliases(s rdf.Term) []string {
	out := []string{}
	for _, t := range r.g.Objects(s, rdf.I(rdf.SKOS+"altLabel")) {
		out = append(out, t.Value)
	}
	return out
}

// validity reads one end of the valid time of an element.
func (r *owlReader) validity(s rdf.Term, end string) *string {
	if t, ok := r.g.Value(s, rdf.I(rdf.BT+end)); ok {
		return new(t.Value)
	}
	return nil
}

// known are the classes that an element points to with a property. A union counts as its members.
func (r *owlReader) known(s rdf.Term, pred string) []string {
	var out []string
	for _, t := range r.g.Objects(s, rdf.I(pred)) {
		terms := []rdf.Term{t}
		if u, ok := r.g.Value(t, rdf.I(rdf.OWL+"unionOf")); ok {
			terms = r.g.ReadList(u)
		}
		for _, x := range terms {
			if id := r.ids[x]; id != "" {
				out = append(out, id)
			}
		}
	}
	return out
}

// class reads one class.
func (r *owlReader) class(s rdf.Term) *ClassDef {
	c := &ClassDef{ID: r.ids[s], Label: r.labelOf(s), Definition: r.text(s, rdf.SKOS+"definition", rdf.RDFS+"comment"),
		Aliases: r.aliases(s), Status: "accepted", Origin: "seed", ValidFrom: r.validity(s, "validFrom"),
		ValidTo: r.validity(s, "validTo"), DisjointWith: r.known(s, rdf.OWL+"disjointWith")}
	above := slices.DeleteFunc(r.known(s, rdf.RDFS+"subClassOf"), func(id string) bool { return id == c.ID })
	if len(above) > 0 {
		c.Parent = new(above[0])
	}
	if len(above) > 1 {
		r.notes = append(r.notes, fmt.Sprintf("“%s” is a kind of several classes. The first one is kept.", c.Label))
	}
	c.normalize()
	return c
}

// property reads one property. One that says neither what it starts from nor what it points to is noted.
func (r *owlReader) property(s rdf.Term, kind string) {
	p := &PropertyDef{ID: r.ids[s], Kind: kind, Label: r.labelOf(s),
		Definition: r.text(s, rdf.SKOS+"definition", rdf.RDFS+"comment"), Aliases: r.aliases(s), Cardinality: "many",
		Status: "accepted", Origin: "seed", ValidFrom: r.validity(s, "validFrom"), ValidTo: r.validity(s, "validTo")}
	from, to := r.known(s, rdf.RDFS+"domain"), r.known(s, rdf.RDFS+"range")
	if p.Kind == "" {
		p.Kind = map[bool]string{true: "object", false: "data"}[len(to) > 0]
	}
	if len(from) == 0 || p.Kind == "object" && len(to) == 0 {
		r.notes = append(r.notes, fmt.Sprintf("“%s” is left out: the file does not say which classes it joins.",
			p.Label))
		return
	}
	p.Domain = from[0]
	if len(from) > 1 {
		r.notes = append(r.notes, fmt.Sprintf("“%s” starts from several classes. “%s” is kept.", p.Label,
			r.o.LabelOf(p.Domain)))
	}
	if p.Kind == "object" {
		p.Range = to[0]
	} else {
		p.Range, p.EnumValues = r.datatype(s)
	}
	if r.g.Has(s, rdfType, rdf.I(rdf.OWL+"FunctionalProperty")) {
		p.Cardinality = "one"
	}
	p.normalize()
	r.o.setProperty(p)
}

// readAs maps the datatypes of other tools to ours.
var readAs = map[string]string{"decimal": "number", "double": "number", "float": "number", "integer": "integer",
	"int": "integer", "long": "integer", "short": "integer", "nonNegativeInteger": "integer",
	"positiveInteger": "integer", "date": "date", "dateTime": "date", "gYear": "date", "boolean": "boolean"}

// datatype is what a data property holds, and the values it allows.
func (r *owlReader) datatype(s rdf.Term) (string, []string) {
	t, _ := r.g.Value(s, rdf.I(rdf.RDFS+"range"))
	if name, ours := strings.CutPrefix(t.Value, DATATYPE); ours && slices.Contains(datatypes, name) {
		return name, nil
	}
	if head, ok := r.g.Value(t, rdf.I(rdf.OWL+"oneOf")); ok {
		var values []string
		for _, v := range r.g.ReadList(head) {
			values = append(values, v.Value)
		}
		return "enum", values
	}
	return cmp.Or(readAs[strings.TrimPrefix(t.Value, rdf.XSD)], "string"), nil
}

// What to do with a class or a property of another ontology.
const (
	Same  = "same"  // it is one that is here already
	Added = "new"   // it is added
	Left  = "leave" // it stays out
)

// Match says what becomes of one class or property of another ontology, and why.
type Match struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"` // class or property
	Label     string   `json:"label"`
	Of        string   `json:"of"` // the class above it, or what a property joins
	Do        string   `json:"do"`
	Here      string   `json:"here"` // the id of the one it is the same as
	HereLabel string   `json:"here_label"`
	Why       string   `json:"why"`
	Like      string   `json:"like"` // one here with a similar name, for a person to look at
	LikeLabel string   `json:"like_label"`
	Renamed   string   `json:"renamed"` // the label it gets, when its own is taken
	Warnings  []string `json:"warnings"`
	Entities  int      `json:"entities"`
	Facts     int      `json:"facts"`
	Chosen    bool     `json:"chosen"`
}

// Matching is what becomes of every class and property of another ontology.
type Matching struct {
	Items       []*Match
	here, there *Ontology
	from        string
	by          map[string]*Match
	taken       map[string]bool
}

// likeEnough is how alike two names are for a person to look at them.
const likeEnough = 0.84

// MatchWith matches the classes and properties of another ontology with those of this one: by id, by name, and by what
// somebody chose, which maps ids there to an id here, to Added or to Left. from is the name of the other one, which
// tells two different things of the same name apart.
func (o *Ontology) MatchWith(there *Ontology, choices map[string]string, from string) (*Matching, error) {
	m := &Matching{here: o, there: there, from: from, by: map[string]*Match{}, taken: map[string]bool{}}
	for id, as := range choices {
		el, to := there.Get(id), o.Get(as)
		switch {
		case el == nil:
			return nil, fault.NotFound("the other ontology has no class or property %s", id)
		case as == Added || as == Left:
		case to == nil || *to.common().Status != "accepted" || to.isClass() != el.isClass():
			return nil, fault.Invalid("“%s” cannot be the same as %s, which is not in use here", *el.common().Label,
				o.LabelOf(as))
		}
	}
	for _, c := range there.parentsFirst() {
		m.class(c, choices[c.ID])
	}
	for _, p := range there.ActiveProperties("") {
		if err := m.property(p, choices[p.ID]); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// parentsFirst lists the active classes, each after the one above it.
func (o *Ontology) parentsFirst() []*ClassDef {
	out := o.ActiveClasses()
	depth := map[string]int{}
	for _, c := range out {
		depth[c.ID] = len(o.Ancestors(c.ID))
	}
	slices.SortStableFunc(out, func(a, b *ClassDef) int { return cmp.Compare(depth[a.ID], depth[b.ID]) })
	return out
}

// put adds the match of an element.
func (m *Matching) put(x *Match) *Match {
	x.Warnings = []string{}
	m.Items = append(m.Items, x)
	m.by[x.ID] = x
	return x
}

// same says that an element is one that is here.
func (m *Matching) same(x *Match, here Element, why string) {
	c := here.common()
	x.Do, x.Here, x.HereLabel, x.Why = Same, *c.ID, *c.Label, why
	m.taken[*c.ID] = true
}

// class matches one class. The one above it is matched already.
func (m *Matching) class(c *ClassDef, choice string) {
	x := m.put(&Match{ID: c.ID, Kind: "class", Label: c.Label, Of: m.there.LabelOf(basic.Deref(c.Parent)), Do: Added,
		Chosen: choice != ""})
	byName := m.classNamed(c)
	own := m.here.Classes[c.ID]
	switch {
	case choice == Left:
		x.Do, x.Why = Left, "You left it out."
	case choice != "" && choice != Added:
		m.same(x, m.here.Classes[choice], "You said so.")
	case choice == "" && own != nil && own.Status == "accepted" && !m.taken[own.ID]:
		m.same(x, own, "It is the same class, from a copy or an export.")
	case choice == "" && byName != nil && !m.taken[byName.ID]:
		why := "It has the same name."
		if textutil.NormLabel(byName.Label) != textutil.NormLabel(c.Label) {
			why = fmt.Sprintf("“%s” and “%s” share a name.", c.Label, byName.Label)
		}
		m.same(x, byName, why)
	default:
		x.Renamed = m.free(c.Label, func(l string) bool { return m.here.dupLabel(l, "") != nil || m.added(l) })
		m.like(x, byName)
	}
}

// added tells whether a class that is added has a label.
func (m *Matching) added(label string) bool {
	n := textutil.NormLabel(label)
	return slices.ContainsFunc(m.Items, func(x *Match) bool {
		return x.Kind == "class" && x.Do == Added && x.Why != "" && textutil.NormLabel(x.label()) == n
	})
}

// label is the label an added element gets.
func (x *Match) label() string { return cmp.Or(x.Renamed, x.Label) }

// free is empty when a label is free, else the label with the name of the other ontology behind it.
func (m *Matching) free(label string, taken func(string) bool) string {
	if !taken(label) {
		return ""
	}
	out := fmt.Sprintf("%s (%s)", label, m.from)
	for i := 2; taken(out); i++ {
		out = fmt.Sprintf("%s (%s %d)", label, m.from, i)
	}
	return out
}

// like points at a class here that may be the same after all.
func (m *Matching) like(x *Match, byName *ClassDef) {
	x.Why = "Nothing here has its name."
	if byName != nil {
		x.Like, x.LikeLabel, x.Why = byName.ID, byName.Label, "Another class has its name."
		return
	}
	best := likeEnough
	for _, h := range m.here.ActiveClasses() {
		if s := textutil.Similarity(strings.ToLower(x.Label), strings.ToLower(h.Label)); s >= best && !m.taken[h.ID] {
			best, x.Like, x.LikeLabel, x.Why = s, h.ID, h.Label, "One here has nearly its name."
		}
	}
}

// To is the id that an element has here after the merge, empty for one that stays out. It answers for the elements that
// are added once Ops has given them their ids.
func (m *Matching) To(id string) string {
	x := m.by[id]
	if x == nil || x.Do == Left {
		return ""
	}
	return x.Here
}

// anchor is the class here that a class is, or the nearest one above it that is here.
func (m *Matching) anchor(id string) (class string, itself bool) {
	for i, c := range append([]string{id}, m.there.Ancestors(id)...) {
		if x := m.by[c]; x != nil && x.Do == Same {
			return x.Here, i == 0
		}
	}
	return "", false
}

// property matches one property. The classes are matched already.
func (m *Matching) property(p *PropertyDef, choice string) error {
	x := m.put(&Match{ID: p.ID, Kind: "property", Label: p.Label, Of: m.there.joins(p), Do: Added,
		Chosen: choice != ""})
	if end := m.missing(p); end != "" && choice != Left {
		x.Do, x.Why = Left, fmt.Sprintf("“%s” is left out.", m.there.LabelOf(end))
		return nil
	}
	own, byName := m.itself(p), m.named(p)
	switch {
	case choice == Left:
		x.Do, x.Why = Left, "You left it out."
		return nil
	case choice != "" && choice != Added:
		h := m.here.Properties[choice]
		if h.Kind != p.Kind {
			return fault.Invalid("“%s” and “%s” cannot be one: one is a link and the other holds a plain value",
				p.Label, h.Label)
		}
		m.same(x, h, "You said so.")
	case choice == "" && own != nil:
		m.same(x, own, "It is the same property, from a copy or an export.")
	case choice == "" && byName != nil && !m.taken[byName.ID]:
		m.same(x, byName, "It has the same name and starts from the same class.")
	default:
		m.newProperty(x, p, byName)
		return nil
	}
	m.differ(x, p, m.here.Properties[x.Here])
	return nil
}

// itself is a property here with the id of one there, from a copy or an export. It is nil when it cannot be the same.
func (m *Matching) itself(p *PropertyDef) *PropertyDef {
	own := m.here.Properties[p.ID]
	if own == nil || own.Status != "accepted" || own.Kind != p.Kind || m.taken[own.ID] {
		return nil
	}
	return own
}

// missing is a class that a property joins and that does not come along, empty when all do.
func (m *Matching) missing(p *PropertyDef) string {
	for _, end := range m.there.ends(p) {
		if m.by[end] == nil || m.by[end].Do == Left {
			return end
		}
	}
	return ""
}

// newProperty says that a property comes in as a new one, with a free name. like is one here of the same name.
func (m *Matching) newProperty(x *Match, p, like *PropertyDef) {
	x.Why = "Nothing here has its name."
	if like != nil {
		x.Like, x.LikeLabel, x.Why = like.ID, m.here.joined(like), "Another property has its name."
	}
	if at, itself := m.anchor(p.Domain); itself {
		x.Renamed = m.free(p.Label, func(l string) bool { return m.here.hasProperty(l, p.Kind, at) })
	}
}

// classNamed finds the class here that has the label of a class there, or one of its aliases.
func (m *Matching) classNamed(c *ClassDef) *ClassDef {
	for _, name := range append([]string{c.Label}, c.Aliases...) {
		if h := m.here.FindClass(name); h != nil {
			return h
		}
	}
	return nil
}

// ends are the classes that a property joins.
func (o *Ontology) ends(p *PropertyDef) []string {
	if p.Kind == "object" {
		return []string{p.Domain, p.Range}
	}
	return []string{p.Domain}
}

// joins says what a property starts from and what it points to or holds.
func (o *Ontology) joins(p *PropertyDef) string {
	return o.LabelOf(p.Domain) + " → " + o.LabelOf(p.Range)
}

// joined is the label of a property with what it joins.
func (o *Ontology) joined(p *PropertyDef) string {
	return p.Label + ", " + o.joins(p)
}

// named is a property here that has the name of another one and starts from the same class or one above it.
func (m *Matching) named(p *PropertyDef) *PropertyDef {
	at, _ := m.anchor(p.Domain)
	names := map[string]bool{textutil.NormLabel(p.Label): true}
	for _, a := range p.Aliases {
		names[textutil.NormLabel(a)] = true
	}
	var found *PropertyDef
	for _, h := range m.here.ActiveProperties(p.Kind) {
		if !m.here.IsA(at, h.Domain) || !slices.ContainsFunc(append([]string{h.Label}, h.Aliases...),
			func(l string) bool { return names[textutil.NormLabel(l)] }) {
			continue
		}
		if found == nil || m.here.IsA(h.Domain, found.Domain) {
			found = h
		}
	}
	return found
}

// differ warns of what two properties that become one do not agree on. The one here stays as it is.
func (m *Matching) differ(x *Match, p, h *PropertyDef) {
	if p.Cardinality != h.Cardinality {
		many := map[string]string{"one": "one value", "many": "many values"}
		x.Warnings = append(x.Warnings, fmt.Sprintf("It holds %s here and %s there. It stays as it is here.",
			many[h.Cardinality], many[p.Cardinality]))
	}
	if p.Kind == "data" && p.Range != h.Range {
		x.Warnings = append(x.Warnings, fmt.Sprintf("Its type is %s here and %s there. Values that do not fit wait "+
			"for you.", h.Range, p.Range))
	}
	if p.Kind == "object" {
		if at, _ := m.anchor(p.Range); !m.here.IsA(at, h.Range) {
			x.Warnings = append(x.Warnings, fmt.Sprintf("It points to “%s” here and to “%s” there. "+
				"Facts that do not fit wait for you.", m.here.LabelOf(h.Range), m.there.LabelOf(p.Range)))
		}
	}
}

// Ops are the changes that bring the other ontology in. They give the added elements their ids, which are the ones
// they have there unless those are taken. Classes and properties that are here keep what they say and learn the other
// names.
func (m *Matching) Ops(ctx context.Context) []Op {
	var first, last []Op
	for _, x := range m.Items {
		if x.Do == Added && x.Here == "" {
			x.Here = x.ID
			if m.here.Get(x.ID) != nil || strings.ContainsFunc(x.ID, rdf.NotInID) {
				x.Here = textutil.NewIDIn(ctx, map[string]string{"class": "cls", "property": "prp"}[x.Kind])
			}
		}
	}
	for _, x := range m.Items {
		el := m.there.Get(x.ID)
		switch {
		case x.Do == Same:
			first = append(first, m.learn(el, m.here.Get(x.Here))...)
		case x.Do == Added && el.isClass():
			add, more := m.addClass(x, el.(*ClassDef))
			first, last = append(first, add), append(last, more...)
		case x.Do == Added:
			p := el.(*PropertyDef)
			first = append(first, m.addProperty(x, p))
			if p.GoodFor > 0 {
				last = append(last, Op{"op": "set_good_for", "target": x.Here, "days": p.GoodFor})
			}
			last = append(last, m.leaving(x, p.PhaseOut)...)
		}
	}
	return append(first, last...)
}

// learn gives an element that is here the names of the same one there, a definition when it has none, and the values
// that a property allows there.
func (m *Matching) learn(there, here Element) []Op {
	t, h := there.common(), here.common()
	var ops []Op
	names := append(cloneStrings(*h.Aliases), *h.Label)
	for _, n := range append([]string{*t.Label}, *t.Aliases...) {
		other := here.isClass() && m.here.FindClass(n) != nil
		if !other && !anyNorm(names, textutil.NormLabel(n)) {
			names = append(names, n)
			ops = append(ops, Op{"op": "add_alias", "target": *h.ID, "alias": n})
		}
	}
	if *h.Definition == "" && *t.Definition != "" {
		ops = append(ops, Op{"op": "set_definition", "target": *h.ID, "definition": *t.Definition})
	}
	p, isProp := here.(*PropertyDef)
	if !isProp || p.Range != "enum" || len(p.EnumValues) == 0 {
		return ops
	}
	values := cloneStrings(p.EnumValues)
	for _, v := range there.(*PropertyDef).EnumValues {
		if !Allows("enum", values, v) {
			values = append(values, v)
		}
	}
	if len(values) > len(p.EnumValues) {
		ops = append(ops, Op{"op": "set_domain_range", "target": p.ID, "enum_values": basic.Anys(values)})
	}
	return ops
}

// addClass is the op that adds a class, and those that follow once every class and property is there.
func (m *Matching) addClass(x *Match, c *ClassDef) (add Op, more []Op) {
	add = Op{"op": "add_class", "id": x.Here, "label": x.label()}
	setStr(add, "definition", c.Definition)
	setList(add, "aliases", c.Aliases)
	setList(add, "examples", c.Examples)
	setStr(add, "valid_from", basic.Deref(c.ValidFrom))
	setStr(add, "valid_to", basic.Deref(c.ValidTo))
	for _, a := range m.there.Ancestors(c.ID) {
		if to := m.To(a); to != "" {
			add["parent"] = to
			break
		}
	}
	if key := m.To(basic.Deref(c.Key)); key != "" {
		more = append(more, Op{"op": "set_key", "target": x.Here, "property": key})
	}
	if c.Fixed {
		more = append(more, Op{"op": "set_fixed", "target": x.Here})
	}
	more = append(more, m.leaving(x, c.PhaseOut)...)
	for _, d := range c.DisjointWith {
		if to := m.To(d); to != "" && (m.by[d].Do == Same || c.ID < d) {
			more = append(more, Op{"op": "set_disjoint", "a": x.Here, "b": to})
		}
	}
	return add, more
}

// leaving is the op that marks an added element as being phased out when it is there, none for one that stays.
func (m *Matching) leaving(x *Match, l *PhaseOut) []Op {
	if l == nil {
		return nil
	}
	op := Op{"op": "phase_out", "target": x.Here, "reason": l.Reason}
	setStr(op, "until", l.Until)
	setStr(op, "use", m.To(m.there.Successor(x.ID)))
	return []Op{op}
}

// addProperty is the op that adds a property.
func (m *Matching) addProperty(x *Match, p *PropertyDef) Op {
	op := Op{"op": "add_property", "id": x.Here, "label": x.label(), "kind": p.Kind, "domain": m.To(p.Domain),
		"range": p.Range, "cardinality": p.Cardinality}
	if p.Kind == "object" {
		op["range"] = m.To(p.Range)
	}
	setStr(op, "definition", p.Definition)
	setList(op, "aliases", p.Aliases)
	setList(op, "enum_values", p.EnumValues)
	setStr(op, "unit", basic.Deref(p.Unit))
	setStr(op, "inverse", m.To(basic.Deref(p.Inverse)))
	setStr(op, "valid_from", basic.Deref(p.ValidFrom))
	setStr(op, "valid_to", basic.Deref(p.ValidTo))
	return op
}

// Cut is a part of an ontology that can stand on its own: the classes that were asked for with everything below them,
// and what those need. Goes has the classes and properties that belong to the part alone, and Shared those that it only
// refers to.
type Cut struct {
	Part   *Ontology
	Goes   map[string]bool
	Shared map[string]bool
}

// CutOut cuts some classes out, with everything below them and the properties that start from any of them. extra are
// classes and properties outside of it that the entities and facts of the part use. The classes above each and those
// that a property points to come along as shared.
func (o *Ontology) CutOut(classes, extra []string) (*Cut, error) {
	c := &Cut{Part: New(), Goes: map[string]bool{}, Shared: map[string]bool{}}
	for _, id := range classes {
		if el := o.Classes[id]; el == nil || el.Status != "accepted" {
			return nil, fault.NotFound("there is no class %s in use", id)
		}
		for _, d := range append([]string{id}, o.Descendants(id)...) {
			if o.Classes[d].Status == "accepted" {
				c.Goes[d] = true
			}
		}
	}
	props := map[string]bool{}
	for _, p := range o.ActiveProperties("") {
		if c.Goes[p.Domain] {
			c.Goes[p.ID], props[p.ID] = true, true
		}
	}
	need := slices.Sorted(maps.Keys(c.Goes))
	for _, id := range extra {
		if p := o.Properties[id]; p != nil && p.Status == "accepted" {
			props[id] = true
		}
		need = append(need, id)
	}
	for id := range props {
		need = append(need, o.ends(o.Properties[id])...)
	}
	c.share(o, need)
	c.fill(o)
	return c, nil
}

// share marks what the part needs and does not take: it is in both ontologies afterwards.
func (c *Cut) share(o *Ontology, need []string) {
	for _, id := range need {
		for _, k := range append([]string{id}, o.Ancestors(id)...) {
			if el := o.Get(k); el != nil && *el.common().Status == "accepted" && !c.Goes[k] {
				c.Shared[k] = true
			}
		}
	}
}

// fill copies the classes and properties of the part. What they say about others that did not come along goes.
func (c *Cut) fill(o *Ontology) {
	in := func(id string) bool { return c.Goes[id] || c.Shared[id] }
	for _, k := range o.ClassList() {
		if !in(k.ID) {
			continue
		}
		k = k.clone()
		k.DisjointWith = slices.DeleteFunc(k.DisjointWith, func(d string) bool { return !in(d) })
		if !in(basic.Deref(k.Key)) {
			k.Key = nil
		}
		c.Part.setClass(k)
	}
	for _, p := range o.PropertyList() {
		if !in(p.ID) {
			continue
		}
		p = p.clone()
		if !in(basic.Deref(p.Inverse)) {
			p.Inverse = nil
		}
		c.Part.setProperty(p)
	}
}
