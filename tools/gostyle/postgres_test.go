// Tests of the rule against LISTEN/NOTIFY and triggers.

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestCheckPostgres finds every way to use a forbidden feature and passes what only looks like one.
func TestCheckPostgres(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.sql")
	for line, want := range map[string]int{
		"SELECT pg_notify('c', 'x');":                        1,
		"LISTEN jobs;":                                       1,
		"listen jobs;":                                       1,
		"NOTIFY jobs, 'x';":                                  1,
		`conn.Exec(ctx, "LISTEN "+channel)`:                  1,
		"conn.WaitForNotification(ctx)":                      1,
		"CREATE TRIGGER t AFTER INSERT ON jobs":              1,
		"create or replace constraint trigger t":             1,
		"CREATE EVENT TRIGGER t":                             1,
		"CREATE FUNCTION f() RETURNS trigger":                1,
		"DROP TRIGGER IF EXISTS t ON jobs;":                  0,
		"-- LISTEN/NOTIFY is forbidden":                      0,
		"address to listen on":                               0,
		`net.Listen("tcp", addr)`:                            0,
		"signal.NotifyContext(ctx)":                          0,
		"The cron trigger creates a run":                     0,
		"CREATE FUNCTION f() RETURNS void LANGUAGE plpgsql;": 0,
	} {
		if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := checkPostgres(path); len(got) != want {
			t.Errorf("%q: %v, want %d problems", line, got, want)
		}
	}
}
