// The tables of the review schema, as the store reads and versions them.

package review

import (
	"embed"
	"io/fs"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// DBSchema is the Postgres schema of the review domain.
const DBSchema = "review"

// Migrations returns the review schema's SQL migrations. The store's own come first.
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

// presence is when and where each member was last seen. It is of now only, so a clone starts without it.
var presence = &store.Table{Name: "team_presence", Key: "name", Unversioned: true, Columns: store.Cols(
	"name", store.Text, "at", store.Stamp, "route", store.Text)}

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

// learnEvents record what the learner believed just before each verdict. A log of its own, not versioned.
var learnEvents = &store.Table{Name: "learn_events", Unversioned: true, Columns: store.Cols(
	"id", store.Text, "fact_id", store.Text, "label", store.Boolean, "verdict", store.Text, "p0", store.Real,
	"p", store.Real, "n_before", store.Integer, "property_id", store.Text, "reviewer", store.Text,
	"audit", store.Boolean, "decided_at", store.Stamp, "created_at", store.Stamp)}

// learnState keeps the learner's snapshots and its last refit. Not versioned: a refit can be redone.
var learnState = &store.Table{Name: "learn_state", Key: "key", Unversioned: true, Columns: store.Cols(
	"key", store.Text, "value", store.JSON, "created_at", store.Stamp)}

// Suggestions are what agents suggest over the agent tools, waiting for a person's yes or no.
var Suggestions = &store.Table{Name: "fact_suggestions", IDPrefix: "sug", Index: []string{"status", "signature"},
	Defaults: store.Row{"times": 1}, Columns: store.Cols(
		"id", store.Text, "kind", store.Text, "status", store.Text, "agent", store.Text, "why", store.Text,
		"payload", store.JSON, "fact_id", store.Text, "result_id", store.Text, "signature", store.Text,
		"times", store.Integer, "decided_by", store.Text, "note", store.Text, "created_at", store.Stamp,
		"decided_at", store.Stamp)}

// AgentChanges are the changes agents made over MCP, each with what is needed to take it back.
var AgentChanges = &store.Table{Name: "agent_changes", IDPrefix: "chg", Unversioned: true, Columns: store.Cols(
	"id", store.Text, "operation", store.Text, "actor", store.Text, "things", store.JSON, "summary", store.JSON,
	"undone_by", store.Text, "undone_at", store.Stamp, "created_at", store.Stamp)}

// tables lists every table of the schema.
var tables = []*store.Table{Items, Rules, ReviewTags, presence, Comments, Assignments, Owners, Notifications,
	Proposals, Events, learnEvents, learnState, savedViews, Suggestions, AgentChanges}

// CorrectionCost is what each kind of correction costs a reviewer, in the evaluation's weighted edit cost.
var CorrectionCost = map[string]int{"accept": 0, "rename": 1, "edit_definition": 1, "retype": 2, "redomain": 2,
	"merge": 2, "split": 3, "move": 2, "delete": 1, "add": 3}
