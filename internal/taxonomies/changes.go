// What was done to the trees. Every change is kept with the versions it replaced, so that it can be taken back, whoever
// made it.

package taxonomies

import (
	"cmp"
	"context"
	"errors"
	"slices"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// locked runs a change to a tree in one transaction while nobody else changes the same one. What a change was checked
// against is still so when it is written.
func locked(ctx context.Context, st *store.Store, tax string, do func(ctx context.Context) error) error {
	return st.Exclusive(ctx, "tree of "+tax, do)
}

// record runs a change to a tree in one transaction and keeps it there too. do returns what it did, in words, and doc
// is the document that it is about, if any. The id is empty when nothing changed.
func record(ctx context.Context, st *store.Store, tax, reason, doc string, by *commonv1.Author,
	do func(ctx context.Context) (string, error)) (string, error) {
	id := ""
	kept, _ := store.Keeping(ctx)
	err := locked(st.Acting(kept, kindOf(by), by.GetId(), reason, true), st, tax, func(ctx context.Context) error {
		title, err := do(ctx)
		if err != nil {
			return err
		}
		things := st.KeptSoFar(ctx)
		if len(things) == 0 {
			return nil
		}
		id, err = st.Insert(ctx, changes, store.Row{"taxonomy_id": tax, "title": title, "reason": reason,
			"things": store.Normalize(things), "author_kind": kindOf(by), "author": by.GetId(),
			"doc_id": loose.NilIfBlank(doc)})
		return err
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

// Change changes a tree, or says what it would be.
func (s *Service) Change(ctx context.Context, sc scope.Scope, m *pb.ChangeTaxonomyRequest, by *commonv1.Author) (
	*pb.ChangeTaxonomyResponse, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	if _, err := tree(ctx, st, m.GetId()); err != nil {
		return nil, err
	}
	if len(m.GetSteps()) == 0 {
		return nil, fault.Invalid("A change needs at least one step")
	}
	if m.GetPreview() {
		return s.preview(ctx, st, m, by)
	}
	id, title, err := s.change(ctx, st, m.GetId(), m.GetSteps(), m.GetReason(), by)
	if err != nil {
		return nil, err
	}
	now, err := s.One(ctx, sc, m.GetId())
	if err != nil {
		return nil, err
	}
	return &pb.ChangeTaxonomyResponse{Taxonomy: now, ChangeId: id, Title: title}, nil
}

// change makes steps and has the documents filed again where that is needed.
func (s *Service) change(ctx context.Context, st *store.Store, tax string, steps []*pb.Step, reason string,
	by *commonv1.Author) (id, title string, err error) {
	var e *edit
	id, err = record(ctx, st, tax, reason, "", by, func(ctx context.Context) (string, error) {
		if e, err = begin(ctx, st, tax, by); err != nil {
			return "", err
		}
		if err = e.steps(ctx, steps); err != nil {
			return "", err
		}
		return e.title(), e.write(ctx, st)
	})
	if err != nil {
		return "", "", err
	}
	if err := s.learnNew(ctx, st, tax, e.learn); err != nil {
		return "", "", err
	}
	return id, e.title(), s.busy(ctx, st, tax, id)
}

// preview is the tree as steps would make it.
func (s *Service) preview(ctx context.Context, st *store.Store, m *pb.ChangeTaxonomyRequest, by *commonv1.Author) (
	*pb.ChangeTaxonomyResponse, error) {
	e, err := begin(ctx, st, m.GetId(), by)
	if err != nil {
		return nil, err
	}
	if err := e.steps(ctx, m.GetSteps()); err != nil {
		return nil, err
	}
	rows := make([]store.Row, 0, len(e.order))
	for _, id := range e.order {
		rows = append(rows, e.rows[id])
	}
	tax, err := tree(ctx, st, m.GetId())
	if err != nil {
		return nil, err
	}
	out, err := s.shown(ctx, st, tax, rows)
	return &pb.ChangeTaxonomyResponse{Taxonomy: out, Title: e.title()}, err
}

// Changes lists what was done to a tree, the last first.
func (s *Service) Changes(ctx context.Context, sc scope.Scope, tax string, limit int) ([]*pb.Change, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	rows, err := st.Rows(ctx, changes, store.Query{Where: of(tax), Limit: min(cmp.Or(max(limit, 0), 50), 200),
		Order: []expr.Order{expr.Desc("created_at"), expr.Desc("id")}})
	if err != nil {
		return nil, err
	}
	out := make([]*pb.Change, len(rows))
	for i, r := range rows {
		out[i] = &pb.Change{Id: store.Str(r, "id"), Title: store.Str(r, "title"), Reason: store.Str(r, "reason"),
			Author: store.AuthorOf(r), CreatedAt: bitemporal.Stamp(store.Str(r, "created_at")),
			UndoneBy: store.Str(r, "undone_by")}
	}
	return out, nil
}

// Undo takes a change back, all of it or nothing.
func (s *Service) Undo(ctx context.Context, sc scope.Scope, id string, by *commonv1.Author) error {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return err
	}
	r, err := st.Get(ctx, changes, id)
	if err != nil {
		return err
	}
	if r == nil {
		return fault.NotFound("There is no change %s", id)
	}
	if by := store.Str(r, "undone_by"); by != "" {
		return fault.Invalid("This was undone already, by %s", by)
	}
	refs, tax := map[string]bool{}, store.Str(r, "taxonomy_id")
	err = locked(st.Acting(ctx, kindOf(by), by.GetId(), "undo "+id, true), st, tax, func(ctx context.Context) error {
		for _, x := range slices.Backward(store.List(r, "things")) {
			m, _ := x.(map[string]any)
			if err := refsOf(ctx, st, m, refs); err != nil {
				return err
			}
			k := store.Kept{Schema: store.Str(m, "schema"), Kind: store.Str(m, "kind"), ID: store.Str(m, "id"),
				Was: store.Strings(m, "was"), Own: store.Strings(m, "own"), Gone: store.Bool(m, "gone")}
			if err := st.Restore(ctx, k, false); err != nil {
				return err
			}
			if err := refsOf(ctx, st, m, refs); err != nil {
				return err
			}
		}
		e, err := begin(ctx, st, tax, by)
		if err != nil {
			return err
		}
		if err := e.sound(); err != nil {
			return err
		}
		_, err = st.Update(ctx, changes, expr.Eq("id", id), "", store.Row{"undone_by": cmp.Or(by.GetId(), "somebody")})
		return err
	})
	if later, ok := errors.AsType[*store.MovedOn](err); ok {
		return fault.Invalid("Undo the later changes to the same subjects first: %s", later.Error())
	}
	if err != nil {
		return err
	}
	if err := s.again(ctx, st, tax, refs); err != nil {
		return err
	}
	return s.busy(ctx, st, tax, "undone "+id)
}

// refsOf adds the source that a decision about a document is for, when a thing that is put back is one.
func refsOf(ctx context.Context, st *store.Store, thing map[string]any, refs map[string]bool) error {
	if store.Str(thing, "kind") != choices.Name {
		return nil
	}
	c, err := st.Get(ctx, choices, store.Str(thing, "id"))
	if err == nil && c != nil {
		refs[store.Str(c, "source_ref")] = true
	}
	return err
}

// again files the documents of some sources anew.
func (s *Service) again(ctx context.Context, st *store.Store, id string, refs map[string]bool) error {
	if len(refs) == 0 {
		return nil
	}
	tax, err := tree(ctx, st, id)
	if err != nil {
		return err
	}
	w, err := s.worker(ctx, st, tax)
	if err != nil {
		return err
	}
	for ref := range refs {
		ds, err := s.Docs.List(ctx, documents.Query{SourceRef: ref, Current: true})
		if err != nil {
			return err
		}
		for _, d := range ds {
			if err := w.refile(ctx, []string{d.ID}); err != nil {
				return err
			}
		}
	}
	return nil
}

// unchosen forgets what people decided about a source and some subjects.
func unchosen(ctx context.Context, st *store.Store, tax, ref string, ids ...string) error {
	_, err := st.Delete(ctx, choices, of(tax, expr.In("subject_id", ids...), expr.Eq("source_ref", ref)))
	return err
}

// placed reads the subject and the document that a request names.
func (s *Service) placed(ctx context.Context, st *store.Store, m *pb.PlaceDocumentRequest) (store.Row,
	documents.Document, error) {
	var none documents.Document
	x, err := st.Get(ctx, subjects, m.GetSubjectId())
	if err != nil {
		return nil, none, err
	}
	if x == nil || store.Str(x, "taxonomy_id") != m.GetTaxonomyId() {
		return nil, none, fault.NotFound("There is no subject %s in this taxonomy", m.GetSubjectId())
	}
	ds, err := s.current(ctx, []string{m.GetDocumentId()})
	if err != nil {
		return nil, none, err
	}
	if len(ds) == 0 {
		return nil, none, fault.NotFound("There is no document %s", m.GetDocumentId())
	}
	return x, ds[0], nil
}

// Place puts a document under a subject, keeps it out, or lets argus decide again.
func (s *Service) Place(ctx context.Context, sc scope.Scope, m *pb.PlaceDocumentRequest, by *commonv1.Author) (string,
	error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return "", err
	}
	x, d, err := s.placed(ctx, st, m)
	if err != nil {
		return "", err
	}
	id, err := record(ctx, st, m.GetTaxonomyId(), "", d.ID, by, func(ctx context.Context) (string, error) {
		if err := unchosen(ctx, st, m.GetTaxonomyId(), d.SourceRef, m.GetSubjectId(),
			m.GetFromSubjectId()); err != nil {
			return "", err
		}
		if m.GetClear() {
			return "Let argus decide about " + d.Name() + " and " + store.Str(x, "label"), nil
		}
		title := "Put " + d.Name() + " under " + store.Str(x, "label")
		if m.GetOut() {
			title = "Keep " + d.Name() + " out of " + store.Str(x, "label")
		}
		choice := func(subject string, out bool) store.Row {
			return store.Row{"taxonomy_id": m.GetTaxonomyId(), "subject_id": subject, "source_ref": d.SourceRef,
				"doc_id": d.ID, "keep_out": out, "author_kind": kindOf(by), "author": by.GetId()}
		}
		rows := []store.Row{choice(m.GetSubjectId(), m.GetOut())}
		if from := m.GetFromSubjectId(); from != "" && from != m.GetSubjectId() {
			rows = append(rows, choice(from, true))
		}
		return title, st.InsertMany(ctx, choices, rows)
	})
	if err != nil {
		return "", err
	}
	tax, err := tree(ctx, st, m.GetTaxonomyId())
	if err != nil {
		return "", err
	}
	w, err := s.worker(ctx, st, tax)
	if err != nil {
		return "", err
	}
	if err := w.refile(ctx, []string{d.ID}); err != nil {
		return "", err
	}
	return id, s.busy(ctx, st, m.GetTaxonomyId(), id)
}
