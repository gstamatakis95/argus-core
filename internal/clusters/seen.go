// How far a pin is current. The job that follows changes notes for each pin up to which step of the documents and which
// place in the history of the graph it has looked. The next one looks at the documents that changed since, and reads
// all documents of a pin only when it is new, when somebody changed it, or when too much changed to tell it one by one.

package clusters

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// mostTold is how many changed documents a job looks at one by one. With more it reads all documents of a pin.
const mostTold = 20_000

// seen is how far a pin is current.
type seen struct {
	Epoch string `json:"epoch"` // of the documents
	Step  int64  `json:"step"`
	Graph string `json:"graph"` // the place in the history of the graph
}

// seenOf reads how far a pin is current, nil when all its documents are to be looked at.
func seenOf(pin store.Row) *seen {
	var out seen
	if json.Unmarshal([]byte(store.Str(pin, "seen")), &out) != nil || out.Epoch == "" || out.Graph == "" {
		return nil
	}
	return &out
}

// disturb changes a pin, and has the next job look at all of its documents, also when one is at it now.
func disturb(ctx context.Context, st *store.Store, pin string, vals store.Row) error {
	vals["seen"] = "changed " + strconv.FormatInt(time.Now().UnixNano(), 10)
	_, err := st.Update(ctx, pins, expr.Eq("id", pin), "", vals)
	return err
}

// news is what a job has to look at for a pin.
type news struct {
	now  seen            // what the pin is current with after that
	all  bool            // every document of the pin
	docs map[string]bool // else these, whether they are of the pin or not
	ids  []string        // the same in order
}

// about tells whether a document is to be looked at.
func (n *news) about(doc string) bool { return n.all || n.docs[doc] }

// news finds out what changed since a pin was looked at. Pins that were looked at together have the same news.
func (w *following) news(ctx context.Context, pin store.Row) (*news, error) {
	was := seenOf(pin)
	key := seen{}
	if was != nil {
		key = *was
	}
	if n := w.told[key]; n != nil {
		return n, nil
	}
	x, err := stateOf(ctx, w.st)
	if err != nil {
		return nil, err
	}
	if x == nil {
		x = &state{}
	}
	touched, now, all, err := w.s.Graph.Touched(ctx, key.Graph, mostTold)
	if err != nil {
		return nil, err
	}
	n := &news{now: seen{Epoch: x.epoch, Step: x.step, Graph: now}, docs: map[string]bool{},
		all: all || was == nil || was.Epoch != x.epoch}
	if !n.all {
		rows, err := w.st.Rows(ctx, places, store.Query{Where: expr.And(expr.Gt("step", was.Step),
			expr.Le("step", x.step)), Cols: []string{"id"}, Limit: mostTold + 1})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			n.docs[store.Str(r, "id")] = true
		}
		for _, d := range touched {
			n.docs[d] = true
		}
		n.ids, n.all = sortedKeys(n.docs), len(n.docs) > mostTold
	}
	if w.told == nil {
		w.told = map[seen]*news{}
	}
	w.told[key] = n
	return n, nil
}

// noted writes that a pin is current, unless somebody changed it meanwhile.
func (w *following) noted(ctx context.Context, pin store.Row, now seen) error {
	raw, err := json.Marshal(now)
	if err != nil || string(raw) == store.Str(pin, "seen") {
		return err
	}
	_, err = w.st.Update(ctx, pins, expr.And(expr.Eq("id", store.Str(pin, "id")),
		expr.Eq("seen", store.Str(pin, "seen"))), "", store.Row{"seen": string(raw)})
	return err
}

// rowsOf reads the members of a pin that a job has to look at, those that somebody took out with them.
func (w *following) rowsOf(ctx context.Context, pin string, n *news) ([]store.Row, error) {
	of, cols := expr.Eq("pin_id", pin), []string{"doc_id", "left_out"}
	if n.all {
		return w.st.Rows(ctx, members, store.Query{Where: of, Cols: cols, Order: []expr.Order{expr.Asc("doc_id")}})
	}
	var out []store.Row
	for some := range slices.Chunk(n.ids, pageSize) {
		got, err := w.st.Rows(ctx, members, store.Query{Where: expr.And(of, expr.In("doc_id", some...)), Cols: cols,
			Order: []expr.Order{expr.Asc("doc_id")}})
		if err != nil {
			return nil, err
		}
		out = append(out, got...)
	}
	return out, nil
}

// keptIn are the documents of rows that nobody took out.
func keptIn(rows []store.Row) []string {
	var out []string
	for _, r := range rows {
		if !store.Bool(r, "left_out") {
			out = append(out, store.Str(r, "doc_id"))
		}
	}
	return out
}
