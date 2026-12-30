// Following the version log. The knowledge store's version log is its transactional outbox: every write appends
// versions in the same transaction as its rows. A refresh reads the versions that opened or closed since its cursor,
// asks the dependency map which documents they touch and rewrites those. The next cursor is taken once the writes under
// way have ended (store.Patience), so a slow transaction is never missed. When one takes too long the cursor stays and
// the index is behind until a later refresh. The schema carries a stamp, and a new stamp rebuilds the kinds that name
// its elements. Passages are the document store's to follow. The state is kept per scope: in memory, in the search
// schema's kv table when a database is given, and beside the documents when the index is shared by processes
// (ports/search.Keeper), which then take turns through a database lock.

package search

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/search"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// logPage is how many versions are read from the log at a time.
const logPage = 2000

// follower keeps an index current with the version log.
type follower struct {
	Index Index
	DB    db.DB
	mu    sync.Mutex
	state map[scope.Scope]*followState
}

// followState is where one scope's index stands, mu is held while the scope is refreshed or rebuilt.
type followState struct {
	port.State
	mu      sync.Mutex
	built   bool
	checked time.Time
	log     store.Patience
}

// newFollower makes a follower over an index, d, when set, keeps the cursor in the search schema and the lock that
// lets one process at a time write a shared index.
func newFollower(ix Index, d db.DB) *follower {
	return &follower{Index: ix, DB: d, state: map[scope.Scope]*followState{}}
}

// stateOf returns the state of a scope, creating it.
func (f *follower) stateOf(s scope.Scope) *followState {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.state[s]
	if st == nil {
		st = &followState{}
		f.state[s] = st
	}
	return st
}

// forget drops what is known of a scope, so that its next refresh starts over.
func (f *follower) forget(s scope.Scope) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.state, s)
}

// Refresh applies what changed since the last refresh. Cheap when nothing did: a new version in the log is seen
// at once (read your own writes), a change of the schema within two seconds, and with force at once.
func (f *follower) Refresh(ctx context.Context, p *Projector, force bool) (map[string]int, error) {
	s := p.X.K.Scope()
	st := f.stateOf(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.built && !force && time.Since(st.checked) < 2*time.Second {
		cur, err := cursorOf(ctx, p.X.K)
		if err != nil || cur == st.Cursor {
			return nil, err
		}
	}
	var out map[string]int
	err := f.exclusive(ctx, s, func(ctx context.Context) error {
		if err := f.load(ctx, s, p, st); err != nil {
			return err
		}
		var err error
		if !st.built {
			out, err = f.rebuild(ctx, p, st, nil)
			return err
		}
		out, err = f.apply(ctx, p, st)
		return err
	})
	return out, err
}

// apply rewrites the documents that the versions since the cursor touch.
func (f *follower) apply(ctx context.Context, p *Projector, st *followState) (_ map[string]int, err error) {
	ctx, done := telemetry.Work(ctx, "search", "follow")
	defer func() { done(err) }()
	s := p.X.K.Scope()
	st.checked = time.Now()
	before := st.State
	touched, err := f.changed(ctx, p, st)
	if err != nil {
		st.State = before
		return nil, err
	}
	out := map[string]int{}
	for kind, ids := range touched {
		n, err := f.write(ctx, p, s, kind, basic.SortedKeys(ids))
		if err != nil {
			st.State = before
			return nil, err
		}
		out[kind] = n
	}
	if st.State == before {
		return out, nil
	}
	return out, f.save(ctx, s, st)
}

// exclusive runs fn, for a shared index under a database lock of the scope, so that processes take turns writing.
func (f *follower) exclusive(ctx context.Context, s scope.Scope, fn func(ctx context.Context) error) error {
	if _, shared := f.Index.(port.Keeper); !shared || f.DB == nil {
		return fn(ctx)
	}
	return f.DB.InTx(ctx, s, func(ctx context.Context, tx db.Tx) error {
		if err := tx.Lock(ctx, "argus_index:"+s.Key(), false); err != nil {
			return err
		}
		return fn(ctx)
	})
}

// load takes over the state a shared index keeps. An index without one, or with vectors of another embedder, is
// built again.
func (f *follower) load(ctx context.Context, s scope.Scope, p *Projector, st *followState) error {
	k, shared := f.Index.(port.Keeper)
	if !shared {
		return nil
	}
	got, ok, err := k.State(ctx, s, port.KnowledgeLayer)
	if err != nil {
		return err
	}
	st.built = ok && got.Embedder == embedderName(p)
	if st.built {
		st.State = got
	}
	return nil
}

// embedderName names the projector's embedder, empty without one.
func embedderName(p *Projector) string {
	if p.Embedder == nil {
		return ""
	}
	return p.Embedder.Name()
}

// Rebuild rebuilds the named kinds (all when empty).
func (f *follower) Rebuild(ctx context.Context, p *Projector, kinds []string) (map[string]int, error) {
	s := p.X.K.Scope()
	st := f.stateOf(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	var out map[string]int
	err := f.exclusive(ctx, s, func(ctx context.Context) error {
		if err := f.load(ctx, s, p, st); err != nil {
			return err
		}
		if !st.built {
			kinds = nil
		}
		var err error
		out, err = f.rebuild(ctx, p, st, kinds)
		return err
	})
	return out, err
}

// rebuild builds kinds from the rows. The cursor is taken first, so nothing written meanwhile is missed. Building some
// kinds only leaves the cursor where it was, and so does a write under way that takes too long: what came after the old
// cursor is then applied once more. An index that was never built has no cursor to keep and waits.
func (f *follower) rebuild(ctx context.Context, p *Projector, st *followState, kinds []string) (
	_ map[string]int, err error) {
	ctx, done := telemetry.Work(ctx, "search", "rebuild")
	defer func() { done(err) }()
	some, next := len(kinds) > 0, port.State{}
	if !some {
		var err error
		if next, err = f.standing(ctx, p, st); err != nil {
			return nil, err
		}
		kinds = Kinds
	}
	out := map[string]int{}
	for _, kind := range kinds {
		docs, err := p.Build(ctx, kind, nil)
		if err != nil {
			return nil, err
		}
		if err := f.Index.Replace(ctx, p.X.K.Scope(), kind, docs); err != nil {
			return nil, err
		}
		out[kind] = len(docs)
	}
	if some {
		return out, nil
	}
	st.built, st.State, st.checked = true, next, time.Now()
	return out, f.save(ctx, p.X.K.Scope(), st)
}

// standing is the state of an index built from the rows as they are now.
func (f *follower) standing(ctx context.Context, p *Projector, was *followState) (port.State, error) {
	st := port.State{Embedder: embedderName(p), BuiltAt: bitemporal.Today()}
	var err error
	if was.built {
		st.Cursor, err = settledCursor(ctx, p.X.K, was)
	} else {
		err = was.log.Wait(ctx, p.X.K, bookmark(p.X.K, &st.Cursor))
	}
	if err != nil {
		return st, err
	}
	st.Schema, err = schemaStamp(ctx, p)
	return st, err
}

// bookmark notes the newest transaction time in the log. Once the writes under way have ended, no version that is
// committed later begins or ends at or before it.
func bookmark(k *store.Store, cur *string) func(ctx context.Context) error {
	return func(ctx context.Context) (err error) {
		*cur, err = cursorOf(ctx, k)
		return err
	}
}

// settledCursor is the bookmark to go on from: a new one, or the old one when a write under way takes too long.
func settledCursor(ctx context.Context, k *store.Store, st *followState) (string, error) {
	cur := ""
	ok, err := st.log.Settled(ctx, k, bookmark(k, &cur))
	if err != nil || !ok {
		return st.Cursor, err
	}
	return cur, nil
}

// cursorOf is the newest transaction time in the log as it is now. A slow write may still commit behind it, so it says
// whether there is something new and is no place to go on from.
func cursorOf(ctx context.Context, k *store.Store) (string, error) {
	got, err := k.Aggregate(context.WithoutCancel(ctx), store.Versions, nil, store.Agg{Fn: "max", Col: "tx_from"},
		store.Agg{Fn: "max", Col: "tx_to"})
	if err != nil {
		return "", err
	}
	cur := ""
	for _, v := range got {
		if s, ok := v.(string); ok && s > cur {
			cur = s
		}
	}
	return cur, nil
}

// touches are the ids of the documents to write again, per kind.
type touches map[string]map[string]bool

// merge adds the documents of another.
func (t touches) merge(m map[string]map[string]bool) {
	for k, ids := range m {
		if t[k] == nil {
			t[k] = map[string]bool{}
		}
		for id := range ids {
			t[k][id] = true
		}
	}
}

// changed reads the versions since the cursor, maps them to the documents they touch and moves the cursor. It waits for
// the writes under way only when the log grew, and reads nothing when they take too long.
func (f *follower) changed(ctx context.Context, p *Projector, st *followState) (touches, error) {
	out, moved := touches{}, 0
	next, err := cursorOf(ctx, p.X.K)
	if err != nil {
		return nil, err
	}
	if next != st.Cursor {
		if next, err = settledCursor(ctx, p.X.K, st); err != nil {
			return nil, err
		}
	}
	if next != st.Cursor {
		if moved, err = readLog(ctx, p, st.Cursor, next, out); err != nil {
			return nil, err
		}
		st.Cursor = next
	}
	telemetry.Count("argus.relay.versions", float64(moved), nil)
	return out, f.stamps(ctx, p, st, out.merge)
}

// readLog adds what the versions touch that began or ended after one transaction time and not after another, and counts
// them.
func readLog(ctx context.Context, p *Projector, after, upto string, out touches) (int, error) {
	opened, err := eachPage(ctx, p, out, func(last store.Row) ([]store.Row, error) {
		return p.X.K.LearnedAfter(ctx, store.MarkOf(last), "", justAfter(after), justAfter(upto), logPage)
	})
	if err != nil || after == "" {
		return opened, err
	}
	closed, err := eachPage(ctx, p, out, func(last store.Row) ([]store.Row, error) {
		where := []expr.Expr{expr.Le("tx_from", after), expr.Gt("tx_to", after), expr.Le("tx_to", upto)}
		if last != nil {
			to := store.Str(last, "tx_to")
			where = append(where, expr.Ge("tx_to", to), expr.Or(expr.Gt("tx_to", to),
				expr.Gt("vid", store.Str(last, "vid"))))
		}
		return p.X.K.RawRows(ctx, store.Versions, store.Query{Where: expr.And(where...),
			Order: []expr.Order{expr.Asc("tx_to"), expr.Asc("vid")}, Limit: logPage})
	})
	return opened + closed, err
}

// justAfter is the next transaction time that there can be, empty for none.
func justAfter(at string) string {
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return ""
	}
	return bitemporal.Micros(t.Add(time.Microsecond))
}

// eachPage reads versions page by page, next gets the last row of the page before it, and adds what they touch.
func eachPage(ctx context.Context, p *Projector, out touches, next func(last store.Row) ([]store.Row, error)) (int,
	error) {
	n, last := 0, store.Row(nil)
	for {
		vs, err := next(last)
		if err != nil {
			return n, err
		}
		for _, v := range vs {
			data := store.Map(v, "data")
			if data == nil {
				data = map[string]any{"id": store.Str(v, "id")}
			}
			got, err := p.Affected(ctx, store.Str(v, "kind"), data, nil)
			if err != nil {
				return n, err
			}
			out.merge(got)
		}
		n += len(vs)
		if len(vs) < logPage {
			return n, nil
		}
		last = vs[len(vs)-1]
	}
}

// stamps adds the kinds that carry labels of the ontology when it moved.
func (f *follower) stamps(ctx context.Context, p *Projector, st *followState,
	merge func(map[string]map[string]bool)) error {
	sch, err := schemaStamp(ctx, p)
	if err != nil || sch == st.Schema {
		return err
	}
	st.Schema = sch
	for _, k := range Kinds {
		merge(map[string]map[string]bool{k: {"*": true}})
	}
	return nil
}

// schemaStamp is the version of the ontology.
func schemaStamp(ctx context.Context, p *Projector) (string, error) {
	o, err := p.X.Registry.Schema(ctx)
	if err != nil {
		return "", err
	}
	return o.Version() + "/" + strconv.Itoa(len(o.Classes())) + "/" + strconv.Itoa(len(o.Properties())), nil
}

// write rebuilds named documents of one kind ("*" for all of them) and removes those whose row is gone.
func (f *follower) write(ctx context.Context, p *Projector, s scope.Scope, kind string, ids []string) (int, error) {
	if len(ids) > 0 && ids[0] == "*" {
		docs, err := p.Build(ctx, kind, nil)
		if err != nil {
			return 0, err
		}
		return len(docs), f.Index.Replace(ctx, s, kind, docs)
	}
	docs, err := p.Build(ctx, kind, ids)
	if err != nil {
		return 0, err
	}
	keep := map[string]bool{}
	for _, d := range docs {
		keep[d.Str("id")] = true
	}
	var gone []string
	for _, id := range ids {
		if !keep[id] {
			gone = append(gone, id)
		}
	}
	if err := f.Index.Remove(ctx, s, kind, gone); err != nil {
		return 0, err
	}
	return len(docs), f.Index.Put(ctx, s, kind, docs)
}

// save keeps a scope's state: beside the documents of a shared index, and the cursor in the search schema. It keeps
// none for a visit to a scope that nobody made.
func (f *follower) save(ctx context.Context, s scope.Scope, st *followState) error {
	if scope.Visiting(ctx) {
		return nil
	}
	if k, shared := f.Index.(port.Keeper); shared {
		if err := k.Keep(ctx, s, port.KnowledgeLayer, st.State); err != nil {
			return err
		}
	}
	if f.DB == nil {
		return nil
	}
	return f.DB.InTx(ctx, s, func(ctx context.Context, tx db.Tx) error {
		at := map[string]any{"cursor": st.Cursor, "built_at": st.BuiltAt, "engine": f.Index.Name()}
		row := db.Row{"key": stateKey, "value": at}
		if n, err := tx.InsertNew(ctx, kv, kv.Names(), []db.Row{row}); err != nil || n == 1 {
			return err
		}
		_, err := tx.Set(ctx, kv, expr.Eq("key", stateKey), db.Row{"value": at})
		return err
	})
}

// Lag is how long the oldest version the index has not applied has waited, in seconds: 0 when it has all of them, -1
// before the first build.
func (f *follower) Lag(ctx context.Context, p *Projector) (float64, error) {
	st := f.stateOf(p.X.K.Scope())
	st.mu.Lock()
	built, cur := st.built, st.Cursor
	st.mu.Unlock()
	if !built {
		return -1, nil
	}
	newest, err := cursorOf(ctx, p.X.K)
	if err != nil || newest == "" || cur == "" || newest <= cur {
		return 0, err
	}
	since, err := waiting(ctx, p.X.K, cur)
	if err != nil || since == "" {
		return 0, err
	}
	at, err := time.Parse("2006-01-02T15:04:05.999999-07:00", since)
	if err != nil {
		return 0, nil
	}
	return max(0, time.Since(at).Seconds()), nil
}

// waiting is when the first version after a cursor opened or closed, "" when there is none.
func waiting(ctx context.Context, k *store.Store, cur string) (string, error) {
	first := ""
	for _, col := range []string{"tx_from", "tx_to"} {
		got, err := k.Aggregate(context.WithoutCancel(ctx), store.Versions, expr.Gt(col, cur),
			store.Agg{Fn: "min", Col: col})
		if err != nil {
			return "", err
		}
		if s, ok := got[0].(string); ok && s != "" && (first == "" || s < first) {
			first = s
		}
	}
	return first, nil
}
