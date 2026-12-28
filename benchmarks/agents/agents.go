// Package agents asks whether an agent gets its work done in Argus. It loads the sample about the Artemis program into
// core, connects over MCP as any agent does, and gives out everyday jobs: what is true now, what was true then, who
// corrected it, what two sources disagree about, what is not on record, and what to do about a gap. Each job is scored
// on the right answer, on sources that were really read, on the calls it took and on the tokens the agent had to read.
//
// Without a model a script does the jobs in the fewest calls that work. That says nothing about how clever an agent
// is, but it fails when the tools can no longer do a job, and it shows when their answers grow. With a model the agent
// finds its own way, once with the skill of the plugin and once without.
package agents

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/server"
)

// M is a JSON object.
type M = map[string]any

// namespace is where the sample goes, and seed what its ids are drawn from.
const (
	namespace = "agent-test"
	seed      = 11
)

// opened counts the places, so that each has a database of its own.
var opened atomic.Int64

// place is one argus with the sample in it, and a connection to its tools.
type place struct {
	server *server.Server
	web    *httptest.Server
	agent  *mcp.ClientSession
	tools  []*mcp.Tool
}

// named puts the namespace on every request.
type named struct{}

// RoundTrip sends one request.
func (named) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("X-Argus-Namespace", namespace)
	return http.DefaultTransport.RoundTrip(r)
}

// open starts core in the memory of the process, loads the sample and connects.
func open(ctx context.Context) (*place, error) {
	d, err := core.Open(ctx, core.Options{URL: fmt.Sprintf("memory://agents%d", opened.Add(1))})
	if err != nil {
		return nil, err
	}
	p := &place{server: server.Of(d, server.Options{})}
	sc, err := scope.New("", namespace)
	if err == nil {
		err = d.Namespaces.Fill(textutil.WithIDs(ctx, seed), sc, "artemis", "")
	}
	if err == nil {
		err = correct(ctx, d, sc)
	}
	if err != nil {
		p.close()
		return nil, err
	}
	p.web = httptest.NewServer(p.server.Handler())
	c := mcp.NewClient(&mcp.Implementation{Name: "agent-test", Version: "1"}, nil)
	p.agent, err = c.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: p.web.URL + "/mcp",
		HTTPClient: &http.Client{Transport: named{}}, DisableStandaloneSSE: true}, nil)
	if err == nil {
		var l *mcp.ListToolsResult
		if l, err = p.agent.ListTools(ctx, nil); err == nil {
			p.tools = l.Tools
			return p, nil
		}
	}
	p.close()
	return nil, err
}

// correct has a person change a fact, since the sample comes without any decisions.
func correct(ctx context.Context, d *core.Domains, sc scope.Scope) error {
	ctx = scope.With(ctx, sc)
	k, err := d.Knowledge.For(ctx, sc)
	if err != nil {
		return err
	}
	rows, err := k.Store().Rows(ctx, knowledge.Assertions, store.Query{Where: expr.And(
		expr.Eq("value", "approximately 10-day"), expr.Eq("status", "committed")), Limit: 1})
	if err == nil && len(rows) == 0 {
		err = errors.New("the sample has no duration of Artemis II")
	}
	if err != nil {
		return err
	}
	_, err = k.EditFact(ctx, store.Str(rows[0], "id"), knowledge.FactEdit{Value: "10 days", HasValue: true},
		"Ana Reviewer", "It came back after ten days")
	return err
}

// close ends the connection and the server.
func (p *place) close() {
	if p.agent != nil {
		_ = p.agent.Close()
	}
	if p.web != nil {
		p.web.Close()
	}
	p.server.Close()
}

// get reads an address of the API, as the workbench does.
func (p *place) get(ctx context.Context, address string) (any, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, p.web.URL+address, nil)
	if err != nil {
		return nil, err
	}
	res, err := (&http.Client{Transport: named{}}).Do(r)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answers %s", address, res.Status)
	}
	var out any
	err = json.NewDecoder(res.Body).Decode(&out)
	return out, err
}

// visit is one agent at one job: what it called and what it read.
type visit struct {
	p      *place
	calls  int
	failed int
	read   strings.Builder
}

// call runs a tool and returns its text, and whether it was an error the agent can read.
func (v *visit) call(ctx context.Context, name string, args M) (string, bool, error) {
	v.calls++
	res, err := v.p.agent.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return "", true, err
	}
	var b strings.Builder
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			b.WriteString(t.Text)
		}
	}
	if res.IsError {
		v.failed++
	}
	v.read.WriteString(b.String())
	return b.String(), res.IsError, nil
}

// report is what an agent hands in. Sources are ids of facts or passages.
type report struct {
	Answer  string   `json:"answer"`
	Known   bool     `json:"known"`
	Sources []string `json:"sources"`
}

// sourced tells whether the report names sources, and only ones that the agent has read.
func (r *report) sourced(read string) bool {
	for _, id := range r.Sources {
		if len(id) < 8 || !strings.Contains(read, id) {
			return false
		}
	}
	return len(r.Sources) > 0
}

// says tells whether the answer has all of some texts. Case and thousands separators do not matter.
func (r *report) says(all ...string) bool {
	got := strings.ToLower(strings.ReplaceAll(r.Answer, ",", ""))
	for _, x := range all {
		if !strings.Contains(got, strings.ToLower(x)) {
			return false
		}
	}
	return true
}

// result is one job done.
type result struct {
	Job     string  `json:"job"`
	Right   bool    `json:"right"`
	Sourced bool    `json:"sourced"`
	Calls   int     `json:"calls"`
	Errors  int     `json:"errors"`
	Tokens  int     `json:"tokens_read"`
	Answer  string  `json:"answer"`
	Problem string  `json:"problem,omitempty"`
	CostUSD float64 `json:"cost_usd,omitempty"`
}

// worker does one job.
type worker func(ctx context.Context, v *visit, j *job) (*report, float64, error)

// score gives a job to a worker and scores what it hands in.
func score(ctx context.Context, p *place, j *job, do worker) (result, error) {
	v := &visit{p: p}
	rep, cost, err := do(ctx, v, j)
	if err != nil {
		return result{}, fmt.Errorf("%s: %w", j.name, err)
	}
	r := result{Job: j.name, Calls: v.calls, Errors: v.failed, CostUSD: cost,
		Tokens: int(llmgateway.EstimateTokens(v.read.String()))}
	if rep == nil {
		r.Problem = "gave up"
		return r, nil
	}
	r.Answer = rep.Answer
	r.Sourced = j.unsourced || rep.sourced(v.read.String())
	r.Right, err = j.right(ctx, p, rep)
	return r, err
}

// team does every job with one worker, in an argus of its own. The last job adds to the graph that the others
// ask, so it waits for them.
func team(ctx context.Context, do worker, log func(string)) ([]result, int, error) {
	p, err := open(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer p.close()
	out := make([]result, len(jobs))
	runs := make([]func() error, len(jobs))
	for i := range jobs {
		runs[i] = func() (err error) {
			out[i], err = score(ctx, p, &jobs[i], do)
			return err
		}
	}
	last := len(runs) - 1
	if err := cmp.Or(pipeline.Parallel(runs[:last]...), runs[last]()); err != nil {
		return nil, 0, err
	}
	for _, r := range out {
		log(fmt.Sprintf("%s: right %v, sourced %v, %d calls, %d tokens", r.Job, r.Right, r.Sourced, r.Calls, r.Tokens))
	}
	b, err := json.Marshal(p.tools)
	return out, int(llmgateway.EstimateTokens(string(b))), err
}

// summed are the scores of one worker over every job.
type summed struct{ right, sourced, calls, errors, tokens float64 }

// sum averages results.
func sum(rs []result) summed {
	var s summed
	n := float64(max(1, len(rs)))
	for _, r := range rs {
		if r.Right {
			s.right += 1 / n
		}
		if r.Sourced {
			s.sourced += 1 / n
		}
		s.calls += float64(r.Calls) / n
		s.errors += float64(r.Errors) / n
		s.tokens += float64(r.Tokens) / n
	}
	return s
}

// gates are the scores with what they need to be.
func (s summed) gates(right float64, listing int) []M {
	gate := func(name, op string, v, bound float64) M {
		v = metrics.Round(v, 4)
		return M{"gate": name, "value": v, "threshold": fmt.Sprintf("%s %v", op, bound), "hard": false,
			"passed": op == ">=" && v >= bound || op == "<=" && v <= bound}
	}
	return []M{
		gate("jobs done right", ">=", s.right, right),
		gate("answers with sources that were read", ">=", s.sourced, right),
		gate("calls per job", "<=", s.calls, 5),
		gate("tokens read per job", "<=", s.tokens, 4000),
		gate("tokens to list the tools", "<=", float64(listing), 8000),
	}
}

// Run scores the script, or a model when there is one.
func Run(ctx context.Context, gen llmgateway.Generator, budget float64, log func(string)) (M, error) {
	if gen == nil {
		rs, listing, err := team(ctx, script, log)
		if err != nil {
			return nil, err
		}
		return M{"agent": "script", "jobs": rs, "gates": sum(rs).gates(1, listing)}, nil
	}
	with, listing, err := team(ctx, model(gen, budget, true), log)
	if err != nil {
		return nil, err
	}
	without, _, err := team(ctx, model(gen, budget, false), log)
	if err != nil {
		return nil, err
	}
	bare := sum(without)
	return M{"agent": "model", "jobs": with, "jobs_without_skill": without, "gates": sum(with).gates(0.9, listing),
		"without_skill": M{"right": metrics.Round(bare.right, 4), "sourced": metrics.Round(bare.sourced, 4),
			"calls": metrics.Round(bare.calls, 2), "tokens": metrics.Round(bare.tokens, 0)}}, nil
}
