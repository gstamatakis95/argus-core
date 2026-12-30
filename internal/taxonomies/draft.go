// Starting a taxonomy: a draft of the tree from the documents. The newest documents are read, put into groups that are
// alike, and named.

package taxonomies

import (
	"context"
	"errors"
	"fmt"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies/shape"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// sample is how many documents a tree is drafted from, the newest ones.
const sample = 3000

// fewest is how many documents a draft needs. Until there are as many the taxonomy waits.
const fewest = 10

// errWaits is returned for a draft that needs more documents.
var errWaits = errors.New("the tree is drafted once there are 10 documents")

// errMade is returned for a draft that came later than the subjects of a person. The next job goes on with those.
var errMade = errors.New("somebody made subjects while the tree was drafted")

// newest reads the newest documents, as many as a tree is drafted from.
func (s *Service) newest(ctx context.Context) ([]shape.Text, error) {
	var ts []shape.Text
	for len(ts) < sample {
		ds, err := s.Docs.List(ctx, documents.Query{Current: true, Order: documents.Newest, Offset: len(ts),
			Limit: pageSize, Body: true})
		if err != nil {
			return nil, err
		}
		for _, d := range ds {
			ts = append(ts, textOf(d))
		}
		if len(ds) < pageSize {
			break
		}
	}
	return ts, nil
}

// draft makes the tree of a taxonomy that has none. Where people made subjects while it waited for documents, theirs is
// the tree. An error of a model alone comes with a tree that is made without it.
func (s *Service) draft(ctx context.Context, st *store.Store, tax store.Row) (err error) {
	ctx, done := telemetry.Work(ctx, "taxonomies", "draft")
	defer func() { done(err) }()
	id := store.Str(tax, "id")
	if n, err := st.Count(ctx, subjects, of(id)); err != nil || n > 0 {
		return errors.Join(err, note(ctx, st, id, store.Row{"state": filing}))
	}
	ts, err := s.newest(ctx)
	if err != nil {
		return err
	}
	if len(ts) < fewest {
		return errWaits
	}
	c, top, said, err := s.grown(ctx, st, tax, ts)
	if err != nil {
		return err
	}
	if err := hold(ctx, st, id); err != nil {
		return err
	}
	sizes, err := planted(ctx, st, id, c, top, len(ts))
	if err != nil {
		return err
	}
	for sub, texts := range sizes {
		if len(texts) == 0 {
			continue
		}
		if err := keepWords(ctx, st, id, sub, shape.ProfileIn(c, texts), len(texts)); err != nil {
			return err
		}
	}
	return said
}

// planted writes a drafted tree unless there is one by now, and returns the texts under each of its subjects. n is how
// many texts it was made from.
func planted(ctx context.Context, st *store.Store, id string, c *shape.Corpus, top []*shape.Node, n int) (
	map[string][]int, error) {
	sizes := map[string][]int{}
	_, err := record(ctx, st, id, "", "", argus, func(ctx context.Context) (string, error) {
		e, err := begin(ctx, st, id, argus)
		if err != nil {
			return "", err
		}
		if err := e.plant(ctx, "", top, sizes); err != nil {
			return "", err
		}
		if len(e.gone)+len(e.order) != len(sizes) {
			return "", errMade
		}
		if err := e.write(ctx, st); err != nil {
			return "", err
		}
		return fmt.Sprintf("Draft %d subjects from %d documents", len(sizes), n), note(ctx, st, id,
			store.Row{"state": filing, "floor": shape.FloorOf(c, top), "common": store.Normalize(c.Common),
				"counted": n})
	})
	return sizes, err
}

// grown drafts a tree from texts and names it. said is what a model did not do.
func (s *Service) grown(ctx context.Context, st *store.Store, tax store.Row, ts []shape.Text) (c *shape.Corpus,
	top []*shape.Node, said, err error) {
	c = shape.NewCorpus(ts, nil, s.Group)
	tools := s.tools(ctx)
	if tools.Ask != nil {
		tools.Ask = holding{Asker: tools.Ask, hold: func() error { return hold(ctx, st, store.Str(tax, "id")) }}
	}
	build, err := shape.Builders.Build(tools, kset.Algorithm(ctx, shape.Builders.Name()), nil)
	if err != nil {
		return nil, nil, nil, err
	}
	namer, err := shape.Namers.Build(tools, kset.Algorithm(ctx, shape.Namers.Name()), nil)
	if err != nil {
		return nil, nil, nil, err
	}
	top, err = build.Build(ctx, c, planOf(tax))
	if errors.Is(err, shape.ErrModel) {
		said, err = err, nil
	}
	if err != nil {
		return nil, nil, nil, err
	}
	if top, err = shape.Tidy(top, len(ts), planOf(tax).Depth); err != nil {
		return nil, nil, nil, err
	}
	err = namer.Name(ctx, c, planOf(tax), top)
	if errors.Is(err, shape.ErrModel) {
		said, err = err, nil
	}
	return c, top, said, err
}

// plant adds the subjects of a draft under one, and notes the texts of each.
func (e *edit) plant(ctx context.Context, parent string, nodes []*shape.Node, texts map[string][]int) error {
	for _, n := range nodes {
		label, err := e.free(n.Label, parent, "")
		for i := 2; err != nil && i < 100; i++ {
			label, err = e.free(fmt.Sprintf("%s %d", n.Label, i), parent, "")
		}
		if err != nil {
			return err
		}
		before := len(e.order)
		if err := e.add(ctx, &pb.AddSubject{Label: label, ParentId: parent, Definition: n.Definition,
			OtherNames: n.Others}); err != nil {
			return err
		}
		id := e.order[before]
		texts[id] = n.Texts
		if err := e.plant(ctx, id, n.Under, texts); err != nil {
			return err
		}
	}
	return nil
}
