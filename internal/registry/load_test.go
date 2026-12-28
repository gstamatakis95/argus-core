// Benchmarks of ontology reads and writes over logs of different lengths, on Postgres: one caller at a time, and
// many callers at a fixed rate over HTTP. docs/pages/ontology-versions.html has the numbers and the commands.

package registry

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	registryv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1/registryv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// logSizes are the lengths of history the benchmarks run on.
var logSizes = []int{100, 1000, 10000}

// opsPerChange is how many ops the benchmarks put in one change set.
const opsPerChange = 10

// syntheticOps makes a log: of every ten ops, five add classes, two add properties and three edit older elements.
func syntheticOps(n int) []Op {
	ops := make([]Op, n)
	for i := range ops {
		id := fmt.Sprintf("c%d", i)
		switch root := fmt.Sprintf("c%d", i/10*10); i % 10 {
		case 5, 6:
			ops[i] = Op{"op": "add_property", "id": fmt.Sprintf("p%d", i), "kind": "data", "range": "string",
				"label": fmt.Sprintf("property %d", i), "domain": root, "definition": "A value somebody stated."}
		case 7:
			ops[i] = Op{"op": "set_definition", "target": root, "definition": fmt.Sprintf("Definition %d.", i)}
		case 8:
			ops[i] = Op{"op": "add_alias", "target": root, "alias": fmt.Sprintf("alias %d", i)}
		case 9:
			ops[i] = Op{"op": "rename", "target": root, "label": fmt.Sprintf("renamed %d", i)}
		default:
			ops[i] = Op{"op": "add_class", "id": id, "label": fmt.Sprintf("class %d", i),
				"definition": "A thing customers talk about on calls."}
			if i%10 != 0 {
				ops[i]["parent"] = root
			}
		}
	}
	return ops
}

// seedLog writes a synthetic log straight into the table, a minor version for every ten ops, one second apart.
func seedLog(tb testing.TB, s *Store, n int) {
	tb.Helper()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rows := make([]store.Row, n)
	for i, op := range syntheticOps(n) {
		cs := i/opsPerChange + 1
		rows[i] = store.Row{"layer": "tbox", "changeset_id": fmt.Sprintf("cha_%d", cs), "op": op,
			"inverse": Op{"op": "_noop"}, "author_kind": "agent", "author": "bench",
			"version":    fmt.Sprintf("0.%d.0", cs),
			"created_at": bitemporal.Micros(start.Add(time.Duration(cs) * time.Second))}
	}
	if err := s.St.InsertMany(context.Background(), OpLog, rows); err != nil {
		tb.Fatal(err)
	}
}

// benchStore opens a registry over a fresh schema with a log of n ops.
func benchStore(tb testing.TB, n int) *Store {
	tb.Helper()
	d := dbtest.Schema(tb, store.Migrations(), Migrations())
	st, err := store.Open(context.Background(), d, scope.Default, Tables()...)
	if err != nil {
		tb.Fatal(err)
	}
	s := NewStore(st)
	seedLog(tb, s, n)
	return s
}

// BenchmarkOntology reads the latest version, an old version and a past belief, one caller at a time.
func BenchmarkOntology(b *testing.B) {
	for _, n := range logSizes {
		s := benchStore(b, n)
		half := n / opsPerChange / 2
		past := bitemporal.Micros(time.Date(2026, 1, 1, 0, 0, half, 0, time.UTC))
		ctx := context.Background()
		for _, c := range []struct {
			name, version string
			ctx           context.Context
		}{{"latest", "", ctx}, {"version", fmt.Sprintf("0.%d.0", half), ctx},
			{"past", "", store.WithView(ctx, bitemporal.Point{TxAt: past})}} {
			b.Run(fmt.Sprintf("%s/ops=%d", c.name, n), func(b *testing.B) {
				for b.Loop() {
					if _, err := s.Ontology(c.ctx, c.version); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

// BenchmarkApply writes one small change set at a time on top of a log.
func BenchmarkApply(b *testing.B) {
	for _, n := range logSizes {
		s := benchStore(b, n)
		i := 0
		b.Run(fmt.Sprintf("ops=%d", n), func(b *testing.B) {
			for b.Loop() {
				i++
				op := Op{"op": "set_definition", "target": "c0", "definition": fmt.Sprintf("Edit %d.", i)}
				if _, failed, _, err := s.ApplyOps(context.Background(), []Op{op}, "agent", "bench", ""); err != nil ||
					len(failed) > 0 {
					b.Fatal(err, failed)
				}
			}
		})
	}
}

// BenchmarkServe sends reads over HTTP at a fixed rate, whatever the answers take, while one writer changes the
// ontology ten times a second. It reports latency percentiles in milliseconds, counted from when a request was due.
func BenchmarkServe(b *testing.B) {
	for _, n := range logSizes {
		s := benchStore(b, n)
		mux := http.NewServeMux()
		mux.Handle(registryv1connect.NewRegistryServiceHandler(NewService(s.St)))
		srv := httptest.NewServer(mux)
		b.Cleanup(srv.Close)
		srv.Client().Transport.(*http.Transport).MaxIdleConnsPerHost = 256
		c := registryv1connect.NewRegistryServiceClient(srv.Client(), srv.URL)
		for _, rate := range []int{100, 500} {
			b.Run(fmt.Sprintf("ops=%d/rps=%d", n, rate), func(b *testing.B) { serveAt(b, s, c, rate) })
		}
	}
}

// serveAt runs one fixed-rate benchmark: b.N reads of one element, rate of them a second.
func serveAt(b *testing.B, s *Store, c registryv1connect.RegistryServiceClient, rate int) {
	ctx, stop := context.WithCancel(context.Background())
	var writer, readers sync.WaitGroup
	writer.Go(func() {
		for i := 0; ctx.Err() == nil; i++ {
			op := Op{"op": "set_definition", "target": "c0", "definition": fmt.Sprintf("Edit %d.", i)}
			if _, _, _, err := s.ApplyOps(context.Background(), []Op{op}, "agent", "bench", ""); err != nil {
				b.Error(err)
				return
			}
			select {
			case <-ctx.Done():
			case <-time.After(100 * time.Millisecond):
			}
		}
	})
	took := make([]time.Duration, b.N)
	start := time.Now()
	for i := range b.N {
		due := start.Add(time.Duration(i) * time.Second / time.Duration(rate))
		time.Sleep(time.Until(due))
		readers.Go(func() {
			_, err := c.GetElement(context.Background(), connect.NewRequest(&registryv1.GetElementRequest{Id: "c0"}))
			if err != nil {
				b.Error(err)
			}
			took[i] = time.Since(due)
		})
	}
	readers.Wait()
	b.StopTimer()
	stop()
	writer.Wait()
	slices.Sort(took)
	ms := func(q float64) float64 { return float64(took[int(q*float64(len(took)-1))].Microseconds()) / 1000 }
	b.ReportMetric(ms(0.5), "p50-ms")
	b.ReportMetric(ms(0.99), "p99-ms")
	b.ReportMetric(ms(1), "max-ms")
}
