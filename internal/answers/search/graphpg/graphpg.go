// Package graphpg answers search's Graph in Postgres itself: anchors by an indexed match on ids, names and aliases
// (and by trigram similarity when pg_trgm is installed), and the walk by a recursive query at a point on both time
// axes: the live table for now, the version log for the past, capped by hops and fan-out. Any other database is
// served by search.RowGraph.
package graphpg

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/search"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/pg"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// graph is the Postgres graph over the knowledge store.
type graph struct {
	st   *store.Store
	db   *pg.DB
	once sync.Once
	trgm bool
}

// New is the fastest graph a store's database can answer: this one on Postgres, search.RowGraph on any other.
func New(st *store.Store) search.Graph {
	if d, ok := st.DB().(*pg.DB); ok {
		return &graph{st: st, db: d}
	}
	return search.RowGraph{St: st}
}

// foldSQL is textutil.Fold in SQL: %s in lower case, without accents and with one form of sigma.
const foldSQL = `translate(normalize(regexp_replace(normalize(lower(%s), NFD), '[\u0300-\u036f]', '', 'g'), NFC),
  'ς', 'σ')`

// anchorSQL matches the query's phrases against ids, names, normalised names and aliases, and word prefixes.
var anchorSQL = strings.NewReplacer("{name}", fmt.Sprintf(foldSQL, "name"),
	"{alias}", `EXISTS (SELECT 1 FROM jsonb_array_elements_text(coalesce(aliases, '[]'::jsonb)) a WHERE `+
		fmt.Sprintf(foldSQL, "a")+` = ANY($3))`).Replace(`SELECT id, name,
  CASE WHEN id = ANY($3) THEN 1.0 WHEN {name} = ANY($3) OR norm = ANY($4) THEN 0.99
       WHEN {alias} THEN 0.95 ELSE 0.6 END AS score,
  CASE WHEN id = ANY($3) THEN 'id' WHEN {name} = ANY($3) OR norm = ANY($4) THEN 'name'
       WHEN {alias} THEN 'alias' ELSE 'prefix' END AS via
FROM entities WHERE tenant = $1 AND namespace = $2 AND status = 'active' AND (
  id = ANY($3) OR {name} = ANY($3) OR norm = ANY($4) OR {alias} OR {name} LIKE ANY($5))
ORDER BY score DESC, length(name) DESC, id LIMIT $6`)

// trgmSQL finds names similar to the whole query by trigrams.
var trgmSQL = strings.ReplaceAll(`SELECT id, name, similarity({name}, $3) AS score FROM entities
WHERE tenant = $1 AND namespace = $2 AND status = 'active' AND similarity({name}, $3) >= 0.45
ORDER BY score DESC, id LIMIT $4`, "{name}", fmt.Sprintf(foldSQL, "name"))

// Anchor finds the entities a query names.
func (g *graph) Anchor(ctx context.Context, text string, limit int) ([]search.Anchor, error) {
	ph, norm, likes := search.Phrases(text)
	if len(ph) == 0 {
		return nil, nil
	}
	if likes == nil {
		likes = []string{}
	}
	sc := g.st.Scope()
	var out []search.Anchor
	err := g.db.Raw(ctx, sc, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, anchorSQL, sc.Tenant, sc.Namespace, ph, norm, likes, limit)
		if err != nil {
			return err
		}
		for rows.Next() {
			var a search.Anchor
			if err := rows.Scan(&a.ID, &a.Name, &a.Score, &a.Via); err != nil {
				return err
			}
			out = append(out, a)
		}
		return rows.Err()
	})
	if err != nil || len(out) > 0 || !g.hasTrgm(ctx) {
		return out, err
	}
	return g.trigram(ctx, textutil.Fold(strings.TrimSpace(text)), limit)
}

// hasTrgm tells, once, whether pg_trgm's similarity() can be called. It looks the function up, since calling one that
// is not there would be an error in the log of the database and in the trace.
func (g *graph) hasTrgm(ctx context.Context) bool {
	g.once.Do(func() {
		err := g.db.Pool.QueryRow(ctx, "SELECT to_regprocedure('similarity(text,text)') IS NOT NULL").Scan(&g.trgm)
		if err != nil {
			g.trgm = false
		}
	})
	return g.trgm
}

// trigram finds names similar to the query.
func (g *graph) trigram(ctx context.Context, text string, limit int) ([]search.Anchor, error) {
	sc := g.st.Scope()
	var out []search.Anchor
	err := g.db.Raw(ctx, sc, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, trgmSQL, sc.Tenant, sc.Namespace, text, limit)
		if err != nil {
			return err
		}
		for rows.Next() {
			a := search.Anchor{Via: "trigram"}
			var s float32
			if err := rows.Scan(&a.ID, &a.Name, &s); err != nil {
				return err
			}
			a.Score = float64(s)
			out = append(out, a)
		}
		return rows.Err()
	})
	return out, err
}

// inUseNow and inUseAt leave out the facts about an entity that waits for a fixed list or was rejected, by now and at a
// point.
const (
	inUseNow = `
    AND subject_id NOT IN (SELECT id FROM aside) AND object_id NOT IN (SELECT id FROM aside)`
	inUseAt = `
    AND data->>'subject_id' NOT IN (SELECT id FROM aside) AND data->>'object_id' NOT IN (SELECT id FROM aside)`
	asideNow = `SELECT id FROM entities WHERE tenant = $1 AND namespace = $2 AND status IN ('waiting', 'rejected')`
	asideAt  = `SELECT id FROM versions WHERE tenant = $1 AND namespace = $2 AND kind = 'entities'
    AND (($4::timestamptz IS NULL AND tx_to IS NULL) OR (tx_from <= $4 AND (tx_to IS NULL OR tx_to > $4)))
    AND (valid_from IS NULL OR valid_from <= $3) AND (valid_to IS NULL OR valid_to > $3)
    AND data->>'status' IN ('waiting', 'rejected')`
)

// edgesNow are the live facts between entities that have begun by now ($4) and have not ended before today ($3), both
// directions.
const edgesNow = `SELECT id, subject_id AS a, object_id AS b FROM assertions
  WHERE tenant = $1 AND namespace = $2 AND status IN ('committed', 'pending') AND object_id IS NOT NULL
    AND subject_id <> object_id AND (valid_to IS NULL OR valid_to > $3)
    AND (valid_from IS NULL OR valid_from <= $4)` + inUseNow + `
  UNION ALL SELECT id, object_id, subject_id FROM assertions
  WHERE tenant = $1 AND namespace = $2 AND status IN ('committed', 'pending') AND object_id IS NOT NULL
    AND subject_id <> object_id AND (valid_to IS NULL OR valid_to > $3)
    AND (valid_from IS NULL OR valid_from <= $4)` + inUseNow

// edgesAt are the fact versions believed at a transaction time ($4, the open ones when null) and true at a valid
// time ($3), live at the time, both directions.
const edgesAt = `SELECT id, data->>'subject_id' AS a, data->>'object_id' AS b FROM versions
  WHERE tenant = $1 AND namespace = $2 AND kind = 'assertions'
    AND (($4::timestamptz IS NULL AND tx_to IS NULL) OR (tx_from <= $4 AND (tx_to IS NULL OR tx_to > $4)))
    AND (valid_from IS NULL OR valid_from <= $3) AND (valid_to IS NULL OR valid_to > $3)
    AND data->>'status' IN ('committed', 'pending', 'superseded') AND data->>'object_id' IS NOT NULL
    AND data->>'subject_id' <> data->>'object_id'` + inUseAt + `
  UNION ALL SELECT id, data->>'object_id', data->>'subject_id' FROM versions
  WHERE tenant = $1 AND namespace = $2 AND kind = 'assertions'
    AND (($4::timestamptz IS NULL AND tx_to IS NULL) OR (tx_from <= $4 AND (tx_to IS NULL OR tx_to > $4)))
    AND (valid_from IS NULL OR valid_from <= $3) AND (valid_to IS NULL OR valid_to > $3)
    AND data->>'status' IN ('committed', 'pending', 'superseded') AND data->>'object_id' IS NOT NULL
    AND data->>'subject_id' <> data->>'object_id'` + inUseAt

// walkSQL is the recursive walk over the edges, at most $6 hops and $7 edges out of each node, never back onto
// its own path. The outer limit stops the recursion early on a dense graph.
const walkSQL = `WITH RECURSIVE aside AS ({aside}), e AS ({edges}),
walk(node, depth, path, nodes, anchor) AS (
  SELECT x, 0, ARRAY[]::text[], ARRAY[x], x FROM unnest($5::text[]) AS x
  UNION ALL
  SELECT n.b, w.depth + 1, w.path || n.id, w.nodes || n.b, w.anchor FROM walk w
  CROSS JOIN LATERAL (SELECT e.id, e.b FROM e WHERE e.a = w.node AND NOT e.b = ANY(w.nodes)
    ORDER BY e.id LIMIT $7) n
  WHERE w.depth < $6)
SELECT node, depth, path, anchor FROM walk LIMIT 20000`

// Expand walks from the anchors at a point of the plane.
func (g *graph) Expand(ctx context.Context, anchors []string, p bitemporal.Point, hops, fanOut int) (*search.Reach,
	error) {
	r := search.NewReach()
	if len(anchors) == 0 {
		return r, nil
	}
	sc := g.st.Scope()
	validAt := p.ValidAt
	if validAt == "" {
		validAt = bitemporal.Today()[:10]
	}
	aside, edges, args := asideNow, edgesNow, []any{sc.Tenant, sc.Namespace, validAt, bitemporal.Today()}
	if !p.IsNow() {
		var tx any
		if p.TxAt != "" {
			tx = p.TxAt
		}
		aside, edges, args = asideAt, edgesAt, []any{sc.Tenant, sc.Namespace, validAt, tx}
	}
	sql := strings.NewReplacer("{aside}", aside, "{edges}", edges).Replace(walkSQL)
	args = append(args, anchors, hops, fanOut)
	err := g.db.Raw(ctx, sc, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var node, anchor string
			var depth int
			var path []string
			if err := rows.Scan(&node, &depth, &path, &anchor); err != nil {
				return err
			}
			r.Add(node, depth, path, anchor)
		}
		return rows.Err()
	})
	return r, err
}
