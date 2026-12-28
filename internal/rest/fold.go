// Folding: many things that are only told apart by a number or a code, such as incident-123 and the 400 like it, are
// shown as one until somebody opens them. The things stay as they are. Which ones fold is counted from the names that
// are there, so it needs no list of patterns, and a class with a few numbered names, such as aircraft, stays whole.

package rest

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

const (
	// foldFrom is how many names of one series a class needs before they are shown as one.
	foldFrom = 12
	// commonShown is how many links that the things of a class share are listed.
	commonShown = 6
	// aboutShown is how many links tell what a numbered thing is about.
	aboutShown = 2
	// foldID starts the id of a node that stands for many things. The id of their class follows.
	foldID = "fold:"
)

// foldedClass is a class whose numbered things are shown as one.
type foldedClass struct {
	ClassID string `json:"class_id"`
	Class   string `json:"class"`
	N       int    `json:"n"`
}

// link is something that many things of a class have in common, and how many do.
type link struct {
	Property string `json:"property"`
	ID       string `json:"id"`
	Name     string `json:"name"`
	N        int    `json:"n"`
}

// folds finds the entities to show as one, each with its class. open are the classes somebody opened.
func (w *wb) folds(open map[string]bool) map[string]string {
	type series struct{ class, word string }
	members := map[series][]string{}
	for _, e := range w.ents {
		cid := store.Str(e, "class_id")
		if store.Str(e, "status") != "active" || cid == "" || open[cid] {
			continue
		}
		if r, ok := textutil.ParseRef(store.Str(e, "name")); ok {
			s := series{cid, r.Series()}
			members[s] = append(members[s], store.Str(e, "id"))
		}
	}
	out := map[string]string{}
	for s, ids := range members {
		if len(ids) < foldFrom {
			continue
		}
		for _, id := range ids {
			out[id] = s.class
		}
	}
	return out
}

// foldList tells what the numbered things of a list are about and what they share, or leaves out those of a class that
// has many and counts them.
func (w *wb) foldList(out *entityListPage, facts []store.Row, leaveOut bool) {
	folded, left := w.folds(nil), map[string]int{}
	if leaveOut {
		out.Items = slices.DeleteFunc(out.Items, func(e listedEntity) bool {
			cid := folded[e.ID]
			if cid != "" {
				left[cid]++
			}
			return cid != ""
		})
		out.Folded = w.foldedClasses(left)
	} else {
		out.Common = w.common(facts, out.Items, folded)
	}
	w.tellAbout(out.Items, facts)
}

// foldedClasses counts the folded entities by class, most first.
func (w *wb) foldedClasses(count map[string]int) []foldedClass {
	out := []foldedClass{}
	for _, cid := range basic.SortedKeys(count) {
		out = append(out, foldedClass{ClassID: cid, Class: w.label(cid), N: count[cid]})
	}
	slices.SortStableFunc(out, func(a, b foldedClass) int { return cmp.Compare(b.N, a.N) })
	return out
}

// other is what a fact links an entity to, "" when it links it to nothing.
func other(f store.Row, id string) string {
	if o := store.Str(f, "object_id"); store.Str(f, "subject_id") == id {
		return o
	}
	return ""
}

// common lists what the listed things that would be shown as one are most often linked to.
func (w *wb) common(facts []store.Row, listed []listedEntity, folded map[string]string) []link {
	in := map[string]bool{}
	for _, e := range listed {
		in[e.ID] = folded[e.ID] != ""
	}
	type key struct{ prop, to string }
	who := map[key]map[string]bool{}
	var order []key
	for _, f := range facts {
		s := store.Str(f, "subject_id")
		o := other(f, s)
		if !in[s] || o == "" || store.Str(f, "assertion_status") != "asserted" {
			continue
		}
		k := key{store.Str(f, "property_id"), o}
		if who[k] == nil {
			who[k] = map[string]bool{}
			order = append(order, k)
		}
		who[k][s] = true
	}
	slices.SortStableFunc(order, func(a, b key) int { return cmp.Compare(len(who[b]), len(who[a])) })
	out := []link{}
	for _, k := range order {
		if len(who[k]) < 2 || len(out) == commonShown {
			break
		}
		out = append(out, link{Property: w.label(k.prop), ID: k.to, Name: w.label(k.to), N: len(who[k])})
	}
	return out
}

// tellAbout says what the numbered things of a page are about, in the words of their first links: a number alone tells
// a reader nothing.
func (w *wb) tellAbout(items []listedEntity, facts []store.Row) {
	at := map[string]int{}
	for i, e := range items {
		if _, ok := textutil.ParseRef(e.Name); ok {
			at[e.ID] = i
		}
	}
	said := map[string][]string{}
	for _, f := range facts {
		id := store.Str(f, "subject_id")
		if _, ok := at[id]; !ok || store.Str(f, "assertion_status") != "asserted" || len(said[id]) == aboutShown {
			continue
		}
		if o := other(f, id); o != "" {
			said[id] = append(said[id], w.label(store.Str(f, "property_id"))+" "+w.label(o))
		}
	}
	for id, i := range at {
		items[i].About = strings.Join(said[id], ", ")
	}
}

// fold settles which entities of the graph are drawn as one. Around a focus only what the walk reaches counts, so a
// handful of numbered neighbours is drawn one by one.
func (b *graphBuild) fold(facts []store.Row) {
	b.folded, b.groups, b.members = b.w.folds(b.q.unfold), map[string]store.Row{}, map[string]map[string]bool{}
	if len(b.q.focus) == 0 {
		return
	}
	reach, n := b.reach(facts), map[string]int{}
	for id, cid := range b.folded {
		if reach[id] {
			n[cid]++
		}
	}
	for id, cid := range b.folded {
		if b.keep[id] || !reach[id] || n[cid] < foldFrom {
			delete(b.folded, id)
		}
	}
}

// reach is every entity within the steps of the walk from the focus.
func (b *graphBuild) reach(facts []store.Row) map[string]bool {
	out := basic.SetOf(b.q.focus)
	for range b.q.depth {
		var next []string
		for _, f := range facts {
			s, o := store.Str(f, "subject_id"), store.Str(f, "object_id")
			if out[s] {
				next = append(next, o)
			}
			if out[o] {
				next = append(next, s)
			}
		}
		for _, id := range next {
			out[id] = true
		}
	}
	return out
}

// home is the node an entity is drawn as: itself, or the one that stands for its class.
func (b *graphBuild) home(id string) string {
	cid := b.folded[id]
	if cid == "" {
		return id
	}
	g := foldID + cid
	if b.members[g] == nil {
		b.members[g] = map[string]bool{}
	}
	b.members[g][id] = true
	b.groups[g] = store.Row{"id": g, "class_id": cid}
	return g
}

// entity is the row behind a node, one made up for a node that stands for many.
func (b *graphBuild) entity(id string) store.Row {
	g := b.groups[id]
	if g == nil {
		return b.w.c.Entities[id]
	}
	g["name"] = fmt.Sprintf("%s (%d)", b.w.label(g["class_id"]), len(b.members[id]))
	return g
}

// linkedFacts keeps the facts that link two things.
func linkedFacts(rows []store.Row) []store.Row {
	return slices.DeleteFunc(rows, func(f store.Row) bool { return store.Str(f, "object_id") == "" })
}
