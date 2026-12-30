// The questions that panels ask Prometheus. Each names a metric as the catalogue does and knows from there what
// Prometheus calls it.

package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// query is one question and what to call its answer.
type query struct {
	expr, legend string
	now          bool // one value for the whole range instead of a line
}

// drawer makes queries, and notes which metrics were shown and what is wrong.
type drawer struct {
	shown    map[string]bool
	problems []string
}

// suffixes are the ends that Prometheus gives a metric for its unit.
var suffixes = map[string]string{"second": "seconds", "byte": "bytes"}

// name is what Prometheus calls a metric of the catalogue: the unit and, for a count, total are part of it. The tags
// the caller uses have to be tags of the metric.
func (d *drawer) name(metric, kind string, by []string) string {
	m, ok := telemetry.Metrics[metric]
	if !ok {
		d.problems = append(d.problems, metric+" is not in the catalogue")
		return metric
	}
	d.shown[metric] = true
	if m.Kind != kind {
		d.problems = append(d.problems, metric+" is a "+m.Kind+", and is shown as a "+kind)
	}
	for _, tag := range by {
		if !slices.Contains(m.Tags, tag) {
			d.problems = append(d.problems, metric+" has no tag "+tag)
		}
	}
	words := strings.Split(strings.ReplaceAll(metric, ".", "_"), "_")
	if s := suffixes[m.Unit]; s != "" && !slices.Contains(words, s) {
		words = append(words, s)
	}
	if kind == "count" {
		words = append(words, "total")
	}
	return strings.Join(words, "_")
}

// legend shows the values of tags, or else a text.
func legend(by []string, or string) string {
	if len(by) == 0 {
		return or
	}
	return "{{" + strings.Join(by, "}} {{") + "}}"
}

// grouped is an aggregation with the tags it keeps.
func grouped(by []string, le bool) string {
	if le {
		by = append([]string{"le"}, by...)
	}
	if len(by) == 0 {
		return "sum"
	}
	return "sum by (" + strings.Join(by, ", ") + ") "
}

// perMinute is how often something was counted in a minute.
func (d *drawer) perMinute(metric, where string, by ...string) query {
	return query{legend: legend(by, "all"), expr: fmt.Sprintf("60 * %s(rate(%s%s[$__rate_interval]))",
		grouped(by, false), d.name(metric, "count", by), where)}
}

// total is what a count grew by in the range on screen. Every process counts from zero in a series of its own, so the
// difference is exact, also for the few events of a laptop, where increase() would guess.
func (d *drawer) total(metric, where string, by ...string) query {
	n := d.name(metric, "count", by) + where
	return query{now: true, legend: legend(by, "all"), expr: fmt.Sprintf(
		"%s(max_over_time(%s[$__range]) - min_over_time(%s[$__range]))", grouped(by, false), n, n)}
}

// timesOf is how many values a histogram took in the range on screen.
func (d *drawer) timesOf(metric, where string, by ...string) query {
	n := d.name(metric, "histogram", by) + "_count" + where
	return query{now: true, legend: legend(by, "all"), expr: fmt.Sprintf(
		"%s(max_over_time(%s[$__range]) - min_over_time(%s[$__range])) > 0", grouped(by, false), n, n)}
}

// quantile is the value that a share of a histogram stays below, over time.
func (d *drawer) quantile(q float64, metric string, by ...string) query {
	return query{legend: legend(by, fmt.Sprintf("%v%%", 100*q)), expr: fmt.Sprintf(
		"histogram_quantile(%v, %s(rate(%s_bucket[$__rate_interval])))", q, grouped(by, true),
		d.name(metric, "histogram", by))}
}

// quantileNow is a quantile over the range on screen.
func (d *drawer) quantileNow(q float64, metric string, by ...string) query {
	x := d.quantile(q, metric, by...)
	x.expr, x.now = strings.ReplaceAll(x.expr, "$__rate_interval", "$__range"), true
	return x
}

// level is a gauge over time. Processes that share a database all count the same things, so the highest one is taken.
func (d *drawer) level(metric, where string, by ...string) query {
	return query{legend: legend(by, "all"), expr: strings.Replace(grouped(by, false), "sum", "max", 1) + "(" +
		d.name(metric, "gauge", by) + where + ")"}
}

// each is a gauge that every process has a part of, so the parts are added.
func (d *drawer) each(metric string, by ...string) query {
	return query{legend: legend(by, "all"), expr: grouped(by, false) + "(" + d.name(metric, "gauge", by) + ")"}
}

// plain is a question about a metric that is not in the catalogue.
func plain(expr, legend string) query { return query{expr: expr, legend: legend} }

// called gives the answer another name.
func (q query) called(name string) query {
	q.legend = name
	return q
}
