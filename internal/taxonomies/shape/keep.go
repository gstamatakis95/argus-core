// Finding what to change in a tree by counting. A subject that holds too many documents is divided, one that holds none
// is dropped, two neighbours with the same documents become one, and documents that fit nowhere get subjects of their
// own. An idea is only offered when the documents bear it out: a new subject must hold together.

package shape

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// The kinds of idea.
const (
	Grow   = "grow"   // a new subject at the top
	Divide = "divide" // narrower subjects under one
	Merge  = "merge"  // two subjects become one
	Drop   = "drop"   // a subject goes
	Other  = "other"  // anything else, as Moves
)

// Idea is a change to a tree that something speaks for. Key names what it is about, so that one that was turned down is
// not brought up again.
type Idea struct {
	Kind    string
	Key     string
	Title   string
	Reason  string
	New     []*Fresh // for Grow and Divide
	Parent  string   // of the new subjects
	Subject string   // to drop, or to merge away
	Into    string   // to merge into
	Moves   []Move   // any other steps, made after the ones above
	ByModel bool
}

// Fresh is a subject to add, with the documents it learns from.
type Fresh struct {
	Label      string
	Definition string
	Others     []string
	Docs       []string
}

// Findings is a tree with its documents. Read reads the texts of documents.
type Findings struct {
	Tree    *Tree
	Docs    map[string][]string // filed right under each subject
	Unfiled []string
	All     int
	Read    func(ctx context.Context, ids []string) ([]Text, error)
	Names   Namer
	Seen    map[string]int // how many documents a subject had when dividing it was last looked at
	Within  string         // look only at this subject and those under it, everywhere when empty
}

// Counts finds what to change by counting.
type Counts struct {
	Unfiled float64 `json:"unfiled"` // the share of the documents that must fit nowhere before new ones are looked for
	Least   int     `json:"least"`   // the documents a new subject needs
	Crowded int     `json:"crowded"` // a subject with this many documents is looked at for narrower ones
	Same    float64 `json:"same"`    // the share of the documents that two subjects have in common to become one
	Alike   float64 `json:"alike"`   // or how alike their words are
	Read    int     `json:"read"`    // the most documents that are read for one idea
	tools   Tools
}

// standardCounts are the parameters when none are set.
var standardCounts = Counts{Unfiled: 0.05, Least: 10, Crowded: 80, Same: 0.6, Alike: 0.85, Read: 1000}

// Check refuses values that cannot work.
func (k Counts) Check() error {
	return errors.Join(share("unfiled", k.Unfiled), share("same", k.Same), share("alike", k.Alike),
		atLeast("least", k.Least, 2), atLeast("crowded", k.Crowded, 4), atLeast("read", k.Read, 10))
}

// Look finds ideas.
func (k Counts) Look(ctx context.Context, f *Findings) ([]Idea, error) {
	inside := setOf(f.Tree.Below(f.Within))
	out := append(k.merges(f, inside), k.drops(f, inside)...)
	if f.Within == "" {
		grow, err := k.grow(ctx, f)
		if err != nil {
			return nil, err
		}
		out = append(out, grow...)
	}
	for _, s := range f.Tree.Subjects {
		n := len(f.Docs[s.ID])
		enough := k.enough(f, s.ID)
		if !inside[s.ID] || n < enough || f.Tree.Level(s.ID) >= f.Tree.Plan.Depth || 2*n < 3*f.Seen[s.ID] {
			continue
		}
		f.Seen[s.ID] = n
		fresh, err := k.fresh(ctx, f, s.ID, f.Docs[s.ID])
		if err != nil {
			return nil, err
		}
		if len(f.Tree.Under(s.ID)) > 0 && len(fresh) > 0 || len(fresh) > 1 {
			out = append(out, Idea{Kind: Divide, Key: "divide " + s.ID + " " + keyOf(fresh), Parent: s.ID, New: fresh,
				Title:  "Add " + listed(fresh) + " under " + s.Label,
				Reason: fmt.Sprintf("%d documents are right under %s, and they fall into groups.", n, s.Label)})
		}
	}
	return out, nil
}

// enough is how many documents a subject needs to be divided. One that somebody asks for needs fewer.
func (k Counts) enough(f *Findings, id string) int {
	if f.Within == id {
		return 2 * k.Least
	}
	return k.Crowded
}

// grow looks for new subjects in what fits nowhere.
func (k Counts) grow(ctx context.Context, f *Findings) ([]Idea, error) {
	n := len(f.Unfiled)
	if n < k.Least || float64(n) < k.Unfiled*float64(f.All) || 2*n < 3*f.Seen[""] {
		return nil, nil
	}
	f.Seen[""] = n
	fresh, err := k.fresh(ctx, f, "", f.Unfiled)
	if err != nil {
		return nil, err
	}
	var out []Idea
	for _, x := range fresh {
		out = append(out, Idea{Kind: Grow, Key: "grow " + strings.ToLower(x.Label), New: []*Fresh{x},
			Title:  "Add " + x.Label,
			Reason: fmt.Sprintf("%d of the %d documents that fit no subject are alike.", len(x.Docs), n)})
	}
	return out, nil
}

// fresh finds subjects in some documents: groups of them that hold together.
func (k Counts) fresh(ctx context.Context, f *Findings, parent string, docs []string) ([]*Fresh, error) {
	ts, err := f.Read(ctx, some(docs, k.Read))
	if err != nil || len(ts) < k.Least {
		return nil, err
	}
	c := NewCorpus(ts, f.Tree.Common, k.tools.Group)
	all := make([]int, len(ts))
	for i := range all {
		all[i] = i
	}
	groups := [][]int{all}
	if most := min(12, len(ts)/k.Least); most > 1 {
		if groups, err = c.Groups(ctx, all, most); err != nil {
			return nil, err
		}
	}
	var nodes []*Node
	for _, g := range groups {
		if len(g) >= k.Least && c.bound(g) >= 1.5*f.Tree.Floor {
			nodes = append(nodes, &Node{Texts: g})
		}
	}
	return named(ctx, f, c, parent, nodes)
}

// named names new subjects among those that are under the parent already.
func named(ctx context.Context, f *Findings, c *Corpus, parent string, nodes []*Node) ([]*Fresh, error) {
	if len(nodes) == 0 {
		return nil, nil
	}
	beside := slices.Clone(nodes)
	for _, s := range f.Tree.Under(parent) {
		beside = append(beside, &Node{Label: s.Label})
	}
	var top []*Node
	if s, ok := f.Tree.Get(parent); ok {
		top = []*Node{{Label: strings.Join(f.Tree.Path(s.ID), " "), Under: beside}}
	} else {
		top = beside
	}
	if err := f.Names.Name(ctx, c, f.Tree.Plan, top); err != nil {
		return nil, err
	}
	out := make([]*Fresh, len(nodes))
	for i, n := range nodes {
		out[i] = &Fresh{Label: n.Label, Definition: n.Definition, Others: n.Others}
		for _, t := range n.Texts {
			out[i].Docs = append(out[i].Docs, c.Texts[t].ID)
		}
	}
	return out, nil
}

// merges finds neighbours that hold the same documents or have the same words.
func (k Counts) merges(f *Findings, inside map[string]bool) []Idea {
	var out []Idea
	gone := map[string]bool{}
	for _, up := range append([]Subject{{}}, f.Tree.Subjects...) {
		kids := f.Tree.Under(up.ID)
		for i, a := range kids {
			for _, b := range kids[i+1:] {
				if gone[a.ID] || gone[b.ID] || !inside[a.ID] || !inside[b.ID] {
					continue
				}
				if x, ok := k.merge(f, a, b); ok {
					gone[x.Subject] = true
					out = append(out, x)
				}
			}
		}
	}
	return out
}

// merge is the idea to make one of two subjects, false when they are not the same.
func (k Counts) merge(f *Findings, a, b Subject) (Idea, bool) {
	x, y := f.below(a.ID), f.below(b.ID)
	if len(x) < k.Least || len(y) < k.Least {
		return Idea{}, false
	}
	same, alike := overlap(x, y), Alike(a.Words, b.Words)
	if same < k.Same && alike < k.Alike {
		return Idea{}, false
	}
	from, into := b, a
	if len(y) > len(x) || b.ByPerson && !a.ByPerson {
		from, into = a, b
	}
	why := fmt.Sprintf("Their documents use almost the same words (%.0f%% alike).", 100*alike)
	if same >= k.Same {
		why = fmt.Sprintf("%.0f%% of the documents of the smaller one are in both.", 100*same)
	}
	return Idea{Kind: Merge, Key: "merge " + min(a.ID, b.ID) + " " + max(a.ID, b.ID), Subject: from.ID, Into: into.ID,
		Reason: why, Title: "Merge " + from.Label + " into " + into.Label}, true
}

// drops finds subjects without documents. A person's subject may wait for its first one.
func (k Counts) drops(f *Findings, inside map[string]bool) []Idea {
	if f.All < 5*k.Least {
		return nil
	}
	var out []Idea
	for _, s := range f.Tree.Subjects {
		if inside[s.ID] && !s.ByPerson && len(f.Tree.Under(s.ID)) == 0 && len(f.Docs[s.ID]) == 0 {
			out = append(out, Idea{Kind: Drop, Key: "drop " + s.ID, Subject: s.ID, Title: "Remove " + s.Label,
				Reason: "No document is about it any more."})
		}
	}
	return out
}

// below are the documents of a subject and of those under it, each once.
func (f *Findings) below(id string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range f.Tree.Below(id) {
		for _, d := range f.Docs[x] {
			if !seen[d] {
				seen[d] = true
				out = append(out, d)
			}
		}
	}
	return out
}

// some are at most n of a list, evenly taken.
func some(ids []string, n int) []string {
	if len(ids) <= n {
		return ids
	}
	out := make([]string, n)
	for i := range out {
		out[i] = ids[i*len(ids)/n]
	}
	return out
}

// listed names subjects in a sentence.
func listed(fs []*Fresh) string {
	names := make([]string, len(fs))
	for i, f := range fs {
		names[i] = f.Label
	}
	if len(names) > 1 {
		return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
	}
	return strings.Join(names, "")
}

// keyOf names new subjects whatever their order.
func keyOf(fs []*Fresh) string {
	names := make([]string, len(fs))
	for i, f := range fs {
		names[i] = strings.ToLower(f.Label)
	}
	slices.Sort(names)
	return strings.Join(names, "|")
}
