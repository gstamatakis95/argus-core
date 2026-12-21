// Package config reads settings from the environment. Every setting is ARGUS_<NAME>; the old ONTOSVC_<NAME> spelling
// is still read when the new one is unset, until the Python package is gone. Every setting is listed in
// docs/configuration.md, which a test checks.
package config

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// Get returns ARGUS_<name>, else ONTOSVC_<name>, else def.
func Get(name, def string) string {
	if v, ok := os.LookupEnv("ARGUS_" + name); ok && v != "" {
		return v
	}
	if v, ok := os.LookupEnv("ONTOSVC_" + name); ok && v != "" {
		return v
	}
	return def
}

// Int returns a whole-number setting, def when unset or unreadable.
func Int(name string, def int) int {
	n, err := strconv.Atoi(Get(name, ""))
	if err != nil {
		return def
	}
	return n
}

// Float returns a number setting, def when unset or unreadable.
func Float(name string, def float64) float64 {
	f, err := strconv.ParseFloat(Get(name, ""), 64)
	if err != nil {
		return def
	}
	return f
}

// Bool returns a yes/no setting: 1, true, yes and on are true.
func Bool(name string, def bool) bool {
	switch strings.ToLower(Get(name, "")) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return def
}

// Duration returns a duration setting such as 30s, def when unset or unreadable.
func Duration(name string, def time.Duration) time.Duration {
	d, err := time.ParseDuration(Get(name, ""))
	if err != nil {
		return def
	}
	return d
}
