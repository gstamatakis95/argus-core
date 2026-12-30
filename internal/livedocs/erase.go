// What happens to the words of documents when a source is deleted. What rested only on it leaves the current text at
// once. When the source is purged, the sections that quoted it lose their words in every version too, and its words
// leave the marks and reasons that are kept to compare the sections with their sources.

package livedocs

import (
	"context"
	"slices"

	"google.golang.org/protobuf/proto"

	askv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ask/v1"
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/livedocs/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// docsOf are the documents that a section quotes.
func docsOf(x *pb.Section) []any {
	out := []any{}
	for _, s := range x.Sources {
		for _, q := range s.Quotes {
			if !slices.Contains(out, any(q.DocId)) {
				out = append(out, q.DocId)
			}
		}
	}
	return out
}

// strip takes the deleted sources out of a section, with the statements that rest on them, and tells whether there
// were any. Sources that other documents carry too only lose the quote.
func strip(x *pb.Section, gone map[string]bool) bool {
	without := map[int32]bool{}
	found := false
	x.Sources = slices.DeleteFunc(x.Sources, func(s *pb.Source) bool {
		had := len(s.Quotes)
		s.Quotes = slices.DeleteFunc(s.Quotes, func(q *pb.Quote) bool { return gone[q.DocId] })
		found = found || len(s.Quotes) < had
		if had > 0 && len(s.Quotes) == 0 {
			without[s.N] = true
		}
		return without[s.N]
	})
	x.Statements = slices.DeleteFunc(x.Statements, func(s *askv1.Statement) bool {
		return slices.ContainsFunc(s.Citations, func(n int32) bool { return without[n] })
	})
	if len(without) > 0 {
		x.Note = "A part of this section left with a source that was deleted."
	}
	return found
}

// Gone settles the deletion of sources in a scope, and remembers them for the sections that are being written.
func (s *Service) Gone(ctx context.Context, sc scope.Scope, docs []string, purged bool) error {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil || len(docs) == 0 {
		return err
	}
	gone := map[string]bool{}
	for _, d := range docs {
		gone[d] = true
	}
	if err := st.Exclusive(acting(ctx, st, argus, "a source was deleted"), lock, func(ctx context.Context) error {
		if _, err := st.Delete(ctx, removed, expr.In("id", docs...)); err != nil {
			return err
		}
		rows := make([]store.Row, 0, len(gone))
		for d := range gone {
			rows = append(rows, store.Row{"id": d})
		}
		if err := st.InsertMany(ctx, removed, rows); err != nil {
			return err
		}
		if purged {
			if err := eraseStates(ctx, st, gone); err != nil {
				return err
			}
		}
		return stripAll(ctx, st, gone)
	}); err != nil || !purged {
		return err
	}
	return erasePast(ctx, st, gone)
}

// stripAll takes deleted sources out of every current text.
func stripAll(ctx context.Context, st *store.Store, gone map[string]bool) error {
	rows, err := st.Rows(ctx, texts, store.Query{})
	if err != nil {
		return err
	}
	for _, r := range rows {
		t, err := textOf(r)
		if err != nil {
			return err
		}
		found := false
		for _, x := range t.Sections {
			found = strip(x, gone) || found
		}
		if !found {
			continue
		}
		t.RefreshId = ""
		if err := keepText(ctx, st, store.Str(r, "id"), t); err != nil {
			return err
		}
	}
	return nil
}

// purgedText stands for the words of a source that were erased.
const purgedText = "a source that was deleted"

// rests tells whether words may come from deleted documents only. Those whose documents are not known may.
func rests(docs []string, gone map[string]bool) bool {
	return !slices.ContainsFunc(docs, func(d string) bool { return !gone[d] })
}

// forget takes the words out of a mark that rests on deleted documents. What was made from facts names only some of the
// documents behind it, so it always loses its words.
func (m *Mark) forget(gone map[string]bool) {
	if m.made() || rests(m.Docs, gone) {
		m.Text = purgedText
	}
}

// eraseStates takes the words of purged sources out of what is kept about the sections: the sources they cite and the
// reasons why they are out of date. That a source is gone still shows.
func eraseStates(ctx context.Context, st *store.Store, gone map[string]bool) error {
	rows, err := st.Rows(ctx, states, store.Query{})
	if err != nil {
		return err
	}
	for _, r := range rows {
		bases, err := basesOf(r)
		if err != nil {
			return err
		}
		for _, b := range bases {
			for i := range b.Cited {
				b.Cited[i].forget(gone)
			}
		}
		reasons := store.List(r, "reasons")
		for _, v := range reasons {
			x, _ := v.(map[string]any)
			m := Mark{Kind: store.Str(x, "kind"), Docs: store.Strings(x, "docs")}
			if m.forget(gone); m.Text != "" {
				x["text"] = m.Text
			}
		}
		if _, err := st.Update(ctx, states, expr.Eq("id", store.Str(r, "id")), "", store.Row{
			"sections": store.Normalize(bases), "reasons": reasons}); err != nil {
			return err
		}
	}
	return nil
}

// erasePast takes the words out of the sections of earlier versions that quote purged sources.
func erasePast(ctx context.Context, st *store.Store, gone map[string]bool) error {
	var broken error
	_, err := st.Redact(ctx, expr.Eq("kind", texts.Name), func(_ string, data map[string]any) (map[string]any,
		[]string) {
		t := &pb.Text{}
		if err := store.FromJSON(data["body"], t); err != nil {
			broken = err
			return data, nil
		}
		found := false
		for i, x := range t.Sections {
			if !strip(proto.CloneOf(x), gone) {
				continue
			}
			found = true
			t.Sections[i] = &pb.Section{Id: x.Id, Title: x.Title, Writer: x.Writer, Model: x.Model,
				WrittenAt: x.WrittenAt, Erased: true, OwnWords: x.OwnWords, By: x.By}
		}
		if found {
			body, err := store.ToJSON(t)
			if err != nil {
				broken = err
				return data, nil
			}
			data["body"] = body
		}
		return data, nil
	})
	if err == nil {
		err = broken
	}
	return err
}

// Returned forgets that sources were deleted, because they are there again.
func (s *Service) Returned(ctx context.Context, sc scope.Scope, docs []string) error {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil || len(docs) == 0 {
		return err
	}
	_, err = st.Delete(ctx, removed, expr.In("id", docs...))
	return err
}
