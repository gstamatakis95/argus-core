// The tools of connected MCP servers. An administrator picks the tools that rules may call. Their input and output are
// kept with the connection, so a rule is checked against them without a call.

package builtin

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jq"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules/action"
)

// listing is how long asking a server for its tools may take.
const listing = 20 * time.Second

// bearer adds the token of a server to every request.
type bearer struct {
	token string
	next  http.RoundTripper
}

// RoundTrip sends the request with the token.
func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	if b.token != "" {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer "+b.token)
	}
	return b.next.RoundTrip(r)
}

// connect opens a session with a server.
func connect(ctx context.Context, c *http.Client, url, token string) (*mcp.ClientSession, error) {
	hc := *c
	hc.Transport = bearer{token: token, next: c.Transport}
	client := mcp.NewClient(&mcp.Implementation{Name: "argus-rules", Version: "1.0.0"}, nil)
	return client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: url, HTTPClient: &hc, MaxRetries: -1,
		DisableStandaloneSSE: true}, nil)
}

// ListTools asks a server for its tools. Whether one may be repeated is what the server says of it.
func ListTools(ctx context.Context, c *http.Client, url, token string) ([]action.RemoteTool, error) {
	ctx, stop := context.WithTimeout(ctx, listing)
	defer stop()
	s, err := connect(ctx, c, url, token)
	if err != nil {
		return nil, errors.New("the server did not answer: " + plain(err))
	}
	defer func() { _ = s.Close() }()
	var out []action.RemoteTool
	for t, err := range s.Tools(ctx, nil) {
		if err != nil {
			return nil, errors.New("the server did not list its tools: " + plain(err))
		}
		x := action.RemoteTool{Name: t.Name, About: t.Description}
		x.Input, _ = t.InputSchema.(map[string]any)
		x.Output, _ = t.OutputSchema.(map[string]any)
		if a := t.Annotations; a != nil {
			x.Repeatable = a.ReadOnlyHint || a.IdempotentHint
		}
		out = append(out, x)
	}
	return out, nil
}

// MCP offers the picked tools of the connected servers.
func MCP(cs action.Connections, c *http.Client) action.Source {
	return action.Func(func(ctx context.Context, _ flow.Vocabulary) ([]action.Action, error) {
		servers, err := pick(ctx, cs, action.MCP)
		if err != nil {
			return nil, err
		}
		var out []action.Action
		for _, s := range servers {
			for _, t := range s.Tools {
				out = append(out, remote(cs, c, s, t))
			}
		}
		return out, nil
	})
}

// remote is one tool of a server as an action.
func remote(cs action.Connections, c *http.Client, s action.Connection, t action.RemoteTool) action.Action {
	give := jq.AnyType
	if t.Output != nil {
		give = flow.FromSchema(t.Output)
	}
	want := flow.FromSchema(t.Input)
	if want.Kind != jq.Object {
		want = &jq.Type{Kind: jq.Object, Open: true, Fields: map[string]*jq.Type{}}
	}
	return action.Action{Title: s.Name + ": " + t.Name, About: t.About,
		Tool: flow.Tool{Name: flow.RemoteTool(s.URL, t.Name), Repeatable: t.Repeatable, Input: want,
			Output: gives(give)},
		Do: func(ctx context.Context, r flow.Request) (any, error) {
			token, err := key(ctx, cs, s.Name)
			if err != nil {
				return nil, err
			}
			return callRemote(ctx, c, s.URL, token, t.Name, r)
		}}
}

// callRemote calls a tool of a server. Until the session is open nothing was carried out.
func callRemote(ctx context.Context, c *http.Client, url, token, name string, r flow.Request) (any, error) {
	s, err := connect(ctx, c, url, token)
	if err != nil {
		f := failed(err)
		f.Later, f.Unsure = f.Later || f.Unsure, false
		return nil, f
	}
	defer func() { _ = s.Close() }()
	res, err := s.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: r.With})
	if err != nil {
		return nil, failed(err)
	}
	var texts []string
	for _, p := range res.Content {
		if t, ok := p.(*mcp.TextContent); ok {
			texts = append(texts, t.Text)
		}
	}
	said := strings.Join(texts, "\n")
	if res.IsError {
		return nil, flow.Fault("runtime", http.StatusUnprocessableEntity, "The tool could not do it", said)
	}
	if res.StructuredContent != nil {
		return res.StructuredContent, nil
	}
	return said, nil
}
