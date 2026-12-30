// Tests that the dashboards show every metric, and that a wrong name does not get through.

package main

import (
	"strings"
	"testing"
)

// TestEveryMetricIsShown draws all dashboards, which fails for a metric that no panel shows.
func TestEveryMetricIsShown(t *testing.T) {
	if _, err := render(); err != nil {
		t.Fatal(err)
	}
}

// TestNames gives the names of Prometheus, and refuses metrics, kinds and tags that do not exist.
func TestNames(t *testing.T) {
	d := &drawer{shown: map[string]bool{}}
	for metric, want := range map[string]string{"argus.uploads.bytes": "argus_uploads_bytes_total",
		"argus.http.requests": "argus_http_requests_total", "argus.llm.cost_usd": "argus_llm_cost_usd_total"} {
		if got := d.name(metric, "count", nil); got != want {
			t.Errorf("%s is %s, want %s", metric, got, want)
		}
	}
	if got := d.name("argus.http.latency", "histogram", nil); got != "argus_http_latency_seconds" {
		t.Error(got)
	}
	if len(d.problems) > 0 {
		t.Fatal(d.problems)
	}
	d.total("argus.nothing", "")
	d.quantile(0.5, "argus.http.requests")
	d.total("argus.http.requests", "", "colour")
	if got := strings.Join(d.problems, "\n"); len(d.problems) != 3 {
		t.Fatalf("got %s", got)
	}
}
