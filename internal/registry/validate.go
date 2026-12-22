// Logical validity (the port of validate.py): hard invariants over the ontology and the op log, the instance
// checks of the knowledge domain behind the ABox port, and SHACL over the exported shapes.

package registry

import (
	"context"
	"errors"
	"strconv"

	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
	"github.com/gstamatakis95/argus-core/internal/registry/rdf"
)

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

// CheckTBox checks the ontology itself: references resolve, the hierarchy is acyclic, nothing is disjoint with
// its own ancestor, keys exist and class labels are unique.
func CheckTBox(o *Ontology) []Violation {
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
	if par := deref(c.Parent); par != "" {
		if pc, ok := o.Classes[par]; !ok || pc.Status != "accepted" {
			v = append(v, Violation{"tbox_refs", c.ID, c.Label + ": parent " + par + " is not an active class"})
		}
	}
	seen := map[string]bool{c.ID: true}
	for cur := deref(c.Parent); cur != ""; {
		if seen[cur] {
			v = append(v, Violation{"acyclic", c.ID, "cycle through " + c.Label})
			break
		}
		seen[cur] = true
		next := ""
		if pc, ok := o.Classes[cur]; ok {
			next = deref(pc.Parent)
		}
		cur = next
	}
	for _, d := range c.DisjointWith {
		if o.IsA(c.ID, d) || o.IsA(d, c.ID) {
			v = append(v, Violation{"disjoint", c.ID, c.Label + " is disjoint with its own ancestor"})
		}
	}
	if k := deref(c.Key); k != "" {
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
		if f, ok := Guarded[Kind(op)]; ok && kind == "agent" {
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

// CheckSHACL validates the instance graph against the exported shapes, each violation names its focus node and
// "path: message".
func CheckSHACL(data *rdf.Graph, o *Ontology) []Violation {
	rep := ValidateSHACL(data, ToSHACL(o))
	out := []Violation{}
	for _, r := range rep.Results {
		if r.Severity != rdf.SH+"Violation" {
			continue
		}
		path := "None"
		if r.Path != nil {
			path = r.Path.Value
		}
		out = append(out, Violation{"shacl", r.Focus.Value, path + ": " + r.Message})
	}
	return out
}

// Validation is the result of validate_all.
type Validation struct {
	Version    string         `json:"version"`
	Violations []Violation    `json:"violations"`
	Counts     map[string]int `json:"counts"`
	Total      int            `json:"total"`
}

// Validate runs every check: TBox, the ABox port when one is set, the lock replay and, with shacl, SHACL over the
// ABox's instance graph (an empty graph without one).
func (s *Store) Validate(ctx context.Context, abox ABox, shacl bool) (*Validation, error) {
	o, err := s.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	vs := CheckTBox(o)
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
	if shacl {
		data := Bind(rdf.NewGraph())
		if abox != nil {
			if data, err = abox.Graph(ctx, o); err != nil {
				return nil, err
			}
		}
		vs = append(vs, CheckSHACL(data, o)...)
	}
	counts := map[string]int{}
	for _, x := range vs {
		counts[x.Check]++
	}
	return &Validation{Version: o.VersionString(), Violations: vs, Counts: counts, Total: len(vs)}, nil
}
