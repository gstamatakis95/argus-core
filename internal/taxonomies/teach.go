// Which algorithm files the documents of a tree, and what it has learned. When the settings name another one every
// document is filed again. One that learns, such as a classifier, is taught here with the documents that are filed.

package taxonomies

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies/shape"
)

// moreDecided is how many documents people must have decided about before a filer learns from that alone.
const moreDecided = 10

// choose builds the filer that the settings name. The standard one stands in for a learner that has learned nothing.
func (w *worker) choose(ctx context.Context) error {
	tools, spec := w.s.tools(ctx), kset.Algorithm(ctx, shape.Filers.Name())
	filer, err := shape.Filers.Build(tools, spec, nil)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(algo.Spec{Name: shape.Filers.Known(spec.Name), Params: spec.Params})
	if err != nil {
		return err
	}
	w.filer, w.spec = filer, string(raw)
	pupil, ok := filer.(shape.Learner)
	if !ok {
		return nil
	}
	w.pupil = pupil
	r, err := w.st.Get(ctx, lessons, w.id)
	if err != nil {
		return err
	}
	if r != nil && store.Str(r, "filer") == w.spec {
		return pupil.Recall(json.RawMessage(store.Str(r, "learned")))
	}
	w.filer, err = shape.Filers.Build(tools, algo.Spec{}, nil)
	return err
}

// afresh has every document filed again, page by page, and notes some values with that.
func (w *worker) afresh(ctx context.Context, vals store.Row) error {
	out := store.Row{"feed": "", "version": ""}
	for k, v := range vals {
		out[k] = v
	}
	for k, v := range out {
		w.p[k] = v
	}
	return note(ctx, w.st, w.id, out)
}

// switched has every document filed again when another algorithm files now, or the same one with other parameters.
func (w *worker) switched(ctx context.Context) error {
	if store.Str(w.p, "filer") == w.spec {
		return nil
	}
	return w.afresh(ctx, store.Row{"filer": w.spec})
}

// teach has the filer learn when it can and there is enough that is new. It is true when it did.
func (w *worker) teach(ctx context.Context) (bool, error) {
	if w.pupil == nil {
		return false, nil
	}
	docs, err := w.counted(ctx)
	if err != nil {
		return false, err
	}
	sure, err := w.st.Count(ctx, filings, of(w.id, expr.Ne("subject_id", ""), expr.Eq("found_by", byPerson)))
	if err != nil {
		return false, err
	}
	tree, err := json.Marshal(treeOf(w.t))
	if err != nil {
		return false, err
	}
	now := store.Row{"id": w.id, "taxonomy_id": w.id, "filer": w.spec, "tree": string(tree),
		"docs": docs.places(docs.everywhere(false)), "sure": sure}
	was, err := w.st.Get(ctx, lessons, w.id)
	if err != nil || !worth(was, now) {
		return false, err
	}
	from, err := w.lessons(ctx)
	if err != nil {
		return false, err
	}
	learned, err := w.pupil.Learn(ctx, w.t, from)
	if errors.Is(err, shape.ErrModel) {
		w.said = err
		return false, nil
	}
	if err != nil {
		return false, err
	}
	now["learned"] = string(learned)
	return true, w.st.InTx(ctx, func(ctx context.Context) error {
		if _, err := w.st.Delete(ctx, lessons, expr.Eq("id", w.id)); err != nil {
			return err
		}
		if _, err := w.st.Insert(ctx, lessons, now); err != nil {
			return err
		}
		return w.afresh(ctx, nil)
	})
}

// worth is true when there is enough to learn from, and enough of it is new. was is nil when nothing was learned.
func worth(was, now store.Row) bool {
	docs, sure := store.Int(now, "docs"), store.Int(now, "sure")
	if docs < learnFrom {
		return false
	}
	return was == nil || was["filer"] != now["filer"] || was["tree"] != now["tree"] ||
		docs >= 2*store.Int(was, "docs") || sure >= 2*store.Int(was, "sure")+moreDecided
}

// lessons are the documents with their subjects.
func (w *worker) lessons(ctx context.Context) (shape.Lessons, error) {
	out := shape.Lessons{Sure: map[string][]string{}, Filed: map[string][]string{}, Read: w.s.texts}
	rows, err := w.st.Rows(ctx, filings, store.Query{Where: of(w.id, expr.Ne("subject_id", "")),
		Cols: []string{"doc_id", "subject_id", "found_by"}, Order: []expr.Order{expr.Asc("doc_id")}})
	if err != nil {
		return out, err
	}
	for _, r := range rows {
		sub, id := store.Str(r, "subject_id"), store.Str(r, "doc_id")
		out.Filed[sub] = append(out.Filed[sub], id)
		if store.Str(r, "found_by") == byPerson {
			out.Sure[sub] = append(out.Sure[sub], id)
		}
	}
	return out, nil
}

// treeOf is what a filer that learned knows of a tree: the subjects, and which one each is under.
func treeOf(t *shape.Tree) map[string]string {
	out := map[string]string{}
	for _, s := range t.Subjects {
		out[s.ID] = s.Parent
	}
	return out
}
