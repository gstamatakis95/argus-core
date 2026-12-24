// A model at work: it gets the tools as MCP lists them, calls what it wants, and hands in a report.

package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/protobuf/types/known/structpb"

	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/plugins"
	"github.com/gstamatakis95/argus-core/ports/llmgateway"
)

const (
	// turns is how often a model may answer before it has given up.
	turns = 16
	// handIn is the tool that ends a job.
	handIn = "hand_in"
	// step names the calls to the LLM Gateway.
	step = "agent_test"
)

// brief is what every model is told.
const brief = "You work for a company that keeps its knowledge in Argus. Do the job you are given with the tools. " +
	"Today is %s. Nobody can answer questions, so decide yourself. When you are done, call hand_in once.\n\n%s"

// reportSchema is the input of hand_in.
var reportSchema = M{"type": "object", "required": []any{"answer", "known", "sources"}, "properties": M{
	"answer":  M{"type": "string", "description": "The answer in one or two sentences, or what you did."},
	"known":   M{"type": "boolean", "description": "False when Argus has nothing on record that answers it."},
	"sources": M{"type": "array", "items": M{"type": "string"}, "description": "The ids of the facts it rests on."},
}}

// structOf turns JSON into the form of the contract.
func structOf(v any) (*structpb.Struct, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	out := &structpb.Struct{}
	return out, out.UnmarshalJSON(b)
}

// offered are the tools of the place and hand_in.
func offered(ts []*mcp.Tool) ([]*gatewayv1.Tool, error) {
	var out []*gatewayv1.Tool
	for _, t := range append(ts[:len(ts):len(ts)], &mcp.Tool{Name: handIn, Description: "Hand in the result.",
		InputSchema: reportSchema}) {
		s, err := structOf(t.InputSchema)
		if err != nil {
			return nil, fmt.Errorf("the schema of %s: %w", t.Name, err)
		}
		out = append(out, &gatewayv1.Tool{Name: t.Name, Description: t.Description, InputSchema: s})
	}
	return out, nil
}

// model is a worker that asks a model what to do next.
func model(gen llmgateway.Generator, budget float64, skill bool) worker {
	return func(ctx context.Context, v *visit, j *job) (*report, float64, error) {
		tools, err := offered(v.p.tools)
		if err != nil {
			return nil, 0, err
		}
		help := v.p.agent.InitializeResult().Instructions
		if skill {
			_, body, _ := strings.Cut(strings.TrimPrefix(plugins.Skill, "---"), "\n---\n")
			help += "\n\n" + strings.TrimSpace(body)
		}
		req := &gatewayv1.GenerateRequest{Context: &gatewayv1.CallContext{Step: step, BudgetUsd: budget},
			Model: llmgateway.Resolve(ctx, step, nil), Tools: tools,
			System:   fmt.Sprintf(brief, time.Now().Format(time.DateOnly), help),
			Messages: []*gatewayv1.Message{textOf("user", j.ask)}, MaxTokens: 4000}
		cost := 0.0
		for range turns {
			out, err := gen.Generate(ctx, req)
			if err != nil {
				return nil, cost, err
			}
			cost += out.GetUsage().GetCostUsd()
			req.Messages = append(req.Messages, &gatewayv1.Message{Role: "assistant", Content: out.GetContent()})
			next, rep := v.answer(ctx, out.GetContent())
			if rep != nil {
				return rep, cost, nil
			}
			req.Messages = append(req.Messages, next)
		}
		return nil, cost, nil
	}
}

// textOf is a message of words.
func textOf(role, text string) *gatewayv1.Message {
	return &gatewayv1.Message{Role: role, Content: []*gatewayv1.ContentPart{
		{Part: &gatewayv1.ContentPart_Text{Text: text}}}}
}

// answer runs the tools a model called and makes the message with their results, or returns the report it handed in.
func (v *visit) answer(ctx context.Context, said []*gatewayv1.ContentPart) (*gatewayv1.Message, *report) {
	next := &gatewayv1.Message{Role: "user"}
	for _, part := range said {
		use := part.GetToolUse()
		if use == nil {
			continue
		}
		if use.GetName() == handIn {
			b, _ := use.GetInput().MarshalJSON()
			r := &report{}
			if json.Unmarshal(b, r) == nil {
				return nil, r
			}
		}
		text, bad, err := v.call(ctx, use.GetName(), use.GetInput().AsMap())
		if err != nil {
			text = err.Error()
			v.failed++
		}
		next.Content = append(next.Content, &gatewayv1.ContentPart{Part: &gatewayv1.ContentPart_ToolResult{
			ToolResult: &gatewayv1.ToolResult{ToolUseId: use.GetId(), Content: text, IsError: bad}}})
	}
	if len(next.Content) == 0 {
		return textOf("user", "Call hand_in with the result."), nil
	}
	return next, nil
}
