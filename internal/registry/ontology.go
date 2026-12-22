// Package registry is the ontology registry (the port of Python's ontology.py, the TBox half of store.py, validate.py
// and export.py): classes and properties changed only by typed, invertible operations that are folded into
// semantic versions, the change sets that record them, validation and every export format that needs only the
// ontology.
package registry

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
)

// Datatypes are the ranges a data property may have.
var Datatypes = []string{"string", "number", "integer", "date", "money", "enum", "boolean"}

// ClassDef is one class. The JSON field order is the Python dataclass's, so to_dict output matches.
type ClassDef struct {
	ID           string   `json:"id"`
	Label        string   `json:"label"`
	Definition   string   `json:"definition"`
	Aliases      []string `json:"aliases"`
	Parent       *string  `json:"parent"`
	Status       string   `json:"status"`
	Origin       string   `json:"origin"`
	Locked       bool     `json:"locked"`
	DisjointWith []string `json:"disjoint_with"`
	Key          *string  `json:"key"`
	Examples     []string `json:"examples"`
	MergedInto   *string  `json:"merged_into"`
	ValidFrom    *string  `json:"valid_from"`
	ValidTo      *string  `json:"valid_to"`
}

// PropertyDef is one object or data property. Range is a class id for object properties, a datatype otherwise.
type PropertyDef struct {
	ID          string   `json:"id"`
	Kind        string   `json:"kind"`
	Label       string   `json:"label"`
	Domain      string   `json:"domain"`
	Range       string   `json:"range"`
	Definition  string   `json:"definition"`
	Aliases     []string `json:"aliases"`
	Cardinality string   `json:"cardinality"`
	Inverse     *string  `json:"inverse"`
	EnumValues  []string `json:"enum_values"`
	Unit        *string  `json:"unit"`
	Status      string   `json:"status"`
	Origin      string   `json:"origin"`
	Locked      bool     `json:"locked"`
	MergedInto  *string  `json:"merged_into"`
	ValidFrom   *string  `json:"valid_from"`
	ValidTo     *string  `json:"valid_to"`
}

// Element is a class or a property: the fields both kinds have, by pointer, so ops can change either.
type Element interface {
	common() common
	isClass() bool
}

// common points at the fields classes and properties share.
type common struct {
	ID         *string
	Label      *string
	Definition *string
	Aliases    *[]string
	Status     *string
	Origin     *string
	Locked     *bool
	MergedInto **string
	ValidFrom  **string
	ValidTo    **string
}

// common returns the shared fields of a class.
func (c *ClassDef) common() common {
	return common{&c.ID, &c.Label, &c.Definition, &c.Aliases, &c.Status, &c.Origin, &c.Locked, &c.MergedInto,
		&c.ValidFrom, &c.ValidTo}
}

// isClass is true for a class.
func (c *ClassDef) isClass() bool { return true }

// common returns the shared fields of a property.
func (p *PropertyDef) common() common {
	return common{&p.ID, &p.Label, &p.Definition, &p.Aliases, &p.Status, &p.Origin, &p.Locked, &p.MergedInto,
		&p.ValidFrom, &p.ValidTo}
}

// isClass is false for a property.
func (p *PropertyDef) isClass() bool { return false }

// clone deep-copies a class.
func (c *ClassDef) clone() *ClassDef {
	out := *c
	out.Aliases = cloneStrings(c.Aliases)
	out.DisjointWith = cloneStrings(c.DisjointWith)
	out.Examples = cloneStrings(c.Examples)
	out.Parent, out.Key, out.MergedInto = clonePtr(c.Parent), clonePtr(c.Key), clonePtr(c.MergedInto)
	out.ValidFrom, out.ValidTo = clonePtr(c.ValidFrom), clonePtr(c.ValidTo)
	return &out
}

// clone deep-copies a property.
func (p *PropertyDef) clone() *PropertyDef {
	out := *p
	out.Aliases = cloneStrings(p.Aliases)
	out.EnumValues = cloneStrings(p.EnumValues)
	out.Inverse, out.Unit, out.MergedInto = clonePtr(p.Inverse), clonePtr(p.Unit), clonePtr(p.MergedInto)
	out.ValidFrom, out.ValidTo = clonePtr(p.ValidFrom), clonePtr(p.ValidTo)
	return &out
}

// normalize replaces nil lists by empty ones, as the Python defaults are.
func (c *ClassDef) normalize() {
	c.Aliases, c.DisjointWith, c.Examples = cloneStrings(c.Aliases), cloneStrings(c.DisjointWith),
		cloneStrings(c.Examples)
	if c.Status == "" {
		c.Status = "accepted"
	}
	if c.Origin == "" {
		c.Origin = "agent"
	}
}

// normalize replaces nil lists by empty ones and fills the Python defaults.
func (p *PropertyDef) normalize() {
	p.Aliases, p.EnumValues = cloneStrings(p.Aliases), cloneStrings(p.EnumValues)
	if p.Status == "" {
		p.Status = "accepted"
	}
	if p.Origin == "" {
		p.Origin = "agent"
	}
	if p.Cardinality == "" {
		p.Cardinality = "many"
	}
}

// cloneStrings copies a list, never returning nil.
func cloneStrings(xs []string) []string {
	return append([]string{}, xs...)
}

// clonePtr copies an optional string.
func clonePtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// sp makes an optional string.
func sp(s string) *string {
	return &s
}

// deref reads an optional string, empty when unset.
func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// Ontology is one version of the TBox. Classes and properties keep their insertion order, as Python dicts do, so
// every iteration (and so every id drawn while writing versions) matches the Python port.
type Ontology struct {
	Classes    map[string]*ClassDef
	Properties map[string]*PropertyDef
	Version    [3]int
	Seq        int64
	classOrder []string
	propOrder  []string
	normed     map[string]string
	labels     *labelIndex
	shared     bool
}

// norm normalises a label and remembers the result, since every op that adds a class compares it with all others. It is
// for an ontology that is being edited, which one goroutine has to itself.
func (o *Ontology) norm(label string) string {
	n, ok := o.normed[label]
	if !ok {
		if o.normed == nil {
			o.normed = map[string]string{}
		}
		n = textutil.NormLabel(label)
		o.normed[label] = n
	}
	return n
}

// New returns an empty ontology at version 0.0.0.
func New() *Ontology {
	return &Ontology{Classes: map[string]*ClassDef{}, Properties: map[string]*PropertyDef{}}
}

// Copy deep-copies the ontology. The copy may be changed.
func (o *Ontology) Copy() *Ontology {
	out := New()
	out.Version, out.Seq = o.Version, o.Seq
	for _, c := range o.ClassList() {
		out.setClass(c.clone())
	}
	for _, p := range o.PropertyList() {
		out.setProperty(p.clone())
	}
	return out
}

// setClass stores a class, keeping its position when the id is already there.
func (o *Ontology) setClass(c *ClassDef) {
	if _, ok := o.Classes[c.ID]; !ok {
		o.classOrder = append(o.classOrder, c.ID)
	}
	o.Classes[c.ID] = c
	o.labelled(c)
}

// setProperty stores a property, keeping its position when the id is already there.
func (o *Ontology) setProperty(p *PropertyDef) {
	if _, ok := o.Properties[p.ID]; !ok {
		o.propOrder = append(o.propOrder, p.ID)
	}
	o.Properties[p.ID] = p
	o.labelled(p)
}

// remove drops an element of either kind.
func (o *Ontology) remove(id string) {
	if _, ok := o.Classes[id]; ok {
		delete(o.Classes, id)
		o.classOrder = without(o.classOrder, id)
	}
	if _, ok := o.Properties[id]; ok {
		delete(o.Properties, id)
		o.propOrder = without(o.propOrder, id)
	}
}

// without returns a list less one value.
func without(xs []string, v string) []string {
	out := xs[:0:0]
	for _, x := range xs {
		if x != v {
			out = append(out, x)
		}
	}
	return out
}

// ClassList returns every class in insertion order.
func (o *Ontology) ClassList() []*ClassDef {
	out := make([]*ClassDef, len(o.classOrder))
	for i, id := range o.classOrder {
		out[i] = o.Classes[id]
	}
	return out
}

// PropertyList returns every property in insertion order.
func (o *Ontology) PropertyList() []*PropertyDef {
	out := make([]*PropertyDef, len(o.propOrder))
	for i, id := range o.propOrder {
		out[i] = o.Properties[id]
	}
	return out
}

// VersionString is the version as major.minor.patch.
func (o *Ontology) VersionString() string {
	return VersionString(o.Version)
}

// VersionString formats a version triple.
func VersionString(v [3]int) string {
	return strconv.Itoa(v[0]) + "." + strconv.Itoa(v[1]) + "." + strconv.Itoa(v[2])
}

// ParseVersion reads major.minor.patch.
func ParseVersion(s string) ([3]int, error) {
	var v [3]int
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return v, &KeyError{Key: "unknown ontology version " + s}
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return v, &KeyError{Key: "unknown ontology version " + s}
		}
		v[i] = n
	}
	return v, nil
}

// ActiveClasses returns the accepted classes sorted by label.
func (o *Ontology) ActiveClasses() []*ClassDef {
	var out []*ClassDef
	for _, c := range o.ClassList() {
		if c.Status == "accepted" {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Label < out[j].Label })
	return out
}

// ActiveProperties returns the accepted properties of a kind (any when empty) sorted by label.
func (o *Ontology) ActiveProperties(kind string) []*PropertyDef {
	var out []*PropertyDef
	for _, p := range o.PropertyList() {
		if p.Status == "accepted" && (kind == "" || p.Kind == kind) {
			out = append(out, p)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Label < out[j].Label })
	return out
}

// Get returns a class or property by id, nil when neither exists.
func (o *Ontology) Get(id string) Element {
	if c, ok := o.Classes[id]; ok {
		return c
	}
	if p, ok := o.Properties[id]; ok {
		return p
	}
	return nil
}

// Resolve follows merge redirects to the surviving element id.
func (o *Ontology) Resolve(id string) string {
	seen := map[string]bool{}
	for id != "" && !seen[id] {
		seen[id] = true
		el := o.Get(id)
		if el == nil || deref(*el.common().MergedInto) == "" {
			return id
		}
		id = *(*el.common().MergedInto)
	}
	return id
}

// Ancestors returns the parent chain of a class, nearest first.
func (o *Ontology) Ancestors(id string) []string {
	out := []string{}
	seen := map[string]bool{id: true}
	cur := o.Classes[id]
	for cur != nil && deref(cur.Parent) != "" && !seen[*cur.Parent] {
		out = append(out, *cur.Parent)
		seen[*cur.Parent] = true
		cur = o.Classes[*cur.Parent]
	}
	return out
}

// Children returns the active classes whose parent is id, by label.
func (o *Ontology) Children(id string) []string {
	out := []string{}
	for _, c := range o.ActiveClasses() {
		if c.Parent != nil && *c.Parent == id {
			out = append(out, c.ID)
		}
	}
	return out
}

// Descendants returns every active class below id, in the order a depth-first walk finds them.
func (o *Ontology) Descendants(id string) []string {
	out := []string{}
	seen := map[string]bool{}
	stack := []string{id}
	for len(stack) > 0 {
		top := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, ch := range o.Children(top) {
			if !seen[ch] {
				seen[ch] = true
				out = append(out, ch)
				stack = append(stack, ch)
			}
		}
	}
	return out
}

// IsA tells whether id is ancestor or below it.
func (o *Ontology) IsA(id, ancestor string) bool {
	if id == "" || ancestor == "" {
		return false
	}
	return id == ancestor || contains(o.Ancestors(id), ancestor)
}

// Depth is the number of ancestors of a class.
func (o *Ontology) Depth(id string) int {
	return len(o.Ancestors(id))
}

// LCA returns the lowest common ancestor of known classes, empty when there is none.
func (o *Ontology) LCA(ids []string) string {
	var chains [][]string
	for _, id := range ids {
		if _, ok := o.Classes[id]; ok {
			chains = append(chains, append([]string{id}, o.Ancestors(id)...))
		}
	}
	if len(chains) == 0 {
		return ""
	}
	for _, cand := range chains[0] {
		all := true
		for _, ch := range chains[1:] {
			all = all && contains(ch, cand)
		}
		if all {
			return cand
		}
	}
	return ""
}

// FindClass returns the active class with a label, else with an alias, matching by normalised label.
func (o *Ontology) FindClass(label string) *ClassDef {
	n := textutil.NormLabel(label)
	act := o.ActiveClasses()
	for _, c := range act {
		if textutil.NormLabel(c.Label) == n {
			return c
		}
	}
	for _, c := range act {
		if anyNorm(c.Aliases, n) {
			return c
		}
	}
	return nil
}

// FindProperty returns the active property of a kind with a label, else with an alias.
func (o *Ontology) FindProperty(label, kind string) *PropertyDef {
	n := textutil.NormLabel(label)
	act := o.ActiveProperties(kind)
	for _, p := range act {
		if textutil.NormLabel(p.Label) == n {
			return p
		}
	}
	for _, p := range act {
		if anyNorm(p.Aliases, n) {
			return p
		}
	}
	return nil
}

// anyNorm tells whether a label in a list normalises to n.
func anyNorm(xs []string, n string) bool {
	for _, a := range xs {
		if textutil.NormLabel(a) == n {
			return true
		}
	}
	return false
}

// contains tells whether a list holds a value.
func contains(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

// Dict is to_dict: the version, the op sequence number and every element sorted by label.
type Dict struct {
	Version    string         `json:"version"`
	Seq        int64          `json:"seq"`
	Classes    []*ClassDef    `json:"classes"`
	Properties []*PropertyDef `json:"properties"`
}

// ToDict returns the ontology as the Python to_dict shapes it.
func (o *Ontology) ToDict() Dict {
	cs := o.ClassList()
	ps := o.PropertyList()
	sort.SliceStable(cs, func(i, j int) bool { return cs[i].Label < cs[j].Label })
	sort.SliceStable(ps, func(i, j int) bool { return ps[i].Label < ps[j].Label })
	return Dict{Version: o.VersionString(), Seq: o.Seq, Classes: cs, Properties: ps}
}

// FromDict reads an ontology from to_dict output.
func FromDict(b []byte) (*Ontology, error) {
	var d struct {
		Version    string         `json:"version"`
		Seq        int64          `json:"seq"`
		Classes    []*ClassDef    `json:"classes"`
		Properties []*PropertyDef `json:"properties"`
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, err
	}
	o := New()
	if d.Version == "" {
		d.Version = "0.0.0"
	}
	v, err := ParseVersion(d.Version)
	if err != nil {
		return nil, err
	}
	o.Version, o.Seq = v, d.Seq
	for _, c := range d.Classes {
		c.normalize()
		o.setClass(c)
	}
	for _, p := range d.Properties {
		p.normalize()
		o.setProperty(p)
	}
	return o, nil
}

// asMap returns an element as a JSON object, the way asdict shapes it.
func asMap(el any) map[string]any {
	b, _ := json.Marshal(el)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

// classFields and propertyFields are the dataclass field orders.
var (
	classFields = []string{"id", "label", "definition", "aliases", "parent", "status", "origin", "locked",
		"disjoint_with", "key", "examples", "merged_into", "valid_from", "valid_to"}
	propertyFields = []string{"id", "kind", "label", "domain", "range", "definition", "aliases", "cardinality",
		"inverse", "enum_values", "unit", "status", "origin", "locked", "merged_into", "valid_from", "valid_to"}
)
