// The tables of the alerts schema, as the store reads and versions them. Names and columns are the Python store's.

package alerts

import (
	"embed"
	"io/fs"

	"github.com/gstamatakis95/argus-core/internal/kit/store"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Schema is the Postgres schema of the alerts domain.
const Schema = "alerts"

// Migrations returns the alerts schema's SQL migrations; the store's own come first.
func Migrations() fs.FS {
	sub, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// Watches are what each person watches: an entity, a class, a property or a fact.
var Watches = &store.Table{Name: "alert_watches", IDPrefix: "ale",
	Unique: [][]string{{"member", "target_id"}}, Columns: store.Cols(
		"id", store.Text, "member", store.Text, "target_kind", store.Text, "target_id", store.Text, "scope", store.Text,
		"properties", store.JSON, "kinds", store.JSON, "created_at", store.Stamp)}

// AlertRows are the alerts raised, one per person and event.
var AlertRows = &store.Table{Name: "alerts", IDPrefix: "alr",
	Unique: [][]string{{"member", "dedupe"}}, Index: []string{"dedupe"}, Columns: store.Cols(
		"id", store.Text, "member", store.Text, "kind", store.Text, "event", store.Text, "title", store.Text,
		"fact_id", store.Text, "other_fact_id", store.Text, "entity_id", store.Text, "property_id", store.Text,
		"payload", store.JSON, "why", store.JSON, "dedupe", store.Text, "notification_id", store.Text,
		"state", store.Text, "snoozed_until", store.Moment, "event_at", store.Moment, "created_at", store.Stamp,
		"done_at", store.Stamp)}

// Prefs are each person's alert preferences.
var Prefs = &store.Table{Name: "alert_prefs", Key: "member", Columns: store.Cols(
	"member", store.Text, "reviewed", store.Boolean, "assigned", store.Boolean, "owned", store.Boolean,
	"soon_days", store.Integer, "updated_at", store.Stamp)}

// Tables lists every table of the schema.
var Tables = []*store.Table{Watches, AlertRows, Prefs}
