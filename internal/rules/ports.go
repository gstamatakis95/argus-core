// The borders of the rules service. It reaches the graph only through Graph, and whatever it does goes through
// action.Source. Neither side knows how rules are kept or run.

package rules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules/action"
)

// Graph is the graph of one scope as the rules service sees it. Package rulestest holds the contract an
// implementation must meet.
type Graph interface {
	action.Graph
	// Vocabulary gives the classes and properties rules can name.
	Vocabulary(ctx context.Context) (flow.Vocabulary, error)
	// Publish makes these the rules that every later change is matched against, in the save that makes the change.
	Publish(ctx context.Context, defs []flow.Def) error
	// Matches lists the matches that were not taken yet, the oldest first. A match is there if and only if its change
	// was saved.
	Matches(ctx context.Context, limit int) ([]Match, error)
	// Take forgets a match.
	Take(ctx context.Context, id string) error
	// Stands tells whether a change is still how things are.
	Stands(ctx context.Context, change json.RawMessage) (bool, error)
	// Past lists the last changes, of one entity or of the whole graph, the newest first.
	Past(ctx context.Context, entity string, limit int) ([]Event, error)
	// WouldStart counts what already holds and fits some rules.
	WouldStart(ctx context.Context, defs []flow.Def) (int, error)
	// StartNow matches what already holds against some rules, and fails when that gives more than limit matches.
	StartNow(ctx context.Context, defs []flow.Def, limit int) (int, error)
}

// Match is a rule that a change started. Change is only read by the graph again. Data is what the rule sees.
type Match struct {
	ID      string
	Rule    string
	Version int
	Change  json.RawMessage
	Data    map[string]any
	// Fault says why the condition of the rule could not be worked out.
	Fault string
	Due   time.Time
	// Holds is set for a match of what held already when the rule was published.
	Holds bool
}

// Event is a change that happened.
type Event struct {
	At   time.Time
	Data map[string]any
}

// Graphs gives the graph of a scope.
type Graphs func(ctx context.Context, s scope.Scope) (Graph, error)

// The kinds of refusal. Every error of the service that a person can do something about is one of them.
var (
	ErrNotFound = errors.New("not found")
	ErrInvalid  = errors.New("invalid")
	ErrConflict = errors.New("conflict")
)

// refused is a refusal with its message.
type refused struct {
	kind error
	msg  string
}

// Error is the message.
func (r *refused) Error() string { return r.msg }

// Unwrap is the kind.
func (r *refused) Unwrap() error { return r.kind }

// refuse makes a refusal.
func refuse(kind error, format string, a ...any) error {
	return &refused{kind: kind, msg: fmt.Sprintf(format, a...)}
}
