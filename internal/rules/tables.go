// The tables of the rules service. A published version is never changed, and every action of a person is an event, so
// the history is complete without the version log.

package rules

import (
	"embed"
	"encoding/json"
	"io/fs"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// Schema is the database schema of the rules service.
const Schema = "rules"

//go:embed migrations/*.sql
var migrations embed.FS

// Migrations are the migrations of the rules service.
func Migrations() fs.FS {
	f, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	return f
}

var (
	rulesTable = &store.Table{Name: "rules", Unversioned: true, Columns: store.Cols("id", store.Text,
		"title", store.Text, "summary", store.Text, "state", store.Text, "note", store.Text, "version", store.Integer,
		"source", store.Text, "draft", store.Text, "created_at", store.Stamp, "created_by", store.Text,
		"updated_at", store.Stamp, "updated_by", store.Text, "live_since", store.Stamp)}
	versionsTable = &store.Table{Name: "rule_versions", Unversioned: true, Columns: store.Cols("id", store.Text,
		"rule_id", store.Text, "version", store.Integer, "source", store.Text, "published_at", store.Stamp,
		"published_by", store.Text)}
	eventsTable = &store.Table{Name: "rule_events", Unversioned: true, IDPrefix: "rev", Columns: store.Cols(
		"id", store.Text, "subject", store.Text, "kind", store.Text, "author", store.Text, "at", store.Stamp,
		"detail", store.Text)}
	runsTable = &store.Table{Name: "rule_runs", Unversioned: true, Columns: store.Cols("id", store.Text,
		"rule_id", store.Text, "rule_version", store.Integer, "state", store.Text, "about", store.Text,
		"change", store.JSON, "event", store.JSON, "turn", store.Integer, "tries", store.Integer, "step", store.Text,
		"fault", store.JSON, "due", store.Stamp, "begins", store.Stamp, "created_at", store.Stamp,
		"updated_at", store.Stamp)}
	stepsTable = &store.Table{Name: "rule_steps", Unversioned: true, Columns: store.Cols("id", store.Text,
		"run_id", store.Text, "entry", store.JSON, "created_at", store.Stamp)}
	connectionsTable = &store.Table{Name: "rule_connections", Unversioned: true, Columns: store.Cols("id", store.Text,
		"kind", store.Text, "url", store.Text, "tools", store.JSON, "secret", store.Boolean, "updated_at", store.Stamp,
		"updated_by", store.Text)}
	secretsTable = &store.Table{Name: "rule_secrets", Unversioned: true, Columns: store.Cols("id", store.Text,
		"sealed", store.Text)}
)

// Tables lists the tables.
func Tables() []*store.Table {
	return []*store.Table{rulesTable, versionsTable, eventsTable, runsTable, stepsTable, connectionsTable, secretsTable}
}

// stamp writes a time as the store keeps it.
func stamp(t time.Time) string {
	return bitemporal.Micros(t)
}

// timeOf reads a time of a row.
func timeOf(r store.Row, col string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, store.Str(r, col))
	return t.UTC()
}

// into reads a JSON column into v.
func into(r store.Row, col string, v any) error {
	if r[col] == nil {
		return nil
	}
	b, err := json.Marshal(r[col])
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}
