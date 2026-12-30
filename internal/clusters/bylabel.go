// The labels that a language model gave documents as groups. A label that was put under another one when they were
// tidied is the level below it. What was not read yet is a group of its own, so that the numbers add up while a model
// is reading.

package clusters

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

const (
	waiting    = "waiting" // the group of the documents that were not read yet
	seqsAtOnce = 20        // writes of a labelling that are read at once
)

var newestFirst = []expr.Order{expr.Desc("created_at"), expr.Asc("id")}

// ByLabel groups documents by the labels of a labelling.
type ByLabel struct{ Of *Service }

// By is the label.
func (ByLabel) By() pb.By { return pb.By_BY_LABEL }

// titled is what a labelling is called.
func titled(r store.Row) string {
	if c := store.Str(r, "criterion"); c != "" {
		return c
	}
	return "What they are about"
}

// Choices are the labellings, the newest first.
func (b ByLabel) Choices(ctx context.Context) ([]*pb.Choice, error) {
	ctx, st, err := b.Of.Home.In(ctx, scope.Of(ctx))
	if err != nil {
		return nil, err
	}
	rows, err := st.Rows(ctx, labellings, store.Query{Order: newestFirst})
	if err != nil {
		return nil, err
	}
	out := make([]*pb.Choice, len(rows))
	for i, r := range rows {
		t, err := treeOf(ctx, st, r)
		if err != nil {
			return nil, err
		}
		read, left := float64(store.Int(r, "texts")), float64(store.Int(r, "left_over"))
		out[i] = &pb.Choice{Of: store.Str(r, "id"), Name: titled(r), About: "Labels from a language model", Levels: 1,
			Share: read / max(1, read+left)}
		for _, g := range t.Groups[1:] {
			if g.Parent == "" {
				out[i].Groups++
			} else {
				out[i].Levels = 2
			}
		}
	}
	return out, nil
}

// Tree reads the labels.
func (b ByLabel) Tree(ctx context.Context, of string) (*Tree, error) {
	ctx, st, r, err := b.read(ctx, of)
	if err != nil {
		return nil, err
	}
	return treeOf(ctx, st, r)
}

// read is the row of a labelling, with its store.
func (b ByLabel) read(ctx context.Context, of string) (context.Context, *store.Store, store.Row, error) {
	ctx, st, err := b.Of.Home.In(ctx, scope.Of(ctx))
	if err != nil {
		return ctx, nil, nil, err
	}
	r, err := st.Get(ctx, labellings, of)
	if err == nil && r == nil {
		err = fault.NotFound("there is no labelling %q. ListClusterSources names them", of)
	}
	return ctx, st, r, err
}

// treeOf is the tree of a labelling. Its first group is for what was not read yet.
func treeOf(ctx context.Context, st *store.Store, r store.Row) (*Tree, error) {
	rows, err := st.Rows(ctx, tags, store.Query{Where: expr.Eq("labelling", store.Str(r, "id")),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	under := 0
	out := &Tree{Name: titled(r), Groups: []Label{{ID: waiting, Name: "Not labelled yet"}}}
	for _, l := range rows {
		out.Groups = append(out.Groups, Label{ID: store.Str(l, "id"), Parent: store.Str(l, "parent"),
			Name: store.Str(l, "name"), About: store.Str(l, "about")})
		if store.Str(l, "parent") != "" {
			under++
		}
	}
	out.Version = fmt.Sprintf("%d %d %d", len(rows), under, store.Int(r, "seq"))
	return out, nil
}

// labelCursor is how far somebody read a labelling: the documents up to a step and an id, and its writes up to a
// number.
type labelCursor struct {
	step int64
	id   string
	seq  int64
}

// cursorOf reads a cursor. A new one starts before the first document and at the last write, because the documents are
// read with the labels they have by now.
func cursorOf(s string, seq int64) labelCursor {
	parts := strings.SplitN(s, " ", 3)
	if len(parts) < 3 {
		return labelCursor{step: -1, seq: seq}
	}
	step, err := strconv.ParseInt(parts[0], 10, 64)
	was, wrong := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || wrong != nil {
		return labelCursor{step: -1, seq: seq}
	}
	return labelCursor{step: step, seq: was, id: parts[2]}
}

// String writes it.
func (c labelCursor) String() string {
	return strconv.FormatInt(c.step, 10) + " " + strconv.FormatInt(c.seq, 10) + " " + c.id
}

// Changed reads documents that are new or have another wording first, and those that were labelled after that.
func (b ByLabel) Changed(ctx context.Context, of, after string, limit int) ([]Labelled, string, bool, error) {
	ctx, st, r, err := b.read(ctx, of)
	if err != nil {
		return nil, "", false, err
	}
	c, last, each := cursorOf(after, store.Int(r, "seq")), store.Int(r, "seq"), store.Bool(r, "each")
	rows, err := st.Rows(ctx, places, store.Query{Where: rowsAfter(c.step, c.id),
		Order: []expr.Order{expr.Asc("step"), expr.Asc("id")}, Limit: limit})
	if err != nil {
		return nil, "", false, err
	}
	if len(rows) > 0 {
		end := rows[len(rows)-1]
		c.step, c.id = store.Int(end, "step"), store.Str(end, "id")
	} else if c.seq < last {
		if rows, err = labelledSince(ctx, st, of, each, c.seq); err != nil {
			return nil, "", false, err
		}
		c.seq = min(last, c.seq+seqsAtOnce)
	} else {
		return nil, c.String(), false, nil
	}
	out, err := withLabels(ctx, st, of, each, rows)
	return out, c.String(), true, err
}

// labelledSince are the places of the documents whose texts were labelled in the next writes.
func labelledSince(ctx context.Context, st *store.Store, of string, each bool, seq int64) ([]store.Row, error) {
	some, err := st.Rows(ctx, tagged, store.Query{Where: expr.And(expr.Eq("labelling", of), expr.Gt("seq", seq),
		expr.Le("seq", seq+seqsAtOnce)), Cols: []string{"text"}})
	if err != nil || len(some) == 0 {
		return nil, err
	}
	texts := make([]string, len(some))
	for i, r := range some {
		texts[i] = store.Str(r, "text")
	}
	return st.Rows(ctx, places, store.Query{Where: expr.In(textColumn(each), texts...)})
}

// textColumn is what of a document its label goes by.
func textColumn(each bool) string {
	if each {
		return "id"
	}
	return "wording"
}

// taggedID is the id of the row with the label of a text.
func taggedID(labelling, text string) string { return labelling + " " + text }

// withLabels reads the labels of documents.
func withLabels(ctx context.Context, st *store.Store, of string, each bool, rows []store.Row) ([]Labelled, error) {
	need := map[string]bool{}
	for _, r := range rows {
		need[taggedID(of, store.Str(r, textColumn(each)))] = true
	}
	have, err := st.Rows(ctx, tagged, store.Query{Where: expr.In("id", sortedKeys(need)...)})
	if err != nil {
		return nil, err
	}
	label := make(map[string]string, len(have))
	for _, r := range have {
		label[store.Str(r, "id")] = store.Str(r, "label")
	}
	out := make([]Labelled, len(rows))
	for i, r := range rows {
		l, ok := label[taggedID(of, store.Str(r, textColumn(each)))]
		if !ok {
			l = waiting
		}
		out[i] = Labelled{Doc: store.Str(r, "id"), Label: l}
	}
	return out, nil
}
