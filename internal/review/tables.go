// The tables of the review schema, as the store reads and versions them. Names and columns are the Python store's
// (review_items, rules, review_tags), team.py's (team_*) and active.py's (learn_*), so history reads the same.

package review

import (
	"embed"
	"io/fs"

	"github.com/gstamatakis95/argus-core/internal/kit/store"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// DBSchema is the Postgres schema of the review domain.
const DBSchema = "review"

// Migrations returns the review schema's SQL migrations; the store's own come first.
func Migrations() fs.FS {
	sub, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// Items are the review items: something an agent or a check wants a person to look at.
var Items = &store.Table{Name: "review_items", Index: []string{"target_id"}, Columns: store.Cols(
	"id", store.Text, "kind", store.Text, "target_id", store.Text, "payload", store.JSON, "status", store.Text,
	"priority", store.Real, "confidence", store.Real, "reason", store.Text, "decided_by", store.Text,
	"created_at", store.Stamp, "decided_at", store.Stamp)}

// Rules are what people taught the agents: blocked facts, forbidden names, examples and more.
var Rules = &store.Table{Name: "rules", Defaults: store.Row{"active": true}, Columns: store.Cols(
	"id", store.Text, "kind", store.Text, "payload", store.JSON, "active", store.Boolean, "created_by", store.Text,
	"source", store.Text, "created_at", store.Stamp)}

// ReviewTags hold the review state of every target a person tagged: one row per target.
var ReviewTags = &store.Table{Name: "review_tags", Key: "target_id", Columns: store.Cols(
	"target_id", store.Text, "target_kind", store.Text, "tag", store.Text, "by", store.Text, "at", store.Stamp)}

// Members are the people on the team. The token hash and presence are not versioned.
var Members = &store.Table{Name: "team_members", Defaults: store.Row{"active": true},
	Dropped: []string{"token_hash", "last_seen", "last_route"},
	Columns: store.Cols("id", store.Text, "name", store.Text, "email", store.Text, "role", store.Text,
		"token_hash", store.Text, "active", store.Boolean, "last_seen", store.Stamp, "last_route", store.Text,
		"created_at", store.Stamp)}

// Comments are the discussion threads: a thread is its first comment, replies carry its id.
var Comments = &store.Table{Name: "team_comments", Defaults: store.Row{"resolved": false},
	Index: []string{"target_id"}, Columns: store.Cols(
		"id", store.Text, "target_kind", store.Text, "target_id", store.Text, "thread_id", store.Text,
		"body", store.Text,
		"author", store.Text, "mentions", store.JSON, "resolved", store.Boolean, "resolved_by", store.Text,
		"created_at", store.Stamp)}

// Assignments are the work handed to a person.
var Assignments = &store.Table{Name: "team_assignments", Columns: store.Cols(
	"id", store.Text, "target_kind", store.Text, "target_id", store.Text, "assignee", store.Text,
	"assigned_by", store.Text, "note", store.Text, "status", store.Text, "created_at", store.Stamp,
	"done_at", store.Stamp)}

// Owners say who looks after a class or property.
var Owners = &store.Table{Name: "team_owners", Key: "target_id", Columns: store.Cols(
	"target_id", store.Text, "owner", store.Text, "set_by", store.Text, "at", store.Stamp)}

// Notifications are what a member is told.
var Notifications = &store.Table{Name: "team_notifications", Defaults: store.Row{"read": false},
	Index: []string{"member"}, Columns: store.Cols(
		"id", store.Text, "member", store.Text, "kind", store.Text, "text", store.Text, "link", store.Text,
		"actor", store.Text, "read", store.Boolean, "created_at", store.Stamp)}

// Proposals are schema changes people propose to each other.
var Proposals = &store.Table{Name: "team_proposals", Columns: store.Cols(
	"id", store.Text, "title", store.Text, "rationale", store.Text, "ops", store.JSON, "status", store.Text,
	"author", store.Text, "base_version", store.Text, "changeset_id", store.Text, "version_after", store.Text,
	"decided_by", store.Text, "decision_note", store.Text, "votes", store.JSON, "created_at", store.Stamp,
	"decided_at", store.Stamp)}

// Events are the team's activity feed.
var Events = &store.Table{Name: "team_events", Columns: store.Cols(
	"id", store.Text, "kind", store.Text, "actor", store.Text, "text", store.Text, "link", store.Text,
	"target_id", store.Text, "created_at", store.Stamp)}

// LearnEvents record what the learner believed just before each verdict. A log of its own, not versioned.
var LearnEvents = &store.Table{Name: "learn_events", Unversioned: true, Columns: store.Cols(
	"id", store.Text, "fact_id", store.Text, "label", store.Boolean, "verdict", store.Text, "p0", store.Real,
	"p", store.Real, "n_before", store.Integer, "property_id", store.Text, "reviewer", store.Text,
	"audit", store.Boolean, "decided_at", store.Stamp, "created_at", store.Stamp)}

// LearnState keeps the learner's snapshots and its last refit. Not versioned: a refit can be redone.
var LearnState = &store.Table{Name: "learn_state", Key: "key", Unversioned: true, Columns: store.Cols(
	"key", store.Text, "value", store.JSON, "created_at", store.Stamp)}

// Questions are the competency questions: what people need to ask of the knowledge, each with the query for it.
var Questions = &store.Table{Name: "competency_questions", Defaults: store.Row{"status": "active"},
	Columns: store.Cols(
		"id", store.Text, "text", store.Text, "sparql", store.Text, "expected", store.JSON, "status", store.Text)}

// Suggestions are what agents suggest over the agent tools, waiting for a person's yes or no.
var Suggestions = &store.Table{Name: "fact_suggestions", IDPrefix: "sug", Index: []string{"status", "signature"},
	Defaults: store.Row{"times": 1}, Columns: store.Cols(
		"id", store.Text, "kind", store.Text, "status", store.Text, "agent", store.Text, "why", store.Text,
		"payload", store.JSON, "fact_id", store.Text, "result_id", store.Text, "signature", store.Text,
		"times", store.Integer, "decided_by", store.Text, "note", store.Text, "created_at", store.Stamp,
		"decided_at", store.Stamp)}

// Tables lists every table of the schema.
var Tables = []*store.Table{Items, Rules, ReviewTags, Members, Comments, Assignments, Owners, Notifications,
	Proposals, Events, LearnEvents, LearnState, SavedViews, Questions, Suggestions}

// CorrectionCost is what each kind of correction costs a reviewer, in the evaluation's weighted edit cost.
var CorrectionCost = map[string]int{"accept": 0, "rename": 1, "edit_definition": 1, "retype": 2, "redomain": 2,
	"merge": 2, "split": 3, "move": 2, "delete": 1, "add": 3}
