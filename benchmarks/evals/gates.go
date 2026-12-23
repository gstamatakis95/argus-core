// Reading the gates of a result. Each suite writes its gates in a shape of its own, and the runner compares them all
// in one.

package evals

import (
	"cmp"
	"strconv"
	"strings"
)

// Gate is one gate of a suite's result. NoValue says that it could not be measured, and LeftOut that the run did not
// measure it on purpose.
type Gate struct {
	ID, Metric       string
	Value, Threshold float64
	Op               string
	Hard, Passed     bool
	NoValue, LeftOut bool
}

// Gates reads the gates of any suite's result, in plain JSON values, with those that have no value.
func Gates(raw M) []Gate {
	gates, _ := raw["gates"].([]any)
	var out []Gate
	for _, x := range gates {
		if g, ok := x.(M); ok {
			out = append(out, gateOf(g))
		}
	}
	return out
}

// gateOf reads one gate of any suite's result.
func gateOf(g M) Gate {
	value, measured := g["value"].(float64)
	out := Gate{ID: firstText(g, "id", "gate", "metric"), Metric: firstText(g, "metric", "key", "gate"), Value: value,
		Hard: g["kind"] == "hard" || g["hard"] == true, NoValue: !measured,
		Passed: measured && (g["passed"] == true || g["pass"] == true), LeftOut: !measured && g["left_out"] == true}
	out.Threshold, out.Op = threshold(g)
	return out
}

// threshold reads a threshold given as a number or as text such as ">= 1.5".
func threshold(g M) (float64, string) {
	op, _ := g["op"].(string)
	switch t := g["threshold"].(type) {
	case float64:
		return t, op
	case string:
		if op, bound, ok := strings.Cut(t, " "); ok {
			v, _ := strconv.ParseFloat(bound, 64)
			return v, op
		}
	}
	return 0, op
}

// firstText is the first of several keys that holds a text.
func firstText(g M, keys ...string) string {
	vals := make([]string, len(keys))
	for i, k := range keys {
		vals[i], _ = g[k].(string)
	}
	return cmp.Or(vals...)
}
