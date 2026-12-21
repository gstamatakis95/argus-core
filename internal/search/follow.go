// Following the version log (the port of ontosvc/search/follow.py). The knowledge store's version log is its
// transactional outbox: every write appends versions in the same transaction as its rows. A refresh reads the
// versions that opened or closed since its cursor (re-reading a few seconds behind it, so a slow transaction is
// never missed), asks the dependency map which documents they touch and rewrites those. Sources and the schema
// carry a stamp; a new stamp rebuilds their kinds. The cursor is kept per scope, in memory and in the search
// schema's index_state table when a database is given.

package search

import (
	"context"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/db"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
)

// overlap is how far behind the cursor versions are re-read.
const overlap = 5 * time.Second

// Follower keeps an index current with the version log.
type Follower struct {
	Index Index
	DB    *db.DB
	mu    sync.Mutex
	state map[scope.Scope]*followState
}

// followState is where one scope's index stands.
type followState struct {
	built   bool
	cursor  string
	seen    map[string]string
	sources string
	schema  string
	checked time.Time
	builtAt string
}

// NewFollower makes a follower over an index; d, when set, keeps the cursor in the search schema.
func NewFollower(ix Index, d *db.DB) *Follower {
	return &Follower{Index: ix, DB: d, state: map[scope.Scope]*followState{}}
}

// stateOf returns the state of a scope, creating it.
func (f *Follower) stateOf(s scope.Scope) *followState {
	st := f.state[s]
	if st == nil {
		st = &followState{seen: map[string]string{}}
		f.state[s] = st
	}
	return st
}

// Refresh applies what changed since the last refresh; cheap when nothing did: a new version in the log is seen
// at once (read your own writes), a change of the sources or the schema within two seconds, and with force at once.
func (f *Follower) Refresh(ctx context.Context, p *Projector, force bool) (map[string]int, error) {
	s := p.X.K.Scope()
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.stateOf(s)
	if !st.built {
		return f.rebuild(ctx, p, st, nil)
	}
	if !force && time.Since(st.checked) < 2*time.Second {
		cur, err := cursorOf(ctx, p.X.K)
		if err != nil || cur == st.cursor {
			return nil, err
		}
	}
	st.checked = time.Now()
	touched, err := f.changed(ctx, p, st)
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	for kind, ids := range touched {
		n, err := f.write(ctx, p, s, kind, keys(ids))
		if err != nil {
			return nil, err
		}
		out[kind] = n
	}
	return out, f.save(ctx, s, st)
}

// Rebuild drops and rebuilds the named kinds (all when empty).
func (f *Follower) Rebuild(ctx context.Context, p *Projector, kinds []string) (map[string]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rebuild(ctx, p, f.stateOf(p.X.K.Scope()), kinds)
}

// rebuild builds kinds from the rows; the cursor is taken first, so nothing written meanwhile is missed.
func (f *Follower) rebuild(ctx context.Context, p *Projector, st *followState, kinds []string) (map[string]int, error) {
	s := p.X.K.Scope()
	cur, err := cursorOf(ctx, p.X.K)
	if err != nil {
		return nil, err
	}
	if len(kinds) == 0 {
		kinds = Kinds
	}
	out := map[string]int{}
	for _, kind := range kinds {
		docs, err := p.Build(ctx, kind, nil)
		if err != nil {
			return nil, err
		}
		if err := f.Index.Drop(ctx, s, kind); err != nil {
			return nil, err
		}
		if err := f.Index.Put(ctx, s, kind, docs); err != nil {
			return nil, err
		}
		out[kind] = len(docs)
	}
	st.built, st.cursor, st.seen, st.checked = true, cur, map[string]string{}, time.Now()
	st.builtAt = bitemporal.Today()
	if st.sources, err = sourcesStamp(ctx, p); err != nil {
		return nil, err
	}
	if st.schema, err = schemaStamp(ctx, p); err != nil {
		return nil, err
	}
	return out, f.save(ctx, s, st)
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
	if st.cursor != "" {
		if t, err := time.Parse("2006-01-02T15:04:05.999999-07:00", st.cursor); err == nil {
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
	seen := map[string]string{}
	for _, v := range vs {
		vid, to := store.Str(v, "vid"), store.Str(v, "tx_to")
		seen[vid] = to
		if prev, ok := st.seen[vid]; ok && prev == to {
			continue
		}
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
			if t > st.cursor {
				st.cursor = t
			}
		}
	}
	st.seen = seen
	return out, f.stamps(ctx, p, st, merge)
}

// stamps adds the kinds whose source moved: documents and passages, or the schema (whose labels the entity and
// fact documents carry).
func (f *Follower) stamps(ctx context.Context, p *Projector, st *followState,
	merge func(map[string]map[string]bool)) error {
	src, err := sourcesStamp(ctx, p)
	if err != nil {
		return err
	}
	sch, err := schemaStamp(ctx, p)
	if err != nil {
		return err
	}
	all := func(kinds ...string) {
		for _, k := range kinds {
			merge(map[string]map[string]bool{k: {"*": true}})
		}
	}
	if src != st.sources {
		st.sources = src
		all("documents", "chunks")
	}
	if sch != st.schema {
		st.schema = sch
		all("schema", "entities", "facts")
	}
	return nil
}

// sourcesStamp is the stamp of the documents and passages.
func sourcesStamp(ctx context.Context, p *Projector) (string, error) {
	if p.X.Sources == nil {
		return "", nil
	}
	return p.X.Sources.Stamp(ctx)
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
		if err := f.Index.Drop(ctx, s, kind); err != nil {
			return 0, err
		}
		return len(docs), f.Index.Put(ctx, s, kind, docs)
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

// save keeps a scope's cursor in the search schema.
func (f *Follower) save(ctx context.Context, s scope.Scope, st *followState) error {
	if f.DB == nil {
		return nil
	}
	return f.DB.InTx(ctx, s, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO index_state (tenant, namespace, cursor, built_at, engine)
			VALUES ($1, $2, $3, $4, $5) ON CONFLICT (tenant, namespace) DO UPDATE SET cursor = $3, built_at = $4,
			engine = $5`, s.Tenant, s.Namespace, st.cursor, st.builtAt, f.Index.Name())
		return err
	})
}

// Lag is how far the index's cursor is behind the newest version, in seconds (-1 before the first build).
func (f *Follower) Lag(ctx context.Context, p *Projector) (float64, error) {
	f.mu.Lock()
	st := f.stateOf(p.X.K.Scope())
	built, cur := st.built, st.cursor
	f.mu.Unlock()
	if !built {
		return -1, nil
	}
	newest, err := cursorOf(ctx, p.X.K)
	if err != nil || newest == "" || cur == "" || newest <= cur {
		return 0, err
	}
	a, err1 := time.Parse("2006-01-02T15:04:05.999999-07:00", newest)
	b, err2 := time.Parse("2006-01-02T15:04:05.999999-07:00", cur)
	if err1 != nil || err2 != nil {
		return 0, nil
	}
	return a.Sub(b).Seconds(), nil
}
