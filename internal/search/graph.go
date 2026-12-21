// Retrieval in Postgres: anchoring and expansion. Anchor finds the entities a query names by id, name or alias
// (and by trigram similarity when pg_trgm is installed), in the knowledge schema of the call's tenant and
// namespace, as currently believed. Expand walks the live facts between entities from the anchors with a
// bitemporal recursive CTE at the query's point on both axes: the live table for now, the version log for a past
// point, capped by hops and fan-out. Both read the knowledge domain's store, under its row-level scope wall.

package search

import (
	"context"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
)

// Anchor is one entity a query names.
type Anchor struct {
	ID    string  `json:"id"`
	Name  string  `json:"name"`
	Score float64 `json:"score"`
	Via   string  `json:"via"`
}

// Reach is where the walk from the anchors got: hops per entity and fact, and the facts that led to each entity.
type Reach struct {
	Nodes map[string]int
	Facts map[string]int
	Path  map[string][]string
	From  map[string]string
}

// Graph anchors and expands in the store of record.
type Graph interface {
	Anchor(ctx context.Context, text string, limit int) ([]Anchor, error)
	Expand(ctx context.Context, anchors []string, p bitemporal.Point, hops, fanOut int) (*Reach, error)
}

// PGGraph is the Postgres graph over the knowledge store.
type PGGraph struct {
	St    *store.Store
	once  sync.Once
	trgm  bool
	trgmM sync.Mutex
}

// anchorSQL matches the query's phrases against ids, names, normalised names and aliases, and word prefixes.
const anchorSQL = `SELECT id, name,
  CASE WHEN id = ANY($3) THEN 1.0 WHEN lower(name) = ANY($3) OR norm = ANY($4) THEN 0.99
       WHEN EXISTS (SELECT 1 FROM jsonb_array_elements_text(coalesce(aliases, '[]'::jsonb)) a WHERE lower(a) = ANY($3))
       THEN 0.95 ELSE 0.6 END AS score,
  CASE WHEN id = ANY($3) THEN 'id' WHEN lower(name) = ANY($3) OR norm = ANY($4) THEN 'name'
       WHEN EXISTS (SELECT 1 FROM jsonb_array_elements_text(coalesce(aliases, '[]'::jsonb)) a WHERE lower(a) = ANY($3))
       THEN 'alias' ELSE 'prefix' END AS via
FROM entities WHERE tenant = $1 AND namespace = $2 AND status = 'active' AND (
  id = ANY($3) OR lower(name) = ANY($3) OR norm = ANY($4)
  OR EXISTS (SELECT 1 FROM jsonb_array_elements_text(coalesce(aliases, '[]'::jsonb)) a WHERE lower(a) = ANY($3))
  OR lower(name) LIKE ANY($5))
ORDER BY score DESC, length(name) DESC, id LIMIT $6`

// trgmSQL finds names similar to the whole query by trigrams.
const trgmSQL = `SELECT id, name, similarity(lower(name), $3) AS score FROM entities
WHERE tenant = $1 AND namespace = $2 AND status = 'active' AND similarity(lower(name), $3) >= 0.45
ORDER BY score DESC, id LIMIT $4`

// phrases are the query's word n-grams of up to four words, longest first.
func phrases(text string) ([]string, []string, []string) {
	words := wordRe.FindAllString(strings.ToLower(text), -1)
	var ph, norm, likes []string
	for n := min(4, len(words)); n >= 1; n-- {
		for i := 0; i+n <= len(words); i++ {
			p := strings.Join(words[i:i+n], " ")
			ph, norm = append(ph, p), append(norm, textutil.NormName(p))
		}
	}
	for _, w := range words {
		if len(w) >= 3 && !stopWords[w] {
			likes = append(likes, w+"%", "% "+w+"%")
		}
	}
	if t := strings.TrimSpace(text); t != "" {
		ph = append(ph, t)
	}
	return ph, norm, likes
}

// stopWords are words that never anchor on their own.
var stopWords = map[string]bool{"the": true, "and": true, "for": true, "with": true, "what": true, "which": true,
	"who": true, "how": true, "are": true, "was": true, "has": true, "have": true, "does": true, "did": true,
	"about": true, "from": true, "this": true, "that": true, "there": true, "many": true, "much": true}

// Anchor finds the entities a query names.
func (g *PGGraph) Anchor(ctx context.Context, text string, limit int) ([]Anchor, error) {
	ph, norm, likes := phrases(text)
	if len(ph) == 0 {
		return nil, nil
	}
	if likes == nil {
		likes = []string{}
	}
	sc := g.St.Scope()
	var out []Anchor
	err := g.St.DB().InTx(ctx, sc, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, anchorSQL, sc.Tenant, sc.Namespace, ph, norm, likes, limit)
		if err != nil {
			return err
		}
		for rows.Next() {
			var a Anchor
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
	return g.trigram(ctx, strings.ToLower(strings.TrimSpace(text)), limit)
}

// hasTrgm tells, once, whether pg_trgm's similarity() can be called.
func (g *PGGraph) hasTrgm(ctx context.Context) bool {
	g.once.Do(func() {
		var x float64
		err := g.St.DB().Pool.QueryRow(ctx, "SELECT similarity('a', 'a')").Scan(&x)
		g.trgmM.Lock()
		g.trgm = err == nil
		g.trgmM.Unlock()
	})
	g.trgmM.Lock()
	defer g.trgmM.Unlock()
	return g.trgm
}

// trigram finds names similar to the query.
func (g *PGGraph) trigram(ctx context.Context, text string, limit int) ([]Anchor, error) {
	sc := g.St.Scope()
	var out []Anchor
	err := g.St.DB().InTx(ctx, sc, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, trgmSQL, sc.Tenant, sc.Namespace, text, limit)
		if err != nil {
			return err
		}
		for rows.Next() {
			a := Anchor{Via: "trigram"}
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

// edgesNow are the live facts between entities that hold today, both directions.
const edgesNow = `SELECT id, subject_id AS a, object_id AS b FROM assertions
  WHERE tenant = $1 AND namespace = $2 AND status IN ('committed', 'pending') AND object_id IS NOT NULL
    AND subject_id <> object_id AND (valid_to IS NULL OR valid_to > $3) AND $4::text IS NULL
  UNION ALL SELECT id, object_id, subject_id FROM assertions
  WHERE tenant = $1 AND namespace = $2 AND status IN ('committed', 'pending') AND object_id IS NOT NULL
    AND subject_id <> object_id AND (valid_to IS NULL OR valid_to > $3) AND $4::text IS NULL`

// edgesAt are the fact versions believed at a transaction time ($4, the open ones when null) and true at a valid
// time ($3), live at the time, both directions.
const edgesAt = `SELECT id, data->>'subject_id' AS a, data->>'object_id' AS b FROM versions
  WHERE tenant = $1 AND namespace = $2 AND kind = 'assertions'
    AND (($4::text IS NULL AND tx_to IS NULL) OR (tx_from <= $4 AND (tx_to IS NULL OR tx_to > $4)))
    AND (valid_from IS NULL OR valid_from <= $3) AND (valid_to IS NULL OR valid_to > $3)
    AND data->>'status' IN ('committed', 'pending', 'superseded') AND data->>'object_id' IS NOT NULL
    AND data->>'subject_id' <> data->>'object_id'
  UNION ALL SELECT id, data->>'object_id', data->>'subject_id' FROM versions
  WHERE tenant = $1 AND namespace = $2 AND kind = 'assertions'
    AND (($4::text IS NULL AND tx_to IS NULL) OR (tx_from <= $4 AND (tx_to IS NULL OR tx_to > $4)))
    AND (valid_from IS NULL OR valid_from <= $3) AND (valid_to IS NULL OR valid_to > $3)
    AND data->>'status' IN ('committed', 'pending', 'superseded') AND data->>'object_id' IS NOT NULL
    AND data->>'subject_id' <> data->>'object_id'`

// walkSQL is the recursive walk over the edges, at most $6 hops and $7 edges out of each node, never back onto
// its own path; the outer limit stops the recursion early on a dense graph.
const walkSQL = `WITH RECURSIVE e AS (%s),
walk(node, depth, path, nodes, anchor) AS (
  SELECT x, 0, ARRAY[]::text[], ARRAY[x], x FROM unnest($5::text[]) AS x
  UNION ALL
  SELECT n.b, w.depth + 1, w.path || n.id, w.nodes || n.b, w.anchor FROM walk w
  CROSS JOIN LATERAL (SELECT e.id, e.b FROM e WHERE e.a = w.node AND NOT e.b = ANY(w.nodes)
    ORDER BY e.id LIMIT $7) n
  WHERE w.depth < $6)
SELECT node, depth, path, anchor FROM walk LIMIT 20000`

// Expand walks from the anchors at a point of the plane.
func (g *PGGraph) Expand(ctx context.Context, anchors []string, p bitemporal.Point, hops, fanOut int) (*Reach,
	error) {
	r := &Reach{Nodes: map[string]int{}, Facts: map[string]int{}, Path: map[string][]string{},
		From: map[string]string{}}
	if len(anchors) == 0 {
		return r, nil
	}
	sc := g.St.Scope()
	validAt := p.ValidAt
	if validAt == "" {
		validAt = bitemporal.Today()[:10]
	}
	edges, args := edgesNow, []any{sc.Tenant, sc.Namespace, validAt, nil}
	if !p.IsNow() {
		var tx any
		if p.TxAt != "" {
			tx = p.TxAt
		}
		edges, args = edgesAt, []any{sc.Tenant, sc.Namespace, validAt, tx}
	}
	sql := strings.Replace(walkSQL, "%s", edges, 1)
	args = append(args, anchors, hops, fanOut)
	err := g.St.DB().InTx(ctx, sc, func(ctx context.Context, tx pgx.Tx) error {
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
			r.add(node, depth, path, anchor)
		}
		return rows.Err()
	})
	return r, err
}

// add records one step of the walk, keeping the shortest way to each node and fact.
func (r *Reach) add(node string, depth int, path []string, anchor string) {
	if d, ok := r.Nodes[node]; !ok || depth < d {
		r.Nodes[node], r.Path[node], r.From[node] = depth, path, anchor
	}
	for i, f := range path {
		if d, ok := r.Facts[f]; !ok || i+1 < d {
			r.Facts[f] = i + 1
			if _, ok := r.Path[f]; !ok || i+1 < len(r.Path[f]) {
				r.Path[f], r.From[f] = path[:i+1], anchor
			}
		}
	}
}
