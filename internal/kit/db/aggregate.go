// Aggregates over rows in memory, for adapters and for reads of the past.

package db

import "github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"

// Aggregate computes one aggregate over rows of a table.
func Aggregate(t *Table, rows []Row, a Agg) any {
	switch a.Fn {
	case "min", "max":
		return extreme(rows, a)
	case "sum":
		return sum(t, rows, a.Col)
	}
	n := int64(0)
	for _, r := range rows {
		if a.Col == "" || r[a.Col] != nil {
			n++
		}
	}
	return n
}

// extreme is the smallest or largest value of a column, nil without one.
func extreme(rows []Row, a Agg) any {
	var best any
	for _, r := range rows {
		v := r[a.Col]
		if v == nil {
			continue
		}
		d, ok := expr.Compare(v, best)
		if best == nil || (ok && ((a.Fn == "max" && d > 0) || (a.Fn == "min" && d < 0))) {
			best = v
		}
	}
	return best
}

// sum adds a column up: int64 for a column of whole numbers, else float64.
func sum(t *Table, rows []Row, col string) any {
	var whole int64
	var real float64
	for _, r := range rows {
		switch v := r[col].(type) {
		case int64:
			whole += v
		case float64:
			real += v
		}
	}
	if t.TypeOf(col) == Integer {
		return whole
	}
	return real + float64(whole)
}
