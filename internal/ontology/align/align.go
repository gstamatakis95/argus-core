// Package align aligns the learned ontology to standard vocabularies: the shipped vocabularies, the offline matcher,
// the alignments table with people's decisions, the mapping exports the registry plugs in, and AlignService.
//
// A vocabulary is a flat list of terms (classes and properties) read from a compact gzip JSON file. schema.org
// and FIBO ship embedded in the binary (data/NOTICE.md gives their sources and licences). Any other vocabulary
// in the same format can be put in the folder that vocabularies of argus.yaml names, so matching needs no network.
package align

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"

	"connectrpc.com/connect"

	alignv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/align/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/align/v1/alignv1connect"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

//go:embed data/*.json.gz
var shipped embed.FS

// Term is one class or property of a standard vocabulary.
type Term struct {
	ID      string
	IRI     string
	Vocab   string
	Kind    string
	Label   string
	Comment string
	Parents []string
	Domains []string
	Ranges  []string
	Alt     []string
}

// TermBrief is the short form of a term the API returns.
type TermBrief struct {
	ID      string `json:"id"`
	IRI     string `json:"iri"`
	Vocab   string `json:"vocab"`
	Kind    string `json:"kind"`
	Label   string `json:"label"`
	Comment string `json:"comment"`
}

// Brief returns the short form of a term.
func (t *Term) Brief() TermBrief {
	return TermBrief{ID: t.ID, IRI: t.IRI, Vocab: t.Vocab, Kind: t.Kind, Label: t.Label, Comment: t.Comment}
}

// Vocabulary is one standard vocabulary: its metadata and its terms in file order.
type Vocabulary struct {
	ID       string
	Name     string
	Version  string
	License  string
	Homepage string
	About    string
	Prefixes map[string]string
	Terms    map[string]*Term
	Order    []string
}

// VocabMeta is what the API says about a vocabulary.
type VocabMeta struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Version    string `json:"version"`
	License    string `json:"license"`
	Homepage   string `json:"homepage"`
	About      string `json:"about"`
	Classes    int    `json:"classes"`
	Properties int    `json:"properties"`
}

// newVocabulary makes an empty vocabulary.
func newVocabulary(id, name, version, license, homepage, about string, prefixes map[string]string) *Vocabulary {
	if prefixes == nil {
		prefixes = map[string]string{}
	}
	return &Vocabulary{ID: id, Name: name, Version: version, License: license, Homepage: homepage, About: about,
		Prefixes: prefixes, Terms: map[string]*Term{}}
}

// Add stores a term, keeping its position when the id is already there.
func (v *Vocabulary) Add(t *Term) {
	if _, ok := v.Terms[t.ID]; !ok {
		v.Order = append(v.Order, t.ID)
	}
	v.Terms[t.ID] = t
}

// List returns the terms in file order.
func (v *Vocabulary) List() []*Term {
	out := make([]*Term, len(v.Order))
	for i, id := range v.Order {
		out[i] = v.Terms[id]
	}
	return out
}

// Meta returns the metadata and the term counts.
func (v *Vocabulary) Meta() VocabMeta {
	n := 0
	for _, t := range v.Terms {
		if t.Kind == "class" {
			n++
		}
	}
	return VocabMeta{ID: v.ID, Name: v.Name, Version: v.Version, License: v.License, Homepage: v.Homepage,
		About: v.About, Classes: n, Properties: len(v.Terms) - n}
}

// Ancestors returns the ancestors of a term, nearest first, breadth first, following every parent.
func (v *Vocabulary) Ancestors(tid string, limit int) []string {
	out := []string{}
	queue := []string{tid}
	seen := map[string]bool{tid: true}
	for len(queue) > 0 && len(out) < limit {
		t := v.Terms[queue[0]]
		queue = queue[1:]
		if t == nil {
			continue
		}
		for _, p := range t.Parents {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
				queue = append(queue, p)
			}
		}
	}
	return out
}

// Path is one chain from the root down to the term, following first parents (what a breadcrumb shows).
func (v *Vocabulary) Path(tid string) []string {
	var out []string
	seen := map[string]bool{}
	for cur := tid; cur != "" && !seen[cur]; {
		seen[cur] = true
		out = append(out, cur)
		t := v.Terms[cur]
		cur = ""
		if t != nil && len(t.Parents) > 0 {
			cur = t.Parents[0]
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// Registry is every vocabulary known: the general one (schema) first, then by id.
type Registry struct {
	Order []string
	ByID  map[string]*Vocabulary
}

// newRegistry orders vocabularies: schema first, then by id, a later one with the same id replaces an earlier one.
func newRegistry(vs ...*Vocabulary) *Registry {
	sorted := append([]*Vocabulary(nil), vs...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i].ID != "schema", sorted[j].ID != "schema"
		if a != b {
			return !a
		}
		return sorted[i].ID < sorted[j].ID
	})
	r := &Registry{ByID: map[string]*Vocabulary{}}
	for _, v := range sorted {
		if _, ok := r.ByID[v.ID]; !ok {
			r.Order = append(r.Order, v.ID)
		}
		r.ByID[v.ID] = v
	}
	return r
}

// List returns the vocabularies in order.
func (r *Registry) List() []*Vocabulary {
	out := make([]*Vocabulary, len(r.Order))
	for i, id := range r.Order {
		out[i] = r.ByID[id]
	}
	return out
}

// Find returns a term of any vocabulary by id, nil when none has it.
func (r *Registry) Find(id string) *Term {
	for _, vid := range r.Order {
		if t, ok := r.ByID[vid].Terms[id]; ok {
			return t
		}
	}
	return nil
}

// fileTerm is one term as the gzip JSON format writes it.
type fileTerm struct {
	ID  string   `json:"id"`
	IRI string   `json:"iri"`
	K   string   `json:"k"`
	L   string   `json:"l"`
	D   string   `json:"d,omitempty"`
	Sup []string `json:"sup,omitempty"`
	Dom []string `json:"dom,omitempty"`
	Rng []string `json:"rng,omitempty"`
	Alt []string `json:"alt,omitempty"`
}

// fileVocab is a vocabulary as the gzip JSON format writes it.
type fileVocab struct {
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	Version  string            `json:"version"`
	License  string            `json:"license"`
	Homepage string            `json:"homepage"`
	About    string            `json:"about"`
	Prefixes map[string]string `json:"prefixes"`
	Terms    []fileTerm        `json:"terms"`
}

// Read reads a vocabulary from gzip JSON.
func Read(r io.Reader) (*Vocabulary, error) {
	z, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	defer func() { _ = z.Close() }()
	var d fileVocab
	if err := json.NewDecoder(z).Decode(&d); err != nil {
		return nil, err
	}
	v := newVocabulary(d.ID, d.Name, d.Version, d.License, d.Homepage, d.About, d.Prefixes)
	for _, r := range d.Terms {
		kind := "property"
		if r.K == "c" {
			kind = "class"
		}
		v.Add(&Term{ID: r.ID, IRI: r.IRI, Vocab: v.ID, Kind: kind, Label: r.L, Comment: r.D, Parents: r.Sup,
			Domains: r.Dom, Ranges: r.Rng, Alt: r.Alt})
	}
	return v, nil
}

// loadFile reads a vocabulary file.
func loadFile(path string) (*Vocabulary, error) {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return Read(f)
}

var (
	shippedOnce sync.Once
	shippedVs   []*Vocabulary
	errShipped  error
	regMu       sync.Mutex
	regStamp    string
	regCache    *Registry
)

// Shipped returns the vocabularies embedded in the binary (schema.org and FIBO).
func Shipped() ([]*Vocabulary, error) {
	shippedOnce.Do(func() {
		names, err := shipped.ReadDir("data")
		if err != nil {
			errShipped = err
			return
		}
		for _, n := range names {
			f, err := shipped.Open("data/" + n.Name())
			if err != nil {
				errShipped = err
				return
			}
			v, err := Read(f)
			_ = f.Close()
			if err != nil {
				errShipped = fmt.Errorf("%s: %w", n.Name(), err)
				return
			}
			shippedVs = append(shippedVs, v)
		}
	})
	return shippedVs, errShipped
}

// folder is where an operator puts more vocabularies, none when empty.
var folder atomic.Pointer[string]

// UseFolder makes Vocabularies read the ones an operator keeps in a folder too.
func UseFolder(dir string) { folder.Store(&dir) }

// added lists the files of the operator's vocabularies.
func added() []string {
	dir := folder.Load()
	if dir == nil || *dir == "" {
		return nil
	}
	files, _ := filepath.Glob(filepath.Join(*dir, "*.json.gz"))
	sort.Strings(files)
	return files
}

// Vocabularies returns every vocabulary: the shipped ones and the operator's, reloaded when a file changes.
func Vocabularies() (*Registry, error) {
	vs, err := Shipped()
	if err != nil {
		return nil, err
	}
	files := added()
	var stamp strings.Builder
	for _, f := range files {
		if st, err := os.Stat(f); err == nil {
			fmt.Fprintf(&stamp, "%s@%d\n", f, st.ModTime().UnixNano())
		}
	}
	regMu.Lock()
	defer regMu.Unlock()
	if regCache != nil && regStamp == stamp.String() {
		return regCache, nil
	}
	all := append([]*Vocabulary(nil), vs...)
	for _, f := range files {
		v, err := loadFile(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		all = append(all, v)
	}
	regCache, regStamp = newRegistry(all...), stamp.String()
	return regCache, nil
}

// The access actions of AlignService: reads are ontology.read. Refreshing, deciding and bulk accepting are
// schema-level decisions, ontology.edit (the steward role).

// init registers the actions of the service's procedures.
func init() {
	r, e := access.OntologyRead, access.OntologyEdit
	access.Register(map[string]string{
		alignv1connect.AlignServiceViewProcedure:             r,
		alignv1connect.AlignServiceSearchTermsProcedure:      r,
		alignv1connect.AlignServiceGetTermProcedure:          r,
		alignv1connect.AlignServiceListVocabulariesProcedure: r,
		alignv1connect.AlignServiceMappingsProcedure:         r,
		alignv1connect.AlignServiceRefreshProcedure:          e,
		alignv1connect.AlignServiceDecideProcedure:           e,
		alignv1connect.AlignServiceBulkAcceptProcedure:       e,
	})
}

// Taking parts of a standard over: the properties and kinds that a matched standard class has, which of them the
// ontology has already, and the ontology ops and decisions that add the rest. The ops go through the review domain, so
// this file only plans them.

// datatypeOf is the datatype that holds the values of a standard term. Text is the last resort, so it is not listed.
var datatypeOf = map[string]string{
	"schema:Boolean": "boolean", "schema:Integer": "integer", "schema:Number": "number", "schema:Float": "number",
	"schema:Date": "date", "schema:DateTime": "date", "schema:MonetaryAmount": "money",
	"cmns-dt:Date": "date", "cmns-dt:DateTime": "date", "cmns-dt:ExplicitDate": "date",
	"cmns-dt:CombinedDateTime": "date", "fibo-fnd-acc-cur:MonetaryAmount": "money",
	"fibo-fnd-acc-cur:AmountOfMoney": "money", "fibo-fnd-acc-cur:MonetaryPrice": "money",
}

// Offer is one property or kind that the standard class has. Have is ours that is matched to it. Like is ours that goes
// by the same name and is not matched, so taking the offer matches it and adds nothing.
type Offer struct {
	TermBrief
	Name       string   `json:"name"`
	From       *TermRef `json:"from"`
	Range      string   `json:"range,omitempty"`
	RangeLabel string   `json:"range_label,omitempty"`
	Have       *ref     `json:"have"`
	Like       *ref     `json:"like"`
}

// Offers is what a standard class has to offer to the class of ours that is matched to it.
type Offers struct {
	Term       string  `json:"term"`
	Properties []Offer `json:"properties"`
	Kinds      []Offer `json:"kinds"`
}

// match is an element of ours that is matched to a standard term.
type match struct {
	id       string
	relation string
}

// offering is what finding offers needs to know: our class, its standard term and what is matched already. on is the
// class with those it is a kind of, whose properties it has too.
type offering struct {
	o       *registry.Ontology
	voc     *Vocabulary
	class   *registry.ClassDef
	term    *Term
	on      []string
	matched map[string][]match
	taken   map[string]bool
}

// offering reads the match of a class. The term is nil when none is accepted.
func (a *Aligner) offering(ctx context.Context, id, vocab string) (*offering, error) {
	o, err := a.Onto.Ontology(ctx)
	if err != nil {
		return nil, err
	}
	reg, err := Vocabularies()
	if err != nil {
		return nil, err
	}
	voc := reg.ByID[vocab]
	if voc == nil {
		return nil, fault.Invalid("%s", "unknown vocabulary "+vocab)
	}
	c := o.Classes[id]
	if c == nil || c.Status != "accepted" {
		return nil, fault.Missing(id)
	}
	slots, err := a.slots(ctx, o, reg)
	if err != nil {
		return nil, err
	}
	of := &offering{o: o, voc: voc, class: c, on: append([]string{id}, o.Ancestors(id)...),
		matched: map[string][]match{}, taken: map[string]bool{}}
	for _, el := range elements(o) {
		_, _, eid := elementInfo(el)
		if acc := slots[eid].ByID[vocab].Accepted; acc != nil {
			of.matched[acc.Term] = append(of.matched[acc.Term], match{id: eid, relation: acc.Relation})
			of.taken[eid] = true
		}
	}
	if acc := slots[id].ByID[vocab].Accepted; acc != nil {
		of.term = voc.Terms[acc.Term]
	}
	return of, nil
}

// Offers lists the properties and kinds of the standard class that a class of ours is matched to. The properties of the
// class itself come first, then those it inherits, the nearest first. Without an accepted match there are none.
func (a *Aligner) Offers(ctx context.Context, id, vocab string) (*Offers, error) {
	of, err := a.offering(ctx, id, vocab)
	if err != nil {
		return nil, err
	}
	out := &Offers{Properties: []Offer{}, Kinds: []Offer{}}
	if of.term == nil {
		return out, nil
	}
	out.Term = of.term.ID
	seen := map[string]bool{}
	for _, from := range append([]string{of.term.ID}, of.voc.Ancestors(of.term.ID, 40)...) {
		var some []Offer
		for _, t := range of.voc.List() {
			if t.Kind == "property" && !seen[t.ID] && slices.Contains(t.Domains, from) {
				seen[t.ID] = true
				some = append(some, of.property(t, from))
			}
		}
		out.Properties = append(out.Properties, byName(some)...)
	}
	for _, t := range of.voc.List() {
		if t.Kind == "class" && slices.Contains(t.Parents, of.term.ID) && !schemaDatatypes[t.ID] {
			out.Kinds = append(out.Kinds, of.kind(t))
		}
	}
	byName(out.Kinds)
	return out, nil
}

// byName sorts offers by their name.
func byName(xs []Offer) []Offer {
	slices.SortStableFunc(xs, func(x, y Offer) int { return strings.Compare(x.Name, y.Name) })
	return xs
}

// property is the offer of a property that a standard class declares.
func (of *offering) property(t *Term, from string) Offer {
	out := Offer{TermBrief: t.Brief(), Name: spoken(t.Label), Have: of.have(t)}
	if from != of.term.ID {
		out.From = &refs(of.voc, []string{from})[0]
	}
	out.Range = of.rangeOf(t)
	out.RangeLabel = out.Range
	if c := of.o.Classes[out.Range]; c != nil {
		out.RangeLabel = c.Label
	}
	if out.Have == nil {
		out.Like = of.sameProperty(out.Name)
	}
	return out
}

// kind is the offer of a class right under the standard class.
func (of *offering) kind(t *Term) Offer {
	out := Offer{TermBrief: t.Brief(), Name: spoken(t.Label), Have: of.have(t)}
	if first := []rune(of.class.Label); len(first) > 0 && unicode.IsUpper(first[0]) {
		out.Name = capital(out.Name)
	}
	if out.Have != nil {
		return out
	}
	for _, c := range of.o.ActiveClasses() {
		if !of.taken[c.ID] && c.ID != of.class.ID && goesBy(out.Name, c.Label, c.Aliases) {
			out.Like = &ref{ID: &c.ID, Label: c.Label}
			break
		}
	}
	return out
}

// have is the element of ours that is matched to a term, nil when none is. A property counts when our class has it.
func (of *offering) have(t *Term) *ref {
	for _, m := range of.matched[t.ID] {
		if p := of.o.Properties[m.id]; p != nil && !slices.Contains(of.on, p.Domain) {
			continue
		}
		_, label, _ := elementInfo(of.o.Get(m.id))
		return &ref{ID: &m.id, Label: label}
	}
	return nil
}

// sameProperty is an unmatched property that our class has or inherits and that goes by a name, nil when none does.
func (of *offering) sameProperty(name string) *ref {
	for _, p := range of.o.ActiveProperties("") {
		if slices.Contains(of.on, p.Domain) && !of.taken[p.ID] && goesBy(name, p.Label, p.Aliases) {
			return &ref{ID: &p.ID, Label: p.Label}
		}
	}
	return nil
}

// goesBy tells whether a label or one of the aliases is a name.
func goesBy(name, label string, aliases []string) bool {
	want := textutil.NormLabel(name)
	return textutil.NormLabel(spoken(label)) == want || slices.ContainsFunc(aliasesOf(aliases), func(a string) bool {
		return textutil.NormLabel(spoken(a)) == want
	})
}

// rangeOf is what a property taken over should hold: a class of ours that is the same as one of its ranges, or nearly,
// else the datatype that fits, else text.
func (of *offering) rangeOf(t *Term) string {
	for _, rel := range []string{"exactMatch", "closeMatch"} {
		for _, r := range t.Ranges {
			for _, m := range of.matched[r] {
				if m.relation == rel {
					return m.id
				}
			}
		}
	}
	for _, r := range t.Ranges {
		if d := datatypeOf[r]; d != "" {
			return d
		}
	}
	return "string"
}

// spoken writes the name of a standard term as people say it: legalName is "legal name". Acronyms stay as they are.
func spoken(label string) string {
	rs := []rune(strings.ReplaceAll(label, "_", " "))
	var words []string
	start := 0
	for i := 1; i <= len(rs); i++ {
		if i < len(rs) && !breaks(rs, i) {
			continue
		}
		if w := strings.TrimSpace(string(rs[start:i])); w != "" {
			words = append(words, w)
		}
		start = i
	}
	for i, w := range words {
		if strings.ToUpper(w) != w || len([]rune(w)) == 1 {
			words[i] = strings.ToLower(w)
		}
	}
	return strings.Join(words, " ")
}

// breaks tells whether a new word begins at a place: after a space, at a capital after a small letter, and at the last
// capital of a run that a small letter follows.
func breaks(rs []rune, i int) bool {
	if unicode.IsSpace(rs[i-1]) {
		return true
	}
	if !unicode.IsUpper(rs[i]) {
		return false
	}
	return unicode.IsLower(rs[i-1]) || unicode.IsDigit(rs[i-1]) ||
		unicode.IsUpper(rs[i-1]) && i+1 < len(rs) && unicode.IsLower(rs[i+1])
}

// capital makes the first letter of a name a capital.
func capital(s string) string {
	rs := []rune(s)
	rs[0] = unicode.ToUpper(rs[0])
	return string(rs)
}

// Take asks for one offer. Label and Range replace the proposed ones when they are set.
type Take struct {
	Term  string `json:"term"`
	Label string `json:"label"`
	Range string `json:"range"`
}

// Taking is what taking offers over comes down to: the ops that add what is missing, and the matches to accept. The
// match of an op has its element's id.
type Taking struct {
	Ops     []registry.Op
	Matches []Decision
}

// Taking plans taking offers over. An offer that ours is matched to already is left out.
func (a *Aligner) Taking(ctx context.Context, id, vocab, by string, takes []Take) (*Taking, error) {
	offers, err := a.Offers(ctx, id, vocab)
	if err != nil {
		return nil, err
	}
	if offers.Term == "" {
		return nil, fault.Invalid("%s", "accept a match in "+vocab+" first, what can be taken over depends on it")
	}
	o, err := a.Onto.Ontology(ctx)
	if err != nil {
		return nil, err
	}
	all := map[string]Offer{}
	for _, x := range append(slices.Clone(offers.Properties), offers.Kinds...) {
		all[x.ID] = x
	}
	out := &Taking{}
	for _, t := range takes {
		x, ok := all[t.Term]
		if !ok {
			return nil, fault.Invalid("%s", t.Term+" is not a property or kind of "+offers.Term)
		}
		delete(all, t.Term)
		if x.Have != nil {
			continue
		}
		m := Decision{Vocab: vocab, Action: "accept", Term: x.ID, Relation: "closeMatch", By: by}
		if x.Like != nil {
			m.ElementID = *x.Like.ID
		} else {
			op := x.op(ctx, o, id, t)
			m.ElementID, _ = op["id"].(string)
			out.Ops = append(out.Ops, op)
			if x.Kind == "class" {
				m.Relation = "exactMatch"
			}
		}
		out.Matches = append(out.Matches, m)
	}
	return out, nil
}

// op is the op that adds an offer to our class. A property is matched as nearly the same, not as the same, because ours
// belongs to one class and the standard one may belong to more.
func (x Offer) op(ctx context.Context, o *registry.Ontology, classID string, t Take) registry.Op {
	name := cmp.Or(strings.TrimSpace(t.Label), x.Name)
	if x.Kind == "class" {
		return registry.Op{"op": "add_class", "id": textutil.NewIDIn(ctx, "cls"), "label": name, "parent": classID,
			"definition": x.Comment, "aliases": []any{}}
	}
	holds, kind := cmp.Or(t.Range, x.Range), "data"
	if o.Classes[holds] != nil {
		kind = "object"
	}
	return registry.Op{"op": "add_property", "id": textutil.NewIDIn(ctx, "prp"), "label": name, "kind": kind,
		"domain": classID, "range": holds, "cardinality": "many", "definition": x.Comment}
}

// Conversions from the domain's values to AlignService messages.

// i32 narrows a count for a message.
func i32(n int) int32 {
	return int32(n)
}

// vocabMsg converts vocabulary metadata.
func vocabMsg(m VocabMeta) *alignv1.Vocabulary {
	return &alignv1.Vocabulary{Id: m.ID, Name: m.Name, Version: m.Version, License: m.License,
		Homepage: m.Homepage, About: m.About, Classes: i32(m.Classes), Properties: i32(m.Properties)}
}

// termMsg converts a term.
func termMsg(t TermBrief) *alignv1.Term {
	return &alignv1.Term{Id: t.ID, Iri: t.IRI, Vocab: t.Vocab, Kind: t.Kind, Label: t.Label, Comment: t.Comment}
}

// slotTermMsg converts a row of a slot, nil stays nil.
func slotTermMsg(t *SlotTerm) *alignv1.SlotTerm {
	if t == nil {
		return nil
	}
	sig := map[string]float64{}
	for k, v := range t.Signals {
		if f, ok := v.(float64); ok {
			sig[k] = f
		}
	}
	return &alignv1.SlotTerm{Row: t.Row, Term: t.Term, Iri: t.IRI, Label: t.Label, Comment: t.Comment,
		Vocab: t.Vocab, Relation: t.Relation, Confidence: t.Confidence, Status: t.Status, Origin: t.Origin,
		Why: t.Why, Signals: sig, DecidedBy: t.DecidedBy, DecidedAt: t.DecidedAt, Note: t.Note}
}

// slotTermsMsg converts rows of a slot.
func slotTermsMsg(ts []SlotTerm) []*alignv1.SlotTerm {
	out := make([]*alignv1.SlotTerm, len(ts))
	for i := range ts {
		out[i] = slotTermMsg(&ts[i])
	}
	return out
}

// slotMsg converts a slot.
func slotMsg(s *Slot) *alignv1.Slot {
	out := &alignv1.Slot{State: s.State, Accepted: slotTermMsg(s.Accepted), Suggestion: slotTermMsg(s.Suggestion),
		Alternatives: slotTermsMsg(s.Alternatives), Rejected: slotTermsMsg(s.Rejected)}
	if s.NoMatch != nil {
		out.NoMatch = &alignv1.NoMatch{By: s.NoMatch.By, At: s.NoMatch.At, Note: s.NoMatch.Note}
	}
	return out
}

// refMsg converts a reference, nil stays nil.
func refMsg(r *ref) *alignv1.Ref {
	if r == nil {
		return nil
	}
	return &alignv1.Ref{Id: r.ID, Label: r.Label}
}

// baseMsg converts what classes and properties share.
func baseMsg(e ElementView) *alignv1.Element {
	out := &alignv1.Element{Id: e.ID, Kind: e.Kind, Label: e.Label, Definition: e.Definition, Aliases: e.Aliases,
		Locked: e.Locked, Review: e.Review, Unmatched: e.Unmatched, Slots: map[string]*alignv1.Slot{}}
	for _, k := range e.Slots.Order {
		out.Slots[k] = slotMsg(e.Slots.ByID[k])
	}
	return out
}

// elementMsg converts a class or property view.
func elementMsg(el any) *alignv1.Element {
	switch e := el.(type) {
	case classView:
		out := baseMsg(e.ElementView)
		out.Parent, out.Depth = refMsg(e.Parent), i32(e.Depth)
		return out
	case propertyView:
		out := baseMsg(e.ElementView)
		out.Domain, out.Range, out.Pkind = refMsg(e.Domain), refMsg(e.Range), e.PKind
		return out
	}
	return nil
}

// stateMsg converts the state of the last matching run, nil stays nil.
func stateMsg(s *State) *alignv1.State {
	if s == nil {
		return nil
	}
	return &alignv1.State{At: s.At, OntologyVersion: s.OntologyVersion, Embedder: s.Embedder,
		Suggestions: i32(s.Suggestions), Vocabularies: s.Vocabularies}
}

// viewMsg converts the Standards screen.
func viewMsg(v *View) *alignv1.ViewResponse {
	out := &alignv1.ViewResponse{State: stateMsg(v.State), Stale: i32(v.Stale), SuggestAt: v.SuggestAt,
		Counts: map[string]*alignv1.Counts{}}
	for _, m := range v.Vocabularies {
		out.Vocabularies = append(out.Vocabularies, vocabMsg(m))
	}
	for _, e := range v.Elements {
		out.Elements = append(out.Elements, elementMsg(e))
	}
	for vid, c := range v.Counts {
		cs := &alignv1.Counts{States: map[string]int32{}}
		for k, n := range c {
			cs.States[k] = i32(n)
		}
		out.Counts[vid] = cs
	}
	for _, r := range v.Relations {
		out.Relations = append(out.Relations, &alignv1.Relation{Id: r.ID, Help: r.Help})
	}
	return out
}

// refsMsg converts term references.
func refsMsg(rs []TermRef) []*alignv1.TermRef {
	out := make([]*alignv1.TermRef, len(rs))
	for i, r := range rs {
		out[i] = &alignv1.TermRef{Id: r.ID, Label: r.Label}
	}
	return out
}

// optI32 converts an optional count.
func optI32(n *int) *int32 {
	if n == nil {
		return nil
	}
	v := i32(*n)
	return &v
}

// termDetailMsg converts a term lookup.
func termDetailMsg(d *TermDetail) *alignv1.GetTermResponse {
	out := &alignv1.GetTermResponse{Term: termMsg(d.TermBrief), Path: refsMsg(d.Path), Parents: refsMsg(d.Parents),
		VocabName: d.VocabName, MoreProperties: optI32(d.MoreProperties),
		InheritedProperties: optI32(d.InheritedProperties), Children: optI32(d.Children)}
	if d.Properties != nil {
		out.Properties = refsMsg(*d.Properties)
	}
	if d.Domains != nil {
		out.Domains, out.Ranges = refsMsg(*d.Domains), refsMsg(*d.Ranges)
	}
	return out
}

// People's decisions on slots (accept, reject, no_match, reset, note), the bulk accept of strong suggestions, and the
// lookup of one standard term.

// Decision is one person's decision on a slot.
type Decision struct {
	ElementID string
	Vocab     string
	Action    string
	Term      string
	Relation  string
	By        string
	Note      string
}

// Decided is what a decision did.
type Decided struct {
	State    string `json:"state"`
	Term     string `json:"term,omitempty"`
	Relation string `json:"relation,omitempty"`
}

// decideCtx is a decision being written: the slot's filter and rows and the stamp of who decided when.
type decideCtx struct {
	d     Decision
	kind  string
	label string
	slot  expr.Expr
	rows  map[string]store.Row
	stamp store.Row
}

// undecided are the values that take a decision back.
var undecided = store.Row{"status": "suggested", "decided_by": nil, "decided_at": nil}

// checkDecision validates the element, vocabulary and relation.
func (a *Aligner) checkDecision(ctx context.Context, d Decision) (*decideCtx, *Registry, error) {
	o, err := a.Onto.Ontology(ctx)
	if err != nil {
		return nil, nil, err
	}
	reg, err := Vocabularies()
	if err != nil {
		return nil, nil, err
	}
	el := o.Get(d.ElementID)
	if el == nil || elementStatus(el) != "accepted" {
		return nil, nil, fault.Missing(d.ElementID)
	}
	if _, ok := reg.ByID[d.Vocab]; !ok {
		return nil, nil, fault.Invalid("%s", "unknown vocabulary "+basic.Quote(d.Vocab))
	}
	if d.Relation != "" && !slices.Contains(relations, d.Relation) {
		return nil, nil, fault.Invalid("%s", "relation must be one of "+strings.Join(relations, ", "))
	}
	kind, label, _ := elementInfo(el)
	dc := &decideCtx{d: d, kind: kind, label: label, rows: map[string]store.Row{},
		slot:  expr.And(expr.Eq("element_id", d.ElementID), expr.Eq("vocab", d.Vocab)),
		stamp: store.Row{"decided_by": d.By, "decided_at": store.Now()}}
	return dc, reg, nil
}

// lockSlots names the lock that every decision holds shared and a refresh holds alone, since a refresh writes all
// slots.
const lockSlots = "alignments"

// lock takes a named lock of the scope until the open transaction ends.
func (a *Aligner) lock(ctx context.Context, name string, shared bool) error {
	sc := a.St.Scope()
	return a.St.DB().InTx(ctx, sc, func(ctx context.Context, tx db.Tx) error {
		return tx.Lock(ctx, strings.Join([]string{Schema, a.St.DB().Schema(), sc.Key(), name}, "\x1f"), shared)
	})
}

// openSlot keeps other decisions on the slot and refreshes out until the transaction ends, then reads the slot's rows.
func (a *Aligner) openSlot(ctx context.Context, dc *decideCtx) error {
	if err := a.lock(ctx, lockSlots, true); err != nil {
		return err
	}
	if err := a.lock(ctx, lockSlots+"\x1f"+dc.d.ElementID+"\x1f"+dc.d.Vocab, false); err != nil {
		return err
	}
	rows, err := a.St.Rows(ctx, alignments, store.Query{Where: dc.slot})
	if err != nil {
		return err
	}
	for _, r := range rows {
		dc.rows[store.Str(r, "term")] = r
	}
	return nil
}

// elementStatus is the status of a class or property.
func elementStatus(el registry.Element) string {
	if c, ok := el.(*registry.ClassDef); ok {
		return c.Status
	}
	return el.(*registry.PropertyDef).Status
}

// Decide applies a decision: accept and reject name a term, no_match is about the slot, reset takes back the
// decision on the slot, or on one term when a term is given. Accepting a term returns any other accepted term
// of the slot to the matcher, or drops it when a person had picked it by hand, so a slot holds at most one. note
// rewrites the note of a decision and leaves the decision as it is.
func (a *Aligner) Decide(ctx context.Context, d Decision) (*Decided, error) {
	return a.decideWhen(ctx, d, nil)
}

// decideWhen is Decide for a slot that still is as the caller saw it. It decides nothing and returns nil when the
// check says no.
func (a *Aligner) decideWhen(ctx context.Context, d Decision, check func(*decideCtx) bool) (*Decided, error) {
	if access.ByAgent(ctx) {
		return nil, fault.Invalid("%s", access.OnlyPerson)
	}
	dc, reg, err := a.checkDecision(ctx, d)
	if err != nil {
		return nil, err
	}
	var out *Decided
	actx := a.St.Acting(ctx, "human", d.By, "alignment: "+d.Action, true)
	err = a.St.InTx(actx, func(ctx context.Context) error {
		err := a.openSlot(ctx, dc)
		if err != nil || (check != nil && !check(dc)) {
			return err
		}
		switch d.Action {
		case "reset":
			out, err = a.reset(ctx, dc)
		case "no_match":
			out, err = a.noMatch(ctx, dc)
		case "note":
			out, err = a.annotate(ctx, dc)
		default:
			out, err = a.decideTerm(ctx, dc, reg)
		}
		return err
	})
	return out, err
}

// row merges values into a new row of the decision's slot.
func (dc *decideCtx) row(vals store.Row) store.Row {
	r := store.Row{"element_id": dc.d.ElementID, "element_kind": dc.kind, "vocab": dc.d.Vocab, "origin": "human",
		"note": dc.d.Note}
	maps.Copy(r, dc.stamp)
	maps.Copy(r, vals)
	return r
}

// update changes rows of the slot matching more conditions.
func (a *Aligner) update(ctx context.Context, where expr.Expr, vals store.Row) error {
	_, err := a.St.Update(ctx, alignments, where, "", vals)
	return err
}

// reset takes back a decision on one term, or the accepted mapping or the no-equivalent of the slot.
func (a *Aligner) reset(ctx context.Context, dc *decideCtx) (*Decided, error) {
	if dc.d.Term != "" {
		row, ok := dc.rows[dc.d.Term]
		if !ok {
			return nil, fault.Missing(dc.d.Term)
		}
		id := expr.Eq("id", store.Str(row, "id"))
		var err error
		if store.Str(row, "origin") == "human" {
			_, err = a.St.Delete(ctx, alignments, id)
		} else {
			err = a.update(ctx, id, undecided)
		}
		return &Decided{State: "reset", Term: dc.d.Term}, err
	}
	if _, err := a.St.Delete(ctx, alignments, expr.And(dc.slot, expr.Eq("status", "no_match"))); err != nil {
		return nil, err
	}
	return &Decided{State: "reset"}, a.withdraw(ctx, dc.slot)
}

// withdraw takes back the accepted mappings among the rows. One that the matcher put up is a suggestion again. One that
// a person picked by hand goes away, since the matcher never suggested it.
func (a *Aligner) withdraw(ctx context.Context, where expr.Expr) error {
	accepted := expr.And(where, expr.Eq("status", "accepted"))
	if _, err := a.St.Delete(ctx, alignments, expr.And(accepted, expr.Eq("origin", "human"))); err != nil {
		return err
	}
	return a.update(ctx, accepted, undecided)
}

// noMatch records that the vocabulary has nothing for the element.
func (a *Aligner) noMatch(ctx context.Context, dc *decideCtx) (*Decided, error) {
	if err := a.withdraw(ctx, dc.slot); err != nil {
		return nil, err
	}
	if _, ok := dc.rows[noTerm]; !ok {
		_, err := a.St.Insert(ctx, alignments, dc.row(store.Row{"term": noTerm, "relation": "", "confidence": 1.0,
			"signals": map[string]any{}, "status": "no_match"}))
		if err != nil {
			return nil, err
		}
	}
	return &Decided{State: "no_match"}, nil
}

// annotate writes the note of the decision on a term, or on the slot when no term is given. An empty one takes it away.
func (a *Aligner) annotate(ctx context.Context, dc *decideCtx) (*Decided, error) {
	for term, row := range dc.rows {
		st := store.Str(row, "status")
		if dc.d.Term != "" && term != dc.d.Term || dc.d.Term == "" && st == "rejected" || st == "suggested" {
			continue
		}
		var note any
		if dc.d.Note != "" {
			note = dc.d.Note
		}
		out := &Decided{State: st, Relation: store.Str(row, "relation")}
		if term != noTerm {
			out.Term = term
		}
		return out, a.update(ctx, expr.Eq("id", store.Str(row, "id")), store.Row{"note": note})
	}
	return nil, fault.Invalid("%s", "nobody has decided this yet, and a note belongs to a decision")
}

// orStr is a text, or another when it is empty.
func orStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// decideTerm accepts or rejects one term of the slot.
func (a *Aligner) decideTerm(ctx context.Context, dc *decideCtx, reg *Registry) (*Decided, error) {
	d := dc.d
	t := reg.Find(d.Term)
	if t == nil || t.Vocab != d.Vocab {
		return nil, fault.Invalid("%s", basic.Quote(d.Term)+" is not a term of "+d.Vocab)
	}
	if t.Kind != dc.kind {
		return nil, fault.Invalid("%s", t.ID+" is a "+t.Kind+", "+dc.label+" is a "+dc.kind)
	}
	row, ok := dc.rows[d.Term]
	switch d.Action {
	case "reject":
		return &Decided{State: "rejected", Term: d.Term}, a.reject(ctx, dc, row, ok)
	case "accept":
	default:
		return nil, fault.Invalid("%s", "action must be accept, reject, no_match, reset or note")
	}
	if _, err := a.St.Delete(ctx, alignments, expr.And(dc.slot, expr.Eq("status", "no_match"))); err != nil {
		return nil, err
	}
	err := a.withdraw(ctx, expr.And(dc.slot, expr.Ne("term", d.Term)))
	if err != nil {
		return nil, err
	}
	rel := orStr(d.Relation, "closeMatch")
	if !ok {
		_, err = a.St.Insert(ctx, alignments, dc.row(store.Row{"term": d.Term, "relation": rel, "confidence": 1.0,
			"signals": map[string]any{"why": []any{"chosen by a person"}}, "status": "accepted"}))
		return &Decided{State: "accepted", Term: d.Term, Relation: rel}, err
	}
	rel = orStr(d.Relation, orStr(store.Str(row, "relation"), "closeMatch"))
	vals := store.Row{"status": "accepted", "relation": orStr(d.Relation, store.Str(row, "relation")),
		"note": noteOr(d.Note, row)}
	maps.Copy(vals, dc.stamp)
	return &Decided{State: "accepted", Term: d.Term, Relation: rel},
		a.update(ctx, expr.Eq("id", store.Str(row, "id")), vals)
}

// noteOr is the new note, else the row's own.
func noteOr(note string, row store.Row) any {
	if note != "" {
		return note
	}
	return row["note"]
}

// reject marks one term of the slot as wrong, inserting a row when the matcher never put it up.
func (a *Aligner) reject(ctx context.Context, dc *decideCtx, row store.Row, ok bool) error {
	if !ok {
		_, err := a.St.Insert(ctx, alignments, dc.row(store.Row{"term": dc.d.Term,
			"relation": orStr(dc.d.Relation, "closeMatch"), "confidence": 0.0, "signals": map[string]any{},
			"status": "rejected"}))
		return err
	}
	vals := store.Row{"status": "rejected", "note": noteOr(dc.d.Note, row)}
	maps.Copy(vals, dc.stamp)
	return a.update(ctx, expr.Eq("id", store.Str(row, "id")), vals)
}

// BulkItem is one slot a bulk accept decided.
type BulkItem struct {
	Element string `json:"element"`
	Term    string `json:"term"`
}

// Bulk is what a bulk accept did.
type Bulk struct {
	Accepted int        `json:"accepted"`
	Items    []BulkItem `json:"items"`
}

// stillSuggested tells whether nobody has decided on the slot or on the decision's term.
func stillSuggested(dc *decideCtx) bool {
	for _, r := range dc.rows {
		if s := store.Str(r, "status"); s == "accepted" || s == "no_match" {
			return false
		}
	}
	return store.Str(dc.rows[dc.d.Term], "status") == "suggested"
}

// BulkAccept accepts the suggestion of every undecided slot whose confidence is at least minConfidence,
// optionally only in one vocabulary or for one kind of element. A slot that a person decides meanwhile is left alone.
func (a *Aligner) BulkAccept(ctx context.Context, minConfidence float64, vocab, kind, by string) (*Bulk, error) {
	o, err := a.Onto.Ontology(ctx)
	if err != nil {
		return nil, err
	}
	reg, err := Vocabularies()
	if err != nil {
		return nil, err
	}
	slots, err := a.slots(ctx, o, reg)
	if err != nil {
		return nil, err
	}
	out := &Bulk{Items: []BulkItem{}}
	for _, el := range elements(o) {
		k, _, id := elementInfo(el)
		if kind != "" && (kind == "class") != (k == "class") {
			continue
		}
		for _, vid := range slots[id].Order {
			s := slots[id].ByID[vid]
			if s.State != "suggested" || s.Suggestion.Confidence < minConfidence || (vocab != "" && vid != vocab) {
				continue
			}
			done, err := a.decideWhen(ctx, Decision{ElementID: id, Vocab: vid, Action: "accept",
				Term: s.Suggestion.Term, By: by}, stillSuggested)
			if err != nil {
				return nil, err
			}
			if done != nil {
				out.Items = append(out.Items, BulkItem{Element: id, Term: s.Suggestion.Term})
			}
		}
	}
	out.Accepted = len(out.Items)
	return out, nil
}

// TermRef is a term by id and label.
type TermRef struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// TermDetail is one standard term with where it sits: its path, parents, and properties or domain and range.
type TermDetail struct {
	TermBrief
	Path                []TermRef  `json:"path"`
	Parents             []TermRef  `json:"parents"`
	VocabName           string     `json:"vocab_name"`
	Properties          *[]TermRef `json:"properties,omitempty"`
	MoreProperties      *int       `json:"more_properties,omitempty"`
	InheritedProperties *int       `json:"inherited_properties,omitempty"`
	Children            *int       `json:"children,omitempty"`
	Domains             *[]TermRef `json:"domains,omitempty"`
	Ranges              *[]TermRef `json:"ranges,omitempty"`
}

// refs names terms of a vocabulary, the local name when the vocabulary lacks one.
func refs(voc *Vocabulary, ids []string) []TermRef {
	out := []TermRef{}
	for _, i := range ids {
		lab := i[strings.Index(i, ":")+1:]
		if t, ok := voc.Terms[i]; ok {
			lab = t.Label
		}
		out = append(out, TermRef{ID: i, Label: lab})
	}
	return out
}

// classDetail adds a class's own properties, how many it inherits and how many classes sit under it.
func classDetail(voc *Vocabulary, t *Term, d *TermDetail) {
	family := basic.SetOf(append(voc.Ancestors(t.ID, 40), t.ID))
	var own []*Term
	inherited, children := 0, 0
	for _, p := range voc.List() {
		if p.Kind == "property" && slices.Contains(p.Domains, t.ID) {
			own = append(own, p)
		}
		if p.Kind == "property" && meets(family, p.Domains) {
			inherited++
		}
		if p.Kind == "class" && slices.Contains(p.Parents, t.ID) {
			children++
		}
	}
	sort.SliceStable(own, func(i, j int) bool { return own[i].Label < own[j].Label })
	props := []TermRef{}
	for i, p := range own {
		if i < 14 {
			props = append(props, TermRef{ID: p.ID, Label: p.Label})
		}
	}
	d.Properties = &props
	more, inh := max(0, len(own)-14), inherited-len(own)
	d.MoreProperties, d.InheritedProperties, d.Children = &more, &inh, &children
}

// TermInfo returns one standard term with where it sits.
func TermInfo(reg *Registry, id string) (*TermDetail, error) {
	t := reg.Find(id)
	if t == nil {
		return nil, fault.Missing(id)
	}
	voc := reg.ByID[t.Vocab]
	d := &TermDetail{TermBrief: t.Brief(), Path: refs(voc, voc.Path(t.ID)), Parents: refs(voc, t.Parents),
		VocabName: voc.Name}
	if t.Kind == "class" {
		classDetail(voc, t, d)
		return d, nil
	}
	dom, rng := refs(voc, t.Domains[:min(8, len(t.Domains))]), refs(voc, t.Ranges[:min(8, len(t.Ranges))])
	d.Domains, d.Ranges = &dom, &rng
	return d, nil
}

// How good the suggested mappings are: the labelled set of the two demo domains and the metrics over it. For every
// learned class and property and each shipped vocabulary (a slot) the set names the terms a careful reviewer would
// accept (ok), defensible ones left out of every score (maybe), or nothing. The labels were written by the author of
// the matcher, and the confidence curve was fitted on the SaaS domain. the insurance domain is the held-out one.

// goldKey is a learned element by kind and label.
type goldKey struct {
	Kind  string
	Label string
}

// goldSlot is the ok and maybe terms of one vocabulary.
type goldSlot [2][]string

// Gold is the labelled set: per domain, per element, per vocabulary. A vocabulary not named has no term.
var Gold = map[string]map[goldKey]map[string]goldSlot{
	"saas_support": {
		{"class", "account"}: {
			"schema": {{"schema:Organization"}, {"schema:Corporation"}},
			"fibo": {
				{"cmns-org:Organization", "fibo-fnd-pas-pas:Customer", "fibo-fnd-pas-pas:Client"},
				{"cmns-org:FormalOrganization"},
			},
		},
		{"class", "bug"}: {},
		{"class", "competitor"}: {
			"schema": {{"schema:Organization", "schema:Corporation"}, {}},
			"fibo":   {{"cmns-org:Organization"}, {"cmns-org:FormalOrganization"}},
		},
		{"class", "contact"}: {
			"schema": {{"schema:Person"}, {}},
			"fibo":   {{"fibo-fnd-aap-ppl:Person", "fibo-fnd-aap-ppl:Contact"}, {}},
		},
		{"class", "feature"}: {
			"fibo": {{}, {"cmns-org:Capability"}},
		},
		{"class", "feature request"}: {
			"fibo": {{}, {"fibo-fnd-arr-rep:Request"}},
		},
		{"class", "integration"}: {
			"schema": {{}, {"schema:SoftwareApplication"}},
			"fibo":   {{}, {"cmns-org:Capability"}},
		},
		{"class", "issue"}:  {},
		{"class", "outage"}: {},
		{"class", "person"}: {
			"schema": {{"schema:Person"}, {}},
			"fibo":   {{"fibo-fnd-aap-ppl:Person"}, {}},
		},
		{"class", "plan"}: {
			"schema": {{}, {"schema:Offer", "schema:Product", "schema:Service"}},
			"fibo":   {{}, {"fibo-fnd-pas-pas:Product"}},
		},
		{"class", "region"}: {
			"schema": {{"schema:DefinedRegion", "schema:Place", "schema:AdministrativeArea"}, {}},
			"fibo":   {{"cmns-loc:GeographicRegion", "cmns-loc:Region"}, {"cmns-loc:Territory"}},
		},
		{"class", "support agent"}: {
			"schema": {{"schema:Person"}, {}},
			"fibo":   {{"fibo-fnd-aap-ppl:Person"}, {"fibo-fnd-org-fm:Employee"}},
		},
		{"class", "team"}: {
			"schema": {{}, {"schema:Organization"}},
			"fibo":   {{"cmns-org:OrganizationalSubUnit"}, {"cmns-org:Organization"}},
		},
		{"class", "ticket"}: {},
		{"property", "account"}: {
			"schema": {{}, {"schema:customer"}},
		},
		{"property", "annual contract value"}: {},
		{"property", "breaks"}: {
			"fibo": {{}, {"cmns-pts:directlyAffects"}},
		},
		{"property", "comparing us with"}: {},
		{"property", "email"}: {
			"schema": {{"schema:email"}, {}},
			"fibo":   {{"fibo-fnd-plc-vrt:hasElectronicMailAddress"}, {}},
		},
		{"property", "filed on"}: {
			"schema": {{}, {"schema:dateCreated", "schema:dateIssued"}},
		},
		{"property", "from"}: {
			"schema": {{"schema:worksFor"}, {}},
			"fibo":   {{"fibo-fnd-org-fm:isEmployedBy"}, {}},
		},
		{"property", "job title"}: {
			"schema": {{"schema:jobTitle"}, {}},
		},
		{"property", "monthly price"}: {
			"schema": {{"schema:price"}, {}},
			"fibo":   {{"fibo-fnd-acc-cur:hasPrice"}, {"fibo-loan-ln-ln:hasCost"}},
		},
		{"property", "operates out of"}: {
			"schema": {{"schema:location", "schema:areaServed"}, {}},
			"fibo":   {{}, {"cmns-loc:hasCoverageArea", "cmns-org:isDomiciledIn"}},
		},
		{"property", "owner"}:    {},
		{"property", "priority"}: {},
		{"property", "relies on"}: {
			"fibo": {{}, {"cmns-cxtdsg:uses"}},
		},
		{"property", "renewal date"}: {
			"fibo": {{}, {"fibo-fbc-fct-breg:hasRenewalDate"}},
		},
		{"property", "seat count"}: {},
		{"property", "severity"}:   {},
		{"property", "status"}: {
			"schema": {{}, {"schema:status"}},
		},
		{"property", "subscribes to"}: {},
		{"property", "team"}: {
			"schema": {{"schema:memberOf"}, {}},
			"fibo":   {{"cmns-col:isMemberOf"}, {}},
		},
	},
	"insurance_claims": {
		{"class", "adjuster"}: {
			"schema": {{}, {"schema:Person"}},
			"fibo":   {{}, {"cmns-pts:Party", "fibo-fnd-org-fm:Employee"}},
		},
		{"class", "auto policy"}: {
			"fibo": {{"fibo-fbc-dae-gty:InsurancePolicy"}, {}},
		},
		{"class", "claim"}: {
			"fibo": {{"fibo-fnd-law-lcap:Claim"}, {}},
		},
		{"class", "contractor"}: {
			"schema": {
				{"schema:GeneralContractor", "schema:HomeAndConstructionBusiness", "schema:LocalBusiness",
					"schema:Organization"},
				{"schema:AutoRepair", "schema:RoofingContractor"},
			},
			"fibo": {{"fibo-fnd-pas-pas:Supplier"}, {"cmns-org:Organization"}},
		},
		{"class", "coverage"}: {},
		{"class", "home policy"}: {
			"fibo": {{"fibo-fbc-dae-gty:InsurancePolicy"}, {}},
		},
		{"class", "office"}: {
			"schema": {{}, {"schema:Place", "schema:LocalBusiness"}},
			"fibo":   {{}, {"fibo-be-le-fbo:Branch", "cmns-loc:Location", "cmns-loc:PhysicalLocation"}},
		},
		{"class", "party"}: {
			"fibo":   {{"cmns-pts:Party"}, {}},
			"schema": {{}, {"schema:Person", "schema:Organization"}},
		},
		{"class", "policy"}: {
			"fibo": {{"fibo-fbc-dae-gty:InsurancePolicy"}, {}},
		},
		{"class", "policyholder"}: {
			"fibo":   {{"fibo-fbc-dae-gty:Policyholder"}, {}},
			"schema": {{}, {"schema:Person"}},
		},
		{"property", "adjuster"}: {},
		{"property", "annual premium"}: {
			"fibo": {{}, {"fibo-ind-mkt-bas:hasPremium", "fibo-loan-ln-ln:hasCost"}},
		},
		{"property", "carries"}: {},
		{"property", "claim amount"}: {
			"schema": {{}, {"schema:amount"}},
			"fibo":   {{}, {"fibo-fnd-acc-cur:hasAmount", "fibo-fnd-acc-cur:hasMonetaryAmount"}},
		},
		{"property", "deductible"}: {},
		{"property", "email"}: {
			"schema": {{"schema:email"}, {}},
			"fibo":   {{"fibo-fnd-plc-vrt:hasElectronicMailAddress"}, {}},
		},
		{"property", "excludes"}: {},
		{"property", "expiry date"}: {
			"schema": {{}, {"schema:expires", "schema:validThrough"}},
			"fibo":   {{"fibo-fnd-arr-doc:hasExpirationDate", "fibo-fbc-fct-breg:hasExpiryDate"}, {}},
		},
		{"property", "invokes"}:      {},
		{"property", "made against"}: {},
		{"property", "made under"}:   {},
		{"property", "office"}: {
			"schema": {{"schema:workLocation"}, {}},
		},
		{"property", "policyholder"}: {
			"fibo": {{}, {"fibo-fnd-rel-rel:isHeldBy"}},
		},
		{"property", "rating"}: {
			"schema": {{}, {"schema:ratingValue", "schema:aggregateRating"}},
			"fibo":   {{}, {"fibo-fnd-arr-rt:hasRating", "fibo-fnd-arr-rt:hasRatingScore"}},
		},
		{"property", "status"}: {
			"schema": {{}, {"schema:status"}},
		},
	},
}

// CheckGold lists every term of the labelled set that the vocabularies lack, sorted.
func CheckGold(reg *Registry) []string {
	var out []string
	for dom, g := range Gold {
		for k, by := range g {
			for _, s := range by {
				for _, t := range append(append([]string{}, s[0]...), s[1]...) {
					if reg.Find(t) == nil {
						out = append(out, dom+": "+k.Kind+" "+k.Label+": "+t)
					}
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// EvalRow is one slot: the top candidate and what the labels say about it.
type EvalRow struct {
	Domain    string
	Kind      string
	Label     string
	Vocab     string
	OK        []string
	Maybe     []string
	Top       string
	Conf      float64
	Raw       float64
	Inherited bool
	Rank      int
	Verdict   string
}

// EvalSlots ranks the candidates of every labelled element of a domain's ontology.
func EvalSlots(o *registry.Ontology, domain string, ix *Index) []EvalRow {
	gold, res := Gold[domain], newMatcher(o, ix, nil, 10).Run()
	var out []EvalRow
	for _, el := range elements(o) {
		kind, lab, id := elementInfo(el)
		by, ok := gold[goldKey{kind, lab}]
		if !ok {
			continue
		}
		for _, vid := range []string{"schema", "fibo"} {
			s := by[vid]
			r := EvalRow{Domain: domain, Kind: kind, Label: lab, Vocab: vid, OK: s[0], Maybe: s[1]}
			cands := res[id].Get(vid)
			for i, c := range cands {
				if r.Rank == 0 && slices.Contains(s[0], c.Term.ID) {
					r.Rank = i + 1
				}
			}
			if len(cands) > 0 {
				top := cands[0]
				r.Top, r.Conf, r.Raw = top.Term.ID, top.Confidence, top.Raw
				r.Inherited = top.Signals.Get("inherited") != 0
				r.Verdict = map[bool]string{true: "true", false: "false"}[slices.Contains(s[0], top.Term.ID)]
				if slices.Contains(s[1], top.Term.ID) {
					r.Verdict = "maybe"
				}
			}
			out = append(out, r)
		}
	}
	return out
}

// Metrics are the scores over a set of slots. A ratio with nothing to divide by is nil.
type Metrics struct {
	Slots            int      `json:"slots"`
	WithAcceptedTerm int      `json:"with_accepted_term"`
	WithNoTerm       int      `json:"with_no_term"`
	Hit1             *float64 `json:"hit@1"`
	Hit3             *float64 `json:"hit@3"`
	MRR              *float64 `json:"mrr"`
	Suggested        int      `json:"suggested"`
	Precision        *float64 `json:"suggestion_precision"`
	Recall           *float64 `json:"suggestion_recall"`
	Restraint        *float64 `json:"restraint"`
	ECE              *float64 `json:"ece"`
	Judged           int      `json:"judged"`
}

// ratio is round(a / b, 3), nil when b is zero.
func ratio(a float64, b int) *float64 {
	if b == 0 {
		return nil
	}
	v := basic.Round(a/float64(b), 3)
	return &v
}

// count counts the rows that pass a test.
func count(rows []EvalRow, f func(EvalRow) bool) int {
	n := 0
	for _, r := range rows {
		if f(r) {
			n++
		}
	}
	return n
}

// ece is the expected calibration error of the top candidates over five equal-width bins.
func ece(judged []EvalRow) float64 {
	var bins [5][]EvalRow
	for _, r := range judged {
		b := min(4, int(r.Conf*5))
		bins[b] = append(bins[b], r)
	}
	out := 0.0
	for _, b := range bins {
		if len(b) == 0 {
			continue
		}
		conf, right := 0.0, 0.0
		for _, x := range b {
			conf += x.Conf
			if x.Verdict == "true" {
				right++
			}
		}
		n := float64(len(b))
		out += n * math.Abs(conf/n-right/n)
	}
	return out
}

// EvalMetrics scores a set of slots.
func EvalMetrics(rows []EvalRow) Metrics {
	var pos, neg, put, judged []EvalRow
	for _, r := range rows {
		switch {
		case len(r.OK) > 0:
			pos = append(pos, r)
		case len(r.Maybe) == 0:
			neg = append(neg, r)
		}
		if r.Top != "" && r.Verdict != "maybe" {
			judged = append(judged, r)
			if r.Conf >= suggestAt {
				put = append(put, r)
			}
		}
	}
	mrr := 0.0
	for _, r := range pos {
		if r.Rank > 0 {
			mrr += 1 / float64(r.Rank)
		}
	}
	return Metrics{Slots: len(rows), WithAcceptedTerm: len(pos), WithNoTerm: len(neg),
		Hit1:      ratio(float64(count(pos, func(r EvalRow) bool { return r.Rank == 1 })), len(pos)),
		Hit3:      ratio(float64(count(pos, func(r EvalRow) bool { return r.Rank > 0 && r.Rank <= 3 })), len(pos)),
		MRR:       ratio(mrr, len(pos)),
		Suggested: len(put), Precision: ratio(float64(count(put, func(r EvalRow) bool { return r.Verdict == "true" })),
			len(put)),
		Recall: ratio(float64(count(pos, func(r EvalRow) bool { return r.Rank == 1 && r.Conf >= suggestAt })),
			len(pos)),
		Restraint: ratio(float64(count(neg, func(r EvalRow) bool { return r.Top == "" || r.Conf < suggestAt })),
			len(neg)),
		ECE: ratio(ece(judged), len(judged)), Judged: len(judged)}
}

// Gate is one threshold of the offline gate.
type Gate struct {
	Metric    string   `json:"metric"`
	Op        string   `json:"op"`
	Threshold float64  `json:"threshold"`
	Value     *float64 `json:"value"`
	Pass      bool     `json:"pass"`
}

// Gates checks the metrics against the thresholds the alignment benchmark enforces.
func Gates(m Metrics) []Gate {
	var out []Gate
	for _, g := range []struct {
		k  string
		v  *float64
		op string
		th float64
	}{{"hit@1", m.Hit1, ">=", 0.70}, {"hit@3", m.Hit3, ">=", 0.80}, {"suggestion_precision", m.Precision, ">=", 0.80},
		{"suggestion_recall", m.Recall, ">=", 0.60}, {"restraint", m.Restraint, ">=", 0.85},
		{"ece", m.ECE, "<=", 0.15}} {
		pass := g.v != nil && ((g.op == ">=" && *g.v >= g.th) || (g.op == "<=" && *g.v <= g.th))
		out = append(out, Gate{Metric: g.k, Op: g.op, Threshold: g.th, Value: g.v, Pass: pass})
	}
	return out
}

// What alignment adds to the exports: mapping axioms in OWL, an sssom mapping table, a JSON-LD context, and the
// instance graph restated in standard terms. Extras plugs them into the registry's export.

// semapv is the namespace of the mapping justifications sssom uses.
const semapv = "https://w3id.org/semapv/vocab/"

// usedPrefixes are the prefixes of the mapped terms.
func usedPrefixes(rows []Mapping) map[string]bool {
	used := map[string]bool{}
	for _, r := range rows {
		used[strings.SplitN(r.Term, ":", 2)[0]] = true
	}
	return used
}

// bindVocabularies binds the prefixes of the vocabularies the mapped terms come from, and align.
func bindVocabularies(g *rdf.Graph, reg *Registry, rows []Mapping) {
	used := usedPrefixes(rows)
	for _, v := range reg.List() {
		for p, ns := range v.Prefixes {
			if used[p] {
				g.Bind(p, ns)
			}
		}
	}
	g.Bind("align", registry.ALIGN)
}

// decimal writes a number with at least one decimal.
func decimal(x float64) string {
	s := strconv.FormatFloat(x, 'f', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}

// addMappings writes mappings into an OWL graph. An accepted mapping becomes a SKOS mapping assertion and, where
// the relation has one, the OWL axiom a reasoner can use (exactMatch: equivalence, broadMatch: subsumption). Every
// mapping, accepted or merely suggested, is also an annotated axiom carrying its status and confidence, so no tool
// takes a suggestion for a fact.
func addMappings(g *rdf.Graph, o *registry.Ontology, reg *Registry, rows []Mapping) int {
	bindVocabularies(g, reg, rows)
	rdfType, ann := rdf.I(rdf.RDF+"type"), rdf.I(rdf.OWL+"AnnotationProperty")
	for _, p := range []string{"confidence", "status", "decidedBy", "decidedAt", "evidence"} {
		g.Add(rdf.I(registry.ALIGN+p), rdfType, ann)
	}
	al := func(p string) rdf.Term { return rdf.I(registry.ALIGN + p) }
	n := 0
	for _, r := range rows {
		if o.Get(r.ElementID) == nil || r.Relation == "" {
			continue
		}
		s, t, pred := registry.IRI(r.ElementID), rdf.I(r.IRI), rdf.I(rdf.SKOS+r.Relation)
		if r.Status == "accepted" {
			addAccepted(g, reg, r, s, t, pred)
		}
		ax := g.NewBNode()
		g.Add(ax, rdfType, rdf.I(rdf.OWL+"Axiom"))
		g.Add(ax, rdf.I(rdf.OWL+"annotatedSource"), s)
		g.Add(ax, rdf.I(rdf.OWL+"annotatedProperty"), pred)
		g.Add(ax, rdf.I(rdf.OWL+"annotatedTarget"), t)
		g.Add(ax, al("status"), rdf.L(r.Status))
		g.Add(ax, al("confidence"), rdf.Typed(decimal(basic.Round(r.Confidence, 3)), rdf.XSD+"decimal"))
		if r.DecidedBy != nil && *r.DecidedBy != "" {
			g.Add(ax, al("decidedBy"), rdf.L(*r.DecidedBy))
			g.Add(ax, al("decidedAt"), rdf.DateTime(basic.Deref(r.DecidedAt)))
		}
		for _, w := range r.Why {
			g.Add(ax, al("evidence"), rdf.L(w))
		}
		n++
	}
	return n
}

// addAccepted writes the assertion and axiom of an accepted mapping, and names the standard term.
func addAccepted(g *rdf.Graph, reg *Registry, r Mapping, s, t, pred rdf.Term) {
	isClass := r.ElementKind == "class"
	g.Add(s, pred, t)
	switch {
	case r.Relation == "exactMatch" && isClass:
		g.Add(s, rdf.I(rdf.OWL+"equivalentClass"), t)
	case r.Relation == "exactMatch":
		g.Add(s, rdf.I(rdf.OWL+"equivalentProperty"), t)
	case r.Relation == "broadMatch" && isClass:
		g.Add(s, rdf.I(rdf.RDFS+"subClassOf"), t)
	case r.Relation == "broadMatch":
		g.Add(s, rdf.I(rdf.RDFS+"subPropertyOf"), t)
	}
	g.Add(t, rdf.I(rdf.RDFS+"label"), rdf.L(r.Label))
	if v, ok := reg.ByID[r.Vocab]; ok {
		g.Add(t, rdf.I(rdf.RDFS+"isDefinedBy"), rdf.I(v.Homepage))
	}
}

// tsvField quotes a field that holds a tab, a quote or a line break.
func tsvField(s string) string {
	if strings.ContainsAny(s, "\t\"\n\r") {
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return s
}

// labelOf is the label of an element.
func labelOf(o *registry.Ontology, id string) string {
	if c, ok := o.Classes[id]; ok {
		return c.Label
	}
	if p, ok := o.Properties[id]; ok {
		return p.Label
	}
	return ""
}

// subjectType is the OWL type of a mapped element.
func subjectType(o *registry.Ontology, r Mapping) string {
	if r.ElementKind == "class" {
		return "owl:Class"
	}
	if p, ok := o.Properties[r.ElementID]; ok && p.Kind == "object" {
		return "owl:ObjectProperty"
	}
	return "owl:DatatypeProperty"
}

// ontCURIE is the short form of an element's IRI, which has the same encoding as in the other exports.
func ontCURIE(id string) string {
	return "ont:" + rdf.ElementName(id)
}

// sssomRow is one line of the mapping table.
func sssomRow(o *registry.Ontology, r Mapping) []string {
	just := "semapv:LexicalMatching"
	if r.Origin == "human" {
		just = "semapv:ManualMappingCuration"
	}
	comment := "suggested, not reviewed"
	if r.Status == "accepted" {
		comment = "accepted by a reviewer"
	}
	if r.Note != nil && *r.Note != "" {
		comment += ", " + *r.Note
	}
	at := basic.Deref(r.DecidedAt)
	return []string{ontCURIE(r.ElementID), labelOf(o, r.ElementID), subjectType(o, r), "skos:" + r.Relation, r.Term,
		r.Label, just, strconv.FormatFloat(r.Confidence, 'f', 2, 64), basic.Deref(r.DecidedBy), at[:min(10, len(at))],
		comment}
}

// sssom writes the mappings as an sssom table (https://w3id.org/sssom), the interchange format mapping tools
// read. today is the mapping date of the set.
func sssom(o *registry.Ontology, reg *Registry, rows []Mapping, ontNS, today string) string {
	prefixes := map[string]string{"ont": ontNS, "skos": rdf.SKOS, "semapv": semapv}
	used := usedPrefixes(rows)
	for _, v := range reg.List() {
		for p, ns := range v.Prefixes {
			if used[p] {
				prefixes[p] = ns
			}
		}
	}
	keys := make([]string, 0, len(prefixes))
	for p := range prefixes {
		keys = append(keys, p)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString("# curie_map:\n")
	for _, p := range keys {
		fmt.Fprintf(&b, "#   %s: \"%s\"\n", p, prefixes[p])
	}
	fmt.Fprintf(&b, "# mapping_set_id: \"%smappings\"\n# mapping_set_version: \"%s\"\n", ontNS, o.VersionString())
	b.WriteString("# license: \"https://creativecommons.org/publicdomain/zero/1.0/\"\n")
	fmt.Fprintf(&b, "# mapping_tool: \"argus align\"\n# mapping_date: \"%s\"\n", today)
	b.WriteString("subject_id\tsubject_label\tsubject_type\tpredicate_id\tobject_id\tobject_label\t" +
		"mapping_justification\tconfidence\treviewer_label\tmapping_date\tcomment\n")
	sorted := append([]Mapping(nil), rows...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, c := sorted[i], sorted[j]
		if a.ElementKind != c.ElementKind {
			return a.ElementKind < c.ElementKind
		}
		if la, lc := labelOf(o, a.ElementID), labelOf(o, c.ElementID); la != lc {
			return la < lc
		}
		return a.Term < c.Term
	})
	for _, r := range sorted {
		fields := sssomRow(o, r)
		for i := range fields {
			fields[i] = tsvField(fields[i])
		}
		b.WriteString(strings.Join(fields, "\t") + "\n")
	}
	return b.String()
}

// jsonKV is one key and value of an ordered JSON object.
type jsonKV struct {
	K string
	V any
}

// jsonObj is a JSON object that keeps its key order.
type jsonObj []jsonKV

// MarshalJSON writes the object in key order.
func (o jsonObj) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("{")
	for i, kv := range o {
		if i > 0 {
			b.WriteString(",")
		}
		k, err := basic.Marshal(kv.K)
		if err != nil {
			return nil, err
		}
		v, err := basic.Marshal(kv.V)
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteString(":")
		b.Write(v)
	}
	b.WriteString("}")
	return b.Bytes(), nil
}

// has tells whether an ordered object has a key.
func (o jsonObj) has(k string) bool {
	for _, kv := range o {
		if kv.K == k {
			return true
		}
	}
	return false
}

// contextKey names an element in a JSON-LD context: UpperCamel for classes, lowerCamel for properties.
func contextKey(label string, isClass bool) string {
	var b strings.Builder
	for w := range strings.FieldsSeq(strings.ReplaceAll(label, "-", " ")) {
		r := []rune(w)
		b.WriteString(strings.ToUpper(string(r[:1])) + string(r[1:]))
	}
	s := []rune(b.String())
	if isClass || len(s) == 0 {
		return string(s)
	}
	return string(unicode.ToLower(s[0])) + string(s[1:])
}

// bestExact picks, per element, the accepted exact (else close) match, schema.org first.
func bestExact(rows []Mapping) map[string]Mapping {
	order := map[string]int{"exactMatch": 0, "closeMatch": 1}
	rank := func(r Mapping) [2]int {
		n := 0
		if r.Vocab != "schema" {
			n = 1
		}
		return [2]int{order[r.Relation], n}
	}
	best := map[string]Mapping{}
	for _, r := range rows {
		if _, ok := order[r.Relation]; r.Status != "accepted" || !ok {
			continue
		}
		cur, ok := best[r.ElementID]
		a, c := rank(r), rank(cur)
		if !ok || a[0] < c[0] || (a[0] == c[0] && a[1] < c[1]) {
			best[r.ElementID] = r
		}
	}
	return best
}

// freeKey is a key for a property that its context does not have yet: the property's name, else with the class it
// belongs to, else also with a number.
func freeKey(ctx jsonObj, o *registry.Ontology, p *registry.PropertyDef) string {
	k := contextKey(p.Label, false)
	if !ctx.has(k) {
		return k
	}
	of := p.ID
	if c, ok := o.Classes[p.Domain]; ok {
		of = contextKey(c.Label, true)
	}
	k += "Of" + of
	free := k
	for n := 2; ctx.has(free); n++ {
		free = k + strconv.Itoa(n)
	}
	return free
}

// jsonldContext writes a JSON-LD context that names every class and property by its label and points it at the
// standard IRI where an exact or close match was accepted, and at our own IRI otherwise.
func jsonldContext(o *registry.Ontology, rows []Mapping, ontNS string) (string, error) {
	best := bestExact(rows)
	ctx := jsonObj{{"ont", ontNS}}
	for _, c := range o.ActiveClasses() {
		v := ontCURIE(c.ID)
		if b, ok := best[c.ID]; ok {
			v = b.IRI
		}
		ctx = append(ctx, jsonKV{contextKey(c.Label, true), v})
	}
	for _, p := range o.ActiveProperties("") {
		k := freeKey(ctx, o, p)
		id := ontCURIE(p.ID)
		if b, ok := best[p.ID]; ok {
			id = b.IRI
		}
		d := jsonObj{{"@id", id}}
		switch {
		case p.Kind == "object":
			d = append(d, jsonKV{"@type", "@id"})
		case p.Range == "date":
			d = append(d, jsonKV{"@type", rdf.XSD + "date"})
		case p.Range == "integer" || p.Range == "boolean":
			d = append(d, jsonKV{"@type", rdf.XSD + p.Range})
		}
		ctx = append(ctx, jsonKV{k, d})
	}
	raw, err := basic.Marshal(jsonObj{{"@context", ctx}})
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, raw, "", "  "); err != nil {
		return "", err
	}
	return out.String(), nil
}

// Restate returns the instance graph in standard terms: every entity also typed with the standard classes its
// class maps to (exact, close or broader), every fact repeated with the standard property.
func Restate(kb *rdf.Graph, reg *Registry, rows []Mapping) *rdf.Graph {
	g := rdf.NewGraph()
	for p, ns := range kb.Prefixes() {
		g.Bind(p, ns)
	}
	bindVocabularies(g, reg, rows)
	cls, prop := map[rdf.Term][]rdf.Term{}, map[rdf.Term][]rdf.Term{}
	for _, r := range rows {
		if r.Status != "accepted" || !slices.Contains([]string{"exactMatch", "closeMatch", "broadMatch"}, r.Relation) {
			continue
		}
		m := prop
		if r.ElementKind == "class" {
			m = cls
		}
		u := registry.IRI(r.ElementID)
		m[u] = append(m[u], rdf.I(r.IRI))
	}
	rdfType := rdf.I(rdf.RDF + "type")
	for _, t := range kb.Triples() {
		g.Add(t.S, t.P, t.O)
		if t.P == rdfType {
			for _, x := range cls[t.O] {
				g.Add(t.S, rdfType, x)
			}
			continue
		}
		for _, x := range prop[t.P] {
			g.Add(t.S, x, t.O)
		}
	}
	return g
}

// Extras plugs alignment into the registry's export: the mapping axioms of the OWL export and the sssom and
// jsonld-context formats. Review tags and the instance formats go to Next (the review and knowledge domains'
// own extras) when it is set.
type Extras struct {
	Al   *Aligner
	Next registry.Extras
}

var _ registry.Extras = (*Extras)(nil)

// bound returns the aligner bound to the context's scope and to the ontology being exported, which can be an older
// version than the one the aligner reads by itself.
func (e *Extras) bound(ctx context.Context, o *registry.Ontology) (*Aligner, error) {
	sc, ok := scope.From(ctx)
	if !ok {
		sc = e.Al.St.Scope()
	}
	a, err := e.Al.For(ctx, sc)
	if err != nil {
		return nil, err
	}
	a.Onto = staticOntology{O: o}
	return a, nil
}

// rows returns the mappings an export carries (mappings: accepted, all, none).
func (e *Extras) rows(ctx context.Context, o *registry.Ontology, mappings string) ([]Mapping, error) {
	if mappings == "none" {
		return []Mapping{}, nil
	}
	a, err := e.bound(ctx, o)
	if err != nil {
		return nil, err
	}
	if mappings == "all" {
		return a.Mappings(ctx, "accepted", "suggested")
	}
	return a.Mappings(ctx, "accepted")
}

// ReviewTags returns the review tags of Next, else of the aligner's tag port.
func (e *Extras) ReviewTags(ctx context.Context) (map[string]registry.ReviewTag, error) {
	if e.Next != nil {
		return e.Next.ReviewTags(ctx)
	}
	return e.Al.reviewTags(ctx)
}

// AddMappings writes the mappings into an OWL export.
func (e *Extras) AddMappings(ctx context.Context, g *rdf.Graph, o *registry.Ontology, mappings string) error {
	rows, err := e.rows(ctx, o, mappings)
	if err != nil {
		return err
	}
	reg, err := Vocabularies()
	if err != nil {
		return err
	}
	addMappings(g, o, reg, rows)
	return nil
}

// ExportData writes the sssom and jsonld-context formats, the instance formats go to Next.
func (e *Extras) ExportData(ctx context.Context, o *registry.Ontology, format, mappings string,
	review bool) (string, error) {
	switch format {
	case "sssom", "jsonld-context":
	default:
		if e.Next == nil {
			return "", registry.ErrFormat{Format: format, Needs: "the knowledge domain"}
		}
		return e.Next.ExportData(ctx, o, format, mappings, review)
	}
	rows, err := e.rows(ctx, o, mappings)
	if err != nil {
		return "", err
	}
	reg, err := Vocabularies()
	if err != nil {
		return "", err
	}
	if format == "sssom" {
		return sssom(o, reg, rows, rdf.ONT, store.Now()[:10]), nil
	}
	return jsonldContext(o, rows, rdf.ONT)
}

// The AlignService handler: every call is bound to the caller's scope. Unknown elements and terms are not found,
// refused decisions are invalid arguments, and writes under a time-travel view fail a precondition.

// Service implements AlignService over an aligner.
type Service struct {
	Al *Aligner
}

var _ alignv1connect.AlignServiceHandler = (*Service)(nil)

// NewService makes the handler.
func NewService(al *Aligner) *Service {
	return &Service{Al: al}
}

// Mount returns the service's route for rpc.Server.
func (s *Service) Mount() rpc.Mount {
	return func(opts ...connect.HandlerOption) (string, http.Handler) {
		return alignv1connect.NewAlignServiceHandler(s, opts...)
	}
}

// bind binds the aligner to the scope of a request. The returned context carries that scope.
func (s *Service) bind(ctx context.Context, sc *commonv1.Scope) (*Aligner, context.Context, error) {
	cur, err := rpc.ScopeOf(ctx, sc)
	if err != nil {
		return nil, ctx, err
	}
	a, err := s.Al.For(ctx, cur)
	return a, scope.With(ctx, cur), err
}

// reviewer is the reviewer of a request, "reviewer" when unset.
func reviewer(r string) string {
	return orStr(r, "reviewer")
}

// View returns every class and property with its slots.
func (s *Service) View(ctx context.Context, req *connect.Request[alignv1.ViewRequest]) (
	*connect.Response[alignv1.ViewResponse], error) {
	a, ctx, err := s.bind(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	v, err := a.View(store.WithView(ctx, registry.Point(req.Msg.GetAt())))
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(viewMsg(v)), nil
}

// Refresh runs the matcher again. Decided rows are kept.
func (s *Service) Refresh(ctx context.Context, req *connect.Request[alignv1.RefreshRequest]) (
	*connect.Response[alignv1.RefreshResponse], error) {
	a, ctx, err := s.bind(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	st, err := a.Refresh(ctx, reviewer(req.Msg.GetReviewer()))
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&alignv1.RefreshResponse{State: stateMsg(st)}), nil
}

// Decide applies one person's decision on a slot.
func (s *Service) Decide(ctx context.Context, req *connect.Request[alignv1.DecideRequest]) (
	*connect.Response[alignv1.DecideResponse], error) {
	m := req.Msg
	a, ctx, err := s.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	d, err := a.Decide(ctx, Decision{ElementID: m.GetId(), Vocab: m.GetVocab(), Action: m.GetAction(),
		Term: m.GetTerm(), Relation: m.GetRelation(), By: reviewer(m.GetReviewer()), Note: m.GetNote()})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&alignv1.DecideResponse{State: d.State, Term: d.Term, Relation: d.Relation}), nil
}

// BulkAccept accepts every strong undecided suggestion.
func (s *Service) BulkAccept(ctx context.Context, req *connect.Request[alignv1.BulkAcceptRequest]) (
	*connect.Response[alignv1.BulkAcceptResponse], error) {
	m := req.Msg
	a, ctx, err := s.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	minConf := 0.9
	if m.MinConfidence != nil {
		minConf = m.GetMinConfidence()
	}
	b, err := a.BulkAccept(ctx, minConf, m.GetVocab(), m.GetKind(), reviewer(m.GetReviewer()))
	if err != nil {
		return nil, err
	}
	out := &alignv1.BulkAcceptResponse{Accepted: i32(b.Accepted)}
	for _, it := range b.Items {
		out.Items = append(out.Items, &alignv1.BulkItem{Element: it.Element, Term: it.Term})
	}
	return connect.NewResponse(out), nil
}

// SearchTerms finds standard terms by name or by words of their definition.
func (s *Service) SearchTerms(_ context.Context, req *connect.Request[alignv1.SearchTermsRequest]) (
	*connect.Response[alignv1.SearchTermsResponse], error) {
	m := req.Msg
	ix, err := GetIndex("none")
	if err != nil {
		return nil, err
	}
	limit := int(m.GetLimit())
	if m.GetLimit() <= 0 {
		limit = 12
	}
	out := &alignv1.SearchTermsResponse{}
	for _, t := range ix.SearchTerms(m.GetQ(), m.GetKind(), m.GetVocab(), min(limit, 40)) {
		out.Terms = append(out.Terms, termMsg(t.Brief()))
	}
	return connect.NewResponse(out), nil
}

// GetTerm returns one standard term with where it sits.
func (s *Service) GetTerm(_ context.Context, req *connect.Request[alignv1.GetTermRequest]) (
	*connect.Response[alignv1.GetTermResponse], error) {
	reg, err := Vocabularies()
	if err != nil {
		return nil, err
	}
	d, err := TermInfo(reg, req.Msg.GetId())
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(termDetailMsg(d)), nil
}

// ListVocabularies lists every known vocabulary.
func (s *Service) ListVocabularies(context.Context, *connect.Request[alignv1.ListVocabulariesRequest]) (
	*connect.Response[alignv1.ListVocabulariesResponse], error) {
	reg, err := Vocabularies()
	if err != nil {
		return nil, err
	}
	out := &alignv1.ListVocabulariesResponse{}
	for _, v := range reg.List() {
		out.Vocabularies = append(out.Vocabularies, vocabMsg(v.Meta()))
	}
	return connect.NewResponse(out), nil
}

// Mappings returns the rows an export carries.
func (s *Service) Mappings(ctx context.Context, req *connect.Request[alignv1.MappingsRequest]) (
	*connect.Response[alignv1.MappingsResponse], error) {
	a, ctx, err := s.bind(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	statuses := []string{"accepted"}
	if req.Msg.GetMappings() == "all" {
		statuses = append(statuses, "suggested")
	}
	rows, err := a.Mappings(store.WithView(ctx, registry.Point(req.Msg.GetAt())), statuses...)
	if err != nil {
		return nil, err
	}
	out := &alignv1.MappingsResponse{}
	for _, r := range rows {
		out.Mappings = append(out.Mappings, &alignv1.Mapping{ElementId: r.ElementID, ElementKind: r.ElementKind,
			Term: slotTermMsg(&r.SlotTerm)})
	}
	return connect.NewResponse(out), nil
}

// What people decided on one class or property over time, read from the versions of its rows. What the matcher did is
// left out: it replaces its suggestions on every run.

// Event is one decision of the past. Action is accepted, relation (the match stayed and how close it is changed), note,
// rejected, no_match or taken_back.
type Event struct {
	At       string `json:"at"`
	By       string `json:"by"`
	Action   string `json:"action"`
	Vocab    string `json:"vocab"`
	Term     string `json:"term"`
	Label    string `json:"label"`
	Relation string `json:"relation"`
	Note     string `json:"note"`
}

// maxEvents is the most decisions a history lists.
const maxEvents = 100

// History returns the decisions on an element, newest first, those in one vocabulary when vocab names it.
func (a *Aligner) History(ctx context.Context, elementID, vocab string) ([]Event, error) {
	reg, err := Vocabularies()
	if err != nil {
		return nil, err
	}
	where := expr.InField("data", "element_id", elementID)
	byRow, mark := map[string][]store.Row{}, store.Mark{}
	for {
		const size = 2000
		vs, err := a.St.Range(ctx, store.Window{Kind: alignments.Name, Where: where, After: mark, Limit: size})
		if err != nil {
			return nil, err
		}
		for _, v := range vs {
			byRow[store.Str(v, "id")] = append(byRow[store.Str(v, "id")], v)
		}
		if len(vs) < size {
			break
		}
		mark = store.MarkOf(vs[len(vs)-1])
	}
	out := []Event{}
	for _, vs := range byRow {
		for _, e := range rowEvents(vs) {
			if vocab != "" && e.Vocab != vocab {
				continue
			}
			if t := reg.Find(e.Term); t != nil {
				e.Label = t.Label
			}
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(x, y Event) int {
		if c := strings.Compare(y.At, x.At); c != 0 {
			return c
		}
		return strings.Compare(x.Action+x.Term, y.Action+y.Term)
	})
	return out[:min(len(out), maxEvents)], nil
}

// rowEvents are the decisions in the versions of one row, oldest first.
func rowEvents(vs []store.Row) []Event {
	var out []Event
	was := map[string]any{"status": "suggested"}
	for _, v := range vs {
		now := store.Map(v, "data")
		if act := actionOf(was, now); act != "" {
			out = append(out, eventOf(act, store.Str(v, "tx_from"), store.Str(v, "author"), now))
		}
		was = now
	}
	last := vs[len(vs)-1]
	if gone := store.Str(last, "tx_to"); gone != "" && store.Str(was, "status") != "suggested" {
		out = append(out, eventOf("taken_back", gone, "", was))
	}
	return out
}

// actionOf says what a person did between two versions of a row, empty when nothing.
func actionOf(was, now map[string]any) string {
	before, after := store.Str(was, "status"), store.Str(now, "status")
	switch {
	case before != after && after == "suggested":
		return "taken_back"
	case before != after:
		return after
	case after == "suggested":
		return ""
	case store.Str(was, "relation") != store.Str(now, "relation"):
		return "relation"
	case store.Str(was, "note") != store.Str(now, "note"):
		return "note"
	}
	return ""
}

// eventOf makes the event of a row's data.
func eventOf(action, at, by string, data map[string]any) Event {
	e := Event{At: at, By: by, Action: action, Vocab: store.Str(data, "vocab"), Term: store.Str(data, "term"),
		Relation: store.Str(data, "relation"), Note: store.Str(data, "note")}
	if e.Term == noTerm {
		e.Term = ""
	}
	return e
}

// The offline matcher: which standard term a learned class or property corresponds to, how, and how surely.
//
// For a learned element e and a standard term t four signals in [0, 1] are computed: name (agreement of the
// normalised names, IDF-weighted token overlap, a trigram fallback for spelling variants), meaning (IDF-weighted
// cosine of the definitions and whether one definition names the other term), structure (whether parent, domain
// and range agree with what was matched for them) and head (the name of t is the head of the name of e). They are
// combined as raw = (0.62 N + 0.38 meaning) guard + 0.24 (structure - 0.5), N = max(name, 0.8 head), guard =
// 0.7 + 0.3 min(1, meaning / 0.3), and confidence is a logistic function of raw fitted on the labelled set.
// Nothing here calls a model service.

// relations are the SKOS mapping relations, in the order the screen lists them.
var relations = []string{"exactMatch", "closeMatch", "broadMatch", "narrowMatch", "relatedMatch"}

// suggestAt is the confidence under which a candidate is kept as an alternative but not put forward.
const suggestAt = 0.5

// stop are the words left out of definitions.
var stop = basic.SetOf(strings.Fields(`
a an the of or and to in on for with by as at from that which who whom whose is are was were be been being it its
this these those such some any each other not no can may might must shall should will would e g i etc used use one
two more most also than then there their they them he she his her we us our you your into about over under between
within per via has have had do does did so if but when where what how thing things something someone anyone relate
relates kind type form given certain specific particular either both`))

// datatypeRanges are the standard terms a data property's range fits.
var datatypeRanges = map[string]map[string]bool{
	"string": basic.SetOf([]string{"schema:Text", "schema:URL", "schema:CssSelectorType", "schema:XPathType",
		"schema:PronounceableText"}),
	"enum": basic.SetOf([]string{"schema:Text", "schema:Enumeration", "schema:DefinedTerm"}),
	"date": basic.SetOf([]string{"schema:Date", "schema:DateTime"}),
	"money": basic.SetOf([]string{"schema:MonetaryAmount", "schema:Number", "schema:PriceSpecification",
		"fibo-fnd-acc-cur:MonetaryAmount", "fibo-fnd-acc-cur:AmountOfMoney", "fibo-fnd-acc-cur:MonetaryPrice"}),
	"number":  basic.SetOf([]string{"schema:Number", "schema:Float", "schema:QuantitativeValue"}),
	"integer": basic.SetOf([]string{"schema:Integer", "schema:Number", "schema:QuantitativeValue"}),
	"boolean": basic.SetOf([]string{"schema:Boolean"}),
}

// schemaDatatypes are the schema.org classes that are datatypes, never matched as classes.
var schemaDatatypes = basic.SetOf([]string{"schema:Text", "schema:URL", "schema:Number", "schema:Integer",
	"schema:Float",
	"schema:Boolean", "schema:Date", "schema:DateTime", "schema:Time", "schema:CssSelectorType", "schema:XPathType",
	"schema:PronounceableText", "schema:DataType"})

// cal is the logistic calibration of the raw score without a sentence embedder.
var cal = [2]float64{6.35, -2.68}

var (
	hasIsRe   = regexp.MustCompile(`^(has|is) `)
	articleRe = regexp.MustCompile(`^(a|an|the) `)
)

// counter counts keys and remembers the order they came in.
type counter struct {
	keys []string
	n    map[string]int
}

// newCounter counts words in order of first appearance.
func newCounter(ws []string) *counter {
	c := &counter{n: map[string]int{}}
	for _, w := range ws {
		if _, ok := c.n[w]; !ok {
			c.keys = append(c.keys, w)
		}
		c.n[w]++
	}
	return c
}

// content returns the content words of a text, singularised.
func content(text string) []string {
	var out []string
	for _, t := range textutil.Tokens(text) {
		if !stop[t] && len(t) > 1 && !textutil.Digits(t) {
			out = append(out, textutil.Singular(t))
		}
	}
	return out
}

// trigrams returns the set of three-character substrings.
func trigrams(s string) map[string]bool {
	r := []rune(s)
	out := map[string]bool{}
	for i := 0; i+3 <= len(r); i++ {
		out[string(r[i:i+3])] = true
	}
	return out
}

// trigramDice is the Dice coefficient of the character trigrams of two strings.
func trigramDice(a, b string) float64 {
	ga, gb := trigrams(a), trigrams(b)
	if len(ga) == 0 || len(gb) == 0 {
		return 0
	}
	n := 0
	for g := range ga {
		if gb[g] {
			n++
		}
	}
	return 2 * float64(n) / float64(len(ga)+len(gb))
}

// signals are the named scores of a candidate, in the order they are written.
type signals struct {
	Keys []string
	Vals map[string]float64
}

// set sets a signal, appending its name the first time.
func (s *signals) set(k string, v float64) {
	if s.Vals == nil {
		s.Vals = map[string]float64{}
	}
	if _, ok := s.Vals[k]; !ok {
		s.Keys = append(s.Keys, k)
	}
	s.Vals[k] = v
}

// Get returns a signal, zero when absent.
func (s signals) Get(k string) float64 {
	return s.Vals[k]
}

// candidate is one standard term put up for a learned element.
type candidate struct {
	Term       *Term
	Confidence float64
	Relation   string
	Signals    signals
	Why        []string
	Raw        float64
}

// Embedder is the optional sentence embedder. The Go build has none, so the matcher runs on names, glosses and
// structure alone. Name is what the state records.
type Embedder struct {
	Name string
}

// newEmbedder reads the align.embedder setting. none, off, empty and auto (which falls back silently when no
// embedder is installed) give the lexical matcher. A named model cannot be loaded in this build.
func newEmbedder(spec string) (Embedder, error) {
	if strings.HasPrefix(spec, "m2v:") || strings.HasPrefix(spec, "st:") {
		return Embedder{}, fmt.Errorf("cannot load the alignment embedder '%s': sentence embedders are not "+
			"available in the Go build", spec)
	}
	return Embedder{Name: "none"}, nil
}

// Index is everything precomputed about the vocabularies: names, gloss vectors, IDF and inverted indexes.
type Index struct {
	Vocabs     *Registry
	Embedder   Embedder
	terms      []*Term
	names      [][]string
	nameTokens []map[string]bool
	gloss      []*counter
	idf        map[string]float64
	idfDef     float64
	gnorm      []float64
	byName     map[string][]int
	byToken    map[string][]int
	byGloss    map[string][]int
	propsOf    map[string]map[string]bool
}

// termNames returns the normalised names of a term, label first.
func termNames(t *Term) []string {
	names := []string{textutil.NormLabel(t.Label)}
	for _, a := range t.Alt {
		names = append(names, textutil.NormLabel(a))
	}
	local := textutil.NormLabel(t.ID[strings.Index(t.ID, ":")+1:])
	if local != "" && !slices.Contains(names, local) {
		names = append(names, local)
	}
	if t.Kind == "property" {
		for _, nm := range append([]string(nil), names...) {
			bare := hasIsRe.ReplaceAllString(nm, "")
			if bare != nm && !slices.Contains(names, bare) {
				names = append(names, bare)
			}
		}
	}
	out := names[:0:0]
	for _, n := range names {
		if n != "" {
			out = append(out, n)
		}
	}
	return out
}

// newIndex precomputes the index of a set of vocabularies.
func newIndex(vocabs *Registry, emb Embedder) *Index {
	ix := &Index{Vocabs: vocabs, Embedder: emb, byName: map[string][]int{}, byToken: map[string][]int{},
		byGloss: map[string][]int{}, propsOf: map[string]map[string]bool{}}
	df := map[string]int{}
	for _, v := range vocabs.List() {
		for _, t := range v.List() {
			if t.Kind == "class" && schemaDatatypes[t.ID] {
				continue
			}
			ix.terms = append(ix.terms, t)
			names := termNames(t)
			ix.names = append(ix.names, names)
			toks := map[string]bool{}
			if len(names) > 0 {
				toks = basic.SetOf(strings.Fields(names[0]))
			}
			ix.nameTokens = append(ix.nameTokens, toks)
			g := newCounter(content(t.Comment))
			ix.gloss = append(ix.gloss, g)
			seen := map[string]bool{}
			for _, w := range g.keys {
				seen[w] = true
			}
			for w := range toks {
				seen[w] = true
			}
			for w := range seen {
				df[w]++
			}
		}
	}
	ix.finish(df)
	return ix
}

// finish computes IDF, gloss norms and the inverted indexes.
func (ix *Index) finish(df map[string]int) {
	n := float64(len(ix.terms))
	ix.idfDef = math.Log(1 + n)
	ix.idf = make(map[string]float64, len(df))
	for w, c := range df {
		ix.idf[w] = math.Log(1 + n/float64(c))
	}
	for i, t := range ix.terms {
		g := ix.gloss[i]
		s := 0.0
		for _, w := range g.keys {
			x := float64(g.n[w]) * ix.idfOf(w)
			s += x * x
		}
		ix.gnorm = append(ix.gnorm, orOne(math.Sqrt(s)))
		for _, nm := range ix.names[i] {
			ix.byName[nm] = append(ix.byName[nm], i)
			for w := range strings.FieldsSeq(nm) {
				ix.byToken[w] = append(ix.byToken[w], i)
			}
		}
		for _, w := range g.keys {
			ix.byGloss[w] = append(ix.byGloss[w], i)
		}
		if t.Kind == "property" {
			for _, d := range t.Domains {
				if ix.propsOf[d] == nil {
					ix.propsOf[d] = map[string]bool{}
				}
				for _, nm := range ix.names[i] {
					ix.propsOf[d][nm] = true
				}
			}
		}
	}
}

// orOne is a weight, 1 when it is not set.
func orOne(x float64) float64 {
	if x == 0 {
		return 1
	}
	return x
}

// idfOf is the IDF of a word, the default for unseen words.
func (ix *Index) idfOf(w string) float64 {
	if v, ok := ix.idf[w]; ok {
		return v
	}
	return ix.idfDef
}

// w is the summed IDF of a set of words.
func (ix *Index) w(toks map[string]bool) float64 {
	keys := make([]string, 0, len(toks))
	for t := range toks {
		keys = append(keys, t)
	}
	sort.Strings(keys)
	s := 0.0
	for _, t := range keys {
		s += ix.idfOf(t)
	}
	return s
}

// ancestors returns up to 40 ancestors of a standard term.
func (ix *Index) ancestors(tid string) []string {
	t := ix.Vocabs.Find(tid)
	if t == nil {
		return nil
	}
	return ix.Vocabs.ByID[t.Vocab].Ancestors(tid, 40)
}

var (
	indexMu  sync.Mutex
	indexKey string
	indexVal *Index
)

// GetIndex returns the index of every known vocabulary for an embedder setting, built once per change.
func GetIndex(embedder string) (*Index, error) {
	reg, err := Vocabularies()
	if err != nil {
		return nil, err
	}
	emb, err := newEmbedder(embedder)
	if err != nil {
		return nil, err
	}
	key := fmt.Sprintf("%p|%s", reg, emb.Name)
	indexMu.Lock()
	defer indexMu.Unlock()
	if indexVal == nil || indexKey != key {
		indexVal, indexKey = newIndex(reg, emb), key
	}
	return indexVal, nil
}

// pname is one name of a learned element: the normalised name, its weight and its source (label or alias).
type pname struct {
	name   string
	weight float64
	src    string
}

// profile is what the matcher knows about one learned element.
type profile struct {
	ID        string
	Kind      string
	names     []pname
	gloss     *counter
	context   map[string]bool
	Parent    string
	Domain    string
	Range     string
	PKind     string
	propNames []map[string]bool
}

// definitionOf drops the placeholder definition the heuristic backend writes.
func definitionOf(d string) string {
	if strings.HasPrefix(strings.ToLower(d), "relates things as in") {
		return ""
	}
	return d
}

// aliasIsInverse tells whether a normalised alias is the name of the inverse (written ~name).
func aliasIsInverse(aliases []string, alias string) bool {
	for _, a := range aliases {
		if strings.HasPrefix(a, "~") && textutil.NormLabel(a[1:]) == alias {
			return true
		}
	}
	return false
}

// profileNames returns the names of an element: its label, then its aliases at a discount.
func profileNames(label string, aliases []string) []pname {
	names := []pname{{textutil.NormLabel(label), 1.0, "label"}}
	for _, a := range aliases {
		a = articleRe.ReplaceAllString(textutil.NormLabel(strings.TrimLeft(a, "~")), "")
		if a == "" || aliasIsInverse(aliases, a) {
			continue
		}
		dup := false
		for _, n := range names {
			dup = dup || n.name == a
		}
		if !dup {
			names = append(names, pname{a, 0.92, "alias"})
		}
	}
	return names
}

// addContent adds the content words of a text to a set.
func addContent(set map[string]bool, text string) {
	for _, w := range content(text) {
		set[w] = true
	}
}

// newProfile reads what the matcher needs of a class or property.
func newProfile(o *registry.Ontology, el registry.Element) *profile {
	var label, def string
	var aliases []string
	c, isClass := el.(*registry.ClassDef)
	p, _ := el.(*registry.PropertyDef)
	if isClass {
		label, def, aliases = c.Label, c.Definition, c.Aliases
	} else {
		label, def, aliases = p.Label, p.Definition, p.Aliases
	}
	pr := &profile{names: profileNames(label, aliases), gloss: newCounter(content(definitionOf(def))),
		context: map[string]bool{}}
	for _, w := range pr.gloss.keys {
		pr.context[w] = true
	}
	for _, n := range pr.names {
		for w := range strings.FieldsSeq(n.name) {
			pr.context[w] = true
		}
	}
	if isClass {
		pr.ID, pr.Kind, pr.Parent = c.ID, "class", basic.Deref(c.Parent)
		if pc, ok := o.Classes[pr.Parent]; ok {
			addContent(pr.context, pc.Label)
		}
		pr.propNames = classPropNames(o, c.ID)
		return pr
	}
	pr.ID, pr.Kind, pr.Domain, pr.Range, pr.PKind = p.ID, "property", p.Domain, p.Range, p.Kind
	for _, cid := range []string{p.Domain, objectRange(p)} {
		if cc, ok := o.Classes[cid]; ok && cid != "" {
			addContent(pr.context, cc.Label)
		}
	}
	return pr
}

// objectRange is the range class of an object property, empty for a data property.
func objectRange(p *registry.PropertyDef) string {
	if p.Kind == "object" {
		return p.Range
	}
	return ""
}

// classPropNames returns the names of each property declared on a class or below it.
func classPropNames(o *registry.Ontology, id string) []map[string]bool {
	family := basic.SetOf(append(o.Descendants(id), id))
	var out []map[string]bool
	for _, p := range o.ActiveProperties("") {
		if !family[p.Domain] {
			continue
		}
		names := map[string]bool{textutil.NormLabel(p.Label): true}
		for _, a := range p.Aliases {
			if !strings.HasPrefix(a, "~") {
				names[articleRe.ReplaceAllString(textutil.NormLabel(a), "")] = true
			}
		}
		out = append(out, names)
	}
	return out
}

// byVocab is the ranked candidates of one element per vocabulary, vocabularies in the order first seen.
type byVocab struct {
	Order []string
	Cands map[string][]*candidate
}

// Get returns the candidates of a vocabulary.
func (b *byVocab) Get(vid string) []*candidate {
	return b.Cands[vid]
}

// put sets the candidates of a vocabulary.
func (b *byVocab) put(vid string, cs []*candidate) {
	if b.Cands == nil {
		b.Cands = map[string][]*candidate{}
	}
	if _, ok := b.Cands[vid]; !ok {
		b.Order = append(b.Order, vid)
	}
	b.Cands[vid] = cs
}

// matcher matches the elements of one ontology against the index.
type matcher struct {
	o         *registry.Ontology
	ix        *Index
	TopK      int
	vocabIDs  map[string]bool
	classBest map[string]map[string][]string
	conf      map[[2]string]float64
	lead      map[[2]string]float64
}

// newMatcher makes a matcher, vocabs limits it to some vocabularies (all when empty).
func newMatcher(o *registry.Ontology, ix *Index, vocabs []string, topK int) *matcher {
	if len(vocabs) == 0 {
		vocabs = ix.Vocabs.Order
	}
	ids := map[string]bool{}
	for _, v := range vocabs {
		if _, ok := ix.Vocabs.ByID[v]; ok {
			ids[v] = true
		}
	}
	return &matcher{o: o, ix: ix, TopK: topK, vocabIDs: ids, classBest: map[string]map[string][]string{},
		conf: map[[2]string]float64{}, lead: map[[2]string]float64{}}
}

// nameMatch is the outcome of the name signal.
type nameMatch struct {
	score, head float64
	how, via    string
}

// overlap scores two names that are not equal: shared words weighted by IDF, with a head-noun check.
func (m *matcher) overlap(p *profile, nm pname, tn string, head float64) (float64, float64) {
	ix := m.ix
	ltoks, ttoks := strings.Fields(nm.name), strings.Fields(tn)
	lset, tset := basic.SetOf(ltoks), basic.SetOf(ttoks)
	common, backed, union, extra := map[string]bool{}, map[string]bool{}, map[string]bool{}, false
	for w := range lset {
		union[w] = true
		if tset[w] {
			common[w] = true
		}
	}
	for w := range tset {
		union[w] = true
		if !lset[w] && p.context[w] {
			backed[w] = true
		} else if !lset[w] {
			extra = true
		}
	}
	if len(common) == 0 {
		return 0, head
	}
	s := (ix.w(common) + 0.8*ix.w(backed)) / ix.w(union)
	sameHead := ttoks[len(ttoks)-1] == ltoks[len(ltoks)-1]
	if !sameHead {
		s *= 0.6
	} else if extra {
		s *= 0.75
	}
	if len(common) == len(tset) && len(tset) < len(lset) && sameHead {
		head = math.Max(head, nm.weight*(0.6+0.4*ix.w(tset)/ix.w(lset)))
	}
	return s, head
}

// name computes the name and head signals of a term for an element.
func (m *matcher) name(p *profile, i int) nameMatch {
	var out nameMatch
	for _, nm := range p.names {
		for _, tn := range m.ix.names[i] {
			var s float64
			h := "overlap"
			if tn == nm.name {
				s, h = 1.0, "equal"
			} else {
				s, out.head = m.overlap(p, nm, tn, out.head)
				if s == 0 && !sharesWord(nm.name, tn) && len([]rune(nm.name)) > 5 && len([]rune(tn)) > 5 {
					if d := trigramDice(nm.name, tn); d >= 0.72 {
						s, h = 0.9*d, "spelling"
					}
				}
			}
			if s*nm.weight > out.score {
				out.score, out.how, out.via = s*nm.weight, h+":"+nm.src, nm.name
			}
		}
	}
	return out
}

// sharesWord tells whether two names have a word in common.
func sharesWord(a, b string) bool {
	bs := basic.SetOf(strings.Fields(b))
	for w := range strings.FieldsSeq(a) {
		if bs[w] {
			return true
		}
	}
	return false
}

// meaning computes the meaning signal and its parts (gloss, mention).
func (m *matcher) meaning(p *profile, i int) (float64, float64, float64) {
	ix, g := m.ix, m.ix.gloss[i]
	gl, mention := 0.0, 0.0
	if len(p.gloss.keys) > 0 {
		dot, pn := 0.0, 0.0
		for _, w := range p.gloss.keys {
			c := float64(p.gloss.n[w])
			if gc, ok := g.n[w]; ok {
				dot += c * ix.idfOf(w) * float64(gc) * ix.idfOf(w)
			}
			x := c * ix.idfOf(w)
			pn += x * x
		}
		gl = math.Min(1.0, 2.5*dot/(orOne(math.Sqrt(pn))*ix.gnorm[i]))
	}
	tname := ix.nameTokens[i]
	if len(tname) > 0 {
		all := true
		for w := range tname {
			_, ok := p.gloss.n[w]
			all = all && ok
		}
		if all {
			mention = 0.85
		}
	}
	return math.Max(gl, mention), gl, mention
}

// familyOf returns the best matches of a learned class in a vocabulary with all their ancestors.
func (m *matcher) familyOf(cid, vocab string) map[string]bool {
	out := map[string]bool{}
	for _, tid := range m.classBest[cid][vocab] {
		out[tid] = true
		for _, a := range m.ix.ancestors(tid) {
			out[a] = true
		}
	}
	return out
}

// meets tells whether a set holds any of a list.
func meets(set map[string]bool, xs []string) bool {
	for _, x := range xs {
		if set[x] {
			return true
		}
	}
	return false
}

// classStructure scores whether a standard class fits where the learned class sits.
func (m *matcher) classStructure(p *profile, t *Term) (float64, string) {
	ix := m.ix
	score, note := 0.5, ""
	if above := m.classBest[p.Parent][t.Vocab]; len(above) > 0 {
		mine := basic.SetOf(append(ix.ancestors(t.ID), t.ID))
		score = 0.3
		if meets(mine, above) {
			score, note = 1.0, "sits under the match of its parent class"
		}
	}
	if len(p.propNames) > 0 {
		theirs := map[string]bool{}
		for _, tid := range append([]string{t.ID}, ix.ancestors(t.ID)...) {
			for n := range ix.propsOf[tid] {
				theirs[n] = true
			}
		}
		hits := 0
		for _, names := range p.propNames {
			for n := range names {
				if theirs[n] {
					hits++
					break
				}
			}
		}
		if hits > 0 {
			score = math.Max(score, map[bool]float64{true: 0.75, false: 1.0}[hits == 1])
			if note != "" {
				note += ", "
			}
			note += fmt.Sprintf("%d of its properties exist on this term", hits)
		}
	}
	return score, note
}

// rangeScore scores the range of a standard property against the learned property's range.
func (m *matcher) rangeScore(p *profile, t *Term) (float64, string, bool) {
	if p.PKind == "data" {
		want := datatypeRanges[p.Range]
		rng := basic.SetOf(t.Ranges)
		for _, r := range t.Ranges {
			for _, a := range m.ix.ancestors(r) {
				rng[a] = true
			}
		}
		ok := false
		for w := range want {
			ok = ok || rng[w]
		}
		if t.Vocab != "schema" && !ok {
			return 0, "", false
		}
		if ok {
			return 1.0, "its range fits a " + p.Range + " value", true
		}
		return 0.2, "", true
	}
	mine := m.familyOf(p.Range, t.Vocab)
	if len(mine) == 0 {
		return 0, "", false
	}
	if meets(mine, t.Ranges) {
		return 1.0, "its range fits the match of " + m.o.Classes[p.Range].Label, true
	}
	onlyData := t.Vocab == "schema"
	for _, r := range t.Ranges {
		onlyData = onlyData && schemaDatatypes[r]
	}
	if onlyData {
		return 0.1, "", true
	}
	return 0.3, "", true
}

// propertyStructure scores whether a standard property's domain and range fit the learned property's.
func (m *matcher) propertyStructure(p *profile, t *Term) (float64, string) {
	var scores []float64
	var notes []string
	if len(t.Domains) > 0 {
		if mine := m.familyOf(p.Domain, t.Vocab); len(mine) > 0 {
			if meets(mine, t.Domains) {
				scores = append(scores, 1.0)
				notes = append(notes, "its domain fits the match of "+m.o.Classes[p.Domain].Label)
			} else {
				scores = append(scores, 0.15)
			}
		}
	}
	if len(t.Ranges) > 0 {
		if s, note, ok := m.rangeScore(p, t); ok {
			scores = append(scores, s)
			if note != "" {
				notes = append(notes, note)
			}
		}
	}
	if len(scores) == 0 {
		return 0.5, strings.Join(notes, ", ")
	}
	sum := 0.0
	for _, s := range scores {
		sum += s
	}
	return sum / float64(len(scores)), strings.Join(notes, ", ")
}

// structure scores the neighbourhood of a term against the element's.
func (m *matcher) structure(p *profile, t *Term) (float64, string) {
	if p.Kind == "class" {
		return m.classStructure(p, t)
	}
	return m.propertyStructure(p, t)
}

// pool gathers the terms worth scoring: those sharing a name, a word of a name or a rare word of the definition.
func (m *matcher) pool(p *profile) []int {
	ix := m.ix
	pool := map[int]bool{}
	add := func(is []int) {
		for _, i := range is {
			pool[i] = true
		}
	}
	for _, nm := range p.names {
		add(ix.byName[nm.name])
		for w := range strings.FieldsSeq(nm.name) {
			if len(ix.byToken[w]) < 400 {
				add(ix.byToken[w])
			}
		}
	}
	var rare []string
	for _, w := range p.gloss.keys {
		if _, ok := ix.byGloss[w]; ok {
			rare = append(rare, w)
		}
	}
	sort.SliceStable(rare, func(a, b int) bool { return len(ix.byGloss[rare[a]]) < len(ix.byGloss[rare[b]]) })
	for k, w := range rare {
		if k < 8 && len(ix.byGloss[w]) < 250 {
			add(ix.byGloss[w])
		}
	}
	if len(pool) == 0 {
		return m.spelledLike(p.names[0].name)
	}
	return basic.SortedKeys(pool)
}

// spelledLike are the terms whose name is spelled much like a label.
func (m *matcher) spelledLike(label string) []int {
	var out []int
	for i, ns := range m.ix.names {
		if len(ns) > 0 && trigramDice(label, ns[0]) > 0.6 {
			out = append(out, i)
		}
	}
	return out
}

// relationOf reads the relation off the kind of evidence.
func relationOf(nm nameMatch, src string, meaning, conf float64) string {
	switch {
	case nm.score >= 0.999 && src == "label":
		return "exactMatch"
	case nm.head > nm.score:
		return "broadMatch"
	case nm.score >= 0.9 || (nm.score >= 0.6 && meaning >= 0.5), conf >= 0.6:
		return "closeMatch"
	}
	return "relatedMatch"
}

// whyOf says in words why a term was put up.
func (m *matcher) whyOf(nm nameMatch, i int, gl, mention float64, note string) []string {
	kind, src, _ := strings.Cut(nm.how, ":")
	why := []string{}
	switch {
	case kind == "equal" && src == "label":
		why = append(why, "same name")
	case kind == "equal":
		why = append(why, "same name as the alias “"+nm.via+"”")
	case nm.head > nm.score:
		why = append(why, "“"+m.ix.names[i][0]+"” is the head of the name: a broader term")
	case kind == "spelling":
		why = append(why, "a spelling variant of the name")
	case nm.score >= 0.3 && src == "label":
		why = append(why, "the names share words")
	case nm.score >= 0.3:
		why = append(why, "shares words with the alias “"+nm.via+"”")
	}
	if gl >= mention && gl >= 0.35 {
		why = append(why, "the definitions use the same words")
	} else if mention > gl && mention >= 0.35 {
		why = append(why, "our own description names this term")
	}
	if note != "" {
		why = append(why, note)
	}
	return why
}

// score scores one term for an element, nil when the name says nothing.
func (m *matcher) score(p *profile, i int) *candidate {
	t := m.ix.terms[i]
	nm := m.name(p, i)
	meaning, gl, mention := m.meaning(p, i)
	if nm.score < 0.3 && nm.head < 0.5 {
		return nil
	}
	st, note := m.structure(p, t)
	n := math.Max(nm.score, 0.8*nm.head)
	guard := 0.7 + 0.3*math.Min(1.0, meaning/0.3)
	raw := (0.62*n+0.38*meaning)*guard + 0.24*(st-0.5)
	conf := 1 / (1 + math.Exp(-(cal[0]*raw + cal[1])))
	_, src, _ := strings.Cut(nm.how, ":")
	c := &candidate{Term: t, Confidence: conf, Relation: relationOf(nm, src, meaning, conf), Raw: raw,
		Why: m.whyOf(nm, i, gl, mention, note)}
	for _, kv := range []struct {
		k string
		v float64
	}{{"name", nm.score}, {"head", nm.head}, {"meaning", meaning}, {"structure", st}, {"gloss", gl},
		{"mention", mention}} {
		c.Signals.set(kv.k, kv.v)
	}
	return c
}

// sortCands orders candidates by raw score, then term id.
func sortCands(cs []*candidate) {
	sort.SliceStable(cs, func(a, b int) bool {
		if cs[a].Raw != cs[b].Raw {
			return cs[a].Raw > cs[b].Raw
		}
		return cs[a].Term.ID < cs[b].Term.ID
	})
}

// Candidates scores every term of the pool for an element, best first.
func (m *matcher) Candidates(p *profile) []*candidate {
	var out []*candidate
	for _, i := range m.pool(p) {
		t := m.ix.terms[i]
		if t.Kind != p.Kind || !m.vocabIDs[t.Vocab] {
			continue
		}
		if c := m.score(p, i); c != nil {
			out = append(out, c)
		}
	}
	sortCands(out)
	return out
}

// top keeps the best TopK candidates per vocabulary.
func (m *matcher) top(cands []*candidate) *byVocab {
	by := &byVocab{Cands: map[string][]*candidate{}}
	for _, c := range cands {
		v := c.Term.Vocab
		if len(by.Cands[v]) < m.TopK {
			by.put(v, append(by.Cands[v], c))
		}
	}
	return by
}

// capByParent caps a child's candidate at the parent's confidence for a term the parent ranked under its best.
func (m *matcher) capByParent(c *registry.ClassDef, cands []*candidate) {
	parent := basic.Deref(c.Parent)
	for _, x := range cands {
		seen, ok := m.conf[[2]string{parent, x.Term.ID}]
		lead := m.lead[[2]string{parent, x.Term.Vocab}]
		if ok && seen < lead && x.Confidence > seen {
			x.Confidence = seen
			x.Raw = math.Min(x.Raw, (math.Log(seen/(1-seen))-cal[1])/cal[0])
			x.Why = append(x.Why, "“"+m.o.Classes[parent].Label+"”, its parent, already preferred another term")
		}
	}
	sortCands(cands)
}

// inherit gives a class with no match of its own the match of its parent, as a broader term.
func (m *matcher) inherit(c *registry.ClassDef, by *byVocab) {
	parent := basic.Deref(c.Parent)
	for _, vid := range m.ix.Vocabs.Order {
		above, ok := m.classBest[parent][vid]
		if !ok || len(above) == 0 {
			continue
		}
		best := by.Get(vid)
		t := m.ix.Vocabs.Find(above[0])
		pc := m.conf[[2]string{parent, above[0]}]
		if t == nil || pc < suggestAt {
			continue
		}
		dup := false
		for _, b := range best {
			dup = dup || b.Term.ID == t.ID
		}
		if dup {
			continue
		}
		inh := &candidate{Term: t, Confidence: 0.85 * pc, Relation: "broadMatch",
			Why: []string{"its parent class “" + m.o.Classes[parent].Label + "” matches this term"}}
		for _, k := range []string{"name", "head", "meaning"} {
			inh.Signals.set(k, 0)
		}
		inh.Signals.set("structure", 1)
		inh.Signals.set("inherited", 1)
		all := append([]*candidate{inh}, best...)
		sort.SliceStable(all, func(a, b int) bool { return all[a].Confidence > all[b].Confidence })
		by.put(vid, all[:min(m.TopK, len(all))])
	}
}

// Run matches the whole ontology: classes first, parents before children, so that structure can use what was
// found above, then properties, which lean on the matches of their domain and range classes.
func (m *matcher) Run() map[string]*byVocab {
	o, out := m.o, map[string]*byVocab{}
	classes := o.ActiveClasses()
	sort.SliceStable(classes, func(a, b int) bool {
		da, db := o.Depth(classes[a].ID), o.Depth(classes[b].ID)
		if da != db {
			return da < db
		}
		return classes[a].Label < classes[b].Label
	})
	for _, c := range classes {
		cands := m.Candidates(newProfile(o, c))
		if basic.Deref(c.Parent) != "" {
			m.capByParent(c, cands)
		}
		by := m.top(cands)
		if basic.Deref(c.Parent) != "" {
			m.inherit(c, by)
		}
		out[c.ID] = by
		m.classBest[c.ID] = map[string][]string{}
		for _, vid := range by.Order {
			cs := by.Cands[vid]
			best := []string{}
			if len(cs) > 0 && cs[0].Confidence >= suggestAt {
				best = append(best, cs[0].Term.ID)
			}
			m.classBest[c.ID][vid] = best
			m.lead[[2]string{c.ID, vid}] = 0
			if len(cs) > 0 {
				m.lead[[2]string{c.ID, vid}] = cs[0].Confidence
			}
			for _, x := range cs {
				m.conf[[2]string{c.ID, x.Term.ID}] = x.Confidence
			}
		}
	}
	for _, p := range o.ActiveProperties("") {
		out[p.ID] = m.top(m.Candidates(newProfile(o, p)))
	}
	return out
}

// searchScore scores a term's names against a query for picking a term by hand, false when it does not match.
func (ix *Index) searchScore(i int, n string, qt map[string]bool) (float64, bool) {
	nm := ix.names[i][0]
	common := 0
	for w := range qt {
		if ix.nameTokens[i][w] {
			common++
		}
	}
	switch {
	case nm == n:
		return 3.0, true
	case strings.HasPrefix(nm, n) || textutil.AnyPrefix(ix.names[i], n):
		return 2.0, true
	case common == len(qt) || strings.Contains(nm, n):
		return 1.5, true
	case common > 0:
		return 0.6 * float64(common) / float64(len(qt)), true
	}
	for x := range qt {
		hit := false
		for _, w := range ix.gloss[i].keys {
			hit = hit || strings.HasPrefix(w, x)
		}
		if !hit {
			return 0, false
		}
	}
	return 0.4, true
}

// SearchTerms looks standard terms up by name, then by words of their definition (for picking one by hand).
func (ix *Index) SearchTerms(q, kind, vocab string, limit int) []*Term {
	n := textutil.NormLabel(q)
	if n == "" {
		return []*Term{}
	}
	qt := basic.SetOf(strings.Fields(n))
	type hit struct {
		i int
		s float64
	}
	var hits []hit
	for i, t := range ix.terms {
		if (kind != "" && t.Kind != kind) || (vocab != "" && t.Vocab != vocab) || len(ix.names[i]) == 0 {
			continue
		}
		if s, ok := ix.searchScore(i, n, qt); ok {
			hits = append(hits, hit{i, s - 0.002*float64(len([]rune(ix.names[i][0])))})
		}
	}
	sort.SliceStable(hits, func(a, b int) bool {
		if hits[a].s != hits[b].s {
			return hits[a].s > hits[b].s
		}
		return ix.terms[hits[a].i].ID < ix.terms[hits[b].i].ID
	})
	out := []*Term{}
	for k, h := range hits {
		if k < limit {
			out = append(out, ix.terms[h.i])
		}
	}
	return out
}

// elements returns the active classes, then the active properties, each by label.
func elements(o *registry.Ontology) []registry.Element {
	var out []registry.Element
	for _, c := range o.ActiveClasses() {
		out = append(out, c)
	}
	for _, p := range o.ActiveProperties("") {
		out = append(out, p)
	}
	return out
}

// elementInfo returns the kind, label and id of an element.
func elementInfo(el registry.Element) (string, string, string) {
	if c, ok := el.(*registry.ClassDef); ok {
		return "class", c.Label, c.ID
	}
	p := el.(*registry.PropertyDef)
	return "property", p.Label, p.ID
}

// The Aligner: mappings from the learned ontology to standard vocabularies, suggested by the matcher and decided by
// people.
//
// One row of alignments is one candidate: (learned element, standard term) with a relation, a confidence and the
// evidence behind it. For each element and vocabulary (a slot) the rows are ranked. A person can accept one,
// reject any, pick a different term by hand, or declare that the vocabulary has no equivalent. Nothing a person
// decided is touched when the matcher runs again, and a slot holds at most one accepted term. Rows are written
// through the store, so every suggestion and every decision has both time axes.

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrations returns what makes the tables of the schema.
func Migrations() []fs.FS {
	return store.Migrations(migrationFiles, Tables()...)
}

// alignments is the table of candidates and decisions. A term has one row in a slot. Postgres also holds a slot to one
// accepted term, elsewhere the locks of Decide do.
var alignments = &store.Table{Name: "alignments", Columns: store.Cols(
	"id", store.Text, "element_id", store.Text, "element_kind", store.Text, "vocab", store.Text, "term", store.Text,
	"relation", store.Text, "confidence", store.Real, "signals", store.JSON, "status", store.Text,
	"origin", store.Text, "decided_by", store.Text, "decided_at", store.Stamp, "note", store.Text,
	"created_at", store.Stamp), Unique: [][]string{{"element_id", "vocab", "term"}},
	Past: []string{"element_id"}}

// Tables lists the tables to open a kit store with.
func Tables() []*store.Table {
	return []*store.Table{alignments}
}

// Schema is the align domain's Postgres schema.
const Schema = "align"

// noTerm is the term of a no_match row: a person said this vocabulary has nothing for the element.
const noTerm = "-"

// relationHelp says what each relation means.
var relationHelp = map[string]string{"exactMatch": "the same thing", "closeMatch": "nearly the same thing",
	"broadMatch": "ours is a narrower kind of it", "narrowMatch": "ours is a broader kind of it",
	"relatedMatch": "related, not the same"}

// Ontologies gives the current ontology of the context's scope and view (the registry domain implements it).
type Ontologies interface {
	Ontology(ctx context.Context) (*registry.Ontology, error)
}

// Tags gives the review tags of classes and properties (the review domain implements it).
type Tags interface {
	ReviewTags(ctx context.Context) (map[string]registry.ReviewTag, error)
}

// RegistryOntologies reads the ontology from the registry's store, bound to the context's scope.
type RegistryOntologies struct {
	St *store.Store
}

// Ontology returns the latest ontology as of the context's view.
func (r RegistryOntologies) Ontology(ctx context.Context) (*registry.Ontology, error) {
	sc, ok := scope.From(ctx)
	if !ok {
		sc = r.St.Scope()
	}
	st, err := r.St.For(ctx, sc)
	if err != nil {
		return nil, err
	}
	return registry.NewStore(st).Ontology(ctx, "")
}

// staticOntology serves one fixed ontology (tests, and a process with no registry).
type staticOntology struct {
	O *registry.Ontology
}

// Ontology returns the fixed ontology.
func (s staticOntology) Ontology(context.Context) (*registry.Ontology, error) {
	return s.O, nil
}

// Aligner is the alignment domain over one scope's store.
type Aligner struct {
	St   *store.Store
	Onto Ontologies
	Tags Tags
}

// For returns the aligner bound to another scope.
func (a *Aligner) For(ctx context.Context, sc scope.Scope) (*Aligner, error) {
	st, err := a.St.For(ctx, sc)
	if err != nil {
		return nil, err
	}
	return &Aligner{St: st, Onto: a.Onto, Tags: a.Tags}, nil
}

// State is what the last matching run recorded.
type State struct {
	At              string            `json:"at"`
	OntologyVersion string            `json:"ontology_version"`
	Embedder        string            `json:"embedder"`
	Suggestions     int               `json:"suggestions"`
	Elements        []string          `json:"elements,omitempty"`
	Vocabularies    map[string]string `json:"vocabularies"`
}

// decidedTerms returns, per (element, vocabulary), the terms people decided on.
func (a *Aligner) decidedTerms(ctx context.Context) (map[[2]string]map[string]bool, error) {
	rows, err := a.St.Rows(ctx, alignments, store.Query{Where: expr.Ne("status", "suggested")})
	if err != nil {
		return nil, err
	}
	out := map[[2]string]map[string]bool{}
	for _, r := range rows {
		k := [2]string{store.Str(r, "element_id"), store.Str(r, "vocab")}
		if out[k] == nil {
			out[k] = map[string]bool{}
		}
		out[k][store.Str(r, "term")] = true
	}
	return out, nil
}

// suggestionRow is the row of one candidate the matcher put up.
func suggestionRow(eid, kind, vid string, c *candidate) store.Row {
	sig := map[string]any{}
	for _, k := range c.Signals.Keys {
		sig[k] = basic.Round(c.Signals.Vals[k], 3)
	}
	why := []any{}
	for _, w := range c.Why {
		why = append(why, w)
	}
	sig["why"] = why
	return store.Row{"element_id": eid, "element_kind": kind, "vocab": vid, "term": c.Term.ID,
		"relation": c.Relation, "confidence": basic.Round(c.Confidence, 4), "signals": sig, "status": "suggested",
		"origin": "agent"}
}

// Refresh runs the matcher over the current ontology and replaces the undecided suggestions with its output. The
// embedder comes from the namespace's align.embedder setting.
func (a *Aligner) Refresh(ctx context.Context, by string) (_ *State, err error) {
	ctx, done := telemetry.Work(ctx, "align", "match")
	defer func() { done(err) }()
	o, err := a.Onto.Ontology(ctx)
	if err != nil {
		return nil, err
	}
	ix, err := GetIndex(kset.Effective(ctx).GetAlign().GetEmbedder())
	if err != nil {
		return nil, fault.Invalid("%s", err.Error())
	}
	res := newMatcher(o, ix, nil, 5).Run()
	var rows []store.Row
	ids := make([]string, 0, len(res))
	for _, el := range elements(o) {
		kind, _, eid := elementInfo(el)
		ids = append(ids, eid)
		for _, vid := range res[eid].Order {
			for _, c := range res[eid].Get(vid) {
				if c.Confidence >= 0.08 {
					rows = append(rows, suggestionRow(eid, kind, vid, c))
				}
			}
		}
	}
	actx := a.St.Acting(ctx, "agent", by, "alignment: suggestions refreshed", true)
	err = a.St.InTx(actx, func(ctx context.Context) (err error) {
		rows, err = a.suggest(ctx, rows)
		return err
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(ids)
	st := &State{At: store.Now(), OntologyVersion: o.VersionString(), Embedder: ix.Embedder.Name,
		Suggestions: len(rows), Elements: ids, Vocabularies: map[string]string{}}
	for _, v := range ix.Vocabs.List() {
		st.Vocabularies[v.ID] = v.Version
	}
	if err := a.St.KVSet(ctx, "align.state", toAny(st)); err != nil {
		return nil, err
	}
	st.Elements = nil
	return st, nil
}

// suggest replaces the undecided suggestions by new ones, without the terms people decided on, and returns those it
// wrote. No decision is made while it runs.
func (a *Aligner) suggest(ctx context.Context, rows []store.Row) ([]store.Row, error) {
	if err := a.lock(ctx, lockSlots, false); err != nil {
		return nil, err
	}
	decided, err := a.decidedTerms(ctx)
	if err != nil {
		return nil, err
	}
	fresh := make([]store.Row, 0, len(rows))
	for _, r := range rows {
		if !decided[[2]string{store.Str(r, "element_id"), store.Str(r, "vocab")}][store.Str(r, "term")] {
			fresh = append(fresh, r)
		}
	}
	if _, err := a.St.Delete(ctx, alignments, expr.Eq("status", "suggested")); err != nil {
		return nil, err
	}
	return fresh, a.St.InsertMany(ctx, alignments, fresh)
}

// toAny turns a value into plain JSON values.
func toAny(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

// State returns what the last matching run recorded, nil before the first.
func (a *Aligner) State(ctx context.Context) (*State, error) {
	v, err := a.St.KVGet(ctx, "align.state", nil)
	if err != nil || v == nil {
		return nil, err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var st State
	return &st, json.Unmarshal(b, &st)
}

// SlotTerm is one row of a slot with its term, as the API shows it.
type SlotTerm struct {
	Row        string         `json:"row"`
	Term       string         `json:"term"`
	IRI        string         `json:"iri"`
	Label      string         `json:"label"`
	Comment    string         `json:"comment"`
	Vocab      string         `json:"vocab"`
	Relation   string         `json:"relation"`
	Confidence float64        `json:"confidence"`
	Status     string         `json:"status"`
	Origin     string         `json:"origin"`
	Why        []string       `json:"why"`
	Signals    map[string]any `json:"signals"`
	DecidedBy  *string        `json:"decided_by"`
	DecidedAt  *string        `json:"decided_at"`
	Note       *string        `json:"note"`
}

// NoMatch is who said a vocabulary has nothing for an element, when, and their note.
type NoMatch struct {
	By   *string `json:"by"`
	At   *string `json:"at"`
	Note *string `json:"note"`
}

// Slot is one element and vocabulary: the accepted term, the no-equivalent decision or the ranked suggestions.
type Slot struct {
	State        string     `json:"state"`
	Accepted     *SlotTerm  `json:"accepted"`
	NoMatch      *NoMatch   `json:"no_match"`
	Suggestion   *SlotTerm  `json:"suggestion"`
	Alternatives []SlotTerm `json:"alternatives"`
	Rejected     []SlotTerm `json:"rejected"`
}

// Slots are the slots of one element, in vocabulary order.
type Slots struct {
	Order []string
	ByID  map[string]*Slot
}

// MarshalJSON writes the slots as an object in vocabulary order.
func (s Slots) MarshalJSON() ([]byte, error) {
	var b strings.Builder
	b.WriteString("{")
	for i, k := range s.Order {
		kb, _ := json.Marshal(k)
		vb, err := json.Marshal(s.ByID[k])
		if err != nil {
			return nil, err
		}
		if i > 0 {
			b.WriteString(",")
		}
		b.Write(kb)
		b.WriteString(":")
		b.Write(vb)
	}
	b.WriteString("}")
	return []byte(b.String()), nil
}

// optStr reads a nullable text column.
func optStr(r store.Row, k string) *string {
	if v, ok := r[k].(string); ok {
		return &v
	}
	return nil
}

// slotTerm joins a row with its standard term, nil when the term is unknown.
func slotTerm(reg *Registry, r store.Row) *SlotTerm {
	t := reg.Find(store.Str(r, "term"))
	if t == nil {
		return nil
	}
	sig := map[string]any{}
	maps.Copy(sig, store.Map(r, "signals"))
	why := []string{}
	if w, ok := sig["why"].([]any); ok {
		for _, x := range w {
			why = append(why, fmt.Sprint(x))
		}
	}
	delete(sig, "why")
	return &SlotTerm{Row: store.Str(r, "id"), Term: t.ID, IRI: t.IRI, Label: t.Label, Comment: t.Comment,
		Vocab: t.Vocab, Relation: store.Str(r, "relation"), Confidence: store.Float(r, "confidence"),
		Status: store.Str(r, "status"), Origin: store.Str(r, "origin"), Why: why, Signals: sig,
		DecidedBy: optStr(r, "decided_by"), DecidedAt: optStr(r, "decided_at"), Note: optStr(r, "note")}
}

// slotTerms joins rows with their terms, dropping unknown terms.
func slotTerms(reg *Registry, rows []store.Row) []SlotTerm {
	out := []SlotTerm{}
	for _, r := range rows {
		if t := slotTerm(reg, r); t != nil {
			out = append(out, *t)
		}
	}
	return out
}

// firstWith returns the first row with a status, nil when none has it.
func firstWith(rows []store.Row, status string) store.Row {
	for _, r := range rows {
		if store.Str(r, "status") == status {
			return r
		}
	}
	return nil
}

// withStatus returns the rows with a status.
func withStatus(rows []store.Row, status string) []store.Row {
	var out []store.Row
	for _, r := range rows {
		if store.Str(r, "status") == status {
			out = append(out, r)
		}
	}
	return out
}

// buildSlot ranks the rows of one slot and says what state it is in.
func buildSlot(reg *Registry, rows []store.Row) *Slot {
	acc, none := firstWith(rows, "accepted"), firstWith(rows, "no_match")
	sugg := withStatus(rows, "suggested")
	sort.SliceStable(sugg, func(i, j int) bool {
		return store.Float(sugg[i], "confidence") > store.Float(sugg[j], "confidence")
	})
	cands := slotTerms(reg, sugg)
	s := &Slot{Rejected: slotTerms(reg, withStatus(rows, "rejected")), Alternatives: cands}
	switch {
	case acc != nil:
		s.State = "accepted"
	case none != nil:
		s.State = "no_match"
	case len(cands) > 0 && cands[0].Confidence >= suggestAt:
		s.State = "suggested"
	case len(cands) > 0:
		s.State = "weak"
	default:
		s.State = "none"
	}
	if acc != nil {
		s.Accepted = slotTerm(reg, acc)
	}
	if none != nil {
		s.NoMatch = &NoMatch{By: optStr(none, "decided_by"), At: optStr(none, "decided_at"),
			Note: optStr(none, "note")}
	}
	if s.State == "suggested" || s.State == "weak" {
		s.Suggestion = &cands[0]
		s.Alternatives = cands[1:]
	}
	return s
}

// slots builds every slot of every active element.
func (a *Aligner) slots(ctx context.Context, o *registry.Ontology, reg *Registry) (map[string]*Slots, error) {
	rows, err := a.St.Rows(ctx, alignments, store.Query{Order: []expr.Order{expr.Asc("created_at"),
		expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	by := map[[2]string][]store.Row{}
	for _, r := range rows {
		k := [2]string{store.Str(r, "element_id"), store.Str(r, "vocab")}
		by[k] = append(by[k], r)
	}
	out := map[string]*Slots{}
	for _, el := range elements(o) {
		_, _, id := elementInfo(el)
		s := &Slots{ByID: map[string]*Slot{}}
		for _, vid := range reg.Order {
			s.Order = append(s.Order, vid)
			s.ByID[vid] = buildSlot(reg, by[[2]string{id, vid}])
		}
		out[id] = s
	}
	return out, nil
}

// ref names a class (or, for a data property's range, a datatype with no id).
type ref struct {
	ID    *string `json:"id"`
	Label string  `json:"label"`
}

// ElementView is what the screen shows of one class or property.
type ElementView struct {
	ID         string   `json:"id"`
	Kind       string   `json:"kind"`
	Label      string   `json:"label"`
	Definition string   `json:"definition"`
	Aliases    []string `json:"aliases"`
	Locked     bool     `json:"locked"`
	Review     string   `json:"review"`
	Slots      *Slots   `json:"slots"`
	Unmatched  bool     `json:"unmatched"`
}

// classView is a class on the screen.
type classView struct {
	ElementView
	Parent *ref `json:"parent"`
	Depth  int  `json:"depth"`
}

// propertyView is a property on the screen.
type propertyView struct {
	ElementView
	Domain *ref   `json:"domain"`
	Range  *ref   `json:"range"`
	PKind  string `json:"pkind"`
}

// RelationView is one relation and what it means.
type RelationView struct {
	ID   string `json:"id"`
	Help string `json:"help"`
}

// View is the Standards screen: every element with its slots, and the counts per vocabulary and state.
type View struct {
	Vocabularies []VocabMeta               `json:"vocabularies"`
	Elements     []any                     `json:"elements"`
	Counts       map[string]map[string]int `json:"counts"`
	State        *State                    `json:"state"`
	Stale        int                       `json:"stale"`
	SuggestAt    float64                   `json:"suggest_at"`
	Relations    []RelationView            `json:"relations"`
}

// refOf names a class of the ontology, nil when it is not one.
func refOf(o *registry.Ontology, id string) *ref {
	c, ok := o.Classes[id]
	if !ok || id == "" {
		return nil
	}
	return &ref{ID: &c.ID, Label: c.Label}
}

// aliasesOf drops the inverse names (written ~name).
func aliasesOf(as []string) []string {
	out := []string{}
	for _, a := range as {
		if !strings.HasPrefix(a, "~") {
			out = append(out, a)
		}
	}
	return out
}

// elementView builds what the screen shows of one element.
func elementView(o *registry.Ontology, el registry.Element, tags map[string]registry.ReviewTag, slots *Slots,
	known map[string]bool) any {
	if c, ok := el.(*registry.ClassDef); ok {
		return classView{ElementView: ElementView{ID: c.ID, Kind: "class", Label: c.Label,
			Definition: definitionOf(c.Definition), Aliases: aliasesOf(c.Aliases), Locked: c.Locked,
			Review: registry.TagOf(c.ID, c.Origin, c.Status, tags), Slots: slots, Unmatched: !known[c.ID]},
			Parent: refOf(o, basic.Deref(c.Parent)), Depth: o.Depth(c.ID)}
	}
	p := el.(*registry.PropertyDef)
	rng := &ref{Label: p.Range}
	if r := refOf(o, p.Range); p.Kind == "object" && r != nil {
		rng = r
	}
	return propertyView{ElementView: ElementView{ID: p.ID, Kind: "property", Label: p.Label,
		Definition: definitionOf(p.Definition), Aliases: aliasesOf(p.Aliases), Locked: p.Locked,
		Review: registry.TagOf(p.ID, p.Origin, p.Status, tags), Slots: slots, Unmatched: !known[p.ID]},
		Domain: refOf(o, p.Domain), Range: rng, PKind: p.Kind}
}

// reviewTags reads the review tags when the review port is set.
func (a *Aligner) reviewTags(ctx context.Context) (map[string]registry.ReviewTag, error) {
	if a.Tags == nil {
		return map[string]registry.ReviewTag{}, nil
	}
	return a.Tags.ReviewTags(ctx)
}

// View returns every class and property with, per vocabulary, the accepted mapping or the ranked suggestions.
func (a *Aligner) View(ctx context.Context) (*View, error) {
	o, err := a.Onto.Ontology(ctx)
	if err != nil {
		return nil, err
	}
	reg, err := Vocabularies()
	if err != nil {
		return nil, err
	}
	tags, err := a.reviewTags(ctx)
	if err != nil {
		return nil, err
	}
	st, err := a.State(ctx)
	if err != nil {
		return nil, err
	}
	slots, err := a.slots(ctx, o, reg)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	if st != nil {
		known = basic.SetOf(st.Elements)
		st.Elements = nil
	}
	v := &View{Elements: []any{}, Counts: map[string]map[string]int{}, State: st, SuggestAt: suggestAt}
	for _, voc := range reg.List() {
		v.Vocabularies = append(v.Vocabularies, voc.Meta())
		v.Counts[voc.ID] = map[string]int{}
	}
	for _, el := range elements(o) {
		_, _, id := elementInfo(el)
		v.Elements = append(v.Elements, elementView(o, el, tags, slots[id], known))
		if !known[id] {
			v.Stale++
		}
		for _, vid := range reg.Order {
			v.Counts[vid][slots[id].ByID[vid].State]++
		}
	}
	for _, r := range relations {
		v.Relations = append(v.Relations, RelationView{ID: r, Help: relationHelp[r]})
	}
	return v, nil
}

// Mapping is one mapped (element, term) for the exports.
type Mapping struct {
	ElementID   string `json:"element_id"`
	ElementKind string `json:"element_kind"`
	SlotTerm
}

// Mappings returns one row per mapped (element, term) for export. With suggested, the candidate the matcher puts
// forward for a slot nobody decided is included too.
func (a *Aligner) Mappings(ctx context.Context, statuses ...string) ([]Mapping, error) {
	o, err := a.Onto.Ontology(ctx)
	if err != nil {
		return nil, err
	}
	reg, err := Vocabularies()
	if err != nil {
		return nil, err
	}
	slots, err := a.slots(ctx, o, reg)
	if err != nil {
		return nil, err
	}
	want := basic.SetOf(statuses)
	out := []Mapping{}
	for _, el := range elements(o) {
		kind, _, id := elementInfo(el)
		for _, vid := range slots[id].Order {
			s := slots[id].ByID[vid]
			var pick *SlotTerm
			if s.Accepted != nil && want["accepted"] {
				pick = s.Accepted
			}
			if pick == nil && want["suggested"] && s.State == "suggested" {
				pick = s.Suggestion
			}
			if pick != nil {
				out = append(out, Mapping{ElementID: id, ElementKind: kind, SlotTerm: *pick})
			}
		}
	}
	return out, nil
}
