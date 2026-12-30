// The files that make the tables of a schema: reading them, and what the first line of one says about older programs.

package pg

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// migration is one file. After one that is not additive, programs from before it cannot work with the schema.
type migration struct {
	version  int64
	name     string
	sql      string
	additive bool
}

// additiveMark starts the first line of a file that programs from before it do not notice.
const additiveMark = "-- additive:"

var (
	comments = regexp.MustCompile(`(?m)--.*$`)
	// adds are the statements that such a file may have.
	adds = regexp.MustCompile(`(?is)^(CREATE TABLE|CREATE INDEX|SELECT scope_wall\(|ALTER TABLE \S+ ADD )`)
	// binds are the words that make a new column more than an addition.
	binds = regexp.MustCompile(`(?i)\b(DROP|ALTER COLUMN|RENAME|CONSTRAINT|UNIQUE|PRIMARY|CHECK|REFERENCES)\b`)
	never = regexp.MustCompile(`(?i)\bNOT NULL\b`)
	given = regexp.MustCompile(`(?i)\bDEFAULT\b`)
)

// readMigrations reads the top-level .sql files of several file systems in the order of their versions. All of them are
// read before the first one runs.
func readMigrations(fsys ...fs.FS) ([]migration, error) {
	var out []migration
	for _, f := range fsys {
		names, err := fs.Glob(f, "*.sql")
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			if name == upgradeFile {
				continue
			}
			m, err := readMigration(f, name)
			if err != nil {
				return nil, fmt.Errorf("migration %s: %w", name, err)
			}
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b migration) int { return cmp.Compare(a.version, b.version) })
	for i := 1; i < len(out); i++ {
		if out[i].version == out[i-1].version {
			return nil, fmt.Errorf("migrations %s and %s have the same number", out[i-1].name, out[i].name)
		}
	}
	return out, nil
}

// readMigration reads one file, whose name starts with its version, as in 00100_things.sql.
func readMigration(f fs.FS, name string) (migration, error) {
	number, _, _ := strings.Cut(name, "_")
	version, err := strconv.ParseInt(number, 10, 64)
	if err != nil || version < 1 {
		return migration{}, errors.New("the name does not start with a number and _")
	}
	b, err := fs.ReadFile(f, name)
	if err != nil {
		return migration{}, err
	}
	m := migration{version: version, name: name, sql: string(b), additive: strings.HasPrefix(string(b), additiveMark)}
	if strings.Contains(m.sql, "+goose") {
		return m, errors.New("it has marks of goose, and all of a file is run here")
	}
	if m.additive {
		return m, onlyAdds(m.sql)
	}
	return m, nil
}

// onlyAdds refuses a file that says it is additive and does more than add tables, indexes and columns that an older
// program can leave out.
func onlyAdds(sql string) error {
	for s := range strings.SplitSeq(comments.ReplaceAllString(sql, ""), ";") {
		s = strings.Join(strings.Fields(s), " ")
		column := strings.HasPrefix(strings.ToUpper(s), "ALTER")
		must := len(never.FindAllString(s, -1)) > len(given.FindAllString(s, -1))
		if s != "" && !adds.MatchString(s) || column && (binds.MatchString(s) || must) {
			return fmt.Errorf("it says %q, and an older argus would notice this: %s", additiveMark, s)
		}
	}
	return nil
}
