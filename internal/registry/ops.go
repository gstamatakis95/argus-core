// Operations: the typed, invertible changes folded into an ontology version. An op is the JSON object that the op log
// stores.

package registry

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// Op is one operation: {"op": kind, ...fields}.
type Op = map[string]any

// majorOps, minorOps: what an op bumps, anything else is a patch.
var (
	majorOps = map[string]bool{"merge": true, "split": true, "deprecate": true, "set_domain_range": true}
	minorOps = map[string]bool{"add_class": true, "add_property": true, "set_parent": true, "set_cardinality": true,
		"set_disjoint": true, "set_key": true}
)

// guarded names, per op an agent may not apply to a locked element, the field that names that element.
var guarded = map[string]string{"rename": "target", "set_definition": "target", "set_parent": "target",
	"merge": "source", "split": "source", "deprecate": "target", "set_domain_range": "target",
	"set_cardinality": "target", "remove_alias": "target", "unlock": "target", "set_validity": "target"}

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
	if st := *el.common().Status; active && st != "accepted" {
		return nil, opErr("inactive", "%s is %s", s, st)
	}
	return el, nil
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
		return opErr("duplicate", "label %s already used by %s", loose.Quote(label), c.ID)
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
		"set_disjoint": opSetDisjoint, "set_key": opSetKey, "lock": opLock, "unlock": opUnlock}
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
	el := o.Get(str(op, guarded[Kind(op)]))
	if el == nil || !*el.common().Locked {
		return nil
	}
	c := el.common()
	return opErr("locked", "%s (%s) is locked by a human", *c.ID, *c.Label)
}

// restoring is the op that puts copies of elements back and takes away those that were added.
func restoring(before []any, added []string) Op {
	elems := make([]any, len(before))
	for i, el := range before {
		elems[i] = loose.Object(el)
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
		return opErr("duplicate", "property %s already on %s", loose.Quote(label), domain)
	}
	o.setProperty(&PropertyDef{ID: id, Kind: pk, Label: label, Domain: domain, Range: str(c.op, "range"),
		Definition: strOr(c.op, "definition", ""), Aliases: strList(c.op, "aliases"),
		Cardinality: strOr(c.op, "cardinality", "many"), Inverse: optStr(c.op, "inverse"),
		EnumValues: strList(c.op, "enum_values"), Unit: optStr(c.op, "unit"), Status: "accepted", Origin: c.author,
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
			return opErr("cycle", "%s is %s or one of its descendants", par, el.ID)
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

// opSplit splits a class into parts, keeping the source as their parent or retiring it.
func opSplit(o *Ontology, c *opCtx) error {
	src, err := o.needClass(c.op["source"])
	if err != nil {
		return err
	}
	raw, err := need(c.op, "into")
	if err != nil {
		return err
	}
	parts, _ := raw.([]any)
	if len(parts) < 2 {
		return opErr("invalid", "split needs at least two parts")
	}
	keep := truthy(c.op, "keep_source")
	for _, part := range parts {
		pm, _ := part.(map[string]any)
		if err := o.addPart(c, src, pm, keep); err != nil {
			return err
		}
	}
	if keep {
		return nil
	}
	src.Status = "deprecated"
	first := str(parts[0].(map[string]any), "id")
	for _, ch := range o.ClassList() {
		if ch.Parent != nil && *ch.Parent == src.ID {
			ch.Parent = new(first)
		}
	}
	return o.repointToParent(src)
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
		Examples: []string{}})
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
			return opErr("in_use", "class %s is used by properties %s", cls.Label, loose.QuoteList(users))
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
		p.EnumValues = strList(c.op, "enum_values")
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
		return loose.Quote(x)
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
