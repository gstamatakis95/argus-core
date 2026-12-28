// The agent tools of every domain as one set, for MCP, AskService and the rules.

package core

import (
	"bytes"
	"context"
	"errors"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/ask"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/tool"
	"github.com/gstamatakis95/argus-knowledge-base/internal/reasoner"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
)

// Tool runs one agent tool in the context's scope, when the caller has the right it needs. Arguments that do not fit
// are answered with what to pass instead, and a name in the place of an id is understood. No model is called.
func (d *Domains) Tool(ctx context.Context, name string, args []byte) (any, error) {
	if err := tool.Allow(ctx, d.Tools(), name); err != nil {
		return nil, err
	}
	b, err := d.Search.For(ctx)
	if err != nil {
		return nil, err
	}
	a := &ask.Asker{B: b}
	all := d.Tools()
	if i := slices.IndexFunc(all, func(t tool.Tool) bool { return t.Name == name }); i >= 0 {
		if why := all[i].Check(args); why != "" {
			return map[string]any{"error": why}, nil
		}
		if ctx, err = d.Enter(ctx, !all[i].Writes && !all[i].Edits); err != nil {
			return nil, err
		}
		if in, ok := asksForNews(args); ok && name == newsTool {
			return d.news(ctx, in)
		}
		meant, why, err := a.Mean(ctx, args)
		if err != nil {
			return nil, err
		}
		if why != "" {
			return map[string]any{"error": why}, nil
		}
		args = meant
	}
	out, err := a.Call(ctx, name, args, nil)
	if errors.Is(err, tool.ErrNoTool) {
		return tool.CallIn(ctx, d.toolsets(), name, args)
	}
	return out, err
}

// Tools lists the agent tools of every domain.
func (d *Domains) Tools() []tool.Tool {
	return tool.All(ask.Tools(), d.toolsets())
}

// toolsets are the tools of the domains besides Ask.
func (d *Domains) toolsets() []tool.Set {
	sets := []tool.Set{reasoner.Toolset{S: d.Reasoner}, review.Toolset{R: d.Review}}
	if d.Views != nil {
		sets = append(sets, d.Views)
	}
	return sets
}

// agentTools are the agent tools of every domain as one set.
type agentTools struct {
	d *Domains
}

// Tools lists the tools.
func (a agentTools) Tools() []tool.Tool {
	return a.d.Tools()
}

// Call runs a tool.
func (a agentTools) Call(ctx context.Context, name string, args []byte) (any, error) {
	return a.d.Tool(ctx, name, args)
}

// Unnamed says which argument with an id holds none, and what was probably meant. A name in the place of an id is
// answered with the id.
func (d *Domains) Unnamed(ctx context.Context, args []byte) (string, error) {
	b, err := d.Search.For(ctx)
	if err != nil {
		return "", err
	}
	meant, why, err := (&ask.Asker{B: b}).Mean(ctx, args)
	if err != nil || why != "" || bytes.Equal(meant, args) {
		return why, err
	}
	return "Ids are needed here, not names. With ids the arguments are " + string(meant) + ".", nil
}
