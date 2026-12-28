// The graph half of retrieval. Anchor finds the entities a query names by id, name or alias, as currently believed (a
// search of the past takes them from its own index).
// Expand walks the live facts between entities from the anchors at the query's point on both axes, capped by hops
// and fan-out. RowGraph does both over the rows of any database. Package graphpg does them in Postgres.

package search

import (
	"context"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// Anchor is one entity a query names.
type Anchor struct {
	ID    string  `json:"id"`
	Name  string  `json:"name"`
	Score float64 `json:"score"`
	Via   string  `json:"via"`
}

// Reach is where the walk from the anchors got: hops per entity and fact, and the facts that led to each entity.
type Reach struct {
	Nodes map[string]int
	Facts map[string]int
	Path  map[string][]string
	From  map[string]string
}

// NewReach is an empty walk.
func NewReach() *Reach {
	return &Reach{Nodes: map[string]int{}, Facts: map[string]int{}, Path: map[string][]string{},
		From: map[string]string{}}
}

// Graph anchors and expands in the store of record.
type Graph interface {
	Anchor(ctx context.Context, text string, limit int) ([]Anchor, error)
	Expand(ctx context.Context, anchors []string, p bitemporal.Point, hops, fanOut int) (*Reach, error)
}

// Phrases are the query's word n-grams of up to four words, longest first, the same normalised, and patterns (with %
// for anything) for the words that may anchor as the start of a word of a name. All are folded (textutil.Fold), so they
// are compared with folded names.
func Phrases(text string) (phrases, normalised, prefixes []string) {
	words := textutil.Words(text)
	var ph, norm, likes []string
	for n := min(4, len(words)); n >= 1; n-- {
		for i := 0; i+n <= len(words); i++ {
			p := strings.Join(words[i:i+n], " ")
			ph, norm = append(ph, p), append(norm, textutil.NormName(p))
		}
	}
	for _, w := range words {
		if utf8.RuneCountInString(w) >= 3 && !stopWords[w] {
			likes = append(likes, w+"%", "% "+w+"%")
		}
	}
	if t := strings.TrimSpace(text); t != "" {
		ph = append(ph, t)
	}
	return ph, norm, likes
}

// stopWords are words that never anchor on their own.
var stopWords = map[string]bool{"the": true, "and": true, "for": true, "with": true, "what": true, "which": true,
	"who": true, "how": true, "are": true, "was": true, "has": true, "have": true, "does": true, "did": true,
	"about": true, "from": true, "this": true, "that": true, "there": true, "many": true, "much": true}

// RowGraph is the graph over the rows of a store, on any database. It reads what it needs into memory, which suits
// the amounts a person tries Argus out with.
type RowGraph struct {
	St *store.Store
}

// Anchor finds the entities a query names, and when it names none the ones spelled alike.
func (g RowGraph) Anchor(ctx context.Context, text string, limit int) ([]Anchor, error) {
	ents, err := g.St.RawRows(ctx, knowledge.Entities, store.Query{Where: expr.Eq("status", "active"),
		Order: []expr.Order{expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	return anchorsAmong(ents, text, limit), nil
}

// anchorsAmong finds the entities that a query names among rows in the order of their ids.
func anchorsAmong(ents []store.Row, text string, limit int) []Anchor {
	ph, norm, likes := Phrases(text)
	if len(ph) == 0 {
		return nil
	}
	var out []Anchor
	for _, e := range ents {
		if a, ok := anchorOf(e, ph, norm, likes); ok {
			out = append(out, a)
		}
	}
	if len(out) == 0 {
		out = alike(ents, text)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Via != "trigram" && utf8.RuneCountInString(out[i].Name) > utf8.RuneCountInString(out[j].Name)
	})
	return out[:min(len(out), limit)]
}

// anchorOf says whether and how a query names an entity.
func anchorOf(e store.Row, ph, norm, likes []string) (Anchor, bool) {
	a := Anchor{ID: store.Str(e, "id"), Name: store.Str(e, "name")}
	low := textutil.Fold(a.Name)
	switch {
	case slices.Contains(ph, a.ID):
		a.Score, a.Via = 1, "id"
	case slices.Contains(ph, low) || slices.Contains(norm, store.Str(e, "norm")):
		a.Score, a.Via = 0.99, "name"
	case slices.ContainsFunc(store.Strings(e, "aliases"), func(x string) bool {
		return slices.Contains(ph, textutil.Fold(x))
	}):
		a.Score, a.Via = 0.95, "alias"
	case slices.ContainsFunc(likes, func(p string) bool {
		p = strings.TrimSuffix(p, "%")
		if inner, ok := strings.CutPrefix(p, "%"); ok {
			return strings.Contains(low, inner)
		}
		return strings.HasPrefix(low, p)
	}):
		a.Score, a.Via = 0.6, "prefix"
	default:
		return a, false
	}
	return a, true
}

// alike finds the entities whose name shares at least 0.45 of its trigrams with a text, as pg_trgm counts them.
func alike(ents []store.Row, text string) []Anchor {
	want := trigrams(text)
	var out []Anchor
	for _, e := range ents {
		have := trigrams(store.Str(e, "name"))
		both := 0
		for t := range have {
			if want[t] {
				both++
			}
		}
		if all := len(want) + len(have) - both; all > 0 && float64(both)/float64(all) >= 0.45 {
			out = append(out, Anchor{ID: store.Str(e, "id"), Name: store.Str(e, "name"), Via: "trigram",
				Score: float64(both) / float64(all)})
		}
	}
	return out
}

// trigrams are the three-letter runs of a text's words, each word padded with two blanks before and one after.
func trigrams(text string) map[string]bool {
	out := map[string]bool{}
	for _, w := range textutil.Words(text) {
		r := []rune("  " + w + " ")
		for i := 0; i+3 <= len(r); i++ {
			out[string(r[i:i+3])] = true
		}
	}
	return out
}

// link is one way along a fact between two entities.
type link struct{ fact, to string }

// links reads the facts between entities that hold at a point, both ways, in order of fact.
func (g RowGraph) links(ctx context.Context, p bitemporal.Point) (map[string][]link, error) {
	validAt := p.ValidAt
	if validAt == "" {
		validAt = bitemporal.Today()[:10]
	}
	live := []string{"committed", "pending"}
	var facts []store.Row
	var err error
	if p.IsNow() {
		facts, err = g.St.RawRows(ctx, knowledge.Assertions, store.Query{Where: expr.And(
			expr.Or(expr.IsNull("valid_from"), expr.Le("valid_from", bitemporal.Today())),
			expr.Or(expr.IsNull("valid_to"), expr.Gt("valid_to", validAt))), Order: []expr.Order{expr.Asc("id")}})
	} else {
		live = append(live, "superseded")
		var vs []store.Row
		vs, err = g.St.Snapshot(ctx, knowledge.Assertions.Name, validAt, p.TxAt, true)
		for _, v := range vs {
			f := store.Copy(store.Map(v, "data"))
			f["id"] = v["id"]
			facts = append(facts, f)
		}
	}
	out := map[string][]link{}
	for _, f := range facts {
		id, a, b := store.Str(f, "id"), store.Str(f, "subject_id"), store.Str(f, "object_id")
		if b != "" && a != b && slices.Contains(live, store.Str(f, "status")) {
			out[a], out[b] = append(out[a], link{id, b}), append(out[b], link{id, a})
		}
	}
	return out, err
}

// place is where one way through the graph has got to.
type place struct {
	node, anchor string
	path, nodes  []string
}

// walkCap bounds the steps of one walk, for dense graphs.
const walkCap = 20000

// Expand walks from the anchors at a point of the plane, nearest first and never back onto its own path.
func (g RowGraph) Expand(ctx context.Context, anchors []string, p bitemporal.Point, hops, fanOut int) (*Reach,
	error) {
	r := NewReach()
	if len(anchors) == 0 {
		return r, nil
	}
	links, err := g.links(ctx, p)
	if err != nil {
		return nil, err
	}
	var queue []place
	for _, a := range anchors {
		queue = append(queue, place{node: a, anchor: a, nodes: []string{a}})
	}
	for i := 0; i < len(queue) && i < walkCap; i++ {
		at := queue[i]
		r.Add(at.node, len(at.path), at.path, at.anchor)
		if len(at.path) >= hops {
			continue
		}
		n := 0
		for _, l := range links[at.node] {
			if n == fanOut {
				break
			}
			if slices.Contains(at.nodes, l.to) {
				continue
			}
			n++
			queue = append(queue, place{node: l.to, anchor: at.anchor, path: append(slices.Clone(at.path), l.fact),
				nodes: append(slices.Clone(at.nodes), l.to)})
		}
	}
	return r, nil
}

// Add records one step of the walk, keeping the shortest way to each node and fact.
func (r *Reach) Add(node string, depth int, path []string, anchor string) {
	if d, ok := r.Nodes[node]; !ok || depth < d {
		r.Nodes[node], r.Path[node], r.From[node] = depth, path, anchor
	}
	for i, f := range path {
		if d, ok := r.Facts[f]; !ok || i+1 < d {
			r.Facts[f] = i + 1
			if _, ok := r.Path[f]; !ok || i+1 < len(r.Path[f]) {
				r.Path[f], r.From[f] = path[:i+1], anchor
			}
		}
	}
}
