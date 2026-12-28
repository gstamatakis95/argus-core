// Package action is the border between the rules and what they can do. A rule only knows the name, the input and the
// output of an action. Whether it writes a log line, posts a message, asks a model or sends an agent to look, it is
// called in the same way, and it learns nothing about rules, runs or where they are kept.
package action

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
)

// Action is one thing a rule can do.
type Action struct {
	flow.Tool
	// Title and About tell people what it does.
	Title string
	About string
	// Reads is set when the action changes nothing outside and costs nothing, so a trial run may carry it out.
	Reads bool
	// Do carries it out in the scope of the context. A failure is a *flow.Error that says whether the call was carried
	// out. Any other error means that it was not even tried, and the run tries again.
	Do func(ctx context.Context, r flow.Request) (any, error)
}

// Source offers actions in the scope of the context. The words of the ontology shape what some of them give back.
type Source interface {
	Actions(ctx context.Context, v flow.Vocabulary) ([]Action, error)
}

// Func is a source made of a function.
type Func func(ctx context.Context, v flow.Vocabulary) ([]Action, error)

// Actions calls the function.
func (f Func) Actions(ctx context.Context, v flow.Vocabulary) ([]Action, error) {
	return f(ctx, v)
}

// Join offers the actions of several sources.
func Join(sources ...Source) Source {
	return Func(func(ctx context.Context, v flow.Vocabulary) ([]Action, error) {
		var out []Action
		for _, s := range sources {
			as, err := s.Actions(ctx, v)
			if err != nil {
				return nil, err
			}
			out = append(out, as...)
		}
		return out, nil
	})
}

// Graph is what actions may read of the graph.
type Graph interface {
	// Facts are the facts that hold about a thing now, a field per property.
	Facts(ctx context.Context, entity string) (map[string]any, error)
	// Incoming lists the things whose facts lead to a thing now, by one property or by any.
	Incoming(ctx context.Context, entity, property string) ([]any, error)
}

// The kinds of connection.
const (
	Slack   = "slack"
	Webhook = "webhook"
	MCP     = "mcp"
)

// Connection is a place outside that an administrator let the rules of a namespace reach.
type Connection struct {
	Name  string       `json:"name"`
	Kind  string       `json:"kind"`
	URL   string       `json:"url"`
	Tools []RemoteTool `json:"tools"`
}

// RemoteTool is a tool of an MCP server that rules may call.
type RemoteTool struct {
	Name       string         `json:"name"`
	About      string         `json:"about"`
	Repeatable bool           `json:"repeatable"`
	Input      map[string]any `json:"input"`
	Output     map[string]any `json:"output,omitempty"`
}

// Connections gives the connections of the scope of the context, and the secret of one, empty when it has none.
type Connections interface {
	Connections(ctx context.Context) ([]Connection, error)
	Secret(ctx context.Context, name string) (string, error)
}
