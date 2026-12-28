// Tests of the agent test: the script does every job, wrong work scores as wrong, and a model's calls reach the tools.

package agents

import (
	"context"
	"strings"
	"sync"
	"testing"

	_ "github.com/gstamatakis95/argus-knowledge-base/internal/adapters"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
)

// quiet drops the log.
func quiet(string) {}

// TestTheScriptDoesEveryJob runs all jobs, twice with the same tokens.
func TestTheScriptDoesEveryJob(t *testing.T) {
	first, _, err := team(context.Background(), script, quiet)
	if err != nil {
		t.Fatal(err)
	}
	again, _, err := team(context.Background(), script, quiet)
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range first {
		if !r.Right || !r.Sourced || r.Errors > 0 {
			t.Errorf("%+v", r)
		}
		if r.Tokens != again[i].Tokens {
			t.Errorf("%s read %d tokens, then %d", r.Job, r.Tokens, again[i].Tokens)
		}
	}
}

// TestIdleWorkIsWrong hands in a guess with a made-up source for every job.
func TestIdleWorkIsWrong(t *testing.T) {
	guess := func(context.Context, *visit, *job) (*report, float64, error) {
		return &report{Answer: "It is done.", Known: true, Sources: []string{"ass_0000000000000000"}}, 0, nil
	}
	rs, _, err := team(context.Background(), guess, quiet)
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range rs {
		if r.Right || r.Sourced && !jobs[i].unsourced {
			t.Errorf("a guess passes: %+v", r)
		}
	}
}

// parrot asks the graph the job's own words, and hands in the facts it cites. It remembers the system prompts.
type parrot struct {
	mu      sync.Mutex
	systems map[string]bool
}

// said is an answer that calls one tool.
func said(name string, in M) (*gatewayv1.GenerateResponse, error) {
	s, err := structOf(in)
	return &gatewayv1.GenerateResponse{StopReason: "tool_use", Usage: &gatewayv1.Usage{CostUsd: 0.01},
		Content: []*gatewayv1.ContentPart{{Part: &gatewayv1.ContentPart_ToolUse{
			ToolUse: &gatewayv1.ToolUse{Id: "t1", Name: name, Input: s}}}}}, err
}

// Generate takes one turn.
func (p *parrot) Generate(_ context.Context, r *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	p.mu.Lock()
	p.systems[r.GetSystem()] = true
	p.mu.Unlock()
	last := r.GetMessages()[len(r.GetMessages())-1].GetContent()[0]
	res := last.GetToolResult()
	if res == nil {
		return said("ask_graph", M{"question": last.GetText()})
	}
	var ids []any
	for _, part := range strings.Split(res.GetContent(), `"id":"`)[1:] {
		id, _, _ := strings.Cut(part, `"`)
		ids = append(ids, id)
	}
	return said(handIn, M{"answer": res.GetContent(), "known": true, "sources": ids})
}

// TestAModelWorks runs a stand-in for a model with the skill and without it.
func TestAModelWorks(t *testing.T) {
	p := &parrot{systems: map[string]bool{}}
	out, err := Run(context.Background(), p, 1, quiet)
	if err != nil {
		t.Fatal(err)
	}
	rs, _ := out["jobs"].([]result)
	if len(rs) != len(jobs) || !rs[0].Right || !rs[0].Sourced || rs[0].Calls != 1 || rs[0].CostUSD != 0.02 {
		t.Errorf("the first job: %+v", rs[0])
	}
	if out["without_skill"] == nil || len(p.systems) != 2 {
		t.Errorf("%d kinds of prompt, want one with the skill and one without", len(p.systems))
	}
}
