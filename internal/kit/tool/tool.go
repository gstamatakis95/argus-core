// Package tool is what the agent tools of the domains have in common. A domain embeds its tools' names, descriptions
// and input schemas as JSON and implements Set, the MCP server and AskService offer the tools of every domain.
package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Tool is one agent tool as agents see it.
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
	Writes      bool           `json:"writes,omitempty"` // it leaves something for a person to decide
	Edits       bool           `json:"edits,omitempty"`  // it changes things at once, and may delete some
}

// ErrNoTool marks a call to a tool that does not exist.
var ErrNoTool = errors.New("no such tool")

// Set is the tools of one domain. Call runs a tool with its JSON arguments in the context's scope. A tool that cannot
// answer as asked returns {"error": ...}, and a name that is not in the set gives ErrNoTool.
type Set interface {
	Tools() []Tool
	Call(ctx context.Context, name string, args []byte) (any, error)
}

// Parse reads tools from their embedded JSON, sorted by name.
func Parse(b []byte) []Tool {
	var out []Tool
	if err := json.Unmarshal(b, &out); err != nil {
		panic(err)
	}
	return sorted(out)
}

// sorted orders tools by name.
func sorted(ts []Tool) []Tool {
	slices.SortFunc(ts, func(a, b Tool) int { return strings.Compare(a.Name, b.Name) })
	return ts
}

// Unknown is the error of a call to a tool that does not exist.
func Unknown(name string) error {
	return fmt.Errorf("%w: %s", ErrNoTool, name)
}

// All lists some tools and those of the sets, sorted by name.
func All(own []Tool, sets []Set) []Tool {
	out := slices.Clone(own)
	for _, s := range sets {
		out = append(out, s.Tools()...)
	}
	return sorted(out)
}

// CallIn runs a tool of the first set that has it.
func CallIn(ctx context.Context, sets []Set, name string, args []byte) (any, error) {
	for _, s := range sets {
		out, err := s.Call(ctx, name, args)
		if !errors.Is(err, ErrNoTool) {
			return out, err
		}
	}
	return nil, Unknown(name)
}
