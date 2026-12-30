// Upgrades of a whole database. A program names the schemas it needs with the files that make their tables. The adapter
// of the database tells what is missing, and brings all of it up to date at once or changes nothing.

package db

import (
	"context"
	"errors"
	"io/fs"
	"strings"
)

var (
	// ErrNewer is wrapped when a newer argus changed the database in a way that this one cannot work with.
	ErrNewer = errors.New("a newer argus changed this database")
	// ErrOlder is wrapped when the database is from before the oldest version that can be upgraded.
	ErrOlder = errors.New("this database is too old")
)

// Part is one schema and the files that make its tables, as DB.Migrate takes them.
type Part struct {
	Schema string
	Files  []fs.FS
}

// State is how a database compares with a program.
type State struct {
	// Version changed the tables last. It is empty for a new database and for one that kept no note of it.
	Version string `json:"changed_by"`
	// New tells that there is nothing in the database yet.
	New bool `json:"new"`
	// Pending are the files that an upgrade would run, as schema/file.
	Pending []string `json:"pending"`
	// Newer are the files that a newer argus ran and this one does not know.
	Newer []string `json:"newer"`
	// OneWay tells that older versions cannot work with the database once Pending has run.
	OneWay bool `json:"one_way"`
}

// Upgrader is what an adapter offers whose databases outlive a program.
type Upgrader interface {
	// State compares without changing anything. When this program cannot use the database, the error says why.
	State(ctx context.Context, url string, parts []Part) (State, error)
	// Upgrade brings every part up to date in one transaction. version is noted beside what it changed.
	Upgrade(ctx context.Context, url, version string, parts []Part) error
}

// upgraders are the adapters that offer it, by URL scheme.
var upgraders = map[string]Upgrader{}

// RegisterUpgrader makes an adapter answer for the databases of a URL scheme.
func RegisterUpgrader(scheme string, u Upgrader) {
	openersMu.Lock()
	defer openersMu.Unlock()
	upgraders[scheme] = u
}

// upgraderOf is the one for a URL, nil for a database that starts empty with every program.
func upgraderOf(url string) Upgrader {
	scheme, _, _ := strings.Cut(url, ":")
	openersMu.RLock()
	defer openersMu.RUnlock()
	return upgraders[scheme]
}

// Look compares the database a URL names with the parts of a program.
func Look(ctx context.Context, url string, parts []Part) (State, error) {
	if url == "" {
		return State{}, ErrNoURL
	}
	if u := upgraderOf(url); u != nil {
		return u.State(ctx, url, parts)
	}
	return State{New: true}, nil
}

// Upgrade brings the database a URL names up to date with the parts of a program.
func Upgrade(ctx context.Context, url, version string, parts []Part) error {
	if url == "" {
		return ErrNoURL
	}
	if u := upgraderOf(url); u != nil {
		return u.Upgrade(ctx, url, version, parts)
	}
	return nil
}
