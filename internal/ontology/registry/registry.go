// Package registry is the ontology registry: classes and properties changed only by typed, invertible operations that
// are folded into semantic versions, the change sets that record them, validation and every export format that needs
// only the ontology.
package registry

import (
	"bytes"
	"container/list"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"go.yaml.in/yaml/v3"
	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	registryv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1/registryv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// datatypes are the ranges a data property may have.
var datatypes = []string{"string", "number", "integer", "date", "money", "enum", "boolean"}

// ClassDef is one class. Stored versions and exports keep this order of the fields.
type ClassDef struct {
	ID           string    `json:"id"`
	Label        string    `json:"label"`
	Definition   string    `json:"definition"`
	Aliases      []string  `json:"aliases"`
	Parent       *string   `json:"parent"`
	Status       string    `json:"status"`
	Origin       string    `json:"origin"`
	Locked       bool      `json:"locked"`
	DisjointWith []string  `json:"disjoint_with"`
	Key          *string   `json:"key"`
	Examples     []string  `json:"examples"`
	MergedInto   *string   `json:"merged_into"`
	ValidFrom    *string   `json:"valid_from"`
	ValidTo      *string   `json:"valid_to"`
	Fixed        bool      `json:"fixed,omitempty"` // a fixed list: only a person adds an entity
	PhaseOut     *PhaseOut `json:"phase_out,omitempty"`
}

// PhaseOut says that a class or property is on its way out: what is filed under it stays and is found as before, and
// nothing new is filed there. Use is the element of the same kind to take instead, and Until the day to be done by.
type PhaseOut struct {
	Reason string `json:"reason"`
	Until  string `json:"until,omitempty"`
	Use    string `json:"use,omitempty"`
}

// PropertyDef is one object or data property. Range is a class id for object properties, a datatype otherwise.
type PropertyDef struct {
	ID          string    `json:"id"`
	Kind        string    `json:"kind"`
	Label       string    `json:"label"`
	Domain      string    `json:"domain"`
	Range       string    `json:"range"`
	Definition  string    `json:"definition"`
	Aliases     []string  `json:"aliases"`
	Cardinality string    `json:"cardinality"`
	Inverse     *string   `json:"inverse"`
	EnumValues  []string  `json:"enum_values"`
	Unit        *string   `json:"unit"`
	Status      string    `json:"status"`
	Origin      string    `json:"origin"`
	Locked      bool      `json:"locked"`
	MergedInto  *string   `json:"merged_into"`
	ValidFrom   *string   `json:"valid_from"`
	ValidTo     *string   `json:"valid_to"`
	GoodFor     int       `json:"good_for,omitempty"` // for how many days a value counts as fresh, 0 for ever
	PhaseOut    *PhaseOut `json:"phase_out,omitempty"`
}

// Allows tells whether a value is on the list of allowed values of a property. A property that has none allows every
// value. Both sides are compared as any two values are, so capitals, accents and signs do not count in any alphabet.
func Allows(datatype string, list []string, value string) bool {
	return datatype != "enum" || len(list) == 0 || slices.ContainsFunc(list, func(v string) bool {
		return textutil.ValueKey(v) == textutil.ValueKey(value)
	})
}

// allowed are the values that an op allows, each once and none empty. The op keeps them as well, for the History.
func allowed(op Op) []string {
	out, seen := []string{}, map[string]bool{}
	for _, v := range strList(op, "enum_values") {
		v = strings.Join(strings.Fields(v), " ")
		if key := textutil.ValueKey(v); v != "" && !seen[key] {
			seen[key] = true
			out = append(out, v)
		}
	}
	if _, ok := op["enum_values"]; ok {
		op["enum_values"] = basic.Anys(out)
	}
	return out
}

// Element is a class or a property: the fields both kinds have, by pointer, so ops can change either.
type Element interface {
	common() common
	isClass() bool
}

// OriginOf is who an element comes from: an agent, a person or the seed.
func OriginOf(el Element) string {
	return *el.common().Origin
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
	PhaseOut   **PhaseOut
}

// common returns the shared fields of a class.
func (c *ClassDef) common() common {
	return common{&c.ID, &c.Label, &c.Definition, &c.Aliases, &c.Status, &c.Origin, &c.Locked, &c.MergedInto,
		&c.ValidFrom, &c.ValidTo, &c.PhaseOut}
}

// isClass is true for a class.
func (c *ClassDef) isClass() bool { return true }

// common returns the shared fields of a property.
func (p *PropertyDef) common() common {
	return common{&p.ID, &p.Label, &p.Definition, &p.Aliases, &p.Status, &p.Origin, &p.Locked, &p.MergedInto,
		&p.ValidFrom, &p.ValidTo, &p.PhaseOut}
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
	out.PhaseOut = c.PhaseOut.clone()
	return &out
}

// clone deep-copies a property.
func (p *PropertyDef) clone() *PropertyDef {
	out := *p
	out.Aliases = cloneStrings(p.Aliases)
	out.EnumValues = cloneStrings(p.EnumValues)
	out.Inverse, out.Unit, out.MergedInto = clonePtr(p.Inverse), clonePtr(p.Unit), clonePtr(p.MergedInto)
	out.ValidFrom, out.ValidTo = clonePtr(p.ValidFrom), clonePtr(p.ValidTo)
	out.PhaseOut = p.PhaseOut.clone()
	return &out
}

// clone copies a mark, nil for an element that stays.
func (l *PhaseOut) clone() *PhaseOut {
	if l == nil {
		return nil
	}
	out := *l
	return &out
}

// normalize replaces nil lists by empty ones.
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

// normalize replaces nil lists by empty ones and fills the defaults.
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

// Ontology is one version of the TBox. Classes and properties keep their insertion order, so that every reading of the
// same log gives the same result.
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
	return versionString(o.Version)
}

// versionString formats a version triple.
func versionString(v [3]int) string {
	return strconv.Itoa(v[0]) + "." + strconv.Itoa(v[1]) + "." + strconv.Itoa(v[2])
}

// parseVersion reads major.minor.patch.
func parseVersion(s string) ([3]int, error) {
	var v [3]int
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return v, fault.NotFound("unknown ontology version %s", s)
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return v, fault.NotFound("unknown ontology version %s", s)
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
		if el == nil || basic.Deref(*el.common().MergedInto) == "" {
			return id
		}
		id = *(*el.common().MergedInto)
	}
	return id
}

// leavingStatus is the status that what is being phased out has in ForReading, and nowhere else.
const leavingStatus = "leaving"

// Leaving is the mark of a class or property that is being phased out, nil for any other.
func (o *Ontology) Leaving(id string) *PhaseOut {
	el := o.Get(id)
	if el == nil || *el.common().Status != "accepted" && *el.common().Status != leavingStatus {
		return nil
	}
	return *el.common().PhaseOut
}

// Successor is what to take instead of an element that is being phased out, empty when nothing in use is named. It
// follows a replacement that was merged or is itself on its way out.
func (o *Ontology) Successor(id string) string {
	seen := map[string]bool{}
	for l := o.Leaving(id); l != nil && l.Use != "" && !seen[id]; l = o.Leaving(id) {
		seen[id] = true
		id = o.Resolve(l.Use)
	}
	if el := o.Get(id); len(seen) == 0 || el == nil || *el.common().Status != "accepted" || o.Leaving(id) != nil {
		return ""
	}
	return id
}

// ForReading is the ontology as documents are read with it. What is being phased out is not offered any more, and its
// names lead to what replaces it. It is the ontology itself when nothing is on its way out.
func (o *Ontology) ForReading() *Ontology {
	if !slices.ContainsFunc(o.ClassList(), func(c *ClassDef) bool { return o.Leaving(c.ID) != nil }) &&
		!slices.ContainsFunc(o.PropertyList(), func(p *PropertyDef) bool { return o.Leaving(p.ID) != nil }) {
		return o
	}
	out := o.Copy()
	for _, id := range append(slices.Clone(o.classOrder), o.propOrder...) {
		if o.Leaving(id) == nil {
			continue
		}
		f := out.Get(id).common()
		*f.Status = leavingStatus
		if to := out.Get(o.Successor(id)); to != nil {
			names := to.common().Aliases
			for _, a := range append([]string{*f.Label}, *f.Aliases...) {
				if !anyNorm(append(cloneStrings(*names), *to.common().Label), textutil.NormLabel(a)) {
					*names = append(*names, a)
				}
			}
		}
	}
	return out
}

// Ancestors returns the parent chain of a class, nearest first.
func (o *Ontology) Ancestors(id string) []string {
	out := []string{}
	seen := map[string]bool{id: true}
	cur := o.Classes[id]
	for cur != nil && basic.Deref(cur.Parent) != "" && !seen[*cur.Parent] {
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
	return id == ancestor || slices.Contains(o.Ancestors(id), ancestor)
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
			all = all && slices.Contains(ch, cand)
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

// Dict is to_dict: the version, the op sequence number and every element sorted by label.
type Dict struct {
	Version    string         `json:"version"`
	Seq        int64          `json:"seq"`
	Classes    []*ClassDef    `json:"classes"`
	Properties []*PropertyDef `json:"properties"`
}

// ToDict returns the ontology as the calls show it.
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
	v, err := parseVersion(d.Version)
	if err != nil {
		return nil, err
	}
	o.Version, o.Seq = v, d.Seq
	if slices.Contains(d.Classes, nil) || slices.Contains(d.Properties, nil) {
		return nil, errors.New("a class or property is empty")
	}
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

// classFields and propertyFields are the orders of the fields.
var (
	classFields = []string{"id", "label", "definition", "aliases", "parent", "status", "origin", "locked",
		"disjoint_with", "key", "examples", "merged_into", "valid_from", "valid_to", "fixed", "phase_out"}
	propertyFields = []string{"id", "kind", "label", "domain", "range", "definition", "aliases", "cardinality",
		"inverse", "enum_values", "unit", "status", "origin", "locked", "merged_into", "valid_from", "valid_to",
		"good_for", "phase_out"}
)

// Conversions between the registry's protobuf messages and the op and element shapes the log stores.

// timeString writes a timestamp as the store writes times: a day at midnight UTC as the date, else an instant.
func timeString(ts *timestamppb.Timestamp) string {
	if ts == nil {
		return ""
	}
	t := ts.AsTime().UTC()
	if t.Hour() == 0 && t.Minute() == 0 && t.Second() == 0 && t.Nanosecond() == 0 {
		return t.Format("2006-01-02")
	}
	return bitemporal.Micros(t)
}

// timestamp reads a stored time (a date or an instant), nil when empty or unreadable.
func timestamp(s string) *timestamppb.Timestamp {
	if s == "" {
		return nil
	}
	n, err := bitemporal.NormTime(s)
	if err != nil || n == "" {
		return nil
	}
	for _, layout := range []string{"2006-01-02", "2006-01-02T15:04:05.999999-07:00"} {
		if t, err := time.Parse(layout, n); err == nil {
			return timestamppb.New(t)
		}
	}
	return nil
}

// Point reads a time point of a request.
func Point(tp *commonv1.TimePoint) bitemporal.Point {
	if tp == nil {
		return bitemporal.Point{}
	}
	return bitemporal.Point{ValidAt: timeString(tp.GetValidAt()), TxAt: timeString(tp.GetKnownAt())}
}

// versionOf reads a version message, empty for none.
func versionOf(v *registryv1.Version) string {
	if v == nil {
		return ""
	}
	return versionString([3]int{int(v.GetMajor()), int(v.GetMinor()), int(v.GetPatch())})
}

// versionMsg writes a version string as a message.
func versionMsg(s string) *registryv1.Version {
	v, err := parseVersion(s)
	if err != nil {
		return nil
	}
	return &registryv1.Version{Major: int32(v[0]), Minor: int32(v[1]), Patch: int32(v[2])}
}

// setStr sets a field of an op when the value is not empty.
func setStr(op Op, k, v string) {
	if v != "" {
		op[k] = v
	}
}

// setList sets a list field of an op when it is not empty.
func setList(op Op, k string, v []string) {
	if len(v) > 0 {
		op[k] = basic.Anys(v)
	}
}

// setValidity sets valid_from and valid_to of an op from a Validity.
func setValidity(op Op, v *commonv1.Validity) {
	setStr(op, "valid_from", timeString(v.GetFrom()))
	setStr(op, "valid_to", timeString(v.GetTo()))
}

// kindName is the op name of a property kind.
func kindName(k registryv1.PropertyKind) string {
	if k == registryv1.PropertyKind_PROPERTY_KIND_DATA {
		return "data"
	}
	return "object"
}

// cardName is the op name of a cardinality, empty when unset.
func cardName(c registryv1.Cardinality) string {
	switch c {
	case registryv1.Cardinality_CARDINALITY_ONE:
		return "one"
	case registryv1.Cardinality_CARDINALITY_MANY:
		return "many"
	}
	return ""
}

// opFromProto turns an op message into the op the log stores.
func opFromProto(m *registryv1.Op) (Op, error) {
	op, err := structuralOp(m)
	if err != nil {
		return nil, err
	}
	if op == nil {
		op = detailOp(m)
	}
	if op == nil {
		return nil, &OpError{Code: "unknown_op", Msg: "empty op"}
	}
	setStr(op, "effective", m.GetEffective())
	return op, nil
}

// structuralOp converts the ops that add, move, merge, split or retire elements, nil for the others.
func structuralOp(m *registryv1.Op) (Op, error) {
	switch x := m.GetOp().(type) {
	case *registryv1.Op_AddClass:
		a := x.AddClass
		op := Op{"op": "add_class", "id": a.GetId(), "label": a.GetLabel()}
		setStr(op, "definition", a.GetDefinition())
		setList(op, "aliases", a.GetAliases())
		setStr(op, "parent", a.GetParent())
		setList(op, "examples", a.GetExamples())
		setValidity(op, a.GetValidity())
		if a.GetId() == "" {
			delete(op, "id")
		}
		return op, nil
	case *registryv1.Op_AddProperty:
		return addPropertyOp(x.AddProperty), nil
	case *registryv1.Op_SetParent:
		op := Op{"op": "set_parent", "target": x.SetParent.GetTarget()}
		setStr(op, "parent", x.SetParent.GetParent())
		return op, nil
	case *registryv1.Op_Merge:
		return Op{"op": "merge", "source": x.Merge.GetSource(), "target": x.Merge.GetTarget()}, nil
	case *registryv1.Op_Split:
		return splitOp(x.Split), nil
	case *registryv1.Op_Deprecate:
		op := Op{"op": "deprecate", "target": x.Deprecate.GetTarget()}
		setStr(op, "moved_to", x.Deprecate.GetMovedTo())
		setStr(op, "effective", x.Deprecate.GetEffective())
		return op, nil
	case *registryv1.Op_Restore:
		var elems []any
		if s := x.Restore.GetElementsJson(); s != "" {
			if err := json.Unmarshal([]byte(s), &elems); err != nil {
				return nil, err
			}
		}
		return Op{"op": "_restore", "remove": basic.Anys(x.Restore.GetRemove()), "elements": elems}, nil
	case *registryv1.Op_Noop:
		return Op{"op": "_noop"}, nil
	}
	return nil, nil
}

// addPropertyOp converts an AddProperty.
func addPropertyOp(a *registryv1.AddProperty) Op {
	op := Op{"op": "add_property", "id": a.GetId(), "kind": kindName(a.GetKind()), "label": a.GetLabel(),
		"domain": a.GetDomain(), "range": a.GetRange()}
	if a.GetId() == "" {
		delete(op, "id")
	}
	setStr(op, "definition", a.GetDefinition())
	setList(op, "aliases", a.GetAliases())
	setStr(op, "cardinality", cardName(a.GetCardinality()))
	setStr(op, "inverse", a.GetInverse())
	setList(op, "enum_values", a.GetEnumValues())
	setStr(op, "unit", a.GetUnit())
	setValidity(op, a.GetValidity())
	return op
}

// splitOp converts a Split.
func splitOp(s *registryv1.Split) Op {
	parts := make([]any, len(s.GetInto()))
	for i, p := range s.GetInto() {
		part := map[string]any{"label": p.GetLabel()}
		setStr(part, "id", p.GetId())
		setStr(part, "definition", p.GetDefinition())
		setList(part, "takes", p.GetTakes())
		setList(part, "pointed_to", p.GetPointedTo())
		setList(part, "members", p.GetMembers())
		setStr(part, "domain", p.GetDomain())
		setStr(part, "range", p.GetRange())
		if p.GetRest() {
			part["rest"] = true
		}
		parts[i] = part
	}
	op := Op{"op": "split", "source": s.GetSource(), "into": parts}
	if s.GetKeepSource() {
		op["keep_source"] = true
	}
	return op
}

// detailOp converts the ops that change one detail of an element, nil when the message holds none.
func detailOp(m *registryv1.Op) Op {
	switch x := m.GetOp().(type) {
	case *registryv1.Op_Rename:
		return Op{"op": "rename", "target": x.Rename.GetTarget(), "label": x.Rename.GetLabel()}
	case *registryv1.Op_SetDefinition:
		return Op{"op": "set_definition", "target": x.SetDefinition.GetTarget(),
			"definition": x.SetDefinition.GetDefinition()}
	case *registryv1.Op_AddAlias:
		return Op{"op": "add_alias", "target": x.AddAlias.GetTarget(), "alias": x.AddAlias.GetAlias()}
	case *registryv1.Op_RemoveAlias:
		return Op{"op": "remove_alias", "target": x.RemoveAlias.GetTarget(), "alias": x.RemoveAlias.GetAlias()}
	case *registryv1.Op_SetValidity:
		return setValidityOp(x.SetValidity)
	case *registryv1.Op_SetDomainRange:
		return domainRangeOp(x.SetDomainRange)
	case *registryv1.Op_SetCardinality:
		return Op{"op": "set_cardinality", "target": x.SetCardinality.GetTarget(),
			"cardinality": cardName(x.SetCardinality.GetCardinality())}
	case *registryv1.Op_SetDisjoint:
		return Op{"op": "set_disjoint", "a": x.SetDisjoint.GetA(), "b": x.SetDisjoint.GetB(),
			"value": x.SetDisjoint.GetValue()}
	case *registryv1.Op_SetKey:
		op := Op{"op": "set_key", "target": x.SetKey.GetTarget()}
		setStr(op, "property", x.SetKey.GetProperty())
		return op
	case *registryv1.Op_SetFixed:
		return Op{"op": "set_fixed", "target": x.SetFixed.GetTarget(), "value": x.SetFixed.GetValue()}
	case *registryv1.Op_SetGoodFor:
		return Op{"op": "set_good_for", "target": x.SetGoodFor.GetTarget(), "days": float64(x.SetGoodFor.GetDays())}
	case *registryv1.Op_PhaseOut:
		return phaseOutOp(x.PhaseOut)
	case *registryv1.Op_Lock:
		return lockOp(x.Lock)
	}
	return nil
}

// domainRangeOp converts a SetDomainRange. What it does not change is left out.
func domainRangeOp(d *registryv1.SetDomainRange) Op {
	op := Op{"op": "set_domain_range", "target": d.GetTarget()}
	setStr(op, "domain", d.GetDomain())
	setStr(op, "range", d.GetRange())
	if d.GetSetEnumValues() {
		op["enum_values"] = basic.Anys(d.GetEnumValues())
	}
	return op
}

// lockOp converts a Lock, which also takes a lock off.
func lockOp(l *registryv1.Lock) Op {
	if l.GetLocked() {
		return Op{"op": "lock", "target": l.GetTarget()}
	}
	return Op{"op": "unlock", "target": l.GetTarget()}
}

// phaseOutOp converts a PhaseOut. Its reason, day and replacement are left out when they are empty.
func phaseOutOp(p *registryv1.PhaseOut) Op {
	op := Op{"op": "phase_out", "target": p.GetTarget(), "value": p.GetValue()}
	setStr(op, "reason", p.GetReason())
	setStr(op, "until", p.GetUntil())
	setStr(op, "use", p.GetUse())
	return op
}

// setValidityOp converts a SetValidity: a bound given is set, a bound cleared is set to null.
func setValidityOp(v *registryv1.SetValidity) Op {
	op := Op{"op": "set_validity", "target": v.GetTarget()}
	setValidity(op, v.GetValidity())
	if v.GetClearFrom() {
		op["valid_from"] = nil
	}
	if v.GetClearTo() {
		op["valid_to"] = nil
	}
	return op
}

// opToProto turns a logged op back into a message (unknown kinds become a no-op).
func opToProto(op Op) *registryv1.Op {
	m := &registryv1.Op{Effective: str(op, "effective")}
	if f, ok := toProtoFuncs[Kind(op)]; ok {
		f(op, m)
		return m
	}
	m.Op = &registryv1.Op_Noop{Noop: &registryv1.Noop{}}
	return m
}

var toProtoFuncs map[string]func(Op, *registryv1.Op)

// init fills the table of op-to-message conversions.
func init() {
	toProtoFuncs = map[string]func(Op, *registryv1.Op){
		"add_class": func(op Op, m *registryv1.Op) {
			m.Op = &registryv1.Op_AddClass{AddClass: &registryv1.AddClass{Id: str(op, "id"), Label: str(op, "label"),
				Definition: str(op, "definition"), Aliases: strList(op, "aliases"), Parent: str(op, "parent"),
				Examples: strList(op, "examples"),
				Validity: validityMsg(optStr(op, "valid_from"), optStr(op, "valid_to"))}}
		},
		"add_property": addPropertyMsg,
		"rename": func(op Op, m *registryv1.Op) {
			m.Op = &registryv1.Op_Rename{Rename: &registryv1.Rename{Target: str(op, "target"), Label: str(op, "label")}}
		},
		"set_definition": func(op Op, m *registryv1.Op) {
			m.Op = &registryv1.Op_SetDefinition{SetDefinition: &registryv1.SetDefinition{Target: str(op, "target"),
				Definition: str(op, "definition")}}
		},
		"add_alias": func(op Op, m *registryv1.Op) {
			m.Op = &registryv1.Op_AddAlias{AddAlias: &registryv1.Alias{Target: str(op, "target"),
				Alias: str(op, "alias")}}
		},
		"remove_alias": func(op Op, m *registryv1.Op) {
			m.Op = &registryv1.Op_RemoveAlias{RemoveAlias: &registryv1.Alias{Target: str(op, "target"),
				Alias: str(op, "alias")}}
		},
		"set_parent": func(op Op, m *registryv1.Op) {
			m.Op = &registryv1.Op_SetParent{SetParent: &registryv1.SetParent{Target: str(op, "target"),
				Parent: str(op, "parent")}}
		},
		"merge": func(op Op, m *registryv1.Op) {
			m.Op = &registryv1.Op_Merge{Merge: &registryv1.Merge{Source: str(op, "source"), Target: str(op, "target")}}
		},
		"split":     splitMsg,
		"deprecate": deprecateMsg,
		"set_validity": func(op Op, m *registryv1.Op) {
			_, cf := op["valid_from"]
			_, ct := op["valid_to"]
			m.Op = &registryv1.Op_SetValidity{SetValidity: &registryv1.SetValidity{Target: str(op, "target"),
				Validity:  validityMsg(optStr(op, "valid_from"), optStr(op, "valid_to")),
				ClearFrom: cf && str(op, "valid_from") == "", ClearTo: ct && str(op, "valid_to") == ""}}
		},
		"set_domain_range": domainRangeMsg,
		"set_cardinality": func(op Op, m *registryv1.Op) {
			m.Op = &registryv1.Op_SetCardinality{SetCardinality: &registryv1.SetCardinality{Target: str(op, "target"),
				Cardinality: cardMsg(str(op, "cardinality"))}}
		},
		"set_disjoint": func(op Op, m *registryv1.Op) {
			m.Op = &registryv1.Op_SetDisjoint{SetDisjoint: &registryv1.SetDisjoint{A: str(op, "a"), B: str(op, "b"),
				Value: ValueOf(op)}}
		},
		"set_key": func(op Op, m *registryv1.Op) {
			m.Op = &registryv1.Op_SetKey{SetKey: &registryv1.SetKey{Target: str(op, "target"),
				Property: str(op, "property")}}
		},
		"set_fixed": func(op Op, m *registryv1.Op) {
			m.Op = &registryv1.Op_SetFixed{SetFixed: &registryv1.SetFixed{Target: str(op, "target"),
				Value: ValueOf(op)}}
		},
		"set_good_for": func(op Op, m *registryv1.Op) {
			m.Op = &registryv1.Op_SetGoodFor{SetGoodFor: &registryv1.SetGoodFor{Target: str(op, "target"),
				Days: basic.Int32(int(basic.Number(op, "days", 0)))}}
		},
		"phase_out": func(op Op, m *registryv1.Op) {
			m.Op = &registryv1.Op_PhaseOut{PhaseOut: &registryv1.PhaseOut{Target: str(op, "target"),
				Value: ValueOf(op), Reason: str(op, "reason"), Until: str(op, "until"), Use: str(op, "use")}}
		},
		"lock":     lockMsg(true),
		"unlock":   lockMsg(false),
		"_restore": restoreMsg,
	}
}

// addPropertyMsg converts an add_property op.
func addPropertyMsg(op Op, m *registryv1.Op) {
	kind := registryv1.PropertyKind_PROPERTY_KIND_OBJECT
	if strOr(op, "kind", "object") == "data" {
		kind = registryv1.PropertyKind_PROPERTY_KIND_DATA
	}
	m.Op = &registryv1.Op_AddProperty{AddProperty: &registryv1.AddProperty{Id: str(op, "id"), Kind: kind,
		Label: str(op, "label"), Domain: str(op, "domain"), Range: str(op, "range"), Definition: str(op, "definition"),
		Aliases: strList(op, "aliases"), Cardinality: cardMsg(str(op, "cardinality")), Inverse: str(op, "inverse"),
		EnumValues: strList(op, "enum_values"), Unit: str(op, "unit"),
		Validity: validityMsg(optStr(op, "valid_from"), optStr(op, "valid_to"))}}
}

// splitMsg converts a split op.
func splitMsg(op Op, m *registryv1.Op) {
	parts, _ := op["into"].([]any)
	s := &registryv1.Split{Source: str(op, "source"), KeepSource: truthy(op, "keep_source")}
	for _, p := range parts {
		pm, _ := p.(map[string]any)
		s.Into = append(s.Into, &registryv1.SplitPart{Id: str(pm, "id"), Label: str(pm, "label"),
			Definition: str(pm, "definition"), Takes: strList(pm, "takes"), Members: strList(pm, "members"),
			Rest: truthy(pm, "rest"), Domain: str(pm, "domain"), Range: str(pm, "range"),
			PointedTo: strList(pm, "pointed_to")})
	}
	m.Op = &registryv1.Op_Split{Split: s}
}

// deprecateMsg converts a deprecate op.
func deprecateMsg(op Op, m *registryv1.Op) {
	m.Op = &registryv1.Op_Deprecate{Deprecate: &registryv1.Deprecate{Target: str(op, "target"),
		Effective: str(op, "effective"), MovedTo: str(op, "moved_to")}}
}

// domainRangeMsg converts a set_domain_range op.
func domainRangeMsg(op Op, m *registryv1.Op) {
	_, has := op["enum_values"]
	m.Op = &registryv1.Op_SetDomainRange{SetDomainRange: &registryv1.SetDomainRange{Target: str(op, "target"),
		Domain: str(op, "domain"), Range: str(op, "range"), EnumValues: strList(op, "enum_values"),
		SetEnumValues: has}}
}

// lockMsg converts a lock or unlock op.
func lockMsg(locked bool) func(Op, *registryv1.Op) {
	return func(op Op, m *registryv1.Op) {
		m.Op = &registryv1.Op_Lock{Lock: &registryv1.Lock{Target: str(op, "target"), Locked: locked}}
	}
}

// restoreMsg converts a _restore op.
func restoreMsg(op Op, m *registryv1.Op) {
	b, _ := json.Marshal(op["elements"])
	m.Op = &registryv1.Op_Restore{Restore: &registryv1.Restore{Remove: strList(op, "remove"), ElementsJson: string(b)}}
}

// cardMsg is the cardinality of an op name.
func cardMsg(s string) registryv1.Cardinality {
	switch s {
	case "one":
		return registryv1.Cardinality_CARDINALITY_ONE
	case "many":
		return registryv1.Cardinality_CARDINALITY_MANY
	}
	return registryv1.Cardinality_CARDINALITY_UNSPECIFIED
}

// validityMsg writes a valid interval, nil when unbounded on both sides.
func validityMsg(from, to *string) *commonv1.Validity {
	if basic.Deref(from) == "" && basic.Deref(to) == "" {
		return nil
	}
	return &commonv1.Validity{From: timestamp(basic.Deref(from)), To: timestamp(basic.Deref(to))}
}

// statusMsg is the status of an element.
func statusMsg(s string) registryv1.Status {
	switch s {
	case "accepted":
		return registryv1.Status_STATUS_ACCEPTED
	case "deprecated":
		return registryv1.Status_STATUS_DEPRECATED
	}
	return registryv1.Status_STATUS_UNSPECIFIED
}

// originMsg is the origin of an element.
func originMsg(s string) registryv1.Origin {
	switch s {
	case "agent":
		return registryv1.Origin_ORIGIN_AGENT
	case "human":
		return registryv1.Origin_ORIGIN_HUMAN
	case "seed":
		return registryv1.Origin_ORIGIN_SEED
	}
	return registryv1.Origin_ORIGIN_UNSPECIFIED
}

// reviewMsg is a review tag as the common enum.
func reviewMsg(tag string) commonv1.ReviewStatus {
	v, ok := commonv1.ReviewStatus_value["REVIEW_STATUS_"+strings.ToUpper(tag)]
	if !ok {
		return commonv1.ReviewStatus_REVIEW_STATUS_UNSPECIFIED
	}
	return commonv1.ReviewStatus(v)
}

// ontologyReview is the review tag the ontology view shows: the tag set, else reviewed for what a person or the
// seed made and unreviewed for what an agent made.
func ontologyReview(id, origin string, tags map[string]ReviewTag) commonv1.ReviewStatus {
	if t, ok := tags[id]; ok {
		return reviewMsg(t.Tag)
	}
	if origin == "human" || origin == "seed" {
		return commonv1.ReviewStatus_REVIEW_STATUS_REVIEWED
	}
	return commonv1.ReviewStatus_REVIEW_STATUS_UNREVIEWED
}

// classMsg writes a class.
func classMsg(c *ClassDef, tags map[string]ReviewTag) *registryv1.ClassDef {
	return &registryv1.ClassDef{Id: c.ID, Label: c.Label, Definition: c.Definition, Aliases: c.Aliases,
		Parent: basic.Deref(c.Parent), Status: statusMsg(c.Status), Origin: originMsg(c.Origin), Locked: c.Locked,
		DisjointWith: c.DisjointWith, Key: basic.Deref(c.Key), Examples: c.Examples,
		MergedInto: basic.Deref(c.MergedInto), Fixed: c.Fixed, PhaseOut: c.PhaseOut.message(c.ID),
		Validity: validityMsg(c.ValidFrom, c.ValidTo), Review: ontologyReview(c.ID, c.Origin, tags)}
}

// propertyMsg writes a property.
func propertyMsg(p *PropertyDef, tags map[string]ReviewTag) *registryv1.PropertyDef {
	kind := registryv1.PropertyKind_PROPERTY_KIND_OBJECT
	if p.Kind == "data" {
		kind = registryv1.PropertyKind_PROPERTY_KIND_DATA
	}
	return &registryv1.PropertyDef{Id: p.ID, Kind: kind, Label: p.Label, Domain: p.Domain, Range: p.Range,
		Definition: p.Definition, Aliases: p.Aliases, Cardinality: cardMsg(p.Cardinality),
		Inverse:    basic.Deref(p.Inverse),
		EnumValues: p.EnumValues, Unit: basic.Deref(p.Unit), Status: statusMsg(p.Status), Origin: originMsg(p.Origin),
		Locked: p.Locked, MergedInto: basic.Deref(p.MergedInto), Validity: validityMsg(p.ValidFrom, p.ValidTo),
		Review: ontologyReview(p.ID, p.Origin, tags), GoodFor: basic.Int32(p.GoodFor),
		PhaseOut: p.PhaseOut.message(p.ID)}
}

// message writes the mark of an element that is being phased out, nil for one that stays.
func (l *PhaseOut) message(id string) *registryv1.PhaseOut {
	if l == nil {
		return nil
	}
	return &registryv1.PhaseOut{Target: id, Value: true, Reason: l.Reason, Until: l.Until, Use: l.Use}
}

// Export formats. The internal model is typed records. OWL 2, SHACL, JSON Schema, LinkML and JSON are views of it.
// Formats that need the knowledge or alignment domains go through the Extras port.

// DATATYPE is the namespace of the datatypes of our own in an OWL export: money, and an enum without values.
const DATATYPE = "https://argus.example/datatype#"

// reviewHelp says what each review state means.
var reviewHelp = [][2]string{{"UNREVIEWED", "made by an agent, nobody has looked at it"},
	{"REVIEWED", "created or changed by a person"}, {"ACCEPTED", "confirmed unchanged by a person"},
	{"REJECTED", "rejected by a person, kept for audit"}}

// xsdOf maps a data property's range to its XSD datatype.
var xsdOf = map[string]string{"string": "string", "enum": "string", "number": "decimal", "integer": "integer",
	"date": "date", "money": "string", "boolean": "boolean"}

// Format is the file name and media type of an export format.
type Format struct {
	Filename  string
	MediaType string
}

// Formats lists every export format.
var Formats = map[string]Format{"owl": {"ontology.ttl", "text/turtle"}, "shacl": {"shapes.ttl", "text/turtle"},
	"jsonschema": {"extraction.schema.json", "application/json"},
	"linkml":     {"ontology.linkml.yaml", "application/yaml"}, "json": {"ontology.json", "application/json"},
	"instances":        {"instances.ttl", "text/turtle"},
	"instances-jsonld": {"instances.jsonld", "application/ld+json"}}

// ErrFormat says that an export format does not exist, or what it needs.
type ErrFormat struct {
	Format string
	Needs  string
}

// Error says what is wrong with the format.
func (e ErrFormat) Error() string {
	if e.Needs == "" {
		return "unknown format " + e.Format
	}
	return "format " + e.Format + " needs " + e.Needs
}

// IRI is the IRI of a schema element.
func IRI(id string) rdf.Term {
	return rdf.Element(id)
}

// Datatype is the XSD datatype of a data property's range, xsd:string when the range is unknown.
func Datatype(rng string) rdf.Term {
	if d, ok := xsdOf[rng]; ok {
		return xsd(d)
	}
	return xsd("string")
}

// xsd is an XSD datatype IRI.
func xsd(name string) rdf.Term {
	return rdf.I(rdf.XSD + name)
}

// Bind binds the prefixes every export uses.
func Bind(g *rdf.Graph) *rdf.Graph {
	for _, p := range [][2]string{{"ont", rdf.ONT}, {"id", rdf.RES}, {"sh", rdf.SH}, {"skos", rdf.SKOS},
		{"owl", rdf.OWL}, {"bt", rdf.BT}, {"prov", rdf.PROV}, {"rev", rdf.REV}, {"dcterms", rdf.TERMS}} {
		g.Bind(p[0], p[1])
	}
	return g
}

// vocabulary terms used below.
var (
	rdfType = rdf.I(rdf.RDF + "type")
	label   = rdf.I(rdf.RDFS + "label")
	owlAnn  = rdf.I(rdf.OWL + "AnnotationProperty")
	skosDef = rdf.I(rdf.SKOS + "definition")
)

// validity writes the valid time of an element as annotations (OWL has no native notion of it).
func validity(g *rdf.Graph, u rdf.Term, from, to *string) {
	for _, x := range []struct {
		v    *string
		pred string
	}{{from, "validFrom"}, {to, "validTo"}} {
		if basic.Deref(x.v) != "" {
			g.Add(rdf.I(rdf.BT+x.pred), rdfType, owlAnn)
			g.Add(u, rdf.I(rdf.BT+x.pred), rdf.TimeLiteral(*x.v))
		}
	}
}

// ToOWL is the ontology as OWL 2. point, when set, is the point of the plane the export describes.
func ToOWL(o *Ontology, point *bitemporal.Point) *rdf.Graph {
	g := Bind(rdf.NewGraph())
	ont := rdf.I(rdf.ONT)
	g.Add(ont, rdfType, rdf.I(rdf.OWL+"Ontology"))
	g.Add(ont, rdf.I(rdf.OWL+"versionInfo"), rdf.L(o.VersionString()))
	if point != nil {
		if point.ValidAt != "" {
			g.Add(ont, rdf.I(rdf.BT+"validAt"), rdf.TimeLiteral(point.ValidAt))
		}
		if point.TxAt != "" {
			g.Add(ont, rdf.I(rdf.BT+"txAt"), rdf.TimeLiteral(point.TxAt))
		}
	}
	for _, c := range o.ActiveClasses() {
		owlClass(g, c)
	}
	for _, p := range o.ActiveProperties("") {
		owlProperty(g, p)
	}
	return g
}

// owlClass writes one class.
func owlClass(g *rdf.Graph, c *ClassDef) {
	u := IRI(c.ID)
	g.Add(u, rdfType, rdf.I(rdf.OWL+"Class"))
	g.Add(u, label, rdf.L(c.Label))
	if c.Definition != "" {
		g.Add(u, skosDef, rdf.L(c.Definition))
	}
	for _, a := range c.Aliases {
		g.Add(u, rdf.I(rdf.SKOS+"altLabel"), rdf.L(a))
	}
	if basic.Deref(c.Parent) != "" {
		g.Add(u, rdf.I(rdf.RDFS+"subClassOf"), IRI(*c.Parent))
	}
	for _, d := range c.DisjointWith {
		g.Add(u, rdf.I(rdf.OWL+"disjointWith"), IRI(d))
	}
	if basic.Deref(c.Key) != "" {
		g.Add(u, rdf.I(rdf.OWL+"hasKey"), g.List([]rdf.Term{IRI(*c.Key)}))
	}
	validity(g, u, c.ValidFrom, c.ValidTo)
	leaving(g, u, c.PhaseOut)
}

// leaving writes that an element is being phased out. It does not say owl:deprecated, because the element is in use.
func leaving(g *rdf.Graph, u rdf.Term, l *PhaseOut) {
	if l == nil {
		return
	}
	g.Add(u, rdf.I(rdf.SKOS+"changeNote"), rdf.L("Being phased out: "+l.Reason))
	if l.Use != "" {
		g.Add(u, rdf.I(rdf.TERMS+"isReplacedBy"), IRI(l.Use))
	}
}

// owlProperty writes one property.
func owlProperty(g *rdf.Graph, p *PropertyDef) {
	u := IRI(p.ID)
	if p.Kind == "object" {
		g.Add(u, rdfType, rdf.I(rdf.OWL+"ObjectProperty"))
		g.Add(u, rdf.I(rdf.RDFS+"range"), IRI(p.Range))
	} else {
		g.Add(u, rdfType, rdf.I(rdf.OWL+"DatatypeProperty"))
		g.Add(u, rdf.I(rdf.RDFS+"range"), owlDatatype(g, p))
	}
	g.Add(u, label, rdf.L(p.Label))
	g.Add(u, rdf.I(rdf.RDFS+"domain"), IRI(p.Domain))
	if p.Definition != "" {
		g.Add(u, skosDef, rdf.L(p.Definition))
	}
	for _, a := range p.Aliases {
		g.Add(u, rdf.I(rdf.SKOS+"altLabel"), rdf.L(strings.TrimLeft(a, "~")))
	}
	if p.Cardinality == "one" {
		g.Add(u, rdfType, rdf.I(rdf.OWL+"FunctionalProperty"))
	}
	if basic.Deref(p.Inverse) != "" {
		g.Add(u, rdf.I(rdf.OWL+"inverseOf"), IRI(*p.Inverse))
	}
	validity(g, u, p.ValidFrom, p.ValidTo)
	leaving(g, u, p.PhaseOut)
}

// owlDatatype is the datatype of a data property. One that XSD does not have gets a declaration, so that an import
// finds it again: an enum is the list of its values, money has a name of its own.
func owlDatatype(g *rdf.Graph, p *PropertyDef) rdf.Term {
	d := rdf.I(DATATYPE + p.Range)
	switch {
	case p.Range == "enum" && len(p.EnumValues) > 0:
		d = g.NewBNode()
		g.Add(d, rdf.I(rdf.OWL+"oneOf"), enumList(g, p))
	case p.Range != "enum" && p.Range != "money":
		return Datatype(p.Range)
	}
	g.Add(d, rdfType, rdf.I(rdf.RDFS+"Datatype"))
	return d
}

// enumList writes the values of an enum as a list.
func enumList(g *rdf.Graph, p *PropertyDef) rdf.Term {
	items := make([]rdf.Term, len(p.EnumValues))
	for i, v := range p.EnumValues {
		items[i] = rdf.L(v)
	}
	return g.List(items)
}

// sh is a SHACL term.
func sh(name string) rdf.Term {
	return rdf.I(rdf.SH + name)
}

// ToSHACL is one node shape per class (range, datatype, cardinality, enum) plus a domain shape per property.
func ToSHACL(o *Ontology) *rdf.Graph {
	g := Bind(rdf.NewGraph())
	props := o.ActiveProperties("")
	for _, c := range o.ActiveClasses() {
		shape := IRI(c.ID + "Shape")
		g.Add(shape, rdfType, sh("NodeShape"))
		g.Add(shape, sh("targetClass"), IRI(c.ID))
		g.Add(shape, sh("name"), rdf.L(c.Label))
		if c.Definition != "" {
			g.Add(shape, sh("description"), rdf.L(c.Definition))
		}
		for _, p := range props {
			if p.Domain == c.ID {
				propertyShape(g, shape, p)
			}
		}
		for _, d := range c.DisjointWith {
			n := g.NewBNode()
			g.Add(shape, sh("not"), n)
			g.Add(n, sh("class"), IRI(d))
		}
	}
	for _, p := range props {
		shape := IRI(p.ID + "DomainShape")
		g.Add(shape, rdfType, sh("NodeShape"))
		g.Add(shape, sh("targetSubjectsOf"), IRI(p.ID))
		g.Add(shape, sh("class"), IRI(p.Domain))
	}
	return g
}

// propertyShape writes the property shape of one property on its domain's node shape.
func propertyShape(g *rdf.Graph, shape rdf.Term, p *PropertyDef) {
	ps := g.NewBNode()
	g.Add(shape, sh("property"), ps)
	g.Add(ps, sh("path"), IRI(p.ID))
	g.Add(ps, sh("name"), rdf.L(p.Label))
	if p.Kind == "object" {
		g.Add(ps, sh("class"), IRI(p.Range))
	} else {
		g.Add(ps, sh("datatype"), xsd(xsdOf[p.Range]))
		if p.Range == "enum" && len(p.EnumValues) > 0 {
			g.Add(ps, sh("in"), enumList(g, p))
		}
	}
	if p.Cardinality == "one" {
		g.Add(ps, sh("maxCount"), rdf.Int(1))
	}
}

// ReviewTag is the review state of one target: its tag, who set it and when.
type ReviewTag struct {
	Tag string
	By  string
	At  string
}

// TagOf is the review tag of a class or property given its id, origin and status.
func TagOf(id, origin, status string, tags map[string]ReviewTag) string {
	if t, ok := tags[id]; ok {
		return t.Tag
	}
	if status == "rejected" {
		return "REJECTED"
	}
	if origin == "human" {
		return "REVIEWED"
	}
	return "UNREVIEWED"
}

// schemaReview says on each active class and property what review state it is in, who put it there and when.
// It returns how many subjects it annotated.
func schemaReview(g *rdf.Graph, o *Ontology, tags map[string]ReviewTag) int {
	type target struct{ id, origin, status string }
	var ts []target
	for _, c := range o.ActiveClasses() {
		ts = append(ts, target{c.ID, c.Origin, c.Status})
	}
	for _, p := range o.ActiveProperties("") {
		ts = append(ts, target{p.ID, p.Origin, p.Status})
	}
	if len(ts) == 0 {
		return 0
	}
	ReviewVocabulary(g)
	rev := func(n string) rdf.Term { return rdf.I(rdf.REV + n) }
	for _, t := range ts {
		u := IRI(t.id)
		g.Add(u, rev("status"), rev(TagOf(t.id, t.origin, t.status, tags)))
		if r, ok := tags[t.id]; ok {
			if r.By != "" {
				g.Add(u, rev("reviewedBy"), rdf.L(r.By))
			}
			if r.At != "" {
				g.Add(u, rev("reviewedAt"), rdf.DateTime(r.At))
			}
		}
	}
	return len(ts)
}

// ReviewVocabulary declares the review states and the three annotation properties.
func ReviewVocabulary(g *rdf.Graph) {
	rev := func(n string) rdf.Term { return rdf.I(rdf.REV + n) }
	g.Add(rev("ReviewStatus"), rdfType, rdf.I(rdf.OWL+"Class"))
	g.Add(rev("ReviewStatus"), label, rdf.L("review status"))
	for _, p := range [][2]string{{"status", "review status"}, {"reviewedBy", "reviewed by"},
		{"reviewedAt", "reviewed at"}} {
		g.Add(rev(p[0]), rdfType, owlAnn)
		g.Add(rev(p[0]), label, rdf.L(p[1]))
	}
	for _, h := range reviewHelp {
		g.Add(rev(h[0]), rdfType, rev("ReviewStatus"))
		g.Add(rev(h[0]), rdfType, rdf.I(rdf.OWL+"NamedIndividual"))
		g.Add(rev(h[0]), label, rdf.L(h[0][:1]+strings.ToLower(h[0][1:])))
		g.Add(rev(h[0]), skosDef, rdf.L(h[1]))
	}
}

// jsonObj is a JSON object that keeps its key order.
type jsonObj []jsonKV

// jsonKV is one key and value of a JSON object.
type jsonKV struct {
	K string
	V any
}

// MarshalJSON writes the object in key order.
func (o jsonObj) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, kv := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(kv.K)
		v, err := basic.Marshal(kv.V)
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// indentedJSON writes a value as JSON with two spaces of indent and everything beyond ASCII escaped.
func indentedJSON(v any) (string, error) {
	raw, err := basic.Marshal(v)
	if err != nil {
		return "", err
	}
	var b bytes.Buffer
	if err := json.Indent(&b, raw, "", "  "); err != nil {
		return "", err
	}
	var out strings.Builder
	for _, r := range b.String() {
		if r < 0x80 {
			out.WriteRune(r)
			continue
		}
		for _, u := range utf16.Encode([]rune{r}) {
			fmt.Fprintf(&out, `\u%04x`, u)
		}
	}
	return out.String(), nil
}

// toJSONSchema is the structured-output contract for closed extraction: only known classes and properties.
func toJSONSchema(o *Ontology) any {
	classes := []string{}
	for _, c := range o.ActiveClasses() {
		classes = append(classes, c.Label)
	}
	props := []string{}
	for _, p := range o.ActiveProperties("") {
		props = append(props, p.Label)
	}
	str := jsonObj{{"type", "string"}}
	entity := jsonObj{{"type", "object"}, {"additionalProperties", false},
		{"required", []string{"name", "type", "quote"}},
		{"properties", jsonObj{{"name", str}, {"type", jsonObj{{"enum", classes}}}, {"quote", str}}}}
	fact := jsonObj{{"type", "object"}, {"additionalProperties", false},
		{"required", []string{"subject", "property", "status", "quote"}},
		{"properties", jsonObj{{"subject", str}, {"property", jsonObj{{"enum", props}}}, {"object", str},
			{"value", str}, {"status", jsonObj{{"enum", []string{"asserted", "negated", "hypothetical", "requested"}}}},
			{"quote", str}}}}
	return jsonObj{{"$schema", "https://json-schema.org/draft/2020-12/schema"},
		{"title", "extraction-" + o.VersionString()}, {"type", "object"}, {"additionalProperties", false},
		{"required", []string{"entities", "facts"}},
		{"properties", jsonObj{{"entities", jsonObj{{"type", "array"}, {"items", entity}}},
			{"facts", jsonObj{{"type", "array"}, {"items", fact}}},
			{"unmapped", jsonObj{{"type", "array"}, {"items", str}}}}}}
}

var slugRe = regexp.MustCompile(`[^\p{L}\p{M}\p{Nd}]+`)

// slug turns a label into a LinkML name.
func slug(s string) string {
	return strings.Trim(slugRe.ReplaceAllString(s, "_"), "_")
}

// linkmlRange maps a data property's range to a LinkML type.
var linkmlRange = map[string]string{"string": "string", "enum": "string", "number": "decimal", "integer": "integer",
	"date": "date", "money": "string", "boolean": "boolean"}

// linkmlSchema is a LinkML schema, with its keys in the usual order.
type linkmlSchema struct {
	ID           string                 `yaml:"id"`
	Name         string                 `yaml:"name"`
	Version      string                 `yaml:"version"`
	DefaultRange string                 `yaml:"default_range"`
	Prefixes     map[string]string      `yaml:"prefixes"`
	Imports      []string               `yaml:"imports"`
	Classes      map[string]linkmlClass `yaml:"classes"`
	Slots        map[string]linkmlSlot  `yaml:"slots"`
}

// linkmlClass is a class of a LinkML schema.
type linkmlClass struct {
	Description string   `yaml:"description,omitempty"`
	IsA         string   `yaml:"is_a,omitempty"`
	Aliases     []string `yaml:"aliases,omitempty"`
	Slots       []string `yaml:"slots,omitempty"`
}

// linkmlSlot is a property of a LinkML schema.
type linkmlSlot struct {
	Description string `yaml:"description,omitempty"`
	Alias       string `yaml:"alias,omitempty"`
	Domain      string `yaml:"domain"`
	Range       string `yaml:"range"`
	Multivalued bool   `yaml:"multivalued"`
}

// linkmlSlots names the slot of each property by its label. A label that several properties have gets the class in
// front, and the id behind when that is not enough, since slots share one list.
func linkmlSlots(o *Ontology, classes map[string]string) map[string]string {
	named := map[string]int{}
	for _, p := range o.ActiveProperties("") {
		named[slug(p.Label)]++
		named[classes[p.Domain]+"_"+slug(p.Label)]++
	}
	out := map[string]string{}
	for _, p := range o.ActiveProperties("") {
		short := slug(p.Label)
		long := classes[p.Domain] + "_" + short
		switch {
		case named[short] == 1:
			out[p.ID] = short
		case named[long] == 1:
			out[p.ID] = long
		default:
			out[p.ID] = long + "_" + slug(p.ID)
		}
	}
	return out
}

// toLinkML writes the ontology as a LinkML schema in YAML.
func toLinkML(o *Ontology) (string, error) {
	names := map[string]string{}
	for _, c := range o.ActiveClasses() {
		names[c.ID] = slug(c.Label)
	}
	schema := linkmlSchema{ID: rdf.ONT, Name: "argus", Version: o.VersionString(), DefaultRange: "string",
		Prefixes: map[string]string{"ont": rdf.ONT, "linkml": "https://w3id.org/linkml/"},
		Imports:  []string{"linkml:types"}, Classes: map[string]linkmlClass{}, Slots: map[string]linkmlSlot{}}
	slotsOf, slots := map[string][]string{}, linkmlSlots(o, names)
	for _, p := range o.ActiveProperties("") {
		slot := linkmlSlot{Description: p.Definition, Domain: names[p.Domain], Range: linkmlRange[p.Range],
			Multivalued: p.Cardinality == "many"}
		if p.Kind == "object" {
			slot.Range = names[p.Range]
		}
		if slots[p.ID] != slug(p.Label) {
			slot.Alias = slug(p.Label)
		}
		schema.Slots[slots[p.ID]] = slot
		slotsOf[p.Domain] = append(slotsOf[p.Domain], slots[p.ID])
	}
	for _, c := range o.ActiveClasses() {
		schema.Classes[names[c.ID]] = linkmlClass{Description: c.Definition, IsA: names[basic.Deref(c.Parent)],
			Aliases: c.Aliases, Slots: slotsOf[c.ID]}
	}
	var out strings.Builder
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(schema); err != nil {
		return "", err
	}
	return out.String(), enc.Close()
}

// Extras is what the formats that need other domains' data plug into: the review tags of the review domain and
// the instances of the knowledge domain.
type Extras interface {
	// ReviewTags returns the review rows of classes and properties by id.
	ReviewTags(ctx context.Context) (map[string]ReviewTag, error)
	// Instances writes the entities and facts, as the format instances or instances-jsonld.
	Instances(ctx context.Context, o *Ontology, format string, review bool) (string, error)
}

// ExportOptions are the choices of one export.
type ExportOptions struct {
	Review bool
	Point  *bitemporal.Point
	Store  bool
	Extras Extras
}

// Export serialises the ontology in a format as text. Formats tells its media type. With Store set (the export is
// made from the database, as every API export is) the OWL export also carries the review status of every class
// and property.
func Export(ctx context.Context, o *Ontology, format string, opt ExportOptions) (_ string, err error) {
	ctx, done := telemetry.Work(ctx, "registry", "export")
	defer func() { done(err) }()
	switch format {
	case "owl":
		return exportOWL(ctx, o, opt)
	case "instances", "instances-jsonld":
		if !opt.Store || opt.Extras == nil {
			return "", ErrFormat{Format: format, Needs: "the database, not only an ontology version"}
		}
		return opt.Extras.Instances(ctx, o, format, opt.Review)
	case "shacl":
		return ToSHACL(o).Turtle(), nil
	case "jsonschema":
		return indentedJSON(toJSONSchema(o))
	case "linkml":
		return toLinkML(o)
	case "json":
		return indentedJSON(o.ToDict())
	}
	return "", ErrFormat{Format: format}
}

// exportOWL writes the OWL export, with review status when made from the database.
func exportOWL(ctx context.Context, o *Ontology, opt ExportOptions) (string, error) {
	g := ToOWL(o, opt.Point)
	if opt.Store {
		tags := map[string]ReviewTag{}
		if opt.Extras != nil {
			t, err := opt.Extras.ReviewTags(ctx)
			if err != nil {
				return "", err
			}
			tags = t
		}
		if opt.Review {
			schemaReview(g, o, tags)
		}
	}
	return g.Turtle(), nil
}

// Folding a log of ops into an ontology, and the element-level diff between two versions.

// FieldChange is one changed field of an element.
type FieldChange struct {
	Field string
	From  any
	To    any
}

// Change is a changed or removed element: its id, label and the fields that differ, in field order.
type Change struct {
	ID     string
	Label  string
	Kind   string
	Fields []FieldChange
}

// DiffResult is the element-level diff: elements added (as they are now), removed (retired) and changed.
type DiffResult struct {
	Added   []Element
	Removed []Change
	Changed []Change
}

// JSON returns the diff as the calls show it.
func (d DiffResult) JSON() map[string]any {
	added := []any{}
	for _, el := range d.Added {
		added = append(added, basic.Object(el))
	}
	return map[string]any{"added": added, "removed": changesJSON(d.Removed), "changed": changesJSON(d.Changed)}
}

// changesJSON renders changes as {"id", "label", "fields": {f: {"from", "to"}}}.
func changesJSON(cs []Change) []any {
	out := []any{}
	for _, c := range cs {
		fields := map[string]any{}
		for _, f := range c.Fields {
			fields[f.Field] = map[string]any{"from": f.From, "to": f.To}
		}
		out = append(out, map[string]any{"id": c.ID, "label": c.Label, "fields": fields})
	}
	return out
}

// elementsOf lists the elements of an ontology, classes then properties, with their asdict maps.
func elementsOf(o *Ontology) ([]string, map[string]Element, map[string]map[string]any) {
	var ids []string
	els := map[string]Element{}
	maps := map[string]map[string]any{}
	add := func(id string, el Element) {
		if _, ok := els[id]; !ok {
			ids = append(ids, id)
		}
		els[id], maps[id] = el, basic.Object(el)
	}
	for _, c := range o.ClassList() {
		add(c.ID, c)
	}
	for _, p := range o.PropertyList() {
		add(p.ID, p)
	}
	return ids, els, maps
}

// Diff compares two versions element by element.
func Diff(a, b *Ontology) DiffResult {
	out := DiffResult{Added: []Element{}, Removed: []Change{}, Changed: []Change{}}
	_, _, da := elementsOf(a)
	ids, els, db := elementsOf(b)
	for _, k := range ids {
		v := db[k]
		before, ok := da[k]
		if !ok {
			out.Added = append(out.Added, els[k])
			continue
		}
		if reflect.DeepEqual(before, v) {
			continue
		}
		order := classFields
		kind := "class"
		if !els[k].isClass() {
			order, kind = propertyFields, "property"
		}
		ch := Change{ID: k, Label: *els[k].common().Label, Kind: kind}
		for _, f := range order {
			if !reflect.DeepEqual(before[f], v[f]) {
				ch.Fields = append(ch.Fields, FieldChange{Field: f, From: before[f], To: v[f]})
			}
		}
		if v["status"] == "deprecated" && before["status"] == "accepted" {
			out.Removed = append(out.Removed, ch)
		} else {
			out.Changed = append(out.Changed, ch)
		}
	}
	return out
}

// An index of labels, so that adding a class or a property looks at the few elements that may share its label
// instead of all of them.

// labelIndex maps a normalised label to the ids of the elements that have, or once had, a label like it. Entries
// are never taken out, so whoever looks one up checks that the element still has the label.
type labelIndex struct {
	classes, properties map[string][]string
}

// add records the label an element has now.
func (x *labelIndex) add(n string, el Element) {
	m := x.properties
	if el.isClass() {
		m = x.classes
	}
	if id := *el.common().ID; !slices.Contains(m[n], id) {
		m[n] = append(m[n], id)
	}
}

// index returns the label index, building it the first time. Like norm, it is for an ontology being edited.
func (o *Ontology) index() *labelIndex {
	if o.labels == nil {
		o.labels = &labelIndex{classes: map[string][]string{}, properties: map[string][]string{}}
		for _, c := range o.ClassList() {
			o.labels.add(o.norm(c.Label), c)
		}
		for _, p := range o.PropertyList() {
			o.labels.add(o.norm(p.Label), p)
		}
	}
	return o.labels
}

// labelled keeps the index, when there is one, up to date with an element's new label.
func (o *Ontology) labelled(el Element) {
	if o.labels != nil {
		o.labels.add(o.norm(*el.common().Label), el)
	}
}

// classLabelled returns the active class whose label normalises like label, other than skip, and nil when there is
// none. Of several it is the first by label, then by age.
func (o *Ontology) classLabelled(label, skip string) *ClassDef {
	n := o.norm(label)
	var best *ClassDef
	for _, id := range o.index().classes[n] {
		c, ok := o.Classes[id]
		if !ok || id == skip || c.Status != "accepted" || o.norm(c.Label) != n {
			continue
		}
		if best == nil || c.Label < best.Label ||
			c.Label == best.Label && slices.Index(o.classOrder, id) < slices.Index(o.classOrder, best.ID) {
			best = c
		}
	}
	return best
}

// hasProperty tells whether a class has an active property of a kind whose label normalises like label.
func (o *Ontology) hasProperty(label, kind, domain string) bool {
	n := o.norm(label)
	return slices.ContainsFunc(o.index().properties[n], func(id string) bool {
		p, ok := o.Properties[id]
		return ok && p.Status == "accepted" && p.Kind == kind && p.Domain == domain && o.norm(p.Label) == n
	})
}

// Operations: the typed, invertible changes folded into an ontology version. An op is the JSON object that the op log
// stores.

// Op is one operation: {"op": kind, ...fields}.
type Op = map[string]any

// majorOps, minorOps: what an op bumps, anything else is a patch.
var (
	majorOps = map[string]bool{"merge": true, "split": true, "deprecate": true, "set_domain_range": true}
	minorOps = map[string]bool{"add_class": true, "add_property": true, "set_parent": true, "set_cardinality": true,
		"set_disjoint": true, "set_key": true, "set_fixed": true, "phase_out": true}
)

// guarded names, per op an agent may not apply to a locked element, the field that names that element.
var guarded = map[string]string{"rename": "target", "set_definition": "target", "set_parent": "target",
	"merge": "source", "split": "source", "deprecate": "target", "set_domain_range": "target",
	"set_cardinality": "target", "remove_alias": "target", "unlock": "target", "set_validity": "target",
	"set_fixed": "target", "phase_out": "target", "set_good_for": "target"}

// OpError is a refused op: a code and a message, printed as "code: message".
type OpError struct {
	Code string
	Msg  string
}

// Error is the message, after the code.
func (e *OpError) Error() string { return e.Code + ": " + e.Msg }

// Unwrap is the kind of refusal it is.
func (e *OpError) Unwrap() error { return fault.ErrConflict }

// opErr makes an OpError.
func opErr(code, format string, args ...any) error {
	return &OpError{Code: code, Msg: fmt.Sprintf(format, args...)}
}

// errShared is a mistake in the caller: applying an op to an ontology that others are reading.
var errShared = errors.New("this ontology is shared with other readers: apply ops to a Copy")

// Kind returns the kind of an op.
func Kind(op Op) string {
	s, _ := op["op"].(string)
	return s
}

// str reads a string field, empty when missing or not a string.
func str(op Op, k string) string {
	s, _ := op[k].(string)
	return s
}

// need reads a required field and says which one is missing.
func need(op Op, k string) (any, error) {
	v, ok := op[k]
	if !ok {
		return nil, opErr("incomplete", "%s needs %q", Kind(op), k)
	}
	return v, nil
}

// needStr reads a required string field.
func needStr(op Op, k string) (string, error) {
	v, err := need(op, k)
	if err != nil {
		return "", err
	}
	s, _ := v.(string)
	return s, nil
}

// optStr reads an optional string, nil when missing or null.
func optStr(op Op, k string) *string {
	s, ok := op[k].(string)
	if !ok {
		return nil
	}
	return &s
}

// truthy tells whether a field says something.
func truthy(op Op, k string) bool {
	switch v := op[k].(type) {
	case nil:
		return false
	case string:
		return v != ""
	case bool:
		return v
	case float64:
		return v != 0
	case int:
		return v != 0
	case []any:
		return len(v) > 0
	case []string:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	return true
}

// strList reads a list of strings.
func strList(op Op, k string) []string {
	out := []string{}
	switch v := op[k].(type) {
	case []any:
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	case []string:
		out = append(out, v...)
	}
	return out
}

// strOr reads a string field with a default when it is missing.
func strOr(op Op, k, def string) string {
	if v, ok := op[k]; ok {
		s, _ := v.(string)
		return s
	}
	return def
}

// Touched returns the element ids an op reads or writes, for conflict and lock checks. A set_domain_range op does not
// say what kind of property it changes, so there the name of a datatype is not taken for a class.
func Touched(op Op) []string {
	out := []string{}
	for _, k := range []string{"target", "source", "a", "b", "id", "parent", "domain"} {
		if s, ok := op[k].(string); ok {
			out = append(out, s)
		}
	}
	k := Kind(op)
	if (k == "add_property" || k == "set_domain_range") && strOr(op, "kind", "object") == "object" {
		s, ok := op["range"].(string)
		if ok && (k == "add_property" || !slices.Contains(datatypes, s)) {
			out = append(out, s)
		}
	}
	return out
}

// reached returns every element id an op names, puts back or takes away. A _restore op names its elements only in
// what it carries.
func reached(op Op) []string {
	out := append(Touched(op), strList(op, "remove")...)
	elems, _ := op["elements"].([]any)
	for _, e := range elems {
		if m, ok := e.(map[string]any); ok {
			out = append(out, str(m, "id"))
		}
	}
	return out
}

// bumpLevel is major, minor or patch by the strongest op.
func bumpLevel(ops []Op) string {
	level := "patch"
	for _, o := range ops {
		if majorOps[Kind(o)] {
			return "major"
		}
		if minorOps[Kind(o)] {
			level = "minor"
		}
	}
	return level
}

// bump raises a version by a level.
func bump(v [3]int, level string) [3]int {
	switch level {
	case "major":
		return [3]int{v[0] + 1, 0, 0}
	case "minor":
		return [3]int{v[0], v[1] + 1, 0}
	}
	return [3]int{v[0], v[1], v[2] + 1}
}

// offered are the accepted elements of a kind, to choose from.
func (o *Ontology) offered(kind string) []textutil.Option {
	var out []textutil.Option
	if kind != "property" {
		for _, id := range basic.SortedKeys(o.Classes) {
			if c := o.Classes[id]; c.Status == "accepted" {
				out = append(out, textutil.Option{Name: c.Label, ID: id, Aliases: c.Aliases})
			}
		}
	}
	if kind != "class" {
		for _, id := range basic.SortedKeys(o.Properties) {
			if p := o.Properties[id]; p.Status == "accepted" {
				out = append(out, textutil.Option{Name: p.Label, ID: id, Aliases: p.Aliases})
			}
		}
	}
	return out
}

// unknown says that there is no element of a kind with an id, and which one was probably meant.
func (o *Ontology) unknown(kind string, id any) error {
	s, _ := id.(string)
	hint := textutil.Meant(s, o.offered(kind))
	if hint != "" {
		hint = ". " + hint
	}
	if kind == "any" {
		kind = "class or property"
	}
	return opErr("missing", "unknown %s %s%s", kind, literal(id), hint)
}

// needEl finds an element of a kind (class, property or any) and, when active, refuses one not accepted.
func (o *Ontology) needEl(id any, kind string, active bool) (Element, error) {
	s, _ := id.(string)
	var el Element
	if kind == "class" || kind == "any" {
		if c, ok := o.Classes[s]; ok {
			el = c
		}
	}
	if el == nil && (kind == "property" || kind == "any") {
		if p, ok := o.Properties[s]; ok {
			el = p
		}
	}
	if el == nil {
		return nil, o.unknown(kind, id)
	}
	if active && *el.common().Status != "accepted" {
		return nil, o.inactive(el)
	}
	return el, nil
}

// inactive says what became of an element that is not in use.
func (o *Ontology) inactive(el Element) error {
	f := el.common()
	if into := o.Get(basic.Deref(*f.MergedInto)); into != nil {
		return opErr("inactive", "“%s” was merged into “%s”", *f.Label, *into.common().Label)
	}
	if *f.Status == "deprecated" {
		return opErr("inactive", "“%s” is retired", *f.Label)
	}
	return opErr("inactive", "“%s” is %s", *f.Label, *f.Status)
}

// needClass finds an active class.
func (o *Ontology) needClass(id any) (*ClassDef, error) {
	el, err := o.needEl(id, "class", true)
	if err != nil {
		return nil, err
	}
	return el.(*ClassDef), nil
}

// needProperty finds an active property.
func (o *Ontology) needProperty(id any) (*PropertyDef, error) {
	el, err := o.needEl(id, "property", true)
	if err != nil {
		return nil, err
	}
	return el.(*PropertyDef), nil
}

// dupLabel refuses a class label an active class already has.
func (o *Ontology) dupLabel(label, skip string) error {
	if c := o.classLabelled(label, skip); c != nil {
		return opErr("duplicate", "there is already a class “%s”", c.Label)
	}
	return nil
}

// opCtx is what one op being applied knows: the op, its author and the ids it adds.
type opCtx struct {
	op     Op
	author string
	human  bool
	added  []string
}

type opFunc func(o *Ontology, c *opCtx) error

var opFuncs map[string]opFunc

// init fills the op table (a literal would refer to itself through Apply).
func init() {
	opFuncs = map[string]opFunc{"add_class": opAddClass, "add_property": opAddProperty, "rename": opRename,
		"set_definition": opSetDefinition, "add_alias": opAddAlias, "remove_alias": opRemoveAlias,
		"set_parent": opSetParent, "merge": opMerge, "split": opSplit, "deprecate": opDeprecate,
		"set_validity": opSetValidity, "set_domain_range": opSetDomainRange, "set_cardinality": opSetCardinality,
		"set_disjoint": opSetDisjoint, "set_key": opSetKey, "set_fixed": opSetFixed, "phase_out": opPhaseOut,
		"set_good_for": opSetGoodFor, "lock": opLock, "unlock": opUnlock}
}

// Apply applies one op in place and returns its inverse (a _restore op). author is agent, human or seed. Agents
// cannot modify locked elements, and a person's edit locks what it touches. An ontology read from the store is
// shared by everyone who reads it, so ops go on a Copy. A refused op leaves the ontology as it was.
func (o *Ontology) Apply(op Op, author string) (Op, error) {
	if o.shared {
		return nil, errShared
	}
	kind := Kind(op)
	if author == "agent" {
		if err := o.yields(op); err != nil {
			return nil, err
		}
	}
	if kind == "_restore" {
		return o.unrestore(op), o.restore(op)
	}
	if kind == "_noop" {
		return Op{"op": "_noop"}, nil
	}
	fn, ok := opFuncs[kind]
	if !ok {
		return nil, opErr("unknown_op", "%s", kind)
	}
	before := o.snapshot(op)
	c := &opCtx{op: op, author: author, human: author == "human"}
	if err := fn(o, c); err != nil {
		o.rollback(before, c.added)
		return nil, err
	}
	if c.human && kind != "lock" && kind != "unlock" {
		o.lockTouched(c)
	}
	return restoring(before, c.added), nil
}

// yields refuses an agent's op on an element that a person locked.
func (o *Ontology) yields(op Op) error {
	if err := o.staysAway(op); err != nil {
		return err
	}
	el := o.Get(str(op, guarded[Kind(op)]))
	if el == nil || !*el.common().Locked {
		return nil
	}
	c := el.common()
	return opErr("locked", "“%s” was decided by a person, and an agent cannot change it", *c.Label)
}

// staysAway refuses an agent's op that builds on a class that is being phased out.
func (o *Ontology) staysAway(op Op) error {
	ends := map[string][]string{"add_class": {"parent"}, "set_parent": {"parent"}, "add_property": {"domain", "range"},
		"set_domain_range": {"domain", "range"}}
	for _, k := range ends[Kind(op)] {
		if c := o.Classes[str(op, k)]; c != nil && o.Leaving(c.ID) != nil {
			return opErr("leaving", "%s", o.Instead(c.ID))
		}
	}
	return nil
}

// Instead says that an element is being phased out, why, and what to take instead.
func (o *Ontology) Instead(id string) string {
	l := o.Leaving(id)
	if l == nil {
		return ""
	}
	say := fmt.Sprintf("“%s” is being phased out: %s", o.LabelOf(id), strings.TrimRight(l.Reason, ". "))
	if to := o.Successor(id); to != "" {
		say += fmt.Sprintf(". Use “%s” instead", o.LabelOf(to))
	}
	return say
}

// restoring is the op that puts copies of elements back and takes away those that were added.
func restoring(before []any, added []string) Op {
	elems := make([]any, len(before))
	for i, el := range before {
		elems[i] = basic.Object(el)
	}
	remove := make([]any, len(added))
	for i, id := range added {
		remove[i] = id
	}
	return Op{"op": "_restore", "elements": elems, "remove": remove}
}

// unrestore is the inverse of a _restore op that is about to be applied: what it will change as it is now, so that the
// undo of an undo brings the change back.
func (o *Ontology) unrestore(op Op) Op {
	var added []string
	for _, id := range reached(op) {
		if o.Get(id) == nil {
			added = append(added, id)
		}
	}
	return restoring(o.copies(reached(op)), added)
}

// rollback takes back what a refused op had already done: the elements it added go, and those it may have changed are
// as snapshot copied them.
func (o *Ontology) rollback(before []any, added []string) {
	for _, id := range added {
		o.remove(id)
	}
	for _, el := range before {
		o.put(el)
	}
}

// put stores a class or a property.
func (o *Ontology) put(el any) {
	switch x := el.(type) {
	case *ClassDef:
		o.setClass(x)
	case *PropertyDef:
		o.setProperty(x)
	}
}

// snapshot copies, before an op, every element it may change.
func (o *Ontology) snapshot(op Op) []any {
	ids := Touched(op)
	switch Kind(op) {
	case "merge", "split", "deprecate":
		src := str(op, "source")
		if !truthy(op, "source") {
			src = str(op, "target")
		}
		ids = append(ids, o.usersOf(src)...)
	}
	if Kind(op) == "merge" {
		for _, p := range o.disjointAcross(str(op, "source"), str(op, "target")) {
			ids = append(ids, p[0], p[1])
		}
	}
	return o.copies(ids)
}

// copies copies the elements of some ids, each once. An id that nothing has is passed over.
func (o *Ontology) copies(ids []string) []any {
	seen := map[string]bool{}
	var out []any
	for _, i := range ids {
		if seen[i] {
			continue
		}
		seen[i] = true
		switch el := o.Get(i).(type) {
		case *ClassDef:
			out = append(out, el.clone())
		case *PropertyDef:
			out = append(out, el.clone())
		}
	}
	return out
}

// usersOf lists the classes and properties that refer to src (children, disjointness, key, domain, range, inverse).
func (o *Ontology) usersOf(src string) []string {
	var ids []string
	for _, c := range o.ClassList() {
		if c.Parent != nil && *c.Parent == src || c.Key != nil && *c.Key == src ||
			slices.Contains(c.DisjointWith, src) {
			ids = append(ids, c.ID)
		}
	}
	for _, p := range o.PropertyList() {
		if p.Domain == src || p.Range == src || (p.Inverse != nil && *p.Inverse == src) {
			ids = append(ids, p.ID)
		}
	}
	return ids
}

// disjointAcross lists the disjoint pairs of a class below src and a class that is dst or above it. A merge of src into
// dst can put the first below the second.
func (o *Ontology) disjointAcross(src, dst string) [][2]string {
	above := append([]string{dst}, o.Ancestors(dst)...)
	var out [][2]string
	for _, c := range o.ClassList() {
		if len(c.DisjointWith) == 0 || !slices.Contains(o.Ancestors(c.ID), src) {
			continue
		}
		for _, d := range c.DisjointWith {
			if slices.Contains(above, d) {
				out = append(out, [2]string{c.ID, d})
			}
		}
	}
	return out
}

// lockTouched locks, after a person's op, the elements it names and the ones it added.
func (o *Ontology) lockTouched(c *opCtx) {
	names := map[string]bool{}
	for _, k := range []string{"target", "id", "source"} {
		if s, ok := c.op[k].(string); ok {
			names[s] = true
		}
	}
	for _, i := range Touched(c.op) {
		if el := o.Get(i); el != nil && names[i] {
			*el.common().Locked = true
		}
	}
	for _, i := range c.added {
		if el := o.Get(i); el != nil {
			*el.common().Locked = true
		}
	}
}

// restore puts elements back as they were and removes the ones an op added. It changes nothing when an element cannot
// be read.
func (o *Ontology) restore(op Op) error {
	elems, _ := op["elements"].([]any)
	back := make([]any, 0, len(elems))
	for _, d := range elems {
		m, _ := d.(map[string]any)
		b, err := json.Marshal(d)
		if err != nil {
			return err
		}
		if _, isProp := m["kind"]; isProp {
			var p PropertyDef
			if err := json.Unmarshal(b, &p); err != nil {
				return err
			}
			p.normalize()
			back = append(back, &p)
			continue
		}
		var c ClassDef
		if err := json.Unmarshal(b, &c); err != nil {
			return err
		}
		c.normalize()
		back = append(back, &c)
	}
	o.rollback(back, strList(op, "remove"))
	return nil
}

// opAddClass adds a class.
func opAddClass(o *Ontology, c *opCtx) error {
	id, err := needStr(c.op, "id")
	if err != nil {
		return err
	}
	if o.Get(id) != nil {
		return opErr("duplicate", "id %s exists", id)
	}
	label, err := needStr(c.op, "label")
	if err != nil {
		return err
	}
	if err := o.dupLabel(label, ""); err != nil {
		return err
	}
	if truthy(c.op, "parent") {
		if _, err := o.needClass(c.op["parent"]); err != nil {
			return err
		}
	}
	o.setClass(&ClassDef{ID: id, Label: label, Definition: strOr(c.op, "definition", ""),
		Aliases: strList(c.op, "aliases"), Parent: optStr(c.op, "parent"), Status: "accepted", Origin: c.author,
		Locked: c.human, DisjointWith: []string{}, Examples: strList(c.op, "examples"),
		ValidFrom: optStr(c.op, "valid_from"), ValidTo: optStr(c.op, "valid_to")})
	c.added = append(c.added, id)
	return nil
}

// opAddProperty adds an object or data property.
func opAddProperty(o *Ontology, c *opCtx) error {
	id, err := needStr(c.op, "id")
	if err != nil {
		return err
	}
	if o.Get(id) != nil {
		return opErr("duplicate", "id %s exists", id)
	}
	pk := strOr(c.op, "kind", "object")
	if pk != "object" && pk != "data" {
		return opErr("invalid", "a property is of kind object, a link, or data, a value, not %s", pk)
	}
	dom, err := need(c.op, "domain")
	if err != nil {
		return err
	}
	if _, err := o.needClass(dom); err != nil {
		return err
	}
	if err := checkRange(o, c.op, pk); err != nil {
		return err
	}
	label, err := needStr(c.op, "label")
	if err != nil {
		return err
	}
	domain := str(c.op, "domain")
	if o.hasProperty(label, pk, domain) {
		return opErr("duplicate", "“%s” already has a property “%s”", o.Classes[domain].Label, label)
	}
	o.setProperty(&PropertyDef{ID: id, Kind: pk, Label: label, Domain: domain, Range: str(c.op, "range"),
		Definition: strOr(c.op, "definition", ""), Aliases: strList(c.op, "aliases"),
		Cardinality: strOr(c.op, "cardinality", "many"), Inverse: optStr(c.op, "inverse"),
		EnumValues: allowed(c.op), Unit: optStr(c.op, "unit"), Status: "accepted", Origin: c.author,
		Locked: c.human, ValidFrom: optStr(c.op, "valid_from"), ValidTo: optStr(c.op, "valid_to")})
	c.added = append(c.added, id)
	return nil
}

// checkRange checks a property's range: an active class for object properties, a known datatype otherwise.
func checkRange(o *Ontology, op Op, pk string) error {
	rng, err := need(op, "range")
	if err != nil {
		return err
	}
	if pk == "object" {
		_, err := o.needClass(rng)
		return err
	}
	s, _ := rng.(string)
	if !slices.Contains(datatypes, s) {
		return opErr("datatype", "unknown datatype %s", literal(rng))
	}
	return nil
}

// opRename relabels an element. The old label becomes an alias.
func opRename(o *Ontology, c *opCtx) error {
	el, err := o.needEl(c.op["target"], "any", true)
	if err != nil {
		return err
	}
	f := el.common()
	label, err := needStr(c.op, "label")
	if err != nil {
		return err
	}
	if el.isClass() {
		if err := o.dupLabel(label, *f.ID); err != nil {
			return err
		}
	}
	if textutil.NormLabel(*f.Label) != textutil.NormLabel(label) && !slices.Contains(*f.Aliases, *f.Label) {
		*f.Aliases = append(*f.Aliases, *f.Label)
	}
	*f.Label = label
	o.labelled(el)
	*f.Aliases = dropNorm(*f.Aliases, label)
	return nil
}

// dropNorm removes the labels that normalise like label.
func dropNorm(xs []string, label string) []string {
	n := textutil.NormLabel(label)
	out := []string{}
	for _, a := range xs {
		if textutil.NormLabel(a) != n {
			out = append(out, a)
		}
	}
	return out
}

// opSetDefinition replaces a definition.
func opSetDefinition(o *Ontology, c *opCtx) error {
	el, err := o.needEl(c.op["target"], "any", true)
	if err != nil {
		return err
	}
	d, err := needStr(c.op, "definition")
	if err != nil {
		return err
	}
	*el.common().Definition = d
	return nil
}

// opAddAlias adds an alias unless the element already answers to it.
func opAddAlias(o *Ontology, c *opCtx) error {
	el, err := o.needEl(c.op["target"], "any", true)
	if err != nil {
		return err
	}
	f := el.common()
	alias, err := needStr(c.op, "alias")
	if err != nil {
		return err
	}
	if !anyNorm(append(cloneStrings(*f.Aliases), *f.Label), textutil.NormLabel(alias)) {
		*f.Aliases = append(*f.Aliases, alias)
	}
	return nil
}

// opRemoveAlias removes the aliases that normalise like the one given.
func opRemoveAlias(o *Ontology, c *opCtx) error {
	el, err := o.needEl(c.op["target"], "any", true)
	if err != nil {
		return err
	}
	alias, err := needStr(c.op, "alias")
	if err != nil {
		return err
	}
	f := el.common()
	*f.Aliases = dropNorm(*f.Aliases, alias)
	return nil
}

// opSetParent moves a class, refusing cycles.
func opSetParent(o *Ontology, c *opCtx) error {
	el, err := o.needClass(c.op["target"])
	if err != nil {
		return err
	}
	if truthy(c.op, "parent") {
		par := str(c.op, "parent")
		if _, err := o.needClass(c.op["parent"]); err != nil {
			return err
		}
		if par == el.ID || slices.Contains(o.Ancestors(par), el.ID) {
			return opErr("cycle", "“%s” is “%s” or below it", o.Classes[par].Label, el.Label)
		}
	}
	el.Parent = optStr(c.op, "parent")
	return nil
}

// MergeProblem says why two properties cannot be one, empty when they can.
func MergeProblem(src, dst *PropertyDef) string {
	switch {
	case src.Kind != dst.Kind:
		return "One is a link to another entity and the other holds a plain value. They cannot be one."
	case basic.Deref(src.Inverse) == dst.ID || basic.Deref(dst.Inverse) == src.ID:
		return "Each says the opposite of the other. They cannot be one."
	}
	return ""
}

// opMerge folds source into target: labels become aliases and every reference moves to the target.
func opMerge(o *Ontology, c *opCtx) error {
	src, err := o.needEl(c.op["source"], "any", true)
	if err != nil {
		return err
	}
	dst, err := o.needEl(c.op["target"], "any", true)
	if err != nil {
		return err
	}
	sf, df := src.common(), dst.common()
	if src.isClass() != dst.isClass() || *sf.ID == *df.ID {
		return opErr("invalid", "merge needs two distinct elements of the same kind")
	}
	for _, a := range append([]string{*sf.Label}, *sf.Aliases...) {
		if !anyNorm(append(cloneStrings(*df.Aliases), *df.Label), textutil.NormLabel(a)) {
			*df.Aliases = append(*df.Aliases, a)
		}
	}
	*sf.Status, *sf.MergedInto = "deprecated", new(*df.ID)
	if s, ok := src.(*ClassDef); ok {
		o.mergeClass(s, dst.(*ClassDef))
		return nil
	}
	o.mergeProperty(src.(*PropertyDef), dst.(*PropertyDef))
	return nil
}

// mergeProperty moves inverses and keys from src to dst. A class whose key would become an object property has none.
func (o *Ontology) mergeProperty(src, dst *PropertyDef) {
	for _, p := range o.PropertyList() {
		if p.Inverse != nil && *p.Inverse == src.ID {
			p.Inverse = new(dst.ID)
		}
	}
	var key *string
	if dst.Kind == "data" {
		key = &dst.ID
	}
	o.rekey(src.ID, key)
}

// rekey gives the classes that have a property as their key another one, or none.
func (o *Ontology) rekey(from string, to *string) {
	for _, c := range o.ClassList() {
		if c.Key != nil && *c.Key == from {
			c.Key = clonePtr(to)
		}
	}
}

// mergeClass moves children, disjointness, domains and ranges from src to dst.
func (o *Ontology) mergeClass(src, dst *ClassDef) {
	pairs := o.disjointAcross(src.ID, dst.ID)
	if slices.Contains(o.Ancestors(dst.ID), src.ID) {
		dst.Parent = clonePtr(src.Parent)
	}
	for _, c := range o.ClassList() {
		if c.Parent != nil && *c.Parent == src.ID && c.ID != dst.ID {
			c.Parent = new(dst.ID)
		}
		if slices.Contains(c.DisjointWith, src.ID) {
			c.DisjointWith = without(c.DisjointWith, src.ID)
			if c.ID != dst.ID {
				o.setDisjoint(c, dst)
				pairs = append(pairs, [2]string{c.ID, dst.ID})
			}
		}
	}
	o.dropContradictions(pairs)
	for _, p := range o.PropertyList() {
		if p.Domain == src.ID {
			p.Domain = dst.ID
		}
		if p.Kind == "object" && p.Range == src.ID {
			p.Range = dst.ID
		}
	}
}

// dropContradictions withdraws the disjointness of each pair in which one class is now above the other.
func (o *Ontology) dropContradictions(pairs [][2]string) {
	for _, p := range pairs {
		if a, b := o.Classes[p[0]], o.Classes[p[1]]; b != nil && (o.IsA(a.ID, b.ID) || o.IsA(b.ID, a.ID)) {
			a.DisjointWith, b.DisjointWith = without(a.DisjointWith, b.ID), without(b.DisjointWith, a.ID)
		}
	}
}

// opSplit splits a class or a property into parts, keeping the source beside them or retiring it.
func opSplit(o *Ontology, c *opCtx) error {
	el, err := o.needEl(c.op["source"], "any", true)
	if err != nil {
		return err
	}
	parts, err := splitInto(c.op)
	if err != nil {
		return err
	}
	if src, ok := el.(*PropertyDef); ok {
		return o.splitProperty(c, src, parts)
	}
	return o.splitClass(c, el.(*ClassDef), parts)
}

// splitInto reads the parts of a split. At most one of them takes the rest.
func splitInto(op Op) ([]map[string]any, error) {
	raw, err := need(op, "into")
	if err != nil {
		return nil, err
	}
	list, _ := raw.([]any)
	parts, rest := make([]map[string]any, len(list)), 0
	for i, p := range list {
		parts[i], _ = p.(map[string]any)
		if truthy(parts[i], "rest") {
			rest++
		}
	}
	switch {
	case len(parts) < 2 && (len(parts) == 0 || !truthy(op, "keep_source")):
		return nil, opErr("invalid", "split needs at least two parts, or one when the source is kept")
	case rest > 1:
		return nil, opErr("invalid", "only one part can take the rest")
	}
	return parts, nil
}

// splitClass makes the parts of a class and hands them the properties and subclasses they take. When the class is
// retired, its other subclasses go to the first part and its other properties to the class above it.
func (o *Ontology) splitClass(c *opCtx, src *ClassDef, parts []map[string]any) error {
	keep, taken, loops := truthy(c.op, "keep_source"), map[string]bool{}, map[string]bool{}
	for _, p := range o.ActiveProperties("object") {
		loops[p.ID] = p.Domain == src.ID && p.Range == src.ID
	}
	for _, part := range parts {
		if err := o.addPart(c, src, part, keep); err != nil {
			return err
		}
		for _, id := range strList(part, "takes") {
			if taken[id] {
				return opErr("invalid", "%s can go to one part only", o.LabelOf(id))
			}
			taken[id] = true
			if err := o.take(src, o.Classes[str(part, "id")], id, keep); err != nil {
				return err
			}
		}
	}
	if err := o.pointAt(parts, loops); err != nil || keep {
		return err
	}
	src.Status = "deprecated"
	for _, ch := range o.ClassList() {
		if ch.Parent != nil && *ch.Parent == src.ID {
			ch.Parent = new(str(parts[0], "id"))
		}
	}
	return o.repointToParent(src)
}

// pointAt lets properties from a split class to itself point to the parts that name them. "works for" can so start from
// an employee and point to an employer. loops has the ids of those properties, and one that was named is taken out.
func (o *Ontology) pointAt(parts []map[string]any, loops map[string]bool) error {
	for _, part := range parts {
		for _, id := range strList(part, "pointed_to") {
			if !loops[id] {
				return opErr("invalid", "%s can point to one part only, and only when it joins the class with itself",
					o.LabelOf(id))
			}
			loops[id] = false
			o.Properties[id].Range = str(part, "id")
		}
	}
	return nil
}

// take gives a part of a split class one property or subclass of it. A property from the class to itself starts from
// the part, and still points to the class when that is kept or to the class above it.
func (o *Ontology) take(src, part *ClassDef, id string, keep bool) error {
	if ch := o.Classes[id]; ch != nil && basic.Deref(ch.Parent) == src.ID && id != part.ID {
		ch.Parent = new(part.ID)
		return nil
	}
	p := o.Properties[id]
	if p == nil || p.Status != "accepted" || !slices.Contains(o.ends(p), src.ID) {
		return opErr("invalid", "%s is no property or subclass of %s", o.LabelOf(id), src.Label)
	}
	if p.Kind == "object" && p.Range == src.ID && (p.Domain != p.Range || !keep && src.Parent == nil) {
		p.Range = part.ID
	}
	if p.Domain == src.ID {
		p.Domain = part.ID
		if basic.Deref(src.Key) == id {
			part.Key, src.Key = new(id), nil
		}
	}
	return nil
}

// splitProperty makes the parts of a property. They are like it but for what they say themselves.
func (o *Ontology) splitProperty(c *opCtx, src *PropertyDef, parts []map[string]any) error {
	if !truthy(c.op, "keep_source") {
		src.Status = "deprecated"
		o.rekey(src.ID, nil)
		for _, p := range o.PropertyList() {
			if basic.Deref(p.Inverse) == src.ID {
				p.Inverse = nil
			}
		}
	}
	for _, part := range parts {
		if len(strList(part, "takes"))+len(strList(part, "pointed_to")) > 0 {
			return opErr("invalid", "%s is a property, so its parts take facts and nothing else", src.Label)
		}
		op := Op{"kind": src.Kind, "domain": src.Domain, "range": src.Range, "cardinality": src.Cardinality}
		if src.Range == "enum" {
			op["enum_values"] = basic.Anys(src.EnumValues)
		}
		if src.Unit != nil {
			op["unit"] = *src.Unit
		}
		for _, k := range []string{"id", "label", "definition", "domain", "range"} {
			setStr(op, k, str(part, k))
		}
		if str(op, "range") != src.Range {
			delete(op, "unit")
			delete(op, "enum_values")
		}
		run := &opCtx{op: op, author: c.author, human: c.human}
		if err := opAddProperty(o, run); err != nil {
			return err
		}
		for _, id := range run.added {
			o.Properties[id].GoodFor = src.GoodFor
		}
		c.added = append(c.added, run.added...)
	}
	return nil
}

// LabelOf is the label of an element, or the id when there is none.
func (o *Ontology) LabelOf(id string) string {
	if el := o.Get(id); el != nil {
		return *el.common().Label
	}
	return id
}

// addPart adds one part of a split.
func (o *Ontology) addPart(c *opCtx, src *ClassDef, part map[string]any, keep bool) error {
	id, err := needStr(part, "id")
	if err != nil {
		return err
	}
	if _, ok := o.Classes[id]; ok {
		return opErr("duplicate", "id %s exists", id)
	}
	label, err := needStr(part, "label")
	if err != nil {
		return err
	}
	if err := o.dupLabel(label, ""); err != nil {
		return err
	}
	parent := clonePtr(src.Parent)
	if keep {
		parent = new(src.ID)
	}
	o.setClass(&ClassDef{ID: id, Label: label, Definition: strOr(part, "definition", ""), Aliases: []string{},
		Parent: parent, Status: "accepted", Origin: c.author, Locked: c.human, DisjointWith: []string{},
		Examples: []string{}, Fixed: src.Fixed})
	c.added = append(c.added, id)
	return nil
}

// repointToParent moves the domains and ranges of a retired class to its parent.
func (o *Ontology) repointToParent(src *ClassDef) error {
	for _, p := range o.PropertyList() {
		if p.Status != "accepted" {
			continue
		}
		obj := p.Kind == "object" && p.Range == src.ID
		if p.Domain != src.ID && !obj {
			continue
		}
		if src.Parent == nil {
			return opErr("invalid", "property %s references root class %s, use keep_source or re-point it first",
				p.Label, src.Label)
		}
		if p.Domain == src.ID {
			p.Domain = *src.Parent
		}
		if obj {
			p.Range = *src.Parent
		}
	}
	return nil
}

// opDeprecate retires an element, and a property is the key of no class any more. With an effective date it stops
// applying in the world from then.
func opDeprecate(o *Ontology, c *opCtx) error {
	el, err := o.needEl(c.op["target"], "any", true)
	if err != nil {
		return err
	}
	if cls, ok := el.(*ClassDef); ok {
		var users []string
		for _, p := range o.ActiveProperties("") {
			if p.Domain == cls.ID || (p.Kind == "object" && p.Range == cls.ID) {
				users = append(users, p.Label)
			}
		}
		if len(users) > 0 {
			return opErr("in_use", "class %s is used by properties %s", cls.Label, basic.QuoteList(users))
		}
		for _, ch := range o.ClassList() {
			if ch.Parent != nil && *ch.Parent == cls.ID {
				ch.Parent = clonePtr(cls.Parent)
			}
		}
	}
	f := el.common()
	if !el.isClass() {
		o.rekey(*f.ID, nil)
	}
	*f.Status = "deprecated"
	if truthy(c.op, "effective") {
		*f.ValidTo = new(str(c.op, "effective"))
	}
	return nil
}

// opSetValidity changes when an element applies in the world.
func opSetValidity(o *Ontology, c *opCtx) error {
	el, err := o.needEl(c.op["target"], "any", false)
	if err != nil {
		return err
	}
	f := el.common()
	vf, vt := basic.Deref(*f.ValidFrom), basic.Deref(*f.ValidTo)
	if _, ok := c.op["valid_from"]; ok {
		vf = str(c.op, "valid_from")
	}
	if _, ok := c.op["valid_to"]; ok {
		vt = str(c.op, "valid_to")
	}
	if vf != "" && vt != "" && vf > vt {
		return opErr("invalid", "valid_from is after valid_to")
	}
	*f.ValidFrom, *f.ValidTo = nonEmpty(vf), nonEmpty(vt)
	return nil
}

// nonEmpty is nil for an empty string.
func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// opSetDomainRange changes a property's domain, range or allowed values.
func opSetDomainRange(o *Ontology, c *opCtx) error {
	p, err := o.needProperty(c.op["target"])
	if err != nil {
		return err
	}
	if truthy(c.op, "domain") {
		if _, err := o.needClass(c.op["domain"]); err != nil {
			return err
		}
		p.Domain = str(c.op, "domain")
	}
	if truthy(c.op, "range") {
		if err := checkRange(o, c.op, p.Kind); err != nil {
			return err
		}
		p.Range = str(c.op, "range")
	}
	if _, ok := c.op["enum_values"]; ok {
		p.EnumValues = allowed(c.op)
	}
	return nil
}

// opSetCardinality makes a property functional or not.
func opSetCardinality(o *Ontology, c *opCtx) error {
	card, err := needStr(c.op, "cardinality")
	if err != nil {
		return err
	}
	if card != "one" && card != "many" {
		return opErr("invalid", "cardinality must be one or many")
	}
	p, err := o.needProperty(c.op["target"])
	if err != nil {
		return err
	}
	p.Cardinality = card
	return nil
}

// opSetDisjoint declares or withdraws that two classes share no instance.
func opSetDisjoint(o *Ontology, c *opCtx) error {
	a, err := o.needClass(c.op["a"])
	if err != nil {
		return err
	}
	b, err := o.needClass(c.op["b"])
	if err != nil {
		return err
	}
	if _, ok := c.op["value"]; ok && !truthy(c.op, "value") {
		a.DisjointWith = without(a.DisjointWith, b.ID)
		b.DisjointWith = without(b.DisjointWith, a.ID)
		return nil
	}
	if o.IsA(a.ID, b.ID) || o.IsA(b.ID, a.ID) {
		return opErr("invalid", "a class cannot be disjoint with its own ancestor")
	}
	o.setDisjoint(a, b)
	return nil
}

// setDisjoint records on both classes that they share no instance.
func (o *Ontology) setDisjoint(a, b *ClassDef) {
	a.DisjointWith = sortedSet(append(cloneStrings(a.DisjointWith), b.ID))
	b.DisjointWith = sortedSet(append(cloneStrings(b.DisjointWith), a.ID))
}

// sortedSet dedups and sorts a list.
func sortedSet(xs []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	sort.Strings(out)
	return out
}

// opSetKey names the data property whose value identifies an instance of a class.
func opSetKey(o *Ontology, c *opCtx) error {
	cls, err := o.needClass(c.op["target"])
	if err != nil {
		return err
	}
	if truthy(c.op, "property") {
		p, err := o.needProperty(c.op["property"])
		if err != nil {
			return err
		}
		if p.Kind != "data" {
			return opErr("invalid", "a key must be a data property")
		}
	}
	cls.Key = optStr(c.op, "property")
	return nil
}

// opSetFixed says whether the entities of a class are a fixed list.
func opSetFixed(o *Ontology, c *opCtx) error {
	cls, err := o.needClass(c.op["target"])
	if err != nil {
		return err
	}
	cls.Fixed = ValueOf(c.op)
	return nil
}

// opPhaseOut marks a class or property as being on its way out, or with value false takes the mark back.
func opPhaseOut(o *Ontology, c *opCtx) error {
	el, err := o.needEl(c.op["target"], "any", true)
	if err != nil {
		return err
	}
	f := el.common()
	if !ValueOf(c.op) {
		*f.PhaseOut = nil
		return nil
	}
	mark := &PhaseOut{Reason: strings.TrimSpace(str(c.op, "reason")), Until: str(c.op, "until"),
		Use: str(c.op, "use")}
	if mark.Reason == "" {
		return opErr("incomplete", "say in \"reason\" why “%s” is phased out", *f.Label)
	}
	if _, err := time.Parse(time.DateOnly, mark.Until); mark.Until != "" && err != nil {
		return opErr("invalid", "\"until\" is a day such as 2027-03-31, not %s", basic.Quote(mark.Until))
	}
	if mark.Use != "" {
		if err := o.replaces(mark.Use, el); err != nil {
			return err
		}
	}
	*f.PhaseOut = mark
	return nil
}

// replaces refuses an element that cannot take the place of another one.
func (o *Ontology) replaces(id string, old Element) error {
	kind := map[bool]string{true: "class", false: "property"}[old.isClass()]
	el, err := o.needEl(id, kind, true)
	if err != nil {
		return err
	}
	to := *el.common().Label
	if id == *old.common().ID {
		return opErr("invalid", "“%s” cannot replace itself", to)
	}
	if o.Leaving(id) != nil {
		return opErr("invalid", "“%s” is being phased out itself", to)
	}
	switch x := el.(type) {
	case *ClassDef:
		if slices.Contains(x.DisjointWith, *old.common().ID) {
			return opErr("invalid", "“%s” cannot replace a class that shares no entity with it", to)
		}
	case *PropertyDef:
		if why := MergeProblem(old.(*PropertyDef), x); why != "" {
			return opErr("invalid", "%s", why)
		}
	}
	return nil
}

// maxGoodFor is a hundred years, the most days that a value may count as fresh.
const maxGoodFor = 36500

// opSetGoodFor says for how many days a value of a property counts as fresh. 0 is for ever.
func opSetGoodFor(o *Ontology, c *opCtx) error {
	p, err := o.needProperty(c.op["target"])
	if err != nil {
		return err
	}
	days := basic.Number(c.op, "days", -1)
	if days < 0 || days > maxGoodFor || days != float64(int(days)) {
		return opErr("invalid", "\"days\" is a whole number from 0 to %d, and 0 is for ever", maxGoodFor)
	}
	p.GoodFor = int(days)
	return nil
}

// ValueOf is the value of an op that turns something on or off. Without one it turns it on.
func ValueOf(op Op) bool {
	_, has := op["value"]
	return !has || truthy(op, "value")
}

// opLock locks an element against agents.
func opLock(o *Ontology, c *opCtx) error {
	el, err := o.needEl(c.op["target"], "any", false)
	if err != nil {
		return err
	}
	*el.common().Locked = true
	return nil
}

// opUnlock unlocks an element.
func opUnlock(o *Ontology, c *opCtx) error {
	el, err := o.needEl(c.op["target"], "any", false)
	if err != nil {
		return err
	}
	*el.common().Locked = false
	return nil
}

// literal writes a value of an op in a message.
func literal(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return basic.Quote(x)
	case bool:
		if x {
			return "True"
		}
		return "False"
	case float64:
		if x == float64(int64(x)) {
			return fmt.Sprintf("%d", int64(x))
		}
		return fmt.Sprint(x)
	}
	return fmt.Sprint(v)
}

// Planned changes: ops that take effect in the world on a later day. An op that works today but not beside what is
// planned is refused when it is made, so the planned change wins and nothing is lost quietly when its day comes.

// dayView is the ontology as readers will see it from a day on, until the next planned change.
type dayView struct {
	day     string
	base, o *Ontology
}

// agenda is today's view and one for each day on which something planned takes effect, in order. It is empty when
// nothing is planned.
type agenda struct {
	today string
	at    func(day string) (*state, error)
	views []*dayView
}

// agenda reads what is planned. The day of a view is a full instant, so that it compares right with the dates and
// instants of ops.
func (s *Store) agenda(ctx context.Context) (*agenda, error) {
	at := func(day string) (*state, error) { return s.stateAt(ctx, noLimit, day) }
	a := &agenda{today: bitemporal.Today(), at: at}
	st, err := a.at(a.today)
	if err != nil || st.to == "" {
		return a, err
	}
	for day := a.today; ; day = instant(st.to) {
		if st, err = a.at(day); err != nil {
			return nil, err
		}
		a.views = append(a.views, &dayView{day: day, base: st.o, o: st.o.Copy()})
		if st.to == "" {
			return a, nil
		}
	}
}

// include adds the view of a day, and today's when it is the first, with the ops applied so far.
func (a *agenda) include(day string, applied []Op, author string) error {
	for _, d := range []string{a.today, instant(day)} {
		if slices.ContainsFunc(a.views, func(v *dayView) bool { return v.day == d }) {
			continue
		}
		st, err := a.at(d)
		if err != nil {
			return err
		}
		v := &dayView{day: d, base: st.o}
		v.rebuild(applied, author)
		a.views = append(a.views, v)
	}
	slices.SortFunc(a.views, func(x, y *dayView) int {
		if x.day < y.day {
			return -1
		}
		return 1
	})
	return nil
}

// rebuild makes the view again from what is stored and the ops applied since, as folding the log will.
func (v *dayView) rebuild(applied []Op, author string) {
	v.o = v.base.Copy()
	for _, op := range applied {
		if str(op, "effective") <= v.day {
			_, _ = v.o.Apply(op, author)
		}
	}
}

// admit applies to every view an op that works today. It is refused when it works in some view but no longer in a
// later one, or in none. An op that has to wait for something planned, and works from then on, is fine.
func (a *agenda) admit(op Op, applied []Op, author string) error {
	eff := str(op, "effective")
	if eff > a.today {
		if err := a.include(eff, applied, author); err != nil {
			return err
		}
	}
	works := len(a.views) == 0
	var clash error
	for _, v := range a.views {
		if eff > v.day {
			continue
		}
		_, err := v.o.Apply(op, author)
		_, refused := errors.AsType[*OpError](err)
		switch {
		case err == nil:
			works, clash = true, nil
		case !refused:
			return err
		case works || clash == nil:
			clash = opErr("planned", "clashes with a change planned for %s: %s", bitemporal.Day(v.day), err)
		}
		if err != nil && works {
			break
		}
	}
	if clash == nil {
		return nil
	}
	for _, v := range a.views {
		v.rebuild(applied, author)
	}
	return clash
}

// What a purge of deleted sources erases from the registry: what discovery quoted from them as the reason for a class
// or a property.

// PurgeQuotes takes the quotes of some documents out of the evidence of proposed changes, as it is now and in every
// earlier version. The number of documents that supported a change stays.
func (s *Store) PurgeQuotes(ctx context.Context, docIDs []string) error {
	return s.St.InTx(ctx, func(ctx context.Context) error {
		rows, err := s.St.RawRows(ctx, ChangeOps, store.Query{Cols: []string{"id", "evidence"}})
		if err != nil {
			return err
		}
		var ids []string
		for _, r := range rows {
			left := quotesLeft(r, docIDs)
			if len(left) == len(store.List(r, "evidence")) {
				continue
			}
			ids = append(ids, store.Str(r, "id"))
			if _, err := s.St.Update(ctx, ChangeOps, expr.Eq("id", store.Str(r, "id")), "",
				store.Row{"evidence": left}); err != nil {
				return err
			}
		}
		if len(ids) == 0 {
			return nil
		}
		_, err = s.St.Redact(ctx, expr.And(expr.Eq("kind", ChangeOps.Name), expr.In("id", ids...)),
			func(_ string, data map[string]any) (map[string]any, []string) {
				data["evidence"] = quotesLeft(data, docIDs)
				return data, nil
			})
		return err
	})
}

// quotesLeft is the evidence of a proposed change without the quotes of some documents.
func quotesLeft(row map[string]any, docIDs []string) []any {
	return slices.DeleteFunc(slices.Clone(store.List(row, "evidence")), func(e any) bool {
		m, _ := e.(map[string]any)
		return slices.Contains(docIDs, store.Str(m, "doc_id"))
	})
}

// The RegistryService handler: every call is bound to the caller's scope and answered from the registry store.

// Edits makes changes to the ontology and takes them back, with the entities and facts that hang on it. Every call
// works in the scope the context carries.
type Edits interface {
	Change(ctx context.Context, ops []Op, authorKind, author, rationale string) (*Result, error)
	Revert(ctx context.Context, csID, reviewer string, force bool) (*Result, error)
}

// Service implements RegistryService. ABox, Extras and Edits are the ports of the knowledge, review and alignment
// domains. Each may be nil. Without the first two the checks and formats that need them are left out, and without
// Edits only the ontology changes.
type Service struct {
	St     *store.Store
	ABox   ABox
	Extras Extras
	Edits  Edits
}

// NewService makes the handler over a kit store opened with Tables().
func NewService(st *store.Store) *Service {
	return &Service{St: st}
}

// The access actions of RegistryService: reads are ontology.read, exports are export.run and changes are ontology.edit.

// Calls are the procedures that the domain serves, each with the right it takes.
func (s *Service) Calls() []rpc.Mount {
	edit, export, read := access.OntologyEdit, access.ExportRun, access.OntologyRead
	return []rpc.Mount{
		rpc.Call(registryv1connect.RegistryServiceGetOntologyProcedure, read, s.GetOntology),
		rpc.Call(registryv1connect.RegistryServiceGetElementProcedure, read, s.GetElement),
		rpc.Call(registryv1connect.RegistryServiceFindElementProcedure, read, s.FindElement),
		rpc.Call(registryv1connect.RegistryServiceHierarchyProcedure, read, s.Hierarchy),
		rpc.Call(registryv1connect.RegistryServiceIsAProcedure, read, s.IsA),
		rpc.Call(registryv1connect.RegistryServiceListChangeSetsProcedure, read, s.ListChangeSets),
		rpc.Call(registryv1connect.RegistryServiceDiffProcedure, read, s.Diff),
		rpc.Call(registryv1connect.RegistryServiceValidateProcedure, read, s.Validate),
		rpc.Call(registryv1connect.RegistryServiceExportProcedure, export, s.Export),
		rpc.Call(registryv1connect.RegistryServiceApplyProcedure, edit, s.Apply),
		rpc.Call(registryv1connect.RegistryServiceUndoProcedure, edit, s.Undo),
	}
}

// storeFor binds the registry to the scope of a request.
func (s *Service) storeFor(ctx context.Context, sc *commonv1.Scope) (*Store, error) {
	cur, err := rpc.ScopeOf(ctx, sc)
	if err != nil {
		return nil, err
	}
	st, err := s.St.For(ctx, cur)
	if err != nil {
		return nil, err
	}
	return NewStore(st), nil
}

// edits is what makes the changes in a scope: the port when it is set, else the store alone.
func (s *Service) edits(ctx context.Context, st *Store) (context.Context, Edits) {
	if s.Edits == nil {
		return ctx, st
	}
	return scope.With(ctx, st.St.Scope()), s.Edits
}

// asked makes every error of a request that has no kind one of what the request asks for.
func asked(err error) error { return fault.As(fault.ErrInvalid, err) }

// ontologyAt reads the ontology of a call: at a time point and a version (latest when empty).
func (s *Service) ontologyAt(ctx context.Context, sc *commonv1.Scope, at *commonv1.TimePoint,
	version string) (context.Context, *Ontology, error) {
	st, err := s.storeFor(ctx, sc)
	if err != nil {
		return ctx, nil, err
	}
	ctx = store.WithView(ctx, Point(at))
	o, err := st.Ontology(ctx, version)
	return ctx, o, asked(err)
}

// tags reads the review tags when the review port is set.
func (s *Service) tags(ctx context.Context) (map[string]ReviewTag, error) {
	if s.Extras == nil {
		return map[string]ReviewTag{}, nil
	}
	return s.Extras.ReviewTags(ctx)
}

// GetOntology returns the ontology, every element sorted by label, with its review tag.
func (s *Service) GetOntology(ctx context.Context, m *registryv1.GetOntologyRequest) (
	*registryv1.GetOntologyResponse, error) {
	ctx, o, err := s.ontologyAt(ctx, m.GetScope(), m.GetAt(), versionOf(m.GetVersion()))
	if err != nil {
		return nil, err
	}
	tags, err := s.tags(ctx)
	if err != nil {
		return nil, asked(err)
	}
	out := &registryv1.Ontology{Version: versionMsg(o.VersionString())}
	d := o.ToDict()
	for _, c := range d.Classes {
		if m.GetIncludeInactive() || c.Status == "accepted" {
			out.Classes = append(out.Classes, classMsg(c, tags))
		}
	}
	for _, p := range d.Properties {
		if m.GetIncludeInactive() || p.Status == "accepted" {
			out.Properties = append(out.Properties, propertyMsg(p, tags))
		}
	}
	return &registryv1.GetOntologyResponse{Ontology: out}, nil
}

// OntologyKeys gives each of some valid times a key. GetOntology answers the same for two times with one key, as long
// as nobody changes the ontology. It is for callers in this process that look at many times.
func (s *Service) OntologyKeys(ctx context.Context, sc *commonv1.Scope, at []*commonv1.TimePoint) ([]string, error) {
	st, err := s.storeFor(ctx, sc)
	if err != nil {
		return nil, err
	}
	days := make([]string, len(at))
	for i, p := range at {
		days[i] = Point(p).ValidAt
	}
	keys, err := st.keysOf(ctx, days)
	return keys, asked(err)
}

// elementResponse writes one element.
func elementResponse(el Element, resolved string, tags map[string]ReviewTag) *registryv1.GetElementResponse {
	out := &registryv1.GetElementResponse{ResolvedId: resolved}
	switch x := el.(type) {
	case *ClassDef:
		out.Element = &registryv1.GetElementResponse_ClassDef{ClassDef: classMsg(x, tags)}
	case *PropertyDef:
		out.Element = &registryv1.GetElementResponse_PropertyDef{PropertyDef: propertyMsg(x, tags)}
	}
	return out
}

// GetElement returns a class or property by id, following merges to the surviving element.
func (s *Service) GetElement(ctx context.Context, m *registryv1.GetElementRequest) (
	*registryv1.GetElementResponse, error) {
	ctx, o, err := s.ontologyAt(ctx, m.GetScope(), m.GetAt(), "")
	if err != nil {
		return nil, err
	}
	id := o.Resolve(m.GetId())
	el := o.Get(id)
	if el == nil {
		return nil, fault.Missing(m.GetId())
	}
	tags, err := s.tags(ctx)
	if err != nil {
		return nil, asked(err)
	}
	return elementResponse(el, id, tags), nil
}

// FindElement finds an active class or property by label or alias.
func (s *Service) FindElement(ctx context.Context, m *registryv1.FindElementRequest) (
	*registryv1.GetElementResponse, error) {
	ctx, o, err := s.ontologyAt(ctx, m.GetScope(), m.GetAt(), "")
	if err != nil {
		return nil, err
	}
	var el Element
	if m.GetPropertyKind() == registryv1.PropertyKind_PROPERTY_KIND_UNSPECIFIED {
		if c := o.FindClass(m.GetLabel()); c != nil {
			el = c
		}
	}
	if el == nil && !m.GetClassesOnly() {
		kind := ""
		if m.GetPropertyKind() != registryv1.PropertyKind_PROPERTY_KIND_UNSPECIFIED {
			kind = kindName(m.GetPropertyKind())
		}
		if p := o.FindProperty(m.GetLabel(), kind); p != nil {
			el = p
		}
	}
	if el == nil {
		return nil, fault.Missing(m.GetLabel())
	}
	tags, err := s.tags(ctx)
	if err != nil {
		return nil, asked(err)
	}
	return elementResponse(el, *el.common().ID, tags), nil
}

// Hierarchy returns the ancestors, children, descendants and depth of a class.
func (s *Service) Hierarchy(ctx context.Context, m *registryv1.HierarchyRequest) (
	*registryv1.HierarchyResponse, error) {
	_, o, err := s.ontologyAt(ctx, m.GetScope(), m.GetAt(), "")
	if err != nil {
		return nil, err
	}
	id := o.Resolve(m.GetId())
	if _, ok := o.Classes[id]; !ok {
		return nil, fault.Missing(m.GetId())
	}
	return &registryv1.HierarchyResponse{Ancestors: o.Ancestors(id), Children: o.Children(id),
		Descendants: o.Descendants(id), Depth: int32(o.Depth(id))}, nil
}

// IsA tells whether a class is another or below it, and gives the lowest common ancestor of common_of.
func (s *Service) IsA(ctx context.Context, m *registryv1.IsARequest) (*registryv1.IsAResponse, error) {
	_, o, err := s.ontologyAt(ctx, m.GetScope(), m.GetAt(), "")
	if err != nil {
		return nil, err
	}
	out := &registryv1.IsAResponse{Holds: o.IsA(m.GetId(), m.GetAncestor())}
	if len(m.GetCommonOf()) > 0 {
		out.LowestCommonAncestor = o.LCA(m.GetCommonOf())
	}
	return out, nil
}

// authorKind maps an author to the op author kind. An importer writes as the seed does.
func authorKind(a *commonv1.Author) (string, error) {
	switch a.GetKind() {
	case commonv1.AuthorKind_AUTHOR_KIND_AGENT:
		return "agent", nil
	case commonv1.AuthorKind_AUTHOR_KIND_HUMAN:
		return "human", nil
	case commonv1.AuthorKind_AUTHOR_KIND_SEED, commonv1.AuthorKind_AUTHOR_KIND_IMPORT:
		return "seed", nil
	}
	return "", fault.Invalid("author.kind is required")
}

// authorID is who wrote: the author's id, else the kind.
func authorID(a *commonv1.Author, kind string) string {
	if a.GetId() != "" {
		return a.GetId()
	}
	return kind
}

// failures writes refused ops.
func failures(fs []Failed) []*registryv1.OpFailure {
	out := make([]*registryv1.OpFailure, len(fs))
	for i, f := range fs {
		out[i] = &registryv1.OpFailure{Index: int32(f.Index), Code: f.Code, Message: f.Err}
	}
	return out
}

// Apply applies ops as one change set (or, with dry_run, only reports what would happen).
func (s *Service) Apply(ctx context.Context, m *registryv1.ApplyRequest) (*registryv1.ApplyResponse, error) {
	st, err := s.storeFor(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	kind, err := authorKind(m.GetAuthor())
	if err != nil {
		return nil, err
	}
	ops := make([]Op, len(m.GetOps()))
	for i, x := range m.GetOps() {
		if ops[i], err = opFromProto(x); err != nil {
			return nil, asked(err)
		}
	}
	if m.GetDryRun() {
		res, _, err := st.DryRun(ctx, ops, kind)
		if err != nil {
			return nil, asked(err)
		}
		return &registryv1.ApplyResponse{Version: versionMsg(res.Version),
			Failures: failures(res.Failed)}, nil
	}
	in, edits := s.edits(ctx, st)
	res, err := edits.Change(in, ops, kind, authorID(m.GetAuthor(), kind), m.GetReason())
	if err != nil {
		return nil, asked(err)
	}
	return s.applyResponse(ctx, st, res)
}

// applyResponse writes the outcome of a change set.
func (s *Service) applyResponse(ctx context.Context, st *Store, res *Result) (*registryv1.ApplyResponse, error) {
	out := &registryv1.ApplyResponse{Version: versionMsg(res.Version), Failures: failures(res.Failed)}
	if res.ChangesetID != "" {
		row, err := st.St.Get(ctx, ChangeSets, res.ChangesetID)
		if err != nil {
			return nil, asked(err)
		}
		if out.ChangeSet, err = s.changeSetMsg(ctx, st, row); err != nil {
			return nil, asked(err)
		}
	}
	return out, nil
}

// changeSetMsg writes a change set row with its ops.
func (s *Service) changeSetMsg(ctx context.Context, st *Store, r store.Row) (*registryv1.ChangeSet, error) {
	ops, err := st.OpsOf(ctx, store.Str(r, "id"))
	if err != nil {
		return nil, err
	}
	kind := commonv1.AuthorKind_AUTHOR_KIND_UNSPECIFIED
	switch store.Str(r, "kind") {
	case "human":
		kind = commonv1.AuthorKind_AUTHOR_KIND_HUMAN
	case "agent", "discovery":
		kind = commonv1.AuthorKind_AUTHOR_KIND_AGENT
	case "seed":
		kind = commonv1.AuthorKind_AUTHOR_KIND_SEED
	}
	out := &registryv1.ChangeSet{Id: store.Str(r, "id"), Version: versionMsg(store.Str(r, "version_after")),
		Author: &commonv1.Author{Kind: kind, Id: store.Str(r, "author")}, Reason: store.Str(r, "rationale"),
		CreatedAt: store.Str(r, "created_at"), Undone: store.Str(r, "status") == "reverted",
		Status: store.Str(r, "status"), Kind: store.Str(r, "kind"),
		BaseVersion: versionMsg(store.Str(r, "base_version"))}
	for _, op := range ops {
		out.Ops = append(out.Ops, opToProto(op))
	}
	return out, nil
}

// Undo reverts a change set. Later ops that touch the same elements block it unless force is set. They come
// back as failures with code "conflict" and the op's sequence number as index.
func (s *Service) Undo(ctx context.Context, m *registryv1.UndoRequest) (*registryv1.ApplyResponse, error) {
	st, err := s.storeFor(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	in, edits := s.edits(ctx, st)
	res, err := edits.Revert(in, m.GetChangeSetId(), authorID(m.GetAuthor(), "reviewer"), m.GetForce())
	if err != nil {
		return nil, asked(err)
	}
	if len(res.Conflicts) > 0 {
		out := &registryv1.ApplyResponse{}
		for _, c := range res.Conflicts {
			b, _ := json.Marshal(c["op"])
			out.Failures = append(out.Failures, &registryv1.OpFailure{Index: int32(store.Int(c, "seq")),
				Code: "conflict", Message: string(b)})
		}
		return out, nil
	}
	return s.applyResponse(ctx, st, res)
}

// ListChangeSets lists change sets newest first, optionally only those whose ops touch an element.
func (s *Service) ListChangeSets(ctx context.Context, m *registryv1.ListChangeSetsRequest) (
	*registryv1.ListChangeSetsResponse, error) {
	st, err := s.storeFor(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	rows, err := st.ChangeSetRows(ctx)
	if err != nil {
		return nil, asked(err)
	}
	var sets []*registryv1.ChangeSet
	for _, r := range rows {
		cs, err := s.changeSetMsg(ctx, st, r)
		if err != nil {
			return nil, asked(err)
		}
		if m.GetElementId() == "" || touches(ctx, st, store.Str(r, "id"), m.GetElementId()) {
			sets = append(sets, cs)
		}
	}
	start, _ := strconv.Atoi(m.GetPage().GetCursor())
	size := int(m.GetPage().GetSize())
	if size <= 0 {
		size = 50
	}
	start = min(max(start, 0), len(sets))
	end := min(start+size, len(sets))
	page := &commonv1.PageResponse{Total: int64(len(sets))}
	if end < len(sets) {
		page.Next = strconv.Itoa(end)
	}
	return &registryv1.ListChangeSetsResponse{ChangeSets: sets[start:end], Page: page}, nil
}

// touches tells whether a change set's ops touch an element.
func touches(ctx context.Context, st *Store, csID, element string) bool {
	ops, err := st.OpsOf(ctx, csID)
	if err != nil {
		return false
	}
	for _, op := range ops {
		if slices.Contains(reached(op), element) {
			return true
		}
	}
	return false
}

// Diff compares two versions element by element. from is required, and to defaults to
// the latest.
func (s *Service) Diff(ctx context.Context, m *registryv1.DiffRequest) (*registryv1.DiffResponse, error) {
	if m.GetFrom() == nil {
		return nil, fault.Invalid("from is required")
	}
	st, err := s.storeFor(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	a, err := st.Ontology(ctx, versionOf(m.GetFrom()))
	if err != nil {
		return nil, asked(err)
	}
	b, err := st.Ontology(ctx, versionOf(m.GetTo()))
	if err != nil {
		return nil, asked(err)
	}
	d := Diff(a, b)
	out := &registryv1.DiffResponse{}
	for _, el := range d.Added {
		after, _ := json.Marshal(el)
		f := el.common()
		kind := "property"
		if el.isClass() {
			kind = "class"
		}
		out.Added = append(out.Added, &registryv1.ElementChange{Id: *f.ID, Kind: kind, Label: *f.Label,
			AfterJson: string(after)})
	}
	out.Removed = changeMsgs(d.Removed)
	out.Changed = changeMsgs(d.Changed)
	return out, nil
}

// changeMsgs writes changed elements: the fields that differ, and their values before and after as JSON objects.
func changeMsgs(cs []Change) []*registryv1.ElementChange {
	var out []*registryv1.ElementChange
	for _, c := range cs {
		before, after := jsonObj{}, jsonObj{}
		ec := &registryv1.ElementChange{Id: c.ID, Kind: c.Kind, Label: c.Label}
		for _, f := range c.Fields {
			ec.Fields = append(ec.Fields, f.Field)
			before = append(before, jsonKV{f.Field, f.From})
			after = append(after, jsonKV{f.Field, f.To})
		}
		b, _ := json.Marshal(before)
		a, _ := json.Marshal(after)
		ec.BeforeJson, ec.AfterJson = string(b), string(a)
		out = append(out, ec)
	}
	return out
}

// Validate runs every check. Each violation is an issue of severity violation.
func (s *Service) Validate(ctx context.Context, m *registryv1.ValidateRequest) (*registryv1.ValidateResponse, error) {
	st, err := s.storeFor(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	v, err := st.Validate(ctx, s.ABox, m.GetShacl())
	if err != nil {
		return nil, asked(err)
	}
	out := &registryv1.ValidateResponse{Conforms: v.Total == 0, Counts: map[string]int32{},
		Version: versionMsg(v.Version)}
	for k, n := range v.Counts {
		out.Counts[k] = int32(n)
	}
	for _, x := range v.Violations {
		out.Issues = append(out.Issues, &registryv1.Issue{Check: x.Check,
			Severity: registryv1.Severity_SEVERITY_VIOLATION, Target: x.Target, Message: x.Detail})
	}
	return out, nil
}

// Export serialises the ontology in a format, as of a version and a time point.
func (s *Service) Export(ctx context.Context, m *registryv1.ExportRequest) (*registryv1.ExportResponse, error) {
	ctx, o, err := s.ontologyAt(ctx, m.GetScope(), m.GetAt(), versionOf(m.GetVersion()))
	if err != nil {
		return nil, err
	}
	review := m.Review == nil || m.GetReview()
	body, err := Export(ctx, o, m.GetFormat(), ExportOptions{Review: review,
		Point: store.ViewOf(ctx), Store: true, Extras: s.Extras})
	if err != nil {
		return nil, asked(err)
	}
	format := Formats[m.GetFormat()]
	return &registryv1.ExportResponse{Filename: format.Filename, MediaType: format.MediaType,
		Body: []byte(body)}, nil
}

// Reading a version without replaying the op log: from the state in memory, else from a stored copy, then only the
// ops after it. And writing: one writer per scope at a time, each storing the whole new ontology with its change.

const (
	// snapshotFormat is raised when folding or the body changes, so that copies made before are ignored.
	snapshotFormat int64 = 3
	// anchorEvery is the least number of ops between two copies that are kept.
	anchorEvery = 500
	// lockOps is the lock that writers of a scope's log hold.
	lockOps = "oplog"
)

// snapshots holds folded copies of the ontology. It is derived from the log.
var snapshots = &store.Table{Name: "ontology_snapshots", Key: "seq", Unversioned: true, Columns: store.Cols(
	"seq", store.Integer, "format", store.Integer, "version", store.Text, "stamp", store.Text, "anchor", store.Boolean,
	"since", store.Integer, "holds_from", store.Text, "holds_to", store.Text,
	"body", store.Text)}

// body is an ontology as a copy stores it: elements in the order they were added, which ToDict does not keep.
type body struct {
	Classes    []*ClassDef    `json:"classes"`
	Properties []*PropertyDef `json:"properties"`
}

// writing is what the one writer of a scope leaves for the cache once its transaction has committed.
type writing struct {
	states *stateCache
	scope  scope.Scope
	made   []madeState
}

// madeState is a state a writer read or made, and the day it was for.
type madeState struct {
	st  *state
	day string
}

// best is the state of the writer's own that covers most of the log up to limit and holds for a day, or nil.
func (w *writing) best(limit int64, day string) *state {
	var found *state
	for _, m := range w.made {
		if m.st.seq <= limit && m.st.holds(day) && (found == nil || m.st.seq > found.seq) {
			found = m.st
		}
	}
	return found
}

// keep replaces the writer's state for a day by a newer one.
func (w *writing) keep(st *state, day string) {
	w.made = slices.DeleteFunc(w.made, func(m madeState) bool { return m.st == st || m.st.holds(day) })
	w.made = append(w.made, madeState{st, day})
}

type writingKey struct{}

// writer returns the writing a context is part of, nil when it is not in one of this scope.
func (s *Store) writer(ctx context.Context) *writing {
	w, _ := ctx.Value(writingKey{}).(*writing)
	if w == nil || w.states != s.states || w.scope != s.St.Scope() {
		return nil
	}
	return w
}

// exclusive runs fn in one transaction as the only writer of the scope's log, so that ops are numbered in the order
// they commit and a reader that has seen an op has seen every op before it. Writers of one process wait for each
// other before they take a connection.
func (s *Store) exclusive(ctx context.Context, fn func(ctx context.Context) error) error {
	if s.writer(ctx) != nil {
		return fn(ctx)
	}
	done, err := s.states.take(ctx, "write "+s.St.Scope().Key())
	if err != nil {
		return err
	}
	defer done()
	w := &writing{states: s.states, scope: s.St.Scope()}
	err = s.St.Exclusive(ctx, lockOps, func(ctx context.Context) error {
		return fn(context.WithValue(ctx, writingKey{}, w))
	})
	if err != nil {
		return err
	}
	for _, m := range w.made {
		s.states.put(w.scope, m.st, m.day, true)
	}
	return nil
}

// stateOf returns the state of a version (the latest when empty) as believed at txAt (now when empty), for a day.
func (s *Store) stateOf(ctx context.Context, version, txAt, day string) (*state, error) {
	limit, ordered, err := s.believed(ctx, txAt)
	if err != nil {
		return nil, err
	}
	if !ordered {
		return s.replay(ctx, version, txAt, day)
	}
	if version != "" {
		end, err := s.endOf(ctx, version, limit)
		if err != nil {
			return nil, err
		}
		limit = min(limit, end)
	}
	return s.stateAt(ctx, limit, day)
}

// believed returns the last op recorded by txAt. It is not ordered when ops recorded later come before it in the
// log, as clocks that disagree can cause. Then what was believed is not a stretch from the start of the log.
func (s *Store) believed(ctx context.Context, txAt string) (limit int64, ordered bool, err error) {
	if txAt == "" {
		return noLimit, true, nil
	}
	last, err := s.edge(ctx, "max", expr.Le("created_at", txAt))
	if err != nil {
		return 0, false, err
	}
	first, err := s.edge(ctx, "min", expr.Gt("created_at", txAt))
	return last, first == 0 || last < first, err
}

// edge returns the lowest or highest seq of the matching TBox ops, 0 when there are none.
func (s *Store) edge(ctx context.Context, fn string, where expr.Expr) (int64, error) {
	got, err := s.St.Aggregate(ctx, OpLog, where, store.Agg{Fn: fn, Col: "seq"})
	if err != nil || len(got) == 0 {
		return 0, err
	}
	return store.Int(store.Row{"v": got[0]}, "v"), nil
}

// endOf returns a seq that covers a version's ops and none of the next version's.
func (s *Store) endOf(ctx context.Context, version string, limit int64) (int64, error) {
	first, err := s.edge(ctx, "min", expr.Eq("version", version))
	if err != nil {
		return 0, err
	}
	if first == 0 || first > limit {
		return 0, fault.NotFound("unknown ontology version %s", version)
	}
	next, err := s.St.Rows(ctx, OpLog, store.Query{Where: expr.And(expr.Gt("seq", first),
		expr.Ne("version", version)), Order: []expr.Order{expr.Asc("seq")}, Limit: 1, Cols: []string{"seq"}})
	if err != nil || len(next) == 0 {
		return noLimit, err
	}
	return store.Int(next[0], "seq") - 1, nil
}

// replay folds the ops recorded by txAt from the start.
func (s *Store) replay(ctx context.Context, version, txAt, day string) (*state, error) {
	log, err := s.tboxLog(ctx, expr.Le("created_at", txAt))
	if err != nil {
		return nil, err
	}
	o, found, err := foldLog(log, version, day)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fault.NotFound("unknown ontology version %s", version)
	}
	return &state{o: o}, nil
}

// after returns the ops that follow a state up to limit. It is false when the op the state ends with is not in the
// log, because the log was replaced or the transaction the state was read in did not commit.
func (s *Store) after(ctx context.Context, st *state, limit int64) ([]store.Row, bool, error) {
	where := expr.Ge("seq", st.seq)
	if limit != noLimit {
		where = expr.And(where, expr.Le("seq", limit))
	}
	rows, err := s.St.Rows(ctx, OpLog, store.Query{Where: where, Order: []expr.Order{expr.Asc("seq")},
		Cols: []string{"seq", "op", "author_kind", "version", "changeset_id", "created_at"}})
	if err != nil || st.seq == 0 {
		return rows, true, err
	}
	if len(rows) == 0 || store.Int(rows[0], "seq") != st.seq || stampOf(rows[0]) != st.stamp {
		return nil, false, nil
	}
	return rows[1:], true, nil
}

// stateAt returns the state that covers the log up to limit, for a day. The usual read finds it in memory and asks
// the log only whether there is anything newer. Otherwise one reader of the scope brings the state up to date and
// those who came meanwhile share the result.
func (s *Store) stateAt(ctx context.Context, limit int64, day string) (*state, error) {
	if w := s.writer(ctx); w != nil {
		return s.writerState(ctx, w, limit, day)
	}
	sc := s.St.Scope()
	st, seen, err := s.look(ctx, limit, day)
	if st != nil || err != nil {
		return st, err
	}
	done, err := s.states.take(ctx, "read "+sc.Key())
	if err != nil {
		return nil, err
	}
	defer done()
	if st := s.states.best(sc, limit, day); st != nil && st.seq >= seen {
		return st, nil
	}
	if st, err = s.load(ctx, s.states.best(sc, limit, day), limit, day); err != nil {
		return nil, err
	}
	s.states.put(sc, st, day, limit == noLimit)
	return st, nil
}

// look returns the state in memory when it covers the log up to limit, else nil and the last op there is.
func (s *Store) look(ctx context.Context, limit int64, day string) (*state, int64, error) {
	st := s.states.best(s.St.Scope(), limit, day)
	if st != nil {
		rows, ok, err := s.after(ctx, st, limit)
		if err != nil || ok && len(rows) == 0 {
			return st, 0, err
		}
		if ok {
			return nil, store.Int(rows[len(rows)-1], "seq"), nil
		}
		s.states.drop(s.St.Scope(), st)
	}
	seen, err := s.edge(ctx, "max", expr.Le("seq", limit))
	return nil, seen, err
}

// writerState is stateAt inside a writer's transaction, which sees ops that nobody else does: the state goes to the
// cache only when the transaction commits.
func (s *Store) writerState(ctx context.Context, w *writing, limit int64, day string) (*state, error) {
	base := w.best(limit, day)
	if base == nil {
		base = s.states.best(w.scope, limit, day)
	}
	st, err := s.load(ctx, base, limit, day)
	if err == nil && limit == noLimit {
		w.keep(st, day)
	}
	return st, err
}

// load makes the state that covers the log up to limit from a state in memory (nil for none), else the nearest
// stored copy, else from nothing.
func (s *Store) load(ctx context.Context, base *state, limit int64, day string) (*state, error) {
	if base != nil {
		if rows, ok, err := s.after(ctx, base, limit); err != nil || ok {
			return advanced(base, rows, day, err)
		}
	}
	st, err := s.stored(ctx, limit, day)
	if err != nil {
		return nil, err
	}
	if st != nil {
		if rows, ok, err := s.after(ctx, st, limit); err != nil || ok {
			return advanced(st, rows, day, err)
		}
	}
	rows, _, err := s.after(ctx, emptyState(), limit)
	if st, err = advanced(emptyState(), rows, day, err); err != nil {
		return nil, err
	}
	if limit == noLimit && s.writer(ctx) == nil {
		s.keepReplayed(ctx, st, rows)
	}
	return st, nil
}

// keysOf gives each of some days a key: two days with one key have the same ontology, as Ontology reads it for a valid
// time. An empty day is a read of now, which shows elements that no longer apply otherwise than a read for a valid
// time, so it has a key of its own.
func (s *Store) keysOf(ctx context.Context, days []string) ([]string, error) {
	keys := make([]string, len(days))
	var st *state
	for i, day := range days {
		if day == "" {
			keys[i] = "now"
			continue
		}
		day = instant(day)
		if st == nil || !st.holds(day) {
			var err error
			if st, err = s.stateAt(ctx, noLimit, day); err != nil {
				return nil, err
			}
		}
		from, to := st.around(day)
		keys[i] = from + " " + to
	}
	return keys, nil
}

// keepReplayed stores the copy that a reader missed, so that the next one need not replay the whole log too. That is so
// after snapshotFormat was raised, and once a planned change has taken effect, until the next write. A state for
// another day than today is not stored, there is one copy for an op. The copy only saves time, so the read goes on
// when it cannot be stored. It takes no lock: another process may have stored the same copy meanwhile, and one that a
// writer has passed goes with the next write.
func (s *Store) keepReplayed(ctx context.Context, st *state, rows []store.Row) {
	if st.seq == 0 || !st.holds(bitemporal.Today()) {
		return
	}
	err := s.St.InTx(ctx, func(ctx context.Context) error {
		row, err := s.copyOf(ctx, st, func(seq int64) int {
			return len(slices.DeleteFunc(slices.Clone(rows), func(r store.Row) bool {
				return store.Int(r, "seq") <= seq
			}))
		})
		if err != nil {
			return err
		}
		if _, err := s.St.Delete(ctx, snapshots, expr.And(expr.Eq("seq", st.seq),
			expr.Le("format", snapshotFormat))); err != nil {
			return err
		}
		return s.St.InsertMany(ctx, snapshots, []store.Row{row})
	})
	if err != nil && !errors.Is(err, db.ErrDuplicate) && ctx.Err() == nil {
		slog.WarnContext(ctx, "the ontology copy of a read was not stored", "scope", s.St.Scope().Key(), "error", err)
	}
}

// advanced is advance for rows that may have failed to load.
func advanced(st *state, rows []store.Row, day string, err error) (*state, error) {
	if err != nil {
		return nil, err
	}
	return st.advance(rows, day)
}

// errGone is a copy that was thinned out or replaced between finding and reading it.
var errGone = errors.New("the ontology copy is gone")

// stored reads the newest stored copy that covers no more than limit and holds for a day, nil when there is none.
func (s *Store) stored(ctx context.Context, limit int64, day string) (*state, error) {
	for range 3 {
		st, err := s.newestCopy(ctx, limit, day)
		if !errors.Is(err, errGone) {
			return st, err
		}
	}
	return nil, nil
}

// newestCopy finds the copy for stored by its columns, then reads its body.
func (s *Store) newestCopy(ctx context.Context, limit int64, day string) (*state, error) {
	metas, err := s.St.Rows(ctx, snapshots, store.Query{Where: expr.And(expr.Le("seq", limit),
		expr.Eq("format", snapshotFormat)), Order: []expr.Order{expr.Desc("seq")},
		Cols: []string{"seq", "version", "stamp", "holds_from", "holds_to"}})
	if err != nil {
		return nil, err
	}
	for _, m := range metas {
		st := &state{seq: store.Int(m, "seq"), stamp: store.Str(m, "stamp"),
			from: store.Str(m, "holds_from"), to: store.Str(m, "holds_to")}
		if !st.holds(day) {
			continue
		}
		rows, err := s.St.Rows(ctx, snapshots, store.Query{Where: expr.And(expr.Eq("seq", st.seq),
			expr.Eq("format", snapshotFormat), expr.Eq("stamp", st.stamp), expr.Eq("holds_from", st.from),
			expr.Eq("holds_to", st.to)), Cols: []string{"body"}})
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return nil, errGone
		}
		st.o, err = readBody(store.Str(rows[0], "body"), store.Str(m, "version"), st.seq)
		return st, err
	}
	return nil, nil
}

// readBody reads the ontology of a copy.
func readBody(text, version string, seq int64) (*Ontology, error) {
	var b body
	if err := json.Unmarshal([]byte(text), &b); err != nil {
		return nil, err
	}
	o := New()
	for _, c := range b.Classes {
		c.normalize()
		o.setClass(c)
	}
	for _, p := range b.Properties {
		p.normalize()
		o.setProperty(p)
	}
	var err error
	o.Version, err = parseVersion(version)
	o.Seq = seq
	return o, err
}

// writeSnapshot stores the whole ontology as it is after a run of ops, in the run's transaction. The copy before it
// goes, unless it is an anchor: anchors are spaced so that all copies together grow with the log, not with its
// square, and a read of an old version replays a bounded stretch. Copies of an earlier format go too, since
// nobody reads them.
func (s *Store) writeSnapshot(ctx context.Context, ops int) error {
	st, err := s.stateAt(ctx, noLimit, bitemporal.Today())
	if err != nil {
		return err
	}
	row, err := s.copyOf(ctx, st, func(int64) int { return ops })
	if err != nil {
		return err
	}
	if _, err := s.St.Delete(ctx, snapshots, expr.Or(expr.Eq("anchor", false), expr.Ge("seq", st.seq),
		expr.Lt("format", snapshotFormat))); err != nil {
		return err
	}
	return s.St.InsertMany(ctx, snapshots, []store.Row{row})
}

// copyOf makes the row of a state. It is an anchor when enough ops passed since the last one. opsAfter counts the ops
// after the copy before it.
func (s *Store) copyOf(ctx context.Context, st *state, opsAfter func(seq int64) int) (store.Row, error) {
	prev, err := s.St.Rows(ctx, snapshots, store.Query{Where: expr.And(expr.Lt("seq", st.seq),
		expr.Eq("format", snapshotFormat)), Order: []expr.Order{expr.Desc("seq")}, Limit: 1,
		Cols: []string{"seq", "anchor", "since"}})
	if err != nil {
		return nil, err
	}
	since, anchor := 0, true
	if len(prev) > 0 {
		if !store.Bool(prev[0], "anchor") {
			since = int(store.Int(prev[0], "since"))
		}
		since += opsAfter(store.Int(prev[0], "seq"))
		anchor = since >= max(anchorEvery, weight(st)/2)
	}
	text, err := json.Marshal(body{Classes: st.o.ClassList(), Properties: st.o.PropertyList()})
	return store.Row{"seq": st.seq, "format": snapshotFormat, "version": st.o.VersionString(), "stamp": st.stamp,
		"anchor": anchor, "since": since, "holds_from": st.from, "holds_to": st.to, "body": string(text)}, err
}

// The states an ontology has been read in, kept in memory. A state is the fold of a stretch of the op log from its
// start. Reading again needs only the ops after it, which are most often none.

// noLimit is the limit of a read that wants the whole log.
const noLimit int64 = math.MaxInt64

// state is the fold of the log up to seq. An op may say it takes effect in the world on a day. The state is right
// for a reader whose day is in [from, to), where the same ops have taken effect. It never changes once made. The bounds
// are dates or instants as the ops have them, and a reader's day is always a full instant (see instant), which
// compares right with both.
type state struct {
	o        *Ontology
	seq      int64
	stamp    string
	from, to string
}

// emptyState is the state before the first op.
func emptyState() *state {
	return &state{o: New()}
}

// stampOf identifies a log row beyond its seq, which a log that was cleared and filled again may repeat.
func stampOf(r store.Row) string {
	return fmt.Sprint(r["version"], "|", r["changeset_id"], "|", r["created_at"])
}

// holds tells whether the state is right for a reader on a day.
func (f *state) holds(day string) bool {
	return f.from <= day && (f.to == "" || day < f.to)
}

// around returns the days around a day for which the ontology reads the same: the same ops have taken effect, and the
// same elements apply.
func (f *state) around(day string) (from, to string) {
	from, to = f.from, f.to
	narrow := func(bound *string) {
		if basic.Deref(bound) == "" {
			return
		}
		switch b := instant(*bound); {
		case b <= day:
			from = max(from, b)
		case to == "" || b < to:
			to = b
		}
	}
	for _, c := range f.o.Classes {
		narrow(c.ValidFrom)
		narrow(c.ValidTo)
	}
	for _, p := range f.o.Properties {
		narrow(p.ValidFrom)
		narrow(p.ValidTo)
	}
	return from, to
}

// planned tells whether an op of the log names the day it takes effect. What clashes with such an op, or waits for
// it, does not count.
func (f *state) planned() bool {
	return f.from != "" || f.to != ""
}

// advance returns the state after more rows of the log, for a reader on a day the state holds for.
func (f *state) advance(rows []store.Row, day string) (*state, error) {
	if len(rows) == 0 {
		return f, nil
	}
	next := *f
	next.o = f.o.Copy()
	for _, r := range rows {
		op := store.Map(r, "op")
		eff := str(op, "effective")
		if eff > day {
			if next.to == "" || eff < next.to {
				next.to = eff
			}
		} else {
			next.from = max(next.from, eff)
			if _, err := next.o.Apply(op, store.Str(r, "author_kind")); err != nil && !next.planned() {
				return nil, err
			}
		}
	}
	last := rows[len(rows)-1]
	v, err := parseVersion(store.Str(last, "version"))
	if err != nil {
		return nil, err
	}
	next.seq, next.stamp = store.Int(last, "seq"), stampOf(last)
	next.o.Version, next.o.Seq = v, next.seq
	return &next, nil
}

// cached is a state in the cache and the scope it belongs to.
type cached struct {
	scope scope.Scope
	st    *state
}

// stateCache keeps the most recently used states of every scope, up to a number of classes and properties.
type stateCache struct {
	mu     sync.Mutex
	limit  int
	size   int
	order  *list.List
	scopes map[scope.Scope][]*list.Element
	turns  map[string]*turn
}

// turn is a lock that callers can stop waiting for, dropped when nobody holds or wants it.
type turn struct {
	held  chan struct{}
	users int
}

// newStateCache makes a cache that holds about limit classes and properties.
func newStateCache(limit int) *stateCache {
	return &stateCache{limit: limit, order: list.New(), scopes: map[scope.Scope][]*list.Element{},
		turns: map[string]*turn{}}
}

// weight is what a state counts for against the limit.
func weight(st *state) int {
	return len(st.o.Classes) + len(st.o.Properties) + 1
}

// best returns the state of a scope that covers most of the log up to limit and holds for a day, or nil.
func (c *stateCache) best(sc scope.Scope, limit int64, day string) *state {
	c.mu.Lock()
	defer c.mu.Unlock()
	var found *list.Element
	for _, el := range c.scopes[sc] {
		st := el.Value.(cached).st
		if st.seq <= limit && st.holds(day) && (found == nil || st.seq > found.Value.(cached).st.seq) {
			found = el
		}
	}
	if found == nil {
		return nil
	}
	c.order.MoveToFront(found)
	return found.Value.(cached).st
}

// put keeps a state. With newest, the state covers the whole log, and earlier ones good for the same day go.
func (c *stateCache) put(sc scope.Scope, st *state, day string, newest bool) {
	st.o.shared = true
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, el := range append([]*list.Element{}, c.scopes[sc]...) {
		old := el.Value.(cached).st
		if old.seq == st.seq && old.from == st.from && old.to == st.to || newest && old.seq < st.seq && old.holds(day) {
			c.remove(el)
		}
	}
	c.scopes[sc] = append(c.scopes[sc], c.order.PushFront(cached{sc, st}))
	c.size += weight(st)
	for c.size > c.limit && c.order.Len() > 1 {
		c.remove(c.order.Back())
	}
}

// drop forgets a state that turned out not to match the log.
func (c *stateCache) drop(sc scope.Scope, st *state) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, el := range c.scopes[sc] {
		if el.Value.(cached).st == st {
			c.remove(el)
			return
		}
	}
}

// remove takes an entry out. The caller holds the lock.
func (c *stateCache) remove(el *list.Element) {
	e := c.order.Remove(el).(cached)
	c.size -= weight(e.st)
	var rest []*list.Element
	for _, x := range c.scopes[e.scope] {
		if x != el {
			rest = append(rest, x)
		}
	}
	if c.scopes[e.scope] = rest; len(rest) == 0 {
		delete(c.scopes, e.scope)
	}
}

// take waits for the one turn of a name in this process and returns the function that gives it up.
func (c *stateCache) take(ctx context.Context, name string) (func(), error) {
	c.mu.Lock()
	t, ok := c.turns[name]
	if !ok {
		t = &turn{held: make(chan struct{}, 1)}
		c.turns[name] = t
	}
	t.users++
	c.mu.Unlock()
	leave := func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if t.users--; t.users == 0 {
			delete(c.turns, name)
		}
	}
	select {
	case t.held <- struct{}{}:
		return func() { <-t.held; leave() }, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}

// Persistence of the ontology: the op log folds into every version, each applied op also writes a version of every
// class or property it changed, and change sets record who changed what and why.

// Schema is the registry's Postgres schema.
const Schema = "registry"

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrations returns what makes the tables of the schema.
func Migrations() []fs.FS {
	return store.Migrations(migrationFiles, Tables()...)
}

// Tables of the registry.
var (
	OpLog = &store.Table{Name: "oplog", Key: "seq", Serial: true, Unversioned: true, Columns: store.Cols(
		"seq", store.Integer, "changeset_id", store.Text, "op", store.JSON, "inverse", store.JSON,
		"author_kind", store.Text, "author", store.Text, "version", store.Text, "created_at", store.Stamp)}
	ChangeSets = &store.Table{Name: "change_sets", Columns: store.Cols(
		"id", store.Text, "status", store.Text, "kind", store.Text, "author", store.Text, "base_version", store.Text,
		"version_after", store.Text, "rationale", store.Text, "run_id", store.Text, "stats", store.JSON,
		"created_at", store.Stamp, "decided_at", store.Stamp)}
	ChangeOps = &store.Table{Name: "change_ops", Columns: store.Cols(
		"id", store.Text, "changeset_id", store.Text, "idx", store.Integer, "op", store.JSON, "status", store.Text,
		"confidence", store.Real, "support", store.Integer, "evidence", store.JSON, "reason", store.Text,
		"note", store.Text)}
)

// Store is the registry over the bitemporal store of one scope.
type Store struct {
	St     *store.Store
	states *stateCache
}

// keptElements is how many classes and properties a process keeps in memory over all namespaces.
const keptElements = 100_000

// NewStore wraps a kit store that was opened with the registry's tables. Registries over the same Open share the
// ontologies they have read.
func NewStore(st *store.Store) *Store {
	kept := st.Shared("registry.states", func() any {
		return newStateCache(keptElements)
	})
	return &Store{St: st, states: kept.(*stateCache)}
}

// Tables lists the tables to open a kit store with. Snapshots is not among them: it is derived from the log.
func Tables() []*store.Table {
	return []*store.Table{OpLog, ChangeSets, ChangeOps}
}

// Derived lists the tables that are worked out from the log. They are never cloned, and erased with a namespace.
func Derived() []*store.Table {
	return []*store.Table{snapshots}
}

// tboxLog reads the TBox op log in order.
func (s *Store) tboxLog(ctx context.Context, where expr.Expr) ([]store.Row, error) {
	return s.St.Rows(ctx, OpLog, store.Query{Where: where,
		Order: []expr.Order{expr.Asc("seq")}})
}

// Ontology returns a version of the ontology, the latest when version is empty. Under a view it is what the log
// said at the viewed transaction time, and an element that was not valid at the viewed valid time counts as
// retired. The result is shared with other readers: Copy it before changing it.
func (s *Store) Ontology(ctx context.Context, version string) (*Ontology, error) {
	if version == "0.0.0" {
		return New(), nil
	}
	var p bitemporal.Point
	if v := store.ViewOf(ctx); v != nil {
		p = *v
	}
	vnow := p.ValidAt
	if vnow == "" {
		vnow = bitemporal.Today()
	}
	vnow = instant(vnow)
	st, err := s.stateOf(store.Live(ctx), version, p.TxAt, vnow)
	if err != nil {
		return nil, err
	}
	if p.ValidAt == "" {
		return st.o, nil
	}
	o := st.o.Copy()
	retireAt(o, p.ValidAt)
	return o, nil
}

// foldLog is the definition of a version, which every faster way to read one must agree with (registry_test.go):
// it replays log rows up to the last op of a version (all when empty), skipping changes in the world that
// had not happened yet at vnow. Beside an op that names its day, what clashes with it or waits for it does not count.
func foldLog(log []store.Row, version, vnow string) (*Ontology, bool, error) {
	o := New()
	vnow = instant(vnow)
	found := version == "" || version == "0.0.0"
	planned := false
	for i, r := range log {
		op := store.Map(r, "op")
		eff := str(op, "effective")
		planned = planned || eff != ""
		if eff <= vnow {
			if _, err := o.Apply(op, store.Str(r, "author_kind")); err != nil && !planned {
				return nil, false, err
			}
		}
		v, err := parseVersion(store.Str(r, "version"))
		if err != nil {
			return nil, false, err
		}
		o.Version, o.Seq = v, store.Int(r, "seq")
		if version != "" && store.Str(r, "version") == version &&
			(i+1 == len(log) || store.Str(log[i+1], "version") != version) {
			return o, true, nil
		}
	}
	return o, found, nil
}

// instant writes a time as a full instant, a date as its midnight, so that it compares right with dates and instants
// alike. What is not a time stays as it is.
func instant(v string) string {
	if c, err := bitemporal.Canon(v); err == nil {
		return c
	}
	return v
}

// retireAt marks retired every element that did not apply at a valid time, and brings back one retired later.
func retireAt(o *Ontology, at string) {
	at = instant(at)
	var els []Element
	for _, c := range o.ClassList() {
		els = append(els, c)
	}
	for _, p := range o.PropertyList() {
		els = append(els, p)
	}
	for _, el := range els {
		f := el.common()
		switch {
		case !bitemporal.Contains(basic.Deref(*f.ValidFrom), basic.Deref(*f.ValidTo), at):
			*f.Status = "deprecated"
		case *f.Status == "deprecated" && basic.Deref(*f.ValidTo) != "" && basic.Deref(*f.MergedInto) == "":
			*f.Status = "accepted"
		}
	}
}

// MaxSeq is the newest sequence number of the TBox log.
func (s *Store) MaxSeq(ctx context.Context) (int64, error) {
	got, err := s.St.Aggregate(ctx, OpLog, nil, store.Agg{Fn: "max", Col: "seq"})
	if err != nil || len(got) == 0 {
		return 0, err
	}
	return store.Int(store.Row{"v": got[0]}, "v"), nil
}

// VersionInfo is one version of the ontology: its change set, when it was made, how many ops it has, and whether a
// person or an agent made it.
type VersionInfo struct {
	Version     string `json:"version"`
	ChangesetID string `json:"changeset_id"`
	CreatedAt   string `json:"created_at"`
	Ops         int    `json:"ops"`
	AuthorKind  string `json:"author_kind"`
}

// Versions lists every version in order.
func (s *Store) Versions(ctx context.Context) ([]VersionInfo, error) {
	log, err := s.St.Rows(ctx, OpLog, store.Query{Order: []expr.Order{expr.Asc("seq")},
		Cols: []string{"seq", "version", "changeset_id", "created_at", "author_kind"}})
	if err != nil {
		return nil, err
	}
	var out []VersionInfo
	idx := map[string]int{}
	for _, r := range log {
		v := store.Str(r, "version")
		i, ok := idx[v]
		if !ok {
			i = len(out)
			idx[v] = i
			out = append(out, VersionInfo{Version: v, ChangesetID: store.Str(r, "changeset_id"),
				CreatedAt: store.Str(r, "created_at"), AuthorKind: store.Str(r, "author_kind")})
		}
		out[i].Ops++
	}
	return out, nil
}

// Failed is an op that was refused and why.
type Failed struct {
	Index int
	Op    Op
	Err   string
	Code  string
}

// step is one stretch of schema change to version: the state before, after, and its effective day.
type step struct {
	before, after *Ontology
	effective     string
}

// applyRun is the state of one ApplyOps call.
type applyRun struct {
	o, before *Ontology
	applied   []Op
	failed    []Failed
	rows      []store.Row
	steps     []step
	agenda    *agenda
}

// dated returns an op with its effective date normalised, on a copy when it has one.
func dated(op Op) (Op, error) {
	if !truthy(op, "effective") {
		return op, nil
	}
	eff, err := bitemporal.NormTime(str(op, "effective"))
	if err != nil {
		return nil, err
	}
	op = cloneMap(op)
	op["effective"] = eff
	return op, nil
}

// checkNew refuses to add an element whose id cannot be part of an IRI as it is, a part of a split with the id of a
// property, and a merge of two properties that cannot be one. Only new ops are checked: what is in the log already
// stays readable, and the exports escape its ids.
func checkNew(o *Ontology, op Op) error {
	var ids []string
	switch Kind(op) {
	case "merge":
		src, dst := o.Properties[str(op, "source")], o.Properties[str(op, "target")]
		if src != nil && dst != nil && src != dst && MergeProblem(src, dst) != "" {
			return opErr("invalid", "%s and %s cannot be merged. %s", src.Label, dst.Label, MergeProblem(src, dst))
		}
	case "add_class", "add_property":
		ids = append(ids, str(op, "id"))
	case "split":
		parts, _ := op["into"].([]any)
		for _, p := range parts {
			if m, ok := p.(map[string]any); ok {
				ids = append(ids, str(m, "id"))
			}
		}
	}
	for _, id := range ids {
		if _, ok := o.Properties[id]; ok {
			return opErr("duplicate", "id %s exists", id)
		}
		if strings.ContainsFunc(id, rdf.NotInID) {
			return opErr("invalid", "id %s has a percent sign or a character that an IRI cannot have", basic.Quote(id))
		}
	}
	return nil
}

// apply applies one op unless it is refused today or clashes with what is planned.
func (r *applyRun) apply(op Op, kind string) (Op, error) {
	if err := checkNew(r.o, op); err != nil {
		return nil, err
	}
	inv, err := r.o.Apply(op, kind)
	if err != nil {
		return nil, err
	}
	if err := r.agenda.admit(op, r.applied, kind); err != nil {
		return nil, errors.Join(err, r.o.restore(inv))
	}
	r.applied = append(r.applied, op)
	return inv, nil
}

// ApplyOps applies ops to the latest ontology in order. It returns the applied ops (with effective dates
// normalised), the refused ones and the new version. Nothing is written when no op applies.
func (s *Store) ApplyOps(ctx context.Context, ops []Op, authorKind, author, changesetID string) (
	applied []Op, failed []Failed, version string, err error) {
	authorKind = access.HandOf(ctx, authorKind)
	if err := noLocks(ctx, ops); err != nil {
		return nil, nil, "", err
	}
	err = s.exclusive(ctx, func(ctx context.Context) error {
		applied, failed, version, err = s.applyOps(ctx, ops, authorKind, author, changesetID)
		return err
	})
	return applied, failed, version, err
}

// applyOps is ApplyOps for the one writer of the scope.
func (s *Store) applyOps(ctx context.Context, ops []Op, authorKind, author, changesetID string) (
	[]Op, []Failed, string, error) {
	o, err := s.Ontology(ctx, "")
	if err != nil {
		return nil, nil, "", err
	}
	plan, err := s.agenda(ctx)
	if err != nil {
		return nil, nil, "", err
	}
	run := &applyRun{o: o.Copy(), before: o, agenda: plan}
	for i, op := range ops {
		if err := run.one(i, op, authorKind, changesetID, author); err != nil {
			return nil, nil, "", err
		}
	}
	if len(run.applied) == 0 {
		return nil, run.failed, o.VersionString(), nil
	}
	version := versionString(bump(o.Version, bumpLevel(run.applied)))
	return run.applied, run.failed, version, s.writeRun(ctx, run, version, authorKind, author)
}

// one applies one op of a run.
func (r *applyRun) one(i int, op Op, kind, changesetID, author string) error {
	op, err := dated(op)
	if err != nil {
		return err
	}
	if str(op, "effective") != "" {
		r.steps = append(r.steps, step{before: r.before, after: r.o.Copy()})
		r.before = r.o.Copy()
	}
	inv, err := r.apply(op, kind)
	if oe, ok := errors.AsType[*OpError](err); ok {
		r.failed = append(r.failed, Failed{Index: i, Op: op, Err: err.Error(), Code: oe.Code})
		return nil
	}
	if err != nil {
		return err
	}
	if eff := str(op, "effective"); eff != "" {
		r.steps = append(r.steps, step{before: r.before, after: r.o.Copy(), effective: eff})
		r.before = r.o.Copy()
	}
	r.rows = append(r.rows, store.Row{"changeset_id": basic.NilIfBlank(changesetID), "op": op,
		"inverse": inv, "author_kind": kind, "author": author})
	return nil
}

// writeRun appends the run's ops to the log and versions every class and property they changed, in one
// transaction at one transaction time.
func (s *Store) writeRun(ctx context.Context, run *applyRun, version, authorKind, author string) error {
	var kinds []string
	for _, a := range run.applied {
		if !slices.Contains(kinds, Kind(a)) {
			kinds = append(kinds, Kind(a))
		}
	}
	ctx = s.St.Acting(ctx, authorKind, author, strings.Join(kinds, ", "), true)
	ts := store.TxOf(ctx)
	for _, r := range run.rows {
		r["version"], r["created_at"] = version, ts
	}
	return s.St.Atomic(ctx, func(ctx context.Context) error {
		if err := s.St.InsertMany(ctx, OpLog, run.rows); err != nil {
			return err
		}
		for _, st := range append(run.steps, step{before: run.before, after: run.o}) {
			if err := s.emitSchema(ctx, st, ts); err != nil {
				return err
			}
		}
		return s.writeSnapshot(ctx, len(run.rows))
	})
}

// emitSchema writes a version of every class and property that differs between two states.
func (s *Store) emitSchema(ctx context.Context, st step, ts string) error {
	var classes, props []store.Item
	for _, c := range st.after.ClassList() {
		if b, ok := st.before.Classes[c.ID]; !ok || !reflect.DeepEqual(b, c) {
			classes = append(classes, item(c.ID, c, c.ValidFrom, c.ValidTo))
		}
	}
	for _, c := range st.before.ClassList() {
		if _, ok := st.after.Classes[c.ID]; !ok {
			classes = append(classes, store.Item{ID: c.ID})
		}
	}
	for _, p := range st.after.PropertyList() {
		if b, ok := st.before.Properties[p.ID]; !ok || !reflect.DeepEqual(b, p) {
			props = append(props, item(p.ID, p, p.ValidFrom, p.ValidTo))
		}
	}
	for _, p := range st.before.PropertyList() {
		if _, ok := st.after.Properties[p.ID]; !ok {
			props = append(props, store.Item{ID: p.ID})
		}
	}
	if err := s.St.Emit(ctx, "class", classes, ts, st.effective); err != nil {
		return err
	}
	return s.St.Emit(ctx, "property", props, ts, st.effective)
}

// item makes the version item of an element.
func item(id string, el any, from, to *string) store.Item {
	return store.Item{ID: id, Data: basic.Object(el), ValidFrom: basic.Deref(from), ValidTo: basic.Deref(to)}
}

// cloneMap copies an op deeply through JSON.
func cloneMap(op Op) Op {
	return store.Normalize(op).(map[string]any)
}

// Result is what applying a change set returns.
type Result struct {
	ChangesetID string
	Applied     []Op
	Failed      []Failed
	Version     string
	Conflicts   []store.Row
}

// fillIDs gives new classes, properties and split parts an id.
func fillIDs(ctx context.Context, o *Ontology, ops []Op) {
	for _, op := range ops {
		k := Kind(op)
		if _, ok := op["id"]; !ok && (k == "add_class" || k == "add_property") {
			prefix := "cls"
			if k == "add_property" {
				prefix = "prp"
			}
			op["id"] = textutil.NewIDIn(ctx, prefix)
		}
		prefix := "cls"
		if o.Properties[str(op, "source")] != nil {
			prefix = "prp"
		}
		parts, _ := op["into"].([]any)
		for _, part := range parts {
			if pm, ok := part.(map[string]any); ok {
				if _, has := pm["id"]; !has {
					pm["id"] = textutil.NewIDIn(ctx, prefix)
				}
			}
		}
	}
}

// noLocks refuses locking and unlocking by an agent.
func noLocks(ctx context.Context, ops []Op) error {
	if !access.ByAgent(ctx) {
		return nil
	}
	for _, op := range ops {
		if k := Kind(op); k == "lock" || k == "unlock" {
			return opErr("locked", "%s", access.OnlyPerson)
		}
	}
	return nil
}

// Change applies ops at once as one change set, the same way for a person, an agent or a seed. The change set is
// accepted when any op applied, rejected otherwise. Each op is recorded with its status.
func (s *Store) Change(ctx context.Context, ops []Op, authorKind, author, rationale string) (res *Result, err error) {
	authorKind = access.HandOf(ctx, authorKind)
	if err := noLocks(ctx, ops); err != nil {
		return nil, err
	}
	err = s.exclusive(ctx, func(ctx context.Context) error {
		res, err = s.change(ctx, ops, authorKind, author, rationale)
		return err
	})
	return res, err
}

// change is Change for the one writer of the scope.
func (s *Store) change(ctx context.Context, ops []Op, authorKind, author, rationale string) (_ *Result, err error) {
	ctx, done := telemetry.Work(ctx, "registry", "change")
	defer func() { done(err) }()
	base, err := s.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	fillIDs(ctx, base, ops)
	kind := authorKind
	cs, err := s.St.Insert(ctx, ChangeSets, store.Row{"status": "accepted", "kind": kind, "author": author,
		"base_version": base.VersionString(), "rationale": rationale, "decided_at": store.Now()})
	if err != nil {
		return nil, err
	}
	applied, failed, version, err := s.ApplyOps(ctx, ops, authorKind, author, cs)
	if err != nil {
		return nil, err
	}
	if err := s.St.InsertMany(ctx, ChangeOps, changeOpRows(cs, applied, failed)); err != nil {
		return nil, err
	}
	vals := store.Row{"version_after": nil, "status": "rejected"}
	if len(applied) > 0 {
		vals = store.Row{"version_after": version, "status": "accepted"}
	}
	if _, err := s.St.Update(ctx, ChangeSets, expr.Eq("id", cs), "", vals); err != nil {
		return nil, err
	}
	return &Result{ChangesetID: cs, Applied: applied, Failed: failed, Version: version}, nil
}

// changeOpRows records each op of a change set as it was tried, its effective date normalised: skipped with its error
// when it was refused, accepted otherwise. Every op is either in failed or, in order, in applied.
func changeOpRows(cs string, applied []Op, failed []Failed) []store.Row {
	rows := make([]store.Row, len(applied)+len(failed))
	refused := map[int]Failed{}
	for _, f := range failed {
		refused[f.Index] = f
	}
	next := 0
	for i := range rows {
		op, status, note := Op(nil), "accepted", any(nil)
		if f, ok := refused[i]; ok {
			op, status, note = f.Op, "skipped", f.Err
		} else {
			op = applied[next]
			next++
		}
		rows[i] = store.Row{"changeset_id": cs, "idx": i, "op": op, "confidence": 1.0, "support": 0,
			"evidence": []any{}, "status": status, "note": note}
	}
	return rows
}

// DryRun applies ops to a copy of the latest ontology and reports what would fail and the version it would make.
func (s *Store) DryRun(ctx context.Context, ops []Op, authorKind string) (*Result, *Ontology, error) {
	o, err := s.Ontology(ctx, "")
	if err != nil {
		return nil, nil, err
	}
	fillIDs(ctx, o, ops)
	authorKind = access.HandOf(ctx, authorKind)
	plan, err := s.agenda(ctx)
	if err != nil {
		return nil, nil, err
	}
	run := &applyRun{o: o.Copy(), agenda: plan}
	res := &Result{Version: o.VersionString()}
	for i, op := range ops {
		op, err := dated(op)
		if err != nil {
			return nil, nil, err
		}
		_, err = run.apply(op, authorKind)
		var oe *OpError
		switch {
		case errors.As(err, &oe):
			res.Failed = append(res.Failed, Failed{Index: i, Op: op, Err: err.Error(), Code: oe.Code})
		case err != nil:
			return nil, nil, err
		}
	}
	if res.Applied = run.applied; len(res.Applied) > 0 {
		res.Version = versionString(bump(o.Version, bumpLevel(res.Applied)))
	}
	return res, run.o, nil
}

// RevertBy undoes a change set by applying the inverses of its ops, newest first, as a new change set. Without
// force it refuses when a later op touched the same elements, and returns those ops as conflicts. Even with force it
// refuses a change set that is already reverted, because undoing it again would only undo what came after, and an undo
// that would break the ontology in a way no edit can.
func (s *Store) RevertBy(ctx context.Context, csID, reviewer string, force bool) (res *Result, err error) {
	err = s.exclusive(ctx, func(ctx context.Context) error {
		res, err = s.revert(ctx, csID, reviewer, force)
		return err
	})
	return res, err
}

// Revert is RevertBy for a caller of its own accord. An agent does not take back what a person changed.
func (s *Store) Revert(ctx context.Context, csID, reviewer string, force bool) (*Result, error) {
	if access.ByAgent(ctx) {
		cs, err := s.St.Get(ctx, ChangeSets, csID)
		if err != nil {
			return nil, err
		}
		if k := store.Str(cs, "kind"); force || k == "human" || k == "correction" || k == "curator" {
			return nil, opErr("locked", "%s", access.Yields)
		}
	}
	return s.RevertBy(ctx, csID, reviewer, force)
}

// Removed are the ids of the classes and properties that a revert took away.
func (r *Result) Removed() []string {
	var out []string
	for _, op := range r.Applied {
		out = append(out, strList(op, "remove")...)
	}
	return out
}

// revert is RevertBy for the one writer of the scope.
func (s *Store) revert(ctx context.Context, csID, reviewer string, force bool) (*Result, error) {
	log, err := s.undoLog(ctx, csID)
	if err != nil {
		return nil, err
	}
	sets, err := s.St.Rows(ctx, ChangeSets, store.Query{Where: expr.Eq("id", csID)})
	if err != nil {
		return nil, err
	}
	if len(sets) > 0 && store.Str(sets[0], "status") == "reverted" {
		return nil, opErr("reverted", "change set %s is already reverted", csID)
	}
	later, err := s.laterTouching(ctx, log)
	if err != nil {
		return nil, err
	}
	if len(later) > 0 && !force {
		return &Result{Conflicts: later}, nil
	}
	base, err := s.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	inverse := inversesOf(log)
	if err := undoable(base, csID, inverse); err != nil {
		return nil, err
	}
	cs, err := s.St.Insert(ctx, ChangeSets, store.Row{"status": "accepted", "kind": "revert", "author": reviewer,
		"rationale": "Revert " + csID, "base_version": base.VersionString(), "decided_at": store.Now()})
	if err != nil {
		return nil, err
	}
	applied, failed, version, err := s.ApplyOps(ctx, inverse, "seed", reviewer, cs)
	if err != nil {
		return nil, err
	}
	if _, err := s.St.Update(ctx, ChangeSets, expr.Eq("id", cs), "", store.Row{"version_after": version}); err != nil {
		return nil, err
	}
	_, err = s.St.Update(ctx, ChangeSets, expr.Eq("id", csID), "", store.Row{"status": "reverted"})
	return &Result{ChangesetID: cs, Applied: applied, Failed: failed, Version: version}, err
}

// undoLog reads the log rows of a change set, each with the op that takes it back. For merges, splits and retirements
// that op is worked out again: they change classes and properties that they do not name, and an older argus changed
// fewer of them than the replay of the log does today. One that is refused today keeps what was noted.
func (s *Store) undoLog(ctx context.Context, csID string) ([]store.Row, error) {
	log, err := s.tboxLog(ctx, expr.Eq("changeset_id", csID))
	if err != nil {
		return nil, err
	}
	if len(log) == 0 {
		return nil, fault.NotFound("change set %s has no applied ops", csID)
	}
	for _, l := range log {
		op := store.Map(l, "op")
		if !slices.Contains([]string{"merge", "split", "deprecate"}, Kind(op)) {
			continue
		}
		st, err := s.stateAt(ctx, store.Int(l, "seq")-1, instant(store.Str(l, "created_at")))
		if err != nil {
			return nil, err
		}
		if inv, err := st.o.Copy().Apply(op, "seed"); err == nil {
			l["inverse"] = inv
		}
	}
	return log, nil
}

// inversesOf are the ops that take back those of some log rows, the last one first.
func inversesOf(log []store.Row) []Op {
	out := make([]Op, 0, len(log))
	for _, l := range slices.Backward(log) {
		out = append(out, store.Map(l, "inverse"))
	}
	return out
}

// undoable tries the inverse of a change set on a copy, and refuses one that does nothing or that breaks the ontology.
// The undo of an undo did nothing before the log kept what an undo replaces.
func undoable(base *Ontology, csID string, inverse []Op) error {
	if !slices.ContainsFunc(inverse, func(op Op) bool { return Kind(op) != "_noop" }) {
		return opErr("invalid", "the log does not say what change set %s replaced. Make the change again instead", csID)
	}
	trial := base.Copy()
	for _, op := range inverse {
		if _, err := trial.Apply(op, "seed"); err != nil {
			return err
		}
	}
	had := checkTBox(base)
	var broken []string
	for _, v := range checkTBox(trial) {
		if !slices.Contains(had, v) {
			broken = append(broken, v.Detail)
		}
	}
	if len(broken) == 0 {
		return nil
	}
	return opErr("conflict", "undoing this would break the ontology, because of what changed since: %s",
		strings.Join(broken, ", "))
}

// changedBy returns the ids a log row touched: what its op names or carries, and what its inverse puts back or removes,
// which includes elements that a merge, split or deprecation changed without naming them.
func changedBy(r store.Row) []string {
	return append(reached(store.Map(r, "op")), reached(store.Map(r, "inverse"))...)
}

// laterTouching returns the ops after a change set's last one that touched what it touched, or what undoing it would
// put back.
func (s *Store) laterTouching(ctx context.Context, log []store.Row) ([]store.Row, error) {
	mine := map[string]bool{}
	for _, r := range log {
		for _, i := range changedBy(r) {
			mine[i] = true
		}
	}
	rows, err := s.tboxLog(ctx, expr.Gt("seq", store.Int(log[len(log)-1], "seq")))
	if err != nil {
		return nil, err
	}
	var out []store.Row
	for _, r := range rows {
		if slices.ContainsFunc(changedBy(r), func(id string) bool { return mine[id] }) {
			out = append(out, store.Row{"seq": r["seq"], "op": r["op"]})
		}
	}
	return out, nil
}

// ChangeSetRows lists change sets, newest first.
func (s *Store) ChangeSetRows(ctx context.Context) ([]store.Row, error) {
	return s.St.Rows(ctx, ChangeSets, store.Query{Order: []expr.Order{expr.Desc("created_at")}})
}

// OpsOf returns the ops of a change set: its recorded ops, else the ops of the log.
func (s *Store) OpsOf(ctx context.Context, csID string) ([]Op, error) {
	rows, err := s.St.Rows(ctx, ChangeOps, store.Query{Where: expr.Eq("changeset_id", csID),
		Order: []expr.Order{expr.Asc("idx")}})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		if rows, err = s.tboxLog(ctx, expr.Eq("changeset_id", csID)); err != nil {
			return nil, err
		}
	}
	out := make([]Op, len(rows))
	for i, r := range rows {
		out[i] = store.Map(r, "op")
	}
	return out, nil
}

// Logical validity: hard invariants over the ontology and the op log, the instance checks of the knowledge domain
// behind the ABox port, and SHACL over the exported shapes.

// Violation is one broken invariant: the check, the element or row it concerns, and what is wrong.
type Violation struct {
	Check  string `json:"check"`
	Target string `json:"target"`
	Detail string `json:"detail"`
}

// ABox is what validation needs from the knowledge domain, which implements it: its own checks of committed
// facts against the ontology (check_abox: domain, range, datatype, enum, cardinality, disjointness, identity,
// provenance and rejected facts) and the instance graph SHACL runs over (kb_graph).
type ABox interface {
	CheckABox(ctx context.Context, o *Ontology) ([]Violation, error)
	Graph(ctx context.Context, o *Ontology) (*rdf.Graph, error)
}

// checkTBox checks the ontology itself: references resolve, the hierarchy is acyclic, nothing is disjoint with
// its own ancestor, keys exist and class labels are unique.
func checkTBox(o *Ontology) []Violation {
	v := []Violation{}
	for _, c := range o.ActiveClasses() {
		v = append(v, classChecks(o, c)...)
	}
	labels := map[string]bool{}
	for _, c := range o.ActiveClasses() {
		k := textutil.NormLabel(c.Label)
		if labels[k] {
			v = append(v, Violation{"tbox_refs", c.ID, "duplicate class label " + c.Label})
		}
		labels[k] = true
	}
	for _, p := range o.ActiveProperties("") {
		if dom, ok := o.Classes[p.Domain]; !ok || dom.Status != "accepted" {
			v = append(v, Violation{"tbox_refs", p.ID, p.Label + ": domain is not an active class"})
		}
		if p.Kind == "object" {
			if rng, ok := o.Classes[p.Range]; !ok || rng.Status != "accepted" {
				v = append(v, Violation{"tbox_refs", p.ID, p.Label + ": range is not an active class"})
			}
		}
	}
	return v
}

// classChecks are the checks of one active class.
func classChecks(o *Ontology, c *ClassDef) []Violation {
	var v []Violation
	if par := basic.Deref(c.Parent); par != "" {
		if pc, ok := o.Classes[par]; !ok || pc.Status != "accepted" {
			v = append(v, Violation{"tbox_refs", c.ID, c.Label + ": parent " + par + " is not an active class"})
		}
	}
	seen := map[string]bool{c.ID: true}
	for cur := basic.Deref(c.Parent); cur != ""; {
		if seen[cur] {
			v = append(v, Violation{"acyclic", c.ID, "cycle through " + c.Label})
			break
		}
		seen[cur] = true
		next := ""
		if pc, ok := o.Classes[cur]; ok {
			next = basic.Deref(pc.Parent)
		}
		cur = next
	}
	for _, d := range c.DisjointWith {
		if o.IsA(c.ID, d) || o.IsA(d, c.ID) {
			v = append(v, Violation{"disjoint", c.ID, c.Label + " is disjoint with its own ancestor"})
		}
	}
	if k := basic.Deref(c.Key); k != "" {
		if p, ok := o.Properties[k]; !ok || p.Status != "accepted" {
			v = append(v, Violation{"tbox_refs", c.ID, c.Label + ": key property missing"})
		}
	}
	return v
}

// CheckLocks replays the log: an agent op that modified an element locked at that point is a violation, and so
// is an op that no longer replays.
func CheckLocks(log []store.Row) []Violation {
	v := []Violation{}
	o := New()
	for _, r := range log {
		op := store.Map(r, "op")
		kind := store.Str(r, "author_kind")
		if f, ok := guarded[Kind(op)]; ok && kind == "agent" {
			if el := o.Get(str(op, f)); el != nil && *el.common().Locked {
				c := el.common()
				v = append(v, Violation{"human_locks", *c.ID, "agent op " + Kind(op) + " at seq " +
					strconv.FormatInt(store.Int(r, "seq"), 10) + " on locked " + *c.Label})
			}
		}
		replay := "seed"
		if kind == "human" {
			replay = "human"
		}
		var oe *OpError
		if _, err := o.Apply(op, replay); errors.As(err, &oe) {
			v = append(v, Violation{"replay", strconv.FormatInt(store.Int(r, "seq"), 10), err.Error()})
		}
	}
	return v
}

// checkSHACL validates the instance graph against the exported shapes. Each violation names its focus node and says
// which path is wrong and why.
func checkSHACL(ctx context.Context, data *rdf.Graph, o *Ontology) ([]Violation, error) {
	shapes, err := rdf.ParseShapes(ToSHACL(o))
	if err != nil {
		return nil, err
	}
	rep, err := rdf.ValidateShapes(ctx, data, shapes, nil)
	if err != nil {
		return nil, err
	}
	out := make([]Violation, len(rep.Results))
	for i, r := range rep.Results {
		detail := r.Message
		if path := r.Path.String(); path != "" {
			detail = path + ": " + detail
		}
		out[i] = Violation{"shacl", r.Focus.Value, detail}
	}
	return out, nil
}

// Validation is the result of validate_all.
type Validation struct {
	Version    string         `json:"version"`
	Violations []Violation    `json:"violations"`
	Counts     map[string]int `json:"counts"`
	Total      int            `json:"total"`
}

// Validate runs every check: TBox, the ABox port when one is set, the lock replay and, with instances, SHACL over the
// ABox's instance graph (an empty graph without one).
func (s *Store) Validate(ctx context.Context, abox ABox, instances bool) (_ *Validation, err error) {
	ctx, done := telemetry.Work(ctx, "registry", "validate")
	defer func() { done(err) }()
	o, err := s.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	vs := checkTBox(o)
	if abox != nil {
		more, err := abox.CheckABox(ctx, o)
		if err != nil {
			return nil, err
		}
		vs = append(vs, more...)
	}
	log, err := s.tboxLog(ctx, nil)
	if err != nil {
		return nil, err
	}
	vs = append(vs, CheckLocks(log)...)
	if instances {
		data := Bind(rdf.NewGraph())
		if abox != nil {
			if data, err = abox.Graph(ctx, o); err != nil {
				return nil, err
			}
		}
		more, err := checkSHACL(ctx, data, o)
		if err != nil {
			return nil, err
		}
		vs = append(vs, more...)
	}
	counts := map[string]int{}
	for _, x := range vs {
		counts[x.Check]++
	}
	return &Validation{Version: o.VersionString(), Violations: vs, Counts: counts, Total: len(vs)}, nil
}
