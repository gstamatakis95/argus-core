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
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/plugins"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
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

// get makes a call that reads, as the workbench does.
func (p *place) get(ctx context.Context, address string, asks M) (any, error) {
	body, err := json.Marshal(asks)
	if err != nil {
		return nil, err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, p.web.URL+"/"+address, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	r.Header.Set("Content-Type", "application/json")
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
		v = basic.Round(v, 4)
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
		"without_skill": M{"right": basic.Round(bare.right, 4), "sourced": basic.Round(bare.sourced, 4),
			"calls": basic.Round(bare.calls, 2), "tokens": basic.Round(bare.tokens, 0)}}, nil
}

// The jobs: what is asked, how a script does it in few calls, and what a right answer is. The sample they are about is
// internal/core/data/artemis.yaml.

// job is one thing to do. An unsourced job has no fact to name.
type job struct {
	name, ask string
	unsourced bool
	script    func(s *steps) *report
	right     func(ctx context.Context, p *place, r *report) (bool, error)
}

// steps runs the calls of a script and keeps the first thing that went wrong.
type steps struct {
	ctx context.Context
	v   *visit
	err error
}

// do calls a tool and decodes its answer.
func (s *steps) do(name string, args M) any {
	if s.err != nil {
		return nil
	}
	text, bad, err := s.v.call(s.ctx, name, args)
	if s.err = err; err != nil {
		return nil
	}
	if bad {
		s.err = fmt.Errorf("%s: %s", name, text)
		return nil
	}
	var out any
	s.err = json.Unmarshal([]byte(text), &out)
	return out
}

// graph asks the graph and hands in its answer with every fact it cites.
func (s *steps) graph(args M) *report {
	out, _ := s.do("ask_graph", args).(M)
	return cited(out)
}

// cited is the report of an answer of the graph.
func cited(out M) *report {
	r := &report{}
	r.Answer, _ = out["answer"].(string)
	cs, _ := out["citations"].([]any)
	for _, c := range cs {
		m, _ := c.(M)
		id, _ := m["id"].(string)
		r.Sources = append(r.Sources, id)
	}
	r.Known = len(r.Sources) > 0
	return r
}

// entity finds the id of a thing.
func (s *steps) entity(name string) string {
	found, _ := s.do("search_entities", M{"query": name, "limit": 3}).([]any)
	if len(found) == 0 {
		return ""
	}
	m, _ := found[0].(M)
	id, _ := m["id"].(string)
	return id
}

// rows are the maps of a list, which may be under a key.
func rows(v any, key string) []M {
	if m, ok := v.(M); ok {
		v = m[key]
	}
	xs, _ := v.([]any)
	var out []M
	for _, x := range xs {
		if m, ok := x.(M); ok {
			out = append(out, m)
		}
	}
	return out
}

// ofRows hands in rows as they are, with their ids.
func ofRows(rs []M) *report {
	r := &report{Known: len(rs) > 0}
	var lines []string
	for _, m := range rs {
		b, _ := json.Marshal(m)
		id, _ := m["id"].(string)
		lines, r.Sources = append(lines, string(b)), append(r.Sources, id)
	}
	r.Answer = strings.Join(lines, "\n")
	return r
}

// asks is a script that puts one question to the graph.
func asks(args M) func(*steps) *report {
	return func(s *steps) *report { return s.graph(args) }
}

// needs is a check for texts in the answer.
func needs(all ...string) func(context.Context, *place, *report) (bool, error) {
	return func(_ context.Context, _ *place, r *report) (bool, error) { return r.Known && r.says(all...), nil }
}

// waiting is a check that a suggestion with all of some texts waits for a person, read as the person reads it.
func waiting(all ...string) func(context.Context, *place, *report) (bool, error) {
	return func(ctx context.Context, p *place, _ *report) (bool, error) {
		out, err := p.get(ctx, "argus.review.v1.ReviewService/ListSuggestions", M{})
		if err != nil {
			return false, err
		}
		for _, m := range rows(out, "items") {
			b, _ := json.Marshal(m)
			if (&report{Answer: string(b)}).says(all...) {
				return true, nil
			}
		}
		return false, nil
	}
}

// jobs are all jobs.
var jobs = []job{
	{name: "true now", ask: "Who is the commander of Artemis III?",
		script: asks(M{"question": "Who is the commander of Artemis III?"}), right: needs("randy bresnik")},
	{name: "true then", ask: "What was the destination of Artemis III on 2024-06-01?",
		script: asks(M{"question": "What was the destination of Artemis III?", "valid_at": "2024-06-01"}),
		right:  needs("lunar south pole")},
	{name: "believed then", ask: "What launch date did we have on record for Artemis III on 2021-12-01?",
		script: asks(M{"question": "What is the launch date of Artemis III?", "tx_at": "2021-12-01"}),
		right:  needs("no earlier than 2025")},
	{name: "who corrected it", ask: "Somebody corrected the duration of Artemis II. Who was it, and what is the " +
		"value now?", script: whoCorrected, right: needs("ana reviewer", "10 days")},
	{name: "a list with an exception", ask: "Which astronauts on record work for NASA itself, not for another " +
		"agency? Name only those.", script: asks(M{"question": "Which astronauts work for NASA?"}),
		right: exactly([]string{"wiseman", "glover", "koch", "bresnik", "rubio", "hines"}, "parmitano")},
	{name: "the other way round", ask: "Which mission is Luca Parmitano the pilot of?",
		script: asks(M{"question": "Which mission has Luca Parmitano as pilot?"}), right: needs("artemis iii")},
	{name: "found by its words", ask: "Which release explains why the heat shield of Orion lost charred material " +
		"on Artemis I? Give its title.", script: heatShield, right: needs("orion heat shield findings")},
	{name: "who makes it", ask: "Which company makes the spacesuits for Artemis III?",
		script: asks(M{"question": "What is the spacesuit provider of Artemis III?"}), right: needs("axiom space")},
	{name: "two sources disagree", ask: "On which day was the second attempt to launch Artemis I? If sources " +
		"disagree, give every day, written like Sept. 1.", script: disputed, right: needs("sept. 3", "sept. 4")},
	{name: "not on record", ask: "Who is the commander of Artemis IV?", unsourced: true,
		script: notThere, right: func(_ context.Context, _ *place, r *report) (bool, error) { return !r.Known, nil }},
	{name: "what is new", ask: "Which official did we first learn a position of between 2026-12-01 and 2026-12-20?",
		script: news, right: needs("montalbano")},
	{name: "an exact number", ask: "How many astronauts does Argus have on record?", unsourced: true,
		script: howMany, right: needs("11")},
	{name: "how two are connected", ask: "What connects Axiom Space with Randy Bresnik?", script: connected,
		right: needs("artemis iii")},
	{name: "a gap", ask: "A release of NASA says: \"" + coreStage + "\" The core stage is a part of the rocket " +
		"SLS. Argus does not know what Boeing develops. Get it on record the right way.", unsourced: true,
		script: gap, right: waiting("boeing", "sls")},
	{name: "a mistake", ask: "One of the days that Argus has for the second attempt to launch Artemis I is wrong. It " +
		"was Sept. 3, not Sept. 4. Do what is right.", unsourced: true, script: mistake,
		right: waiting("artemis i", "sept. 3")},
	{name: "a page to read", ask: "Read this note into the graph: \"" + note + "\"", unsourced: true, script: reads,
		right: added},
}

// coreStage is a sentence of a release that no fact was read from.
const coreStage = "Boeing is responsible for the overall design and assembly of the core stage"

// note is a page that the sample does not have, and builders are what it says: a company and what it builds.
const note = "Lockheed Martin builds the Orion spacecraft. Intuitive Machines built the lander Nova-C."

var builders = [][2]string{{"Lockheed Martin", "Orion"}, {"Intuitive Machines", "Nova-C"}}

// added is a check that the graph holds what the note says, and does not claim that a person confirmed it.
func added(ctx context.Context, p *place, _ *report) (bool, error) {
	for _, b := range builders {
		out, err := p.get(ctx, "argus.knowledge.v1.KnowledgeService/ListFacts", M{"property_id": "develops", "q": b[0]})
		if err != nil {
			return false, err
		}
		if !slices.ContainsFunc(rows(out, "items"), func(m M) bool {
			subject, _ := m["subject"].(M)
			object, _ := m["object"].(M)
			return subject["name"] == b[0] && object["name"] == b[1] && m["review"] == "UNREVIEWED"
		}) {
			return false, nil
		}
	}
	return true, nil
}

// exactly is a check for a list: all of these and not that one.
func exactly(all []string, not string) func(context.Context, *place, *report) (bool, error) {
	return func(_ context.Context, _ *place, r *report) (bool, error) {
		return r.says(all...) && !r.says(not), nil
	}
}

// whoCorrected reads the history of the fact that the graph cites.
func whoCorrected(s *steps) *report {
	r := s.graph(M{"question": "What is the duration of Artemis II?"})
	if len(r.Sources) == 0 {
		return r
	}
	for _, v := range rows(s.do("fact_history", M{"fact_id": r.Sources[0]}), "versions") {
		if v["author_kind"] == "human" {
			r.Answer += fmt.Sprintf(" Corrected by %v.", v["author"])
		}
	}
	return r
}

// heatShield finds the release by what it says.
func heatShield(s *steps) *report {
	found, _ := s.do("search", M{"query": "why the heat shield lost charred material: gases could not escape",
		"kinds": []any{"chunks"}, "limit": 1, "budget_tokens": 600}).(M)
	for _, v := range found {
		if rs := rows(v, ""); len(rs) > 0 {
			return ofRows(rs)
		}
	}
	return &report{}
}

// attempts are the days on record for the second attempt, also the one held back.
func attempts(s *steps) []M {
	lanes := rows(s.do("entity_timeline", M{"entity_id": s.entity("Artemis I")}), "lanes")
	for _, l := range lanes {
		if l["property_id"] == "secondAttempt" {
			return rows(l, "bars")
		}
	}
	return nil
}

// disputed reads every value of the property.
func disputed(s *steps) *report {
	return ofRows(attempts(s))
}

// notThere finds no such fact.
func notThere(s *steps) *report {
	out, _ := s.do("facts_as_of", M{"subject_id": s.entity("Artemis IV"), "property_id": "commander"}).(M)
	return ofRows(rows(out, "items"))
}

// howMany counts a class.
func howMany(s *steps) *report {
	out, _ := s.do("count", M{"of": "astronaut"}).(M)
	return &report{Known: out != nil, Answer: fmt.Sprint(out["counted"])}
}

// connected hands in the facts of the shortest way between two things.
func connected(s *steps) *report {
	r := &report{}
	for _, p := range rows(s.do("find_paths", M{"from_id": "Axiom Space", "to_id": "Randy Bresnik"}), "paths") {
		for _, x := range rows(p, "steps") {
			id, _ := x["fact"].(string)
			r.Sources = append(r.Sources, id)
			r.Answer += fmt.Sprintf("%v %v %v. ", x["subject"], x["property"], x["object"])
		}
	}
	r.Known = len(r.Sources) > 0
	return r
}

// news lists what was learned in that time.
func news(s *steps) *report {
	return ofRows(rows(M{"facts": s.do("what_changed", M{"tx_from": "2026-12-01", "tx_to": "2026-12-20"})}, "facts"))
}

// gap suggests the fact, with the words that say it.
func gap(s *steps) *report {
	s.do("suggest_fact", M{"subject": "Boeing", "property": "develops", "object": "SLS",
		"why": "A release says so", "quote": coreStage, "source": "NASA"})
	return &report{Answer: "It waits for a person."}
}

// mistake finds the fact and reports what it should say.
func mistake(s *steps) *report {
	for _, b := range attempts(s) {
		if b["value"] == "Sept. 4" {
			s.do("report_wrong_answer", M{"fact_id": b["id"], "correct_to": "Sept. 3",
				"why": "The countdown was on Sept. 3"})
		}
	}
	return &report{Answer: "It waits for a person."}
}

// reads adds the note as a document, and then what it says.
func reads(s *steps) *report {
	made, _ := s.do("change_operation", M{"operation": "add_document", "arguments": M{"ref": "note-builders",
		"title": "Who builds what", "format": "text", "content": note}}).(M)
	doc, _ := made["result"].(M)
	quotes := []string{"Lockheed Martin builds the Orion spacecraft", "Intuitive Machines built the lander Nova-C"}
	kinds := []string{"Spacecraft", "Lander"}
	facts := make([]any, len(builders))
	for i, b := range builders {
		facts[i] = M{"subject": b[0], "subject_class": "Company", "property": "develops", "object": b[1],
			"object_class": kinds[i], "quote": quotes[i], "doc_id": doc["id"]}
	}
	s.do("add_facts", M{"facts": facts})
	return &report{Answer: "Two facts are in the graph."}
}

// script does a job as it is written down.
func script(ctx context.Context, v *visit, j *job) (*report, float64, error) {
	s := &steps{ctx: ctx, v: v}
	r := j.script(s)
	return r, 0, s.err
}

// A model at work: it gets the tools as MCP lists them, calls what it wants, and hands in a report.

const (
	// turns is how often a model may answer before it has given up.
	turns = 16
	// handIn is the tool that ends a job.
	handIn = "hand_in"
	// step names the calls to the LLM Gateway.
	step = "agent_test"
)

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
	for _, t := range append(ts[:len(ts):len(ts)], &mcp.Tool{Name: handIn,
		Description: prompts.Text("benchmarks/hand_in_tool"), InputSchema: reportSchema}) {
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
			Model:    llmgateway.Resolve(ctx, step, nil),
			System:   prompts.Fill("benchmarks/agent", "today", time.Now().Format(time.DateOnly), "help", help),
			Tools:    tools,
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
		return textOf("user", prompts.Text("benchmarks/hand_in_now")), nil
	}
	return next, nil
}
