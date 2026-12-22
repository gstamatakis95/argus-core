// Package builtin holds the actions that come with Argus: a log line, a web hook, a Slack message, a question to a
// model, an agent that looks into something, two reads of the graph, and the tools of connected MCP servers. Each is
// an action.Source of its own, so any of them can be left out or replaced.
package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/flow"
	"github.com/gstamatakis95/argus-core/internal/kit/jq"
	"github.com/gstamatakis95/argus-core/internal/kit/outbound"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/rules/action"
)

// named is the full name of a built-in action.
func named(name string) string {
	return name + ":1.0.0@default"
}

// Standard names the built-in actions that every namespace has.
var Standard = []string{named("log"), named("webhook"), named("slack-post"), named("ask-model"), named("investigate"),
	named("graph-facts"), named("graph-incoming")}

// gives says that an action always gives the same type.
func gives(t *jq.Type) func(map[string]*jq.Type) *jq.Type {
	return func(map[string]*jq.Type) *jq.Type { return t }
}

// only offers one action in every scope.
func only(a action.Action) action.Source {
	return action.Func(func(context.Context, flow.Vocabulary) ([]action.Action, error) {
		return []action.Action{a}, nil
	})
}

// text reads a text argument.
func text(with map[string]any, name string) string {
	s, _ := with[name].(string)
	return s
}

// Log writes a line to the log of the process.
func Log(l *slog.Logger) action.Source {
	return only(action.Action{Title: "Write a log line", About: "Writes a line to the log of the server.",
		Tool: flow.Tool{Name: named("log"), Repeatable: true, Output: gives(jq.NullType),
			Input: jq.Record(map[string]*jq.Type{"text": jq.StringType, "data": jq.AnyType})},
		Do: func(ctx context.Context, r flow.Request) (any, error) {
			s, _ := scope.From(ctx)
			l.InfoContext(ctx, "rule: "+text(r.With, "text"), "tenant", s.Tenant, "namespace", s.Namespace,
				"run", r.Run,
				"data", r.With["data"])
			return nil, nil
		}})
}

// Reads offers the two reads of the graph. graph gives the graph of the scope of a context.
func Reads(graph func(ctx context.Context) (action.Graph, error)) action.Source {
	return action.Func(func(_ context.Context, v flow.Vocabulary) ([]action.Action, error) {
		facts := action.Action{Title: "Read the facts of a thing", Reads: true,
			About: "Gives the facts that hold about a thing now, one field per property.",
			Tool: flow.Tool{Name: named("graph-facts"), Repeatable: true,
				Input:  jq.Record(map[string]*jq.Type{"entity": jq.StringType}),
				Output: func(with map[string]*jq.Type) *jq.Type { return factsType(v, with["entity"]) }},
			Do: func(ctx context.Context, r flow.Request) (any, error) {
				g, err := graph(ctx)
				if err != nil {
					return nil, err
				}
				return g.Facts(ctx, text(r.With, "entity"))
			}}
		incoming := action.Action{Title: "List what points to a thing", Reads: true,
			About: "Lists the things whose facts lead to a thing now, by one property or by any.",
			Tool: flow.Tool{Name: named("graph-incoming"), Repeatable: true, Output: gives(flow.ThingsType(v)),
				Input: jq.Record(map[string]*jq.Type{"entity": jq.StringType, "property": propertyType(v).Optional()})},
			Do: func(ctx context.Context, r flow.Request) (any, error) {
				g, err := graph(ctx)
				if err != nil {
					return nil, err
				}
				return g.Incoming(ctx, text(r.With, "entity"), text(r.With, "property"))
			}}
		return []action.Action{facts, incoming}, nil
	})
}

// factsType is the type of the facts of the thing an argument names.
func factsType(v flow.Vocabulary, entity *jq.Type) *jq.Type {
	if entity == nil {
		return jq.AnyType
	}
	return flow.FactsType(v, entity.Of)
}

// propertyType is a text that names a property.
func propertyType(v flow.Vocabulary) *jq.Type {
	var ids []string
	for _, p := range v.Properties() {
		ids = append(ids, p.ID)
	}
	return jq.OneOf(ids...)
}

// failed turns the error of a request into what the run needs to know: whether it was carried out.
func failed(err error) *flow.Error {
	f := flow.Fault("communication", http.StatusServiceUnavailable, "The other side did not answer", plain(err))
	switch {
	case errors.Is(err, outbound.ErrInside):
		return flow.Fault("configuration", http.StatusBadRequest, "The address cannot be used",
			outbound.ErrInside.Error())
	case outbound.NotSent(err):
		f.Later = true
	default:
		f.Unsure = true
	}
	return f
}

// plain is an error without the address, which may hold a secret.
func plain(err error) string {
	msg := err.Error()
	if i := strings.LastIndex(msg, `": `); i >= 0 {
		msg = msg[i+3:]
	}
	return msg
}

// refusedBy turns an HTTP status that is not a success into an error.
func refusedBy(status int, detail string) *flow.Error {
	title := fmt.Sprintf("The other side answered %d", status)
	switch {
	case status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable:
		f := flow.Fault("communication", status, title, detail)
		f.Later = true
		return f
	case status == http.StatusUnauthorized:
		return flow.Fault("authentication", status, title, detail)
	case status == http.StatusForbidden:
		return flow.Fault("authorization", status, title, detail)
	case status >= http.StatusInternalServerError:
		f := flow.Fault("communication", status, title, detail)
		f.Unsure = true
		return f
	}
	return flow.Fault("communication", status, title, detail)
}

// pick lists the connections of a kind.
func pick(ctx context.Context, c action.Connections, kind string) ([]action.Connection, error) {
	all, err := c.Connections(ctx)
	if err != nil {
		return nil, err
	}
	var out []action.Connection
	for _, x := range all {
		if x.Kind == kind {
			out = append(out, x)
		}
	}
	return out, nil
}

// names lists the names of connections.
func names(cs []action.Connection) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Name
	}
	return out
}

// compact writes a value as JSON.
func compact(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}
