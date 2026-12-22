// Following the version log (the port of Python's search/follow.py). The knowledge store's version log is its
// transactional outbox: every write appends versions in the same transaction as its rows. A refresh reads the
// versions that opened or closed since its cursor (re-reading a few seconds behind it, so a slow transaction is
// never missed), asks the dependency map which documents they touch and rewrites those. The schema carries a stamp, and
// a new stamp rebuilds the kinds that name its elements. Passages are the document store's to follow. The state is
// kept per scope: in memory, in the search schema's index_state table when a database is given, and beside the
// documents when the index is shared by processes (ports/search.Keeper), which then take turns through a database lock.

package search

import (
	"context"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/db"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	port "github.com/gstamatakis95/argus-core/ports/search"
	"github.com/gstamatakis95/argus-core/ports/telemetry"
)

// overlap is how far behind the cursor versions are re-read.
const overlap = 5 * time.Second

// indexState is the table of cursors, one row per scope.
var indexState = &db.Table{Name: "index_state", Unique: [][]string{{"tenant", "namespace"}}, Columns: []db.Column{
	{Name: "cursor"}, {Name: "built_at", Type: db.Stamp}, {Name: "engine"}}}

// Follower keeps an index current with the version log.
type Follower struct {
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
	seen    map[string]string
	checked time.Time
}

// NewFollower makes a follower over an index, d, when set, keeps the cursor in the search schema and the lock that
// lets one process at a time write a shared index.
func NewFollower(ix Index, d db.DB) *Follower {
	return &Follower{Index: ix, DB: d, state: map[scope.Scope]*followState{}}
}

// stateOf returns the state of a scope, creating it.
func (f *Follower) stateOf(s scope.Scope) *followState {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.state[s]
	if st == nil {
		st = &followState{seen: map[string]string{}}
		f.state[s] = st
	}
	return st
}

// forget drops what is known of a scope, so that its next refresh starts over.
func (f *Follower) forget(s scope.Scope) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.state, s)
}

// Refresh applies what changed since the last refresh. Cheap when nothing did: a new version in the log is seen
// at once (read your own writes), a change of the schema within two seconds, and with force at once.
func (f *Follower) Refresh(ctx context.Context, p *Projector, force bool) (map[string]int, error) {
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
func (f *Follower) apply(ctx context.Context, p *Projector, st *followState) (map[string]int, error) {
	s := p.X.K.Scope()
	st.checked = time.Now()
	before := st.State
	touched, err := f.changed(ctx, p, st)
	if err != nil {
		st.State, st.seen = before, map[string]string{}
		return nil, err
	}
	out := map[string]int{}
	for kind, ids := range touched {
		n, err := f.write(ctx, p, s, kind, keys(ids))
		if err != nil {
			st.State, st.seen = before, map[string]string{}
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
func (f *Follower) exclusive(ctx context.Context, s scope.Scope, fn func(ctx context.Context) error) error {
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
func (f *Follower) load(ctx context.Context, s scope.Scope, p *Projector, st *followState) error {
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
func (f *Follower) Rebuild(ctx context.Context, p *Projector, kinds []string) (map[string]int, error) {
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

// rebuild builds kinds from the rows. The cursor is taken first, so nothing written meanwhile is missed. Building
// some kinds only leaves the cursor where it was.
func (f *Follower) rebuild(ctx context.Context, p *Projector, st *followState, kinds []string) (map[string]int, error) {
	next, err := f.standing(ctx, p)
	if err != nil {
		return nil, err
	}
	some := len(kinds) > 0
	if !some {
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
	st.built, st.State, st.seen, st.checked = true, next, map[string]string{}, time.Now()
	return out, f.save(ctx, p.X.K.Scope(), st)
}

// standing is the state of an index built from the rows as they are now.
func (f *Follower) standing(ctx context.Context, p *Projector) (port.State, error) {
	st := port.State{Embedder: embedderName(p), BuiltAt: bitemporal.Today()}
	var err error
	if st.Cursor, err = cursorOf(ctx, p.X.K); err != nil {
		return st, err
	}
	st.Schema, err = schemaStamp(ctx, p)
	return st, err
}

// cursorOf is the newest transaction time in the log.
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

// changed reads the versions around the cursor and maps them to the documents they touch.
func (f *Follower) changed(ctx context.Context, p *Projector, st *followState) (map[string]map[string]bool, error) {
	low := ""
	if st.Cursor != "" {
		if t, err := time.Parse("2006-01-02T15:04:05.999999-07:00", st.Cursor); err == nil {
			low = bitemporal.Micros(t.Add(-overlap))
		}
	}
	vs, err := p.X.K.RawRows(ctx, store.Versions, store.Query{Where: expr.Or(expr.Ge("tx_from", low),
		expr.Ge("tx_to", low)), Order: []expr.Order{expr.Asc("tx_from"), expr.Asc("vid")}})
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]bool{}
	merge := func(m map[string]map[string]bool) {
		for k, ids := range m {
			if out[k] == nil {
				out[k] = map[string]bool{}
			}
			for id := range ids {
				out[k][id] = true
			}
		}
	}
	seen, moved := map[string]string{}, 0
	for _, v := range vs {
		vid, to := store.Str(v, "vid"), store.Str(v, "tx_to")
		seen[vid] = to
		if prev, ok := st.seen[vid]; ok && prev == to {
			continue
		}
		moved++
		data := store.Map(v, "data")
		if data == nil {
			data = map[string]any{"id": store.Str(v, "id")}
		}
		got, err := p.Affected(ctx, store.Str(v, "kind"), data, nil)
		if err != nil {
			return nil, err
		}
		merge(got)
		for _, t := range []string{store.Str(v, "tx_from"), to} {
			if t > st.Cursor {
				st.Cursor = t
			}
		}
	}
	telemetry.Count("argus.relay.versions", float64(moved), nil)
	st.seen = seen
	return out, f.stamps(ctx, p, st, merge)
}

// stamps adds the kinds that carry labels of the ontology when it moved.
func (f *Follower) stamps(ctx context.Context, p *Projector, st *followState,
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
	return o.Version() + "/" + itoa(len(o.Classes())) + "/" + itoa(len(o.Properties())), nil
}

// write rebuilds named documents of one kind ("*" for all of them) and removes those whose row is gone.
func (f *Follower) write(ctx context.Context, p *Projector, s scope.Scope, kind string, ids []string) (int, error) {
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

// save keeps a scope's state: beside the documents of a shared index, and the cursor in the search schema.
func (f *Follower) save(ctx context.Context, s scope.Scope, st *followState) error {
	if k, shared := f.Index.(port.Keeper); shared {
		if err := k.Keep(ctx, s, port.KnowledgeLayer, st.State); err != nil {
			return err
		}
	}
	if f.DB == nil {
		return nil
	}
	return f.DB.InTx(ctx, s, func(ctx context.Context, tx db.Tx) error {
		row := db.Row{"cursor": st.Cursor, "built_at": st.BuiltAt, "engine": f.Index.Name()}
		if n, err := tx.InsertNew(ctx, indexState, indexState.Names(), []db.Row{row}); err != nil || n == 1 {
			return err
		}
		_, err := tx.Set(ctx, indexState, nil, row)
		return err
	})
}

// Lag is how long the oldest version the index has not applied has waited, in seconds: 0 when it has all of them, -1
// before the first build.
func (f *Follower) Lag(ctx context.Context, p *Projector) (float64, error) {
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
