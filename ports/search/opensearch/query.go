// The queries: the live rule of each kind, filters, the two time axes, the subgraph, and the two ways to rank.

package opensearch

import (
	"fmt"
	"regexp"
	"slices"

	"github.com/gstamatakis95/argus-core/ports/search"
)

// obj is a JSON object.
type obj = map[string]any

// maxTerms is how many values one terms query takes (OpenSearch allows 65,536).
const maxTerms = 60000

// minScore is cosine 0.15 on OpenSearch's (1 + cosine) / 2 scale: the floor of core's in-process index.
const minScore = 0.575

var fieldRe = regexp.MustCompile(`^[a-z_]+$`)

// term is an exact match on one value.
func term(field, value string) obj {
	return obj{"term": obj{field: value}}
}

// not negates a query.
func not(q obj) obj {
	return obj{"bool": obj{"must_not": q}}
}

// anyOf matches when one of the queries does.
func anyOf(qs ...obj) obj {
	return obj{"bool": obj{"should": qs, "minimum_should_match": 1}}
}

// mine confines a query to a scope.
func mine(s search.Scope) []obj {
	return []obj{term("f_tenant", s.Tenant), term("f_namespace", s.Namespace)}
}

// live is the rule that makes a document of a kind a candidate at all.
func live(kind string) obj {
	switch kind {
	case "entities":
		return term("f_status", "active")
	case "facts":
		return term("f_live", "True")
	case "schema":
		return term("f_active", "True")
	}
	return not(term("f_status", "superseded"))
}

// oneOf matches documents whose field holds one of a set of ids, however many there are.
func oneOf(field string, set map[string]bool) obj {
	ids := make([]string, 0, len(set))
	for id, in := range set {
		if in {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	if len(ids) <= maxTerms {
		return obj{"terms": obj{field: ids}}
	}
	var parts []obj
	for c := range slices.Chunk(ids, maxTerms) {
		parts = append(parts, obj{"terms": obj{field: c}})
	}
	return anyOf(parts...)
}

// values reads a filter value as the keywords it may match.
func values(v any) []string {
	out := []string{}
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		for _, e := range x {
			if s, ok := keyword(e); ok {
				out = append(out, s)
			}
		}
	default:
		if s, ok := keyword(v); ok {
			out = append(out, s)
		}
	}
	return out
}

// bound compares a time field, a missing one matching: an interval without a start began long ago, and one without
// an end still holds.
func bound(field, op, value string) obj {
	return anyOf(obj{"range": obj{field: obj{op: value}}}, not(obj{"exists": obj{"field": field}}))
}

// axis are the filters of one time axis: a point must fall inside the interval, a period must overlap it.
func axis(name, at, from, to string) []obj {
	lo, hi := "f_"+name+"_from", "f_"+name+"_to"
	var out []obj
	if at != "" {
		out = append(out, bound(lo, "lte", at), bound(hi, "gt", at))
	}
	if to != "" {
		out = append(out, bound(lo, "lt", to))
	}
	if from != "" {
		out = append(out, bound(hi, "gt", from))
	}
	return out
}

// filters are everything a candidate must match.
func filters(s search.Scope, q search.Query) ([]obj, error) {
	out := append(mine(s), live(q.Kind))
	for k, v := range q.Filters {
		if !fieldRe.MatchString(k) || k == "tenant" || k == "namespace" {
			return nil, fmt.Errorf("unknown filter %q", k)
		}
		out = append(out, obj{"terms": obj{"f_" + k: values(v)}})
	}
	if q.IDs != nil {
		out = append(out, oneOf("id", q.IDs))
	}
	if q.Near != nil && q.Kind == "entities" {
		out = append(out, oneOf("id", q.Near))
	} else if q.Near != nil {
		out = append(out, oneOf("f_ends", q.Near))
	}
	w := q.When
	out = append(out, axis("valid", w.ValidAt, w.ValidFrom, w.ValidTo)...)
	return append(out, axis("tx", w.TxAt, w.TxFrom, w.TxTo)...), nil
}

// words matches the typed words: each with one edit of slack from four letters on, the whole phrase boosted, and
// the last word as a prefix, since the person may still be typing. Names count three times as much as running text.
func words(q string) obj {
	match := func(kind string, more obj, fields ...string) obj {
		m := obj{"query": q, "type": kind, "fields": fields}
		for k, v := range more {
			m[k] = v
		}
		return obj{"multi_match": m}
	}
	return anyOf(match("best_fields", obj{"fuzziness": "AUTO:4,8", "prefix_length": 1}, "head^3", "body"),
		match("phrase", nil, "head^4", "body^2"),
		match("bool_prefix", nil, "head.prefix^2", "head.prefix._2gram", "head.prefix._3gram"))
}

// lexical ranks by the typed words.
func lexical(q search.Query, flt []obj, fields []string) obj {
	return obj{"size": q.Size, "_source": fields, "query": obj{"bool": obj{"must": words(q.Text), "filter": flt}},
		"sort": []any{"_score", obj{"id": "asc"}}}
}

// nearest ranks by the cosine of the vectors. The filters apply during the search, so size results come back when
// there are that many.
func nearest(q search.Query, flt []obj, fields []string) obj {
	k := min(max(q.Size*4, 100), 10000)
	return obj{"size": q.Size, "_source": fields, "min_score": minScore, "query": obj{"knn": obj{
		vectorField(len(q.Vec)): obj{"vector": q.Vec, "k": k, "filter": obj{"bool": obj{"filter": flt}}}}}}
}
