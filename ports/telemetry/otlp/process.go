// The process itself: its memory, goroutines and CPU time, under the names OpenTelemetry has for programs in Go.

package otlp

import (
	"runtime/metrics"
)

// processMetrics are the metrics of the process, in the order that process fills them in.
var processMetrics = []struct{ name, unit, kind, about string }{
	{"go.goroutine.count", "{goroutine}", "gauge", "Goroutines that live"},
	{"go.memory.used", "By", "gauge", "Memory that the Go runtime uses"},
	{"go.memory.allocated", "By", "total", "Memory allocated on the heap since the start"},
	{"go.memory.gc.cycles", "{gc_cycle}", "total", "Garbage collections since the start"},
	{"process.cpu.time", "s", "total", "CPU time the process used since the start"},
}

// The names Go has for them.
const (
	goroutines = "/sched/goroutines:goroutines"
	allMemory  = "/memory/classes/total:bytes"
	freed      = "/memory/classes/heap/released:bytes"
	allocated  = "/gc/heap/allocs:bytes"
	cycles     = "/gc/cycles/total:gc-cycles"
)

// process reads the metrics of the process. Reading them costs microseconds and stops nothing.
func (in *instruments) process() {
	read := []metrics.Sample{{Name: goroutines}, {Name: allMemory}, {Name: freed}, {Name: allocated}, {Name: cycles}}
	metrics.Read(read)
	v := make([]float64, len(read))
	for i, s := range read {
		if s.Value.Kind() == metrics.KindUint64 {
			v[i] = float64(s.Value.Uint64())
		}
	}
	for i, now := range []float64{v[0], v[1] - v[2], v[3], v[4], cpuSeconds()} {
		in.own[i].record(now, nil)
	}
}
