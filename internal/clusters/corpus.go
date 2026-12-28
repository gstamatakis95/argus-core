// The documents of a scope as the groups are made from them. They are read once and grouped by their wording, and
// that stays in memory until a document changes. Only the wordings are kept, not the texts.

package clusters

import (
	"context"
	"encoding/json"
	"iter"
	"slices"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

const (
	// mostDocuments is how many documents are grouped, the newest ones.
	mostDocuments = 20_000
	// mostHeld is how many documents of all scopes together stay in memory.
	mostHeld = 60_000
	// pageSize is how many texts are read at a time.
	pageSize = 500
	// near is the distance under which wordings count as one when topics are made.
	near = 0.3
)

// shelf holds the corpus of one scope. Its lock is held while the corpus is made or asked, so that a scope is worked
// out once however many people look.
type shelf struct {
	mu   sync.Mutex
	c    *corpus
	used time.Time // under the lock of the service
	size int
}

// corpus is the documents of a scope at one version, with their wordings.
type corpus struct {
	version string // of the documents and of the chosen algorithms
	docs    []documents.Document
	at      map[string]int // the place of a document
	leftOut int
	forest  *grouping.Forest
	df      []int // in how many documents each word is

	// Topics are made of points, wordings that are nearly the same.
	base    []grouping.Group
	pointOf []int // of each leaf
	topicer grouping.Topicer
	words   *grouping.Points // the points as vectors of words, made when needed

	read      map[string]grouping.Vector // what the model read, by document
	model     string
	dims      int
	suggested map[string]int
	views     map[view]*grouped
}

// withCorpus runs a piece of work on the corpus of the context's scope.
func (s *Service) withCorpus(ctx context.Context, do func(c *corpus) error) error {
	sc := scope.Of(ctx)
	s.mu.Lock()
	if s.held == nil {
		s.held = map[scope.Scope]*shelf{}
	}
	h := s.held[sc]
	if h == nil {
		h = &shelf{}
		s.held[sc] = h
	}
	h.used = time.Now()
	s.mu.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	version, err := s.Docs.Version(ctx)
	if err != nil {
		return err
	}
	chosen, err := json.Marshal([]algo.Spec{kset.Algorithm(ctx, grouping.Patterns.Name()),
		kset.Algorithm(ctx, grouping.Topics.Name())})
	if err != nil {
		return err
	}
	version += string(chosen)
	if h.c == nil || h.c.version != version {
		c, err := s.load(ctx, version)
		if err != nil {
			return err
		}
		if h.c != nil {
			c.keep(h.c)
		}
		h.c = c
		s.makeRoom(h, len(c.docs))
	}
	return do(h.c)
}

// makeRoom notes the size of a corpus and drops those that nobody looked at for the longest time.
func (s *Service) makeRoom(h *shelf, size int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h.size = size
	for {
		all, oldest := 0, scope.Scope{}
		var least *shelf
		for sc, x := range s.held {
			all += x.size
			if x != h && (least == nil || x.used.Before(least.used)) {
				least, oldest = x, sc
			}
		}
		if all <= mostHeld || least == nil {
			return
		}
		delete(s.held, oldest)
	}
}

// load reads the documents of the context's scope and groups them by wording.
func (s *Service) load(ctx context.Context, version string) (*corpus, error) {
	how, err := grouping.Patterns.Build(struct{}{}, kset.Algorithm(ctx, grouping.Patterns.Name()), nil)
	if err != nil {
		return nil, err
	}
	c := &corpus{version: version, at: map[string]int{}, read: map[string]grouping.Vector{},
		suggested: map[string]int{}, views: map[view]*grouped{}}
	c.topicer, err = grouping.Topics.Build(struct{}{}, kset.Algorithm(ctx, grouping.Topics.Name()), nil)
	if err != nil {
		return nil, err
	}
	all, err := s.Docs.Count(ctx, documents.Query{Current: true})
	if err != nil {
		return nil, err
	}
	c.docs, err = s.Docs.List(ctx, documents.Query{Current: true, Order: documents.Newest, Limit: mostDocuments})
	if err != nil {
		return nil, err
	}
	c.leftOut = max(0, all-len(c.docs))
	for i, d := range c.docs {
		c.at[d.ID] = i
	}
	var failed error
	c.forest = how.Group(s.texts(ctx, c.docs, &failed))
	if failed != nil {
		return nil, failed
	}
	c.df = c.forest.Frequencies()
	c.base = c.forest.Cut(near)
	c.pointOf = leavesOf(c.forest, c.base)
	return c, nil
}

// texts reads the texts of documents one after the other. A document that is gone meanwhile has none.
func (s *Service) texts(ctx context.Context, ds []documents.Document, failed *error) iter.Seq[string] {
	return func(yield func(string) bool) {
		for page := range slices.Chunk(ds, pageSize) {
			ids := make([]string, len(page))
			for i, d := range page {
				ids[i] = d.ID
			}
			body, err := s.bodies(ctx, ids)
			if err != nil {
				*failed = err
				return
			}
			for _, id := range ids {
				if !yield(body[id].Body) {
					return
				}
			}
		}
	}
}

// bodies reads some documents with their texts, by id.
func (s *Service) bodies(ctx context.Context, ids []string) (map[string]documents.Document, error) {
	out := make(map[string]documents.Document, len(ids))
	for some := range slices.Chunk(ids, pageSize) {
		got, err := s.Docs.List(ctx, documents.Query{IDs: some, Body: true})
		if err != nil {
			return nil, err
		}
		for _, d := range got {
			out[d.ID] = d
		}
	}
	return out, nil
}

// keep takes over what the model read of documents that are the same as before.
func (c *corpus) keep(old *corpus) {
	c.model, c.dims = old.model, old.dims
	for id, v := range old.read {
		if i, ok := c.at[id]; ok && c.docs[i].Stamp == old.docs[old.at[id]].Stamp {
			c.read[id] = v
		}
	}
}

// leavesOf is the group of each leaf.
func leavesOf(f *grouping.Forest, gs []grouping.Group) []int {
	of := make([]int, len(f.Leaves))
	for g := range gs {
		for _, l := range gs[g].Leaves {
			of[l] = g
		}
	}
	return of
}

// central is the document in the middle of a group: the newest one with the wording closest to all others.
func (c *corpus) central(g grouping.Group) string {
	return c.docs[c.forest.Leaves[g.Medoid].Texts[0]].ID
}

// documentsOf are the documents of a group of leaves, the newest first.
func (c *corpus) documentsOf(leaves []int) []int {
	var out []int
	for _, l := range leaves {
		out = append(out, c.forest.Leaves[l].Texts...)
	}
	slices.Sort(out)
	return out
}
