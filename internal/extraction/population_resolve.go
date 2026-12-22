// Entity resolution during population: blocking by normalised name and aliases, then class compatibility.
// near-miss names go to the backend's set clustering. Human must-link, cannot-link and forbid rules win.

package extraction

import (
	"context"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
)

// bareName drops a leading article and a trailing type word of the entity's own class branch: "the Apex plan"
// and "Nordics territory" name "Apex" and "Nordics".
func (pp *Population) bareName(name, cls string) string {
	words := strings.Fields(name)
	if len(words) > 1 {
		switch strings.ToLower(words[0]) {
		case "the", "a", "an", "our", "their":
			words = words[1:]
		}
	}
	for _, n := range []int{2, 1} {
		if len(words) <= n {
			continue
		}
		tail, ok := pp.clsIx[textutil.NormLabel(strings.Join(words[len(words)-n:], " "))]
		if ok && (cls == "" || pp.o.IsA(cls, tail) || pp.o.IsA(tail, cls)) {
			words = words[:len(words)-n]
			break
		}
	}
	if len(words) == 0 {
		return name
	}
	return strings.Join(words, " ")
}

// resolve returns the entity a name of a class refers to and whether it was created. "" when the name names
// no entity (a forbidden name, or an untyped name nobody knows).
func (pp *Population) resolve(ctx context.Context, name, cls string) (string, bool, error) {
	name = pp.bareName(name, cls)
	k := NameKey(name)
	if pp.noEntity[k] {
		return "", false, nil
	}
	if id, err := pp.forced(ctx, k); id != "" || err != nil {
		return id, false, err
	}
	cands, err := pp.candidates(ctx, name, k)
	if err != nil {
		return "", false, err
	}
	for _, e := range cands {
		if pp.cannotLink[pair2(k, e.id)] {
			continue
		}
		if cls == "" || pp.o.IsA(cls, e.class) || pp.o.IsA(e.class, cls) {
			pp.join(e, name, k, cls)
			return e.id, false, nil
		}
	}
	if cls == "" {
		return "", false, nil
	}
	for _, e := range cands {
		if pp.cannotLink[pair2(k, e.id)] || NameKey(e.name) != k || pp.disjoint(cls, e.class) {
			continue
		}
		current := e.class
		pp.later(func(ctx context.Context) error { return pp.typeConflict(ctx, e.id, name, current, cls) })
		return e.id, false, nil
	}
	return pp.add(ctx, name, cls), true, nil
}

// forced is the entity a reviewer's must-link rule ties a name to, "" when there is none.
func (pp *Population) forced(ctx context.Context, k string) (string, error) {
	id := pp.mustLink[k]
	if id == "" {
		return "", nil
	}
	e, err := pp.k.Entity(ctx, id)
	return store.Str(e, "id"), err
}

// add adds a new entity and indexes it.
func (pp *Population) add(ctx context.Context, name, cls string) string {
	id := textutil.NewIDIn(ctx, knowledge.Entities.IDPrefix)
	pp.later(func(ctx context.Context) error {
		_, err := pp.k.AddEntity(ctx, knowledge.NewEntity{ID: id, ClassID: cls, Name: name, Origin: "agent"})
		return err
	})
	pp.indexEntity(&pent{id: id, name: name, class: cls, status: "active", aliases: []string{}})
	pp.inc("entities_created", 1)
	return id
}

// candidates are the active entities with the name. A long name nobody has gets the near misses the backend
// clusters with it.
func (pp *Population) candidates(ctx context.Context, name, k string) ([]*pent, error) {
	var cands []*pent
	for _, e := range pp.entIx[k] {
		if e.status == "active" {
			cands = append(cands, e)
		}
	}
	if len(cands) > 0 || !pp.p.FuzzyNames || rlen(k) < 8 {
		return cands, nil
	}
	return pp.nearMisses(ctx, name, k)
}

// nearMisses are the entities one edit away from a name that the backend clusters with it.
func (pp *Population) nearMisses(ctx context.Context, name, k string) ([]*pent, error) {
	n := rlen(k)
	var cands, near []*pent
	for _, kk := range pp.entKeys {
		if d := rlen(kk) - n; d >= -1 && d <= 1 && edit1(kk, k) {
			near = append(near, pp.entIx[kk]...)
		}
	}
	if len(near) == 0 {
		return nil, nil
	}
	names := []string{name}
	for _, e := range near {
		names = append(names, e.name)
	}
	groups, err := pp.be.ClusterEntities(ctx, names)
	if err != nil {
		return nil, err
	}
	for _, g := range groups {
		if !containsInt(g, 0) {
			continue
		}
		for _, i := range g {
			if i > 0 {
				cands = append(cands, near[i-1])
			}
		}
	}
	return cands, nil
}

// containsInt tells whether a list holds a number.
func containsInt(xs []int, x int) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// join links a name to an entity: a more specific class retypes it (unless a person fixed its type) and a new
// wording of its name becomes an alias.
func (pp *Population) join(e *pent, name, k, cls string) {
	if cls != "" && cls != e.class && pp.o.IsA(cls, e.class) && !e.locked {
		pp.retype(e, cls, "")
	}
	if NameKey(e.name) == k || contains(e.aliases, name) {
		return
	}
	e.aliases = append(e.aliases, name)
	pp.later(func(ctx context.Context) error { return pp.alias(ctx, e.id, name) })
	pp.indexEntity(e)
}

// alias adds a wording to the names an entity has by now.
func (pp *Population) alias(ctx context.Context, id, name string) error {
	r, err := pp.k.Store().Get(ctx, knowledge.Entities, id)
	if err != nil || r == nil {
		return err
	}
	had := store.Strings(r, "aliases")
	if contains(had, name) {
		return nil
	}
	_, err = pp.k.Store().Update(ctx, knowledge.Entities, expr.Eq("id", id), "",
		store.Row{"aliases": anyStrings(append(had, name))})
	return err
}

// retype gives an entity a more specific class and logs it, unless a person fixed its type by then.
func (pp *Population) retype(e *pent, cls, why string) {
	op := map[string]any{"op": "retype_entity", "id": e.id, "from": e.class, "to": cls}
	if why != "" {
		op["why"] = why
	}
	pp.later(func(ctx context.Context) error {
		n, err := pp.k.Store().Update(ctx, knowledge.Entities, expr.And(expr.Eq("id", e.id),
			expr.Eq("locked", false)), "", store.Row{"class_id": cls})
		if err != nil || n == 0 {
			return err
		}
		_, err = pp.k.Store().Insert(ctx, knowledge.Oplog, store.Row{"layer": "abox", "op": op,
			"author_kind": "agent", "author": "population", "version": "", "created_at": bitemporal.Today()})
		return err
	})
	e.class = cls
	pp.inc("retyped", 1)
}

// typeConflict notes that one name was used with two unrelated classes: one thing, with a retype for review.
func (pp *Population) typeConflict(ctx context.Context, id, name, current, cls string) error {
	items, err := pp.k.Review().Items(ctx, "retype")
	if err != nil {
		return err
	}
	open := false
	for _, it := range items {
		open = open || (it.TargetID == id && it.Status == "open")
	}
	if !open {
		if _, err := pp.k.Review().AddItem(ctx, knowledge.Item{Kind: "retype", TargetID: id, Status: "open",
			Confidence: 0.5, Priority: 0.6, Payload: map[string]any{"suggested": cls, "current": current, "name": name,
				"note": "the same name was used with two unrelated classes"}}); err != nil {
			return err
		}
	}
	pp.inc("type_conflicts", 1)
	return nil
}

// disjoint tells whether two classes, or any of their ancestors, are declared disjoint.
func (pp *Population) disjoint(a, b string) bool {
	ys := strset{b: true}
	for _, x := range pp.o.Ancestors(b) {
		ys[x] = true
	}
	for _, x := range append([]string{a}, pp.o.Ancestors(a)...) {
		c, ok := pp.o.Classes[x]
		if !ok {
			continue
		}
		for _, d := range c.DisjointWith {
			if ys[d] {
				return true
			}
		}
	}
	return false
}

// edit1 tells whether two strings are within one edit.
func edit1(a, b string) bool {
	if a == b {
		return true
	}
	ra, rb := []rune(a), []rune(b)
	if len(ra)-len(rb) > 1 || len(rb)-len(ra) > 1 {
		return false
	}
	if len(ra) > len(rb) {
		ra, rb = rb, ra
	}
	i := 0
	for i < len(ra) && ra[i] == rb[i] {
		i++
	}
	if string(ra[i:]) == string(rb[min(i+1, len(rb)):]) {
		return true
	}
	return len(ra) == len(rb) && string(ra[min(i+1, len(ra)):]) == string(rb[min(i+1, len(rb)):])
}

// anyStrings turns strings into a JSON array value.
func anyStrings(xs []string) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}
