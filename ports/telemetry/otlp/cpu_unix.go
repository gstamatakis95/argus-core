//go:build unix

// CPU time where the system can say it.

package otlp

import (
	"syscall"
)

// cpuSeconds is the CPU time the process used, its own and that of the system for it.
func cpuSeconds() float64 {
	var u syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &u) != nil {
		return 0
	}
	sec := func(t syscall.Timeval) float64 { return float64(t.Sec) + float64(t.Usec)/1e6 }
	return sec(u.Utime) + sec(u.Stime)
}
