// What changed since an agent last looked: facts, entities, classes and properties, what became of its suggestions, and
// what waits for a person, in one answer. When the agent last looked is kept under its name.

package core

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
)

const (
	// newsTool is the tool that says what changed.
	newsTool = "what_changed"
	// lookKey is where the last look of an agent is kept, before its name.
	lookKey = "agent-look:"
	// firstLook is how far back an agent looks that was never here.
	firstLook = 7 * 24 * time.Hour
	// maxAgent is the length of the longest name of an agent.
	maxAgent = 200
	// newsRows is how many versions of a kind are read, newest first, and newsShown how many things of it are listed.
	newsRows, newsShown = 5000, 10
)

// newsOf are the kinds of thing that news are about, each with the name people know it by.
var newsOf = []struct{ kind, name string }{{"assertions", "facts"}, {"entities", "entities"}, {"class", "classes"},
	{"property", "properties"}}

// over are the states of a fact, entity, class or property that no longer counts.
var over = []string{"superseded", "retracted", "rejected", "deprecated", "merged", "deleted"}

// News is what changed from one instant to another.
type News struct {
	Since       string           `json:"since"`
	Until       string           `json:"until"`
	Note        string           `json:"note,omitempty"`
	Changed     map[string]*Kind `json:"changed"`
	Suggestions []map[string]any `json:"your_suggestions,omitempty"`
	Waiting     map[string]int   `json:"waiting_for_a_person"`
}

// Kind is what changed among the things of one kind. Each thing counts once, by where it ended up.
type Kind struct {
	New     int    `json:"new"`
	Changed int    `json:"changed"`
	Ended   int    `json:"ended"`
	More    bool   `json:"there_is_more,omitempty"`
	Latest  []Item `json:"latest"`
}

// Item is one thing that changed.
type Item struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	How   string `json:"how"`
	When  string `json:"when"`
	By    string `json:"by,omitempty"`
}

// agentKey is the context key of the name an agent signed in with.
type agentKey struct{}

// WithAgent is a context that knows under which name an agent signed in, empty when it did not.
func WithAgent(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, agentKey{}, name)
}

// newsArgs are the arguments of what_changed that ask for news.
type newsArgs struct {
	Agent string `json:"agent"`
	Since string `json:"since"`
}

// asksForNews tells whether a call of what_changed names no window, so that it is about the last look.
func asksForNews(raw []byte) (newsArgs, bool) {
	in := struct {
		newsArgs
		TxFrom string `json:"tx_from"`
		TxTo   string `json:"tx_to"`
	}{}
	if len(raw) > 0 && json.Unmarshal(raw, &in) != nil {
		return newsArgs{}, false
	}
	return in.newsArgs, in.TxFrom == "" && in.TxTo == ""
}

// news answers what_changed without a window. An agent with a name starts where it left off, unless it says since when.
func (d *Domains) news(ctx context.Context, in newsArgs) (any, error) {
	ctx = store.Live(ctx)
	r, err := d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	name := in.Agent
	if s, _ := ctx.Value(agentKey{}).(string); s != "" {
		name = s
	}
	name = strings.TrimSpace(name)
	if len(name) > maxAgent {
		return map[string]any{"error": "keep your name short, the same one each time"}, nil
	}
	n := &News{Changed: map[string]*Kind{}, Waiting: map[string]int{}}
	if n.Since, err = bitemporal.NormTime(in.Since); err != nil {
		return map[string]any{"error": "since must be an ISO-8601 date or instant, such as 2026-03-31T09:00:00Z"}, nil
	}
	if n.Since == "" {
		if n.Since, n.Note, err = lastLook(ctx, r.Store(), name); err != nil {
			return nil, err
		}
	}
	settled, err := d.settle(ctx, n)
	if err != nil {
		return nil, err
	}
	if err := d.fill(ctx, n, r, name); err != nil {
		return nil, err
	}
	if name != "" && settled && in.Since == "" {
		err = r.Store().KVSet(ctx, lookKey+name, n.Until)
	}
	return n, err
}

// lastLook is when an agent last looked, and a note when argus does not know.
func lastLook(ctx context.Context, st *store.Store, name string) (string, string, error) {
	first, err := bitemporal.NormTime(time.Now().UTC().Add(-firstLook).Format(time.RFC3339))
	if err != nil {
		return "", "", err
	}
	if name == "" {
		return first, "Give your name as agent, the same one each time, to start from your last look. These are the " +
			"last seven days.", nil
	}
	v, err := st.KVGet(ctx, lookKey+name, nil)
	if s, _ := v.(string); s != "" || err != nil {
		return s, "", err
	}
	return first, "This is your first look, so these are the last seven days.", nil
}

// settle sets the end of the news, once no write from before it is under way. When one takes too long the answer is
// what there is, and the look does not count: the next one starts at the same place.
func (d *Domains) settle(ctx context.Context, n *News) (bool, error) {
	n.Until = store.Now()
	settled := true
	for _, st := range []*store.Store{d.RegStore, d.Knowledge.Store(), d.Review.Store()} {
		b, err := st.For(ctx, scope.Of(ctx))
		if err != nil {
			return false, err
		}
		ok, err := (&store.Patience{}).Settled(ctx, b, func(context.Context) error { return nil })
		if err != nil {
			return false, err
		}
		settled = settled && ok
	}
	return settled, nil
}

// fill reads the news.
func (d *Domains) fill(ctx context.Context, n *News, r *review.Review, name string) error {
	a, err := d.Asker(ctx)
	if err != nil {
		return err
	}
	label, err := a.Labeller(ctx, nil)
	if err != nil {
		return err
	}
	for _, k := range newsOf {
		st := d.Knowledge.Store()
		if k.kind == "class" || k.kind == "property" {
			st = d.RegStore
		}
		if st, err = st.For(ctx, scope.Of(ctx)); err != nil {
			return err
		}
		if n.Changed[k.name], err = kindNews(ctx, st, k.kind, n, label); err != nil {
			return err
		}
	}
	return errors.Join(suggested(ctx, r.Store(), n, name), waiting(ctx, r.Store(), n))
}

// kindNews reads what changed among the things of one kind: versions that began, and things whose last version ended.
func kindNews(ctx context.Context, st *store.Store, kind string, n *News,
	label func(kind string, data map[string]any) string) (*Kind, error) {
	out := &Kind{Latest: []Item{}}
	within := func(col string) expr.Expr {
		return expr.And(expr.Eq("kind", kind), expr.Ge(col, n.Since), expr.Lt(col, n.Until))
	}
	began, err := st.RawRows(ctx, store.Versions, store.Query{Where: within("tx_from"), Limit: newsRows,
		Order: []expr.Order{expr.Desc("tx_from"), expr.Desc("vid")}})
	if err != nil {
		return nil, err
	}
	ended, err := st.RawRows(ctx, store.Versions, store.Query{Where: within("tx_to"), Limit: newsRows,
		Order: []expr.Order{expr.Desc("tx_to"), expr.Desc("vid")}})
	if err != nil {
		return nil, err
	}
	out.More = len(began) == newsRows || len(ended) == newsRows
	open, err := openIDs(ctx, st, kind, ended)
	if err != nil {
		return nil, err
	}
	items, latest := itemsOf(slices.Concat(began, ended), n, open)
	for _, it := range items {
		out.count(it.How)
		if len(out.Latest) < newsShown {
			it.Label = label(kind, store.Map(latest[it.ID], "data"))
			out.Latest = append(out.Latest, *it)
		}
	}
	return out, nil
}

// itemsOf makes one item of all versions of a thing, newest first, and returns the newest version of each.
func itemsOf(vs []store.Row, n *News, open map[string]bool) ([]*Item, map[string]store.Row) {
	things, latest := map[string]*Item{}, map[string]store.Row{}
	var out []*Item
	for _, v := range vs {
		id := store.Str(v, "id")
		it := things[id]
		if it == nil {
			it = itemOf(v, open[id])
			things[id], latest[id] = it, v
			out = append(out, it)
		}
		if it.How == "changed" && !loose.Present(v["prev_vid"]) && inWindow(v, n) {
			it.How = "new"
		}
	}
	slices.SortStableFunc(out, func(a, b *Item) int { return strings.Compare(b.When, a.When) })
	return out, latest
}

// itemOf is a thing by its newest version. One without an open version is gone.
func itemOf(v store.Row, open bool) *Item {
	it := &Item{ID: store.Str(v, "id"), How: "changed", When: store.Str(v, "tx_from"), By: store.Str(v, "author")}
	if slices.Contains(over, store.Str(store.Map(v, "data"), "status")) {
		it.How = "ended"
	}
	if to := store.Str(v, "tx_to"); to != "" && !open {
		it.How, it.When, it.By = "ended", to, ""
	}
	return it
}

// inWindow tells whether a version began within the news.
func inWindow(v store.Row, n *News) bool {
	from := store.Str(v, "tx_from")
	return from >= n.Since && from < n.Until
}

// count adds one thing.
func (k *Kind) count(how string) {
	switch how {
	case "new":
		k.New++
	case "ended":
		k.Ended++
	default:
		k.Changed++
	}
}

// openIDs are the things of some versions that still have an open one.
func openIDs(ctx context.Context, st *store.Store, kind string, vs []store.Row) (map[string]bool, error) {
	out := map[string]bool{}
	var ids []string
	for _, v := range vs {
		ids = append(ids, store.Str(v, "id"))
	}
	slices.Sort(ids)
	for part := range slices.Chunk(slices.Compact(ids), 500) {
		rows, err := st.RawRows(ctx, store.Versions, store.Query{Where: expr.And(expr.Eq("kind", kind),
			expr.IsNull("tx_to"), expr.In("id", part...))})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[store.Str(r, "id")] = true
		}
	}
	return out, nil
}

// suggested adds what people decided about the suggestions of the agent.
func suggested(ctx context.Context, st *store.Store, n *News, name string) error {
	if name == "" {
		return nil
	}
	rows, err := st.Rows(ctx, review.Suggestions, store.Query{Where: expr.And(expr.Eq("agent", name),
		expr.Ge("decided_at", n.Since), expr.Lt("decided_at", n.Until)), Order: []expr.Order{expr.Desc("decided_at")},
		Limit: 2 * newsShown})
	for _, s := range rows {
		n.Suggestions = append(n.Suggestions, map[string]any{"id": s["id"], "kind": s["kind"], "status": s["status"],
			"note": s["note"], "fact_id": s["fact_id"], "result_id": s["result_id"]})
	}
	return err
}

// waiting counts what waits for a person.
func waiting(ctx context.Context, st *store.Store, n *News) error {
	for name, t := range map[string]*store.Table{"review_items": review.Items, "suggestions": review.Suggestions,
		"proposals": review.Proposals} {
		c, err := st.Count(ctx, t, review.InState(review.StateOpen))
		if err != nil {
			return err
		}
		n.Waiting[name] = c
	}
	return nil
}
