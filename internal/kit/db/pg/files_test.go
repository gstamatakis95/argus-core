// Tests of what a file may do that says older programs can go on after it.

package pg

import (
	"testing"
	"testing/fstest"
)

// TestAdditive reads files that only add and files that an older argus would notice.
func TestAdditive(t *testing.T) {
	for sql, fine := range map[string]bool{
		"CREATE TABLE a (id text PRIMARY KEY, n int NOT NULL);\nSELECT scope_wall('a');\n": true,
		"CREATE INDEX a_n ON a (n);": true,
		"ALTER TABLE a ADD b text;\nALTER TABLE a ADD COLUMN c int NOT NULL DEFAULT 0; -- a count": true,
		"ALTER TABLE a ADD b text NOT NULL;":             false,
		"ALTER TABLE a ADD b text, DROP COLUMN c;":       false,
		"ALTER TABLE a ADD CONSTRAINT x CHECK (n > 0);":  false,
		"ALTER TABLE a ADD b text REFERENCES c;":         false,
		"ALTER TABLE a RENAME TO b;":                     false,
		"CREATE UNIQUE INDEX a_n ON a (n);":              false,
		"UPDATE a SET n = 1;":                            false,
		"CREATE TABLE b (id text);\n\nDROP TABLE a;\n":   false,
		"CREATE OR REPLACE FUNCTION f() RETURNS integer": false,
	} {
		text := "-- additive: nobody reads it yet\n" + sql
		m, err := readMigration(fstest.MapFS{"00101_a.sql": {Data: []byte(text)}}, "00101_a.sql")
		if (err == nil) != fine || !m.additive {
			t.Errorf("%s gave %v", sql, err)
		}
		if m, err = readMigration(fstest.MapFS{"1_a.sql": {Data: []byte(sql)}}, "1_a.sql"); err != nil || m.additive {
			t.Errorf("without the mark %s gave %v %v", sql, m.additive, err)
		}
	}
}
