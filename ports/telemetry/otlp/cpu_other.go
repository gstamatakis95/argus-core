//go:build !unix

// CPU time where the system does not say it.

package otlp

// cpuSeconds is unknown here.
func cpuSeconds() float64 { return 0 }
