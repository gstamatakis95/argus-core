// The Postgres features this code base never uses: LISTEN/NOTIFY and triggers. A connection held open to listen does
// not survive a pooler or a failover, and a trigger hides work inside a write. Code says both out loud instead.
// Dropping a trigger is allowed, so that a migration can remove an old one.

package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
)

// sqlFiles are the extensions of files that can hold SQL.
var sqlFiles = []string{".go", ".sql", ".ts", ".js", ".mjs", ".sh", ".py", ".yml", ".yaml", ".tf"}

// forbidden names each feature and the ways to use it.
var forbidden = []struct {
	name string
	use  *regexp.Regexp
}{
	{"LISTEN/NOTIFY", regexp.MustCompile(`(?i:\bpg_(notify|listening_channels)\b)|\bWaitForNotification\b|` +
		`["'\x60](UN)?(LISTEN|NOTIFY)\s|(?i:^\s*(UN)?(LISTEN|NOTIFY)\s+["*\w]+\s*(,[^;]*)?;)`)},
	{"a Postgres trigger", regexp.MustCompile(`(?i)\bcreate\s+(or\s+replace\s+)?((constraint|event)\s+)?trigger\b|` +
		`\breturns\s+(event_)?trigger\b`)},
}

// checkPostgres returns the lines of one file that use a forbidden feature. The rule's own files name them all.
func checkPostgres(path string) []string {
	if !slices.Contains(sqlFiles, filepath.Ext(path)) || filepath.Base(filepath.Dir(path)) == "gostyle" {
		return nil
	}
	src, err := os.ReadFile(path)
	if err != nil {
		return []string{err.Error()}
	}
	var out []string
	for i, line := range bytes.Split(src, []byte("\n")) {
		for _, f := range forbidden {
			if f.use.Match(line) {
				out = append(out, fmt.Sprintf("%s:%d: uses %s, which is forbidden (AGENTS.md)", path, i+1, f.name))
			}
		}
	}
	return out
}
