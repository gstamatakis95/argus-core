// The agent tools of every domain as one set, for MCP, AskService and the rules.

package core

import (
	"context"
	"errors"

	"github.com/gstamatakis95/argus-core/internal/ask"
	"github.com/gstamatakis95/argus-core/internal/kit/tool"
	"github.com/gstamatakis95/argus-core/internal/reasoner"
	"github.com/gstamatakis95/argus-core/internal/review"
)

// Tool runs one agent tool in the context's scope, when the caller has the right it needs. No model is called.
func (d *Domains) Tool(ctx context.Context, name string, args []byte) (any, error) {
	if err := tool.Allow(ctx, d.Tools(), name); err != nil {
		return nil, err
	}
	b, err := d.Search.For(ctx)
	if err != nil {
		return nil, err
	}
	out, err := (&ask.Asker{B: b}).Call(ctx, name, args, nil)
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
