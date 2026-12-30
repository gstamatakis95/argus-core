// What other domains read of a taxonomy: its tree, and which documents were filed since they last looked. A reader with
// a million documents goes on from its cursor and never reads all of them again.

package taxonomies

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies/shape"
)

// Filed is a document with its places, none when it fits nowhere.
type Filed struct {
	DocID  string
	Places []FiledPlace
}

// FiledPlace is a subject that a document is filed under. Scores tell the places of one document apart. That of a
// place a person chose is no measure of how sure it is.
type FiledPlace struct {
	Subject  string
	Score    float64
	ByPerson bool
}

// Tree reads the subjects of a taxonomy, and a version that is another one when they or their words change.
func (s *Service) Tree(ctx context.Context, sc scope.Scope, id string) (*shape.Tree, string, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, "", err
	}
	tax, err := tree(ctx, st, id)
	if err != nil {
		return nil, "", err
	}
	t, err := s.load(ctx, st, tax)
	if err != nil {
		return nil, "", err
	}
	raw, err := json.Marshal(t.Subjects)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(raw)
	return t, hex.EncodeToString(sum[:8]), nil
}

// FiledAfter reads the documents that were filed after a cursor, in the order of that, and the cursor to go on from.
// An empty cursor is the beginning. It is at the end when it returns no document. A document that is filed again
// comes again, with all its places. One that was deleted does not come, the documents say that themselves.
func (s *Service) FiledAfter(ctx context.Context, sc scope.Scope, id, after string, limit int) ([]Filed, string,
	error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, "", err
	}
	if _, err := tree(ctx, st, id); err != nil {
		return nil, "", err
	}
	at, doc, _ := strings.Cut(after, " ")
	step, err := strconv.ParseInt("0"+at, 10, 64)
	if err != nil {
		return nil, "", fault.Invalid("%q is not a cursor", after)
	}
	next := expr.Or(expr.Gt("step", step), expr.And(expr.Eq("step", step), expr.Gt("doc_id", doc)))
	size := max(limit, 1)
	for {
		rows, err := st.Rows(ctx, filings, store.Query{Where: of(id, expr.Ge("step", step), next), Limit: size + 1,
			Order: []expr.Order{expr.Asc("step"), expr.Asc("doc_id"), expr.Desc("score")}})
		if err != nil {
			return nil, "", err
		}
		out, cursor := together(rows, len(rows) > size)
		if len(out) > 0 || len(rows) <= size {
			return out, cmp.Or(cursor, after), nil
		}
		size *= 2
	}
}

// together puts the rows of each document together, and gives the cursor after the last one. When there are more rows
// the last document is left out, because some of its rows may be missing.
func together(rows []store.Row, more bool) ([]Filed, string) {
	var out []Filed
	var cursors []string
	for _, r := range rows {
		doc := store.Str(r, "doc_id")
		if len(out) == 0 || out[len(out)-1].DocID != doc {
			out = append(out, Filed{DocID: doc})
			cursors = append(cursors, strconv.FormatInt(store.Int(r, "step"), 10)+" "+doc)
		}
		if sub := store.Str(r, "subject_id"); sub != "" {
			last := &out[len(out)-1]
			last.Places = append(last.Places, FiledPlace{Subject: sub, Score: store.Float(r, "score"),
				ByPerson: store.Str(r, "found_by") == byPerson})
		}
	}
	if more {
		out, cursors = out[:len(out)-1], cursors[:len(cursors)-1]
	}
	if len(out) == 0 {
		return nil, ""
	}
	return out, cursors[len(cursors)-1]
}
