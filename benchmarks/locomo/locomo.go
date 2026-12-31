// Package locomo asks how well argus answers questions about long conversations when it does all the work itself. The
// chats of LoCoMo go in one by one in the order of their dates, argus builds its ontology and facts from them, and then
// it is asked every question once, with the settings that anybody gets. The next door suite "locomo" of the package
// public only searches.
package locomo

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/public"
	testsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1/answertestsv1connect"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	extractionv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/extraction/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/extraction/v1/extractionv1connect"
	ingestv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ingest/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ingest/v1/ingestv1connect"
	knowledgev1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1/knowledgev1connect"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	registryv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1/registryv1connect"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway/providers"
	"github.com/gstamatakis95/argus-knowledge-base/server"
)

// M is a JSON object.
type M = map[string]any

// Options are the choices of one run.
type Options struct {
	Config config.Config // the settings that argus runs with, its prompts and guidance included
	Setup  string        // the name of these settings, see SetupOf
	// Model gives a new view of the kept answers. In one view a request that comes again wants another answer, and in a
	// new one it gets the first again.
	Model func() port.Generator
	Again int // how many more times every question is asked, to see how much of a score is chance
	N     int // how many conversations, all when negative
	Way   Way
	Ask   *testsv1.AskOptions // how every question is asked, as the Ask screen does when nil
	Dir   string              // where the report goes, which quotes the data and so is never committed
	Log   func(string)
}

// Standard is the setup in which argus has the prompts it is shipped with and nobody told it anything about the data.
const Standard = "standard"

// SetupOf names the settings of a file, so that scores of different setups are not taken for each other: Standard, or
// the folder of the file when it brings prompts or guidance of its own.
func SetupOf(c config.Config, file string) string {
	if c.Prompts == "" && proto.Size(c.Settings.GetGuidance()) == 0 {
		return Standard
	}
	dir, err := filepath.Abs(filepath.Dir(file))
	if err != nil {
		return "own"
	}
	return filepath.Base(dir)
}

// Way is how a run loads and asks. The zero value loads session by session and asks for all that argus knows.
type Way struct {
	AtOnce bool // load all sessions, then learn from them together, which costs less and shows no growth
	After  int  // ask as argus knew it after so many sessions, 0 for all it knows
}

// ReadWay reads the setting of a run: nothing, at_once, or after_N.
func ReadWay(setting string) (Way, error) {
	switch setting {
	case "":
		return Way{}, nil
	case "at_once":
		return Way{AtOnce: true}, nil
	}
	s, ok := strings.CutPrefix(setting, "after_")
	n, err := strconv.Atoi(s)
	if !ok || err != nil || n < 1 {
		return Way{}, fmt.Errorf("the setting %q is neither at_once nor after_N, such as after_10", setting)
	}
	return Way{After: n}, nil
}

// Run loads conversations, asks their questions and writes the report. What it returns holds numbers only.
func Run(ctx context.Context, o Options) (M, error) {
	if o.Model == nil {
		return nil, errors.New("this suite needs a model: make bench-model S=locomo-answers")
	}
	talks, err := public.LoadLoCoMo(ctx, o.N)
	if err != nil {
		return nil, err
	}
	cs := make([]*conversation, len(talks))
	for i, t := range talks {
		if cs[i], err = conversationOf(t); err != nil {
			return nil, err
		}
	}
	return score(ctx, o, cs)
}

// score runs conversations at the same time, each in an argus of its own, and writes the report.
func score(ctx context.Context, o Options, cs []*conversation) (M, error) {
	parts, runs := make([]*part, len(cs)), make([]func() error, len(cs))
	for i, c := range cs {
		runs[i] = func() (err error) {
			if parts[i], err = o.one(ctx, c); err != nil {
				return fmt.Errorf("%s: %w", c.id, err)
			}
			return nil
		}
	}
	if err := pipeline.Parallel(runs...); err != nil {
		return nil, err
	}
	r := &report{setup: cmp.Or(o.Setup, Standard), after: o.Way.After, parts: parts}
	news, err := r.write(o.Dir)
	if err != nil {
		return nil, err
	}
	o.Log("the report is in " + o.Dir + ". " + news)
	return r.scores(), nil
}

// one loads a conversation and asks its questions.
func (o Options) one(ctx context.Context, c *conversation) (*part, error) {
	p, err := open(ctx, o)
	if err != nil {
		return nil, err
	}
	defer p.close()
	l := &loader{p: p, log: func(st step) {
		o.Log(fmt.Sprintf("%s: %s of %d sessions, %d classes, %d properties, %d entities, %d facts", c.id, st.Session,
			len(c.sessions), st.Classes, st.Properties, st.Entities, st.Facts))
	}}
	load := l.inTurn
	if o.Way.AtOnce {
		load = l.atOnce
	}
	if err := load(ctx, c.sessions); err != nil {
		return nil, err
	}
	qs, at, last := c.answerable(len(c.sessions)), time.Time{}, len(c.sessions)
	if n := o.Way.After; n > 0 && n < len(c.sessions) {
		qs, at, last = c.answerable(n), l.steps[n-1].knownAt, n
	}
	if len(qs) == 0 {
		return nil, fmt.Errorf("no question can be answered after %d sessions", o.Way.After)
	}
	o.Log(fmt.Sprintf("%s: asking %d questions", c.id, len(qs)))
	p.model.renew()
	out, how := &part{id: c.id, steps: l.steps}, askedOn(o.Ask, c.sessions[last-1].day)
	for i := range 1 + o.Again {
		as, err := l.ask(ctx, fmt.Sprintf("%s round %d", c.id, i+1), qs, at, how)
		if err != nil {
			return nil, err
		}
		for k := range as {
			as[k].Conversation, as[k].Again = c.id, i
		}
		out.rounds = append(out.rounds, as)
		if err := graded(as); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// askedOn has questions asked on the day of the last chat, unless the options name another, since "how long ago" would
// otherwise be counted from the day of the run.
func askedOn(how *testsv1.AskOptions, day string) *testsv1.AskOptions {
	out := &testsv1.AskOptions{}
	if how != nil {
		out = proto.CloneOf(how)
	}
	out.Today = cmp.Or(out.Today, day)
	return out
}

// An argus of its own for one conversation, in this process and in memory, and the clients of its public API.

// seed is what the ids are drawn from, so that a second run asks the model the same and finds its answers kept.
const seed = 11

// opened counts the places, so that each has a database of its own.
var opened atomic.Int64

// place is a running argus and the clients of its services.
type place struct {
	model      *model
	domains    *core.Domains
	runs       int // the runs of argus that were seen
	server     *server.Server
	web        *httptest.Server
	stop       context.CancelFunc
	worked     chan error
	ingest     ingestv1connect.IngestServiceClient
	extraction extractionv1connect.ExtractionServiceClient
	registry   registryv1connect.RegistryServiceClient
	knowledge  knowledgev1connect.KnowledgeServiceClient
	tests      answertestsv1connect.AnswerTestsServiceClient
}

// model serves the kept answers as the only provider of a gateway.
type model struct {
	open func() port.Generator
	view atomic.Pointer[port.Generator]
}

// renew starts a new view, so that what an earlier step asked is answered from disk.
func (m *model) renew() {
	v := m.open()
	m.view.Store(&v)
}

// Generate asks the view of the step under way.
func (m *model) Generate(ctx context.Context, r *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	return (*m.view.Load()).Generate(ctx, r)
}

// Info names the provider.
func (*model) Info() *gatewayv1.ProviderInfo {
	return &gatewayv1.ProviderInfo{Name: "kept",
		Capabilities: []gatewayv1.Capability{gatewayv1.Capability_CAPABILITY_GENERATE}}
}

// readingAll are the settings of the run with every new document read, not only dropped files.
func readingAll(c config.Config) config.Config {
	s := &settingsv1.Settings{}
	if c.Settings.Settings != nil {
		s = proto.CloneOf(c.Settings.Settings)
	}
	if s.Extraction == nil {
		s.Extraction = &settingsv1.Extraction{}
	}
	s.Extraction.ReadNew = proto.String("all")
	c.Settings = config.Settings{Settings: s}
	return c
}

// open starts argus with the settings of the run. Its calls to a model go to the generator, which counts the money and
// tries again when a provider refuses. New documents are not queued for reading, since the loader reads each itself.
func open(ctx context.Context, o Options) (*place, error) {
	gw := port.New(nil)
	gw.Register(providers.NewHash(0))
	m := &model{open: o.Model}
	m.renew()
	gw.Register(m)
	d, err := core.Open(ctx, core.Options{URL: fmt.Sprintf("memory://locomo%d", opened.Add(1)),
		Config: readingAll(o.Config),
		LLM:    &llmgateway.Domain{Gateway: gw, Handler: &llmgateway.Handler{Gateway: gw}}})
	if err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(core.LearnHere(textutil.WithIDs(ctx, seed)))
	p := &place{model: m, domains: d, server: server.Of(d, server.Options{}), stop: stop, worked: make(chan error, 1)}
	p.web = httptest.NewUnstartedServer(p.server.Handler())
	p.web.Config.BaseContext = func(net.Listener) context.Context { return ctx }
	p.web.Start()
	go func() { p.worked <- p.server.Work(ctx) }()
	h, base := p.web.Client(), p.web.URL
	p.ingest = ingestv1connect.NewIngestServiceClient(h, base)
	p.extraction = extractionv1connect.NewExtractionServiceClient(h, base)
	p.registry = registryv1connect.NewRegistryServiceClient(h, base)
	p.knowledge = knowledgev1connect.NewKnowledgeServiceClient(h, base)
	p.tests = answertestsv1connect.NewAnswerTestsServiceClient(h, base)
	return p, nil
}

// close stops the work and the server.
func (p *place) close() {
	p.stop()
	if err := <-p.worked; err != nil && !errors.Is(err, context.Canceled) {
		slog.Warn("the worker stopped with an error", "error", err)
	}
	p.web.Close()
	p.server.Close()
}

// put stores a session as a transcript.
func (p *place) put(ctx context.Context, s session) (string, error) {
	r, err := p.ingest.PutDocument(ctx, connect.NewRequest(&ingestv1.PutDocumentRequest{Title: s.title,
		Ref: s.ref, Content: structpb.NewStringValue(s.body), Format: "transcript_json"}))
	if err != nil {
		return "", err
	}
	return r.Msg.GetId(), nil
}

// body is the text of a document as argus keeps it.
func (p *place) body(ctx context.Context, id string) (string, error) {
	r, err := p.ingest.GetDocument(ctx, connect.NewRequest(&ingestv1.GetDocumentRequest{Id: id}))
	if err != nil {
		return "", err
	}
	return r.Msg.GetBody(), nil
}

// learn has argus learn from a document, as it does from a dropped file, and returns the runs that this took.
func (p *place) learn(ctx context.Context, id string) ([]*extractionv1.Run, error) {
	p.model.renew()
	ctx = scope.With(textutil.WithIDs(ctx, seed+1+uint64(p.runs)), scope.Default)
	if _, err := p.domains.Extraction.Handle(ctx, extraction.LearnJob(id, "bench")); err != nil {
		return nil, err
	}
	r, err := p.extraction.ListRuns(ctx, connect.NewRequest(&extractionv1.ListRunsRequest{
		Page: &commonv1.PageRequest{Size: 200}}))
	if err != nil {
		return nil, err
	}
	fresh := r.Msg.GetRuns()[:len(r.Msg.GetRuns())-p.runs]
	p.runs += len(fresh)
	for _, x := range fresh {
		if _, err := done(connect.NewResponse(x), nil); err != nil {
			return nil, err
		}
	}
	return fresh, nil
}

// discover has classes and properties proposed from documents.
func (p *place) discover(ctx context.Context, ids []string) (*extractionv1.Run, error) {
	p.model.renew()
	r, err := p.extraction.StartDiscovery(ctx, connect.NewRequest(&extractionv1.StartDiscoveryRequest{
		DocumentIds: ids}))
	return done(r, err)
}

// populate has facts read from documents.
func (p *place) populate(ctx context.Context, ids []string) (*extractionv1.Run, error) {
	p.model.renew()
	r, err := p.extraction.StartPopulation(ctx, connect.NewRequest(&extractionv1.StartPopulationRequest{
		DocumentIds: ids}))
	return done(r, err)
}

// done is the finished run, or why it did not finish well.
func done(r *connect.Response[extractionv1.Run], err error) (*extractionv1.Run, error) {
	if err != nil {
		return nil, err
	}
	if m := r.Msg; m.GetState() != "done" {
		return nil, fmt.Errorf("the %s run is %s: %s", m.GetKind(), m.GetState(), m.GetError())
	}
	return r.Msg, nil
}

// ontology is the ontology as it is now.
func (p *place) ontology(ctx context.Context) (*registryv1.Ontology, error) {
	r, err := p.registry.GetOntology(ctx, connect.NewRequest(&registryv1.GetOntologyRequest{}))
	if err != nil {
		return nil, err
	}
	return r.Msg.GetOntology(), nil
}

// counts is how many entities and facts there are.
func (p *place) counts(ctx context.Context) (entities, facts int64, err error) {
	e, err := p.knowledge.ListEntities(ctx, connect.NewRequest(&knowledgev1.ListEntitiesRequest{Limit: 1}))
	if err != nil {
		return 0, 0, err
	}
	f, err := p.knowledge.ListFacts(ctx, connect.NewRequest(&knowledgev1.ListFactsRequest{Limit: 1}))
	if err != nil {
		return 0, 0, err
	}
	total := func(m *structpb.Struct) int64 { return int64(m.GetFields()["total"].GetNumberValue()) }
	return total(e.Msg), total(f.Msg), nil
}

// quotes are the words that current facts rest on, by document. They come from the store, since a list shows only the
// first passages of a fact.
func (p *place) quotes(ctx context.Context) (map[string][]string, error) {
	k, err := p.domains.KnowledgeIn(scope.With(ctx, scope.Default))
	if err != nil {
		return nil, err
	}
	live, err := k.Store().Rows(ctx, knowledge.Assertions,
		store.Query{Where: expr.In("status", knowledge.LiveFactStates...)})
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(live))
	for i, f := range live {
		ids[i] = store.Str(f, "id")
	}
	said, err := k.Store().Rows(ctx, knowledge.Evidence, store.Query{Where: expr.In("target_id", ids...)})
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, e := range said {
		out[store.Str(e, "doc_id")] = append(out[store.Str(e, "doc_id")], store.Str(e, "quote"))
	}
	return out, nil
}

// Asking and judging, with the answer tests that argus has for its users: the questions become a dataset, a run asks
// them the way the Ask screen does, and the model of the step "grade" holds each answer against the expected one.

// The reasons why an answer was not right, in the order of the pipeline.
const (
	madeUp    = "argus answered what nobody said"
	askedBack = "argus asked back which one was meant"
	neverRead = "no fact was read from the message"
	notFound  = "a fact was read and not found"
	misread   = "the message was found, the answer is wrong"
	unknown   = "the data does not name the message"
)

const (
	leastOverlap = 12  // letters that two texts share before they count as the same words
	unlimited    = 1e6 // dollars: the budget of the benchmark holds, and answers from disk count here as if paid
	batch        = 100 // questions put at once
	firstLook    = time.Second / 4
	longestWait  = 15 * time.Second
)

// answer is one question answered and judged.
type answer struct {
	Conversation string  `json:"conversation"`
	Kind         string  `json:"kind"`
	Question     string  `json:"question"`
	Expected     string  `json:"expected"`
	Answer       string  `json:"answer"`
	Writer       string  `json:"writer"`                // model or rules
	Note         string  `json:"writer_note,omitempty"` // why rules wrote it and not the model
	Status       string  `json:"status"`
	Verdict      string  `json:"verdict"`
	Reason       string  `json:"reason"`
	Cause        string  `json:"cause,omitempty"`
	Cites        []cite  `json:"cites"`
	CostUSD      float64 `json:"cost_usd"`
	Again        int     `json:"again,omitempty"` // 0 the first time, 1 when it was asked again, and so on
}

// cite is what an answer rests on.
type cite struct {
	Kind  string `json:"kind"`
	Text  string `json:"text"`
	Quote string `json:"quote,omitempty"`
}

// dataset stores the questions as an answer test and returns its id, and the questions by theirs.
func (p *place) dataset(ctx context.Context, name string, qs []question) (string, map[string]question, error) {
	d, err := p.tests.PutDataset(ctx, connect.NewRequest(&testsv1.PutDatasetRequest{Name: name}))
	if err != nil {
		return "", nil, err
	}
	by := map[string]question{}
	for part := range slices.Chunk(qs, batch) {
		req := &testsv1.PutQuestionsRequest{DatasetId: d.Msg.GetId()}
		for _, q := range part {
			req.Questions = append(req.Questions, &testsv1.Question{Text: q.text, Tags: []string{q.kind},
				Checks: &testsv1.Checks{Answer: q.expected}})
		}
		r, err := p.tests.PutQuestions(ctx, connect.NewRequest(req))
		if err != nil {
			return "", nil, err
		}
		for i, q := range r.Msg.GetQuestions() {
			if q.GetText() != part[i].text || q.GetChecks().GetAnswer() != part[i].expected {
				return "", nil, fmt.Errorf("a question was changed on its way in: %q", part[i].text)
			}
			by[q.GetId()] = part[i]
		}
	}
	return d.Msg.GetId(), by, nil
}

// ask asks every question once, as of a moment or now when it is zero, and returns the judged answers. Asked again in
// the same view of the kept answers, the model answers anew.
func (l *loader) ask(ctx context.Context, name string, qs []question, at time.Time,
	how *testsv1.AskOptions) ([]answer, error) {
	id, by, err := l.p.dataset(ctx, name, qs)
	if err != nil {
		return nil, err
	}
	req := &testsv1.StartRunRequest{DatasetId: id, UseModel: true, Grade: true, BudgetUsd: unlimited,
		Ask: how}
	if !at.IsZero() {
		req.KnownAt = timestamppb.New(at)
	}
	run, err := l.p.tests.StartRun(ctx, connect.NewRequest(req))
	if err != nil {
		return nil, err
	}
	if err := l.p.finished(ctx, run.Msg.GetId()); err != nil {
		return nil, err
	}
	rs, err := l.p.tests.ListResults(ctx, connect.NewRequest(&testsv1.ListResultsRequest{RunId: run.Msg.GetId()}))
	if err != nil {
		return nil, err
	}
	quotes, err := l.p.quotes(ctx)
	if err != nil {
		return nil, err
	}
	var out []answer
	for _, r := range rs.Msg.GetResults() {
		q := by[r.GetQuestion().GetId()]
		a := answerOf(name, q, r)
		if a.Verdict != right {
			a.Cause = l.cause(q, a, quotes)
		}
		out = append(out, a)
	}
	return out, nil
}

// finished waits for a run, looking less often the longer it takes.
func (p *place) finished(ctx context.Context, id string) error {
	for wait := firstLook; ; wait = min(2*wait, longestWait) {
		r, err := p.tests.GetRun(ctx, connect.NewRequest(&testsv1.GetRunRequest{Id: id}))
		if err != nil || r.Msg.GetState() == testsv1.RunState_RUN_STATE_DONE {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-p.worked:
			p.worked <- err
			return errors.Join(errors.New("the worker that asks the questions stopped"), err)
		case <-time.After(wait):
		}
	}
}

// The verdicts of a report.
const (
	right   = "right"
	partly  = "partly right"
	wrong   = "wrong"
	noGrade = "not graded"
)

// answerOf is a result as the report keeps it.
func answerOf(name string, q question, r *testsv1.Result) answer {
	a := answer{Conversation: name, Kind: q.kind, Question: q.text, Expected: q.expected,
		Answer: r.GetAnswer().GetText(),
		Writer: r.GetAnswer().GetWriter(), Note: r.GetAnswer().GetWriterNote(),
		Status:  r.GetAnswer().GetStatus(),
		Verdict: noGrade, Reason: r.GetError(), CostUSD: r.GetSpendUsd()}
	switch r.GetVerdict() {
	case testsv1.Verdict_VERDICT_RIGHT:
		a.Verdict = right
	case testsv1.Verdict_VERDICT_PARTLY:
		a.Verdict = partly
	case testsv1.Verdict_VERDICT_WRONG:
		a.Verdict = wrong
	}
	for _, c := range r.GetChecks() {
		a.Reason = strings.TrimSpace(a.Reason + " " + c.GetReason())
	}
	for _, c := range r.GetAnswer().GetCitations() {
		a.Cites = append(a.Cites, cite{Kind: c.GetKind(), Text: c.GetText(), Quote: c.GetQuote()})
	}
	return a
}

// cause finds the first step of the pipeline that lost a message with a part of the answer, unless there was nothing to
// answer, or argus did not answer and asked which thing of that name was meant.
func (l *loader) cause(q question, a answer, quotes map[string][]string) string {
	if q.kind == public.Unsaid {
		return madeUp
	}
	if a.Status == "ambiguous" {
		return askedBack
	}
	if len(q.evidence) == 0 {
		return unknown
	}
	out := misread
	for _, e := range q.evidence {
		if slices.ContainsFunc(a.Cites, func(c cite) bool {
			return overlap(c.Text, e.text) || overlap(c.Quote, e.text)
		}) {
			continue
		}
		read := quotes[l.docs[e.session]]
		if !slices.ContainsFunc(read, func(s string) bool { return overlap(s, e.text) }) {
			return neverRead
		}
		out = notFound
	}
	return out
}

// squash writes a text on one line, to compare it.
func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

// overlap tells whether one text holds the other.
func overlap(a, b string) bool {
	a, b = strings.ToLower(squash(a)), strings.ToLower(squash(b))
	return min(len(a), len(b)) >= leastOverlap && (strings.Contains(a, b) || strings.Contains(b, a))
}

// graded is an error when a question could not be asked or judged, which would make the score say too little.
func graded(as []answer) error {
	n, why := 0, ""
	for _, a := range as {
		if a.Verdict == noGrade {
			n, why = n+1, a.Reason
		}
	}
	if n == 0 {
		return nil
	}
	return fmt.Errorf("%d of %d questions have no verdict. Run again, answers that came are kept. The last reason: %s",
		n, len(as), why)
}

// LoCoMo as argus gets it: every session of a conversation is a dated transcript with all that was said and shared, in
// the very words, spaces and line breaks that were published. The summaries, observations and event lists that come
// with the data stay out, since they give answers away.

// session is one chat, as it is stored.
type session struct {
	ref   string
	title string
	day   string
	body  string            // the transcript as JSON
	turns map[string]string // what was said, by the id of the turn
	texts []string          // every text of the session as it was published
}

// question is one question, with the sessions and the words that hold its answer.
type question struct {
	kind     string
	text     string
	expected string
	last     int // the place of the last session it needs
	evidence []quote
}

// quote is words of a session.
type quote struct {
	session int
	text    string
}

// conversation is one part of the dataset, which gets an argus of its own.
type conversation struct {
	id        string
	sessions  []session
	questions []question
}

// sessionOf writes a session down.
func sessionOf(id string, s public.LoCoMoSession) (session, error) {
	out := session{ref: fmt.Sprintf("%s-%d", id, s.N), title: "Chat of " + s.At.Format("Monday, 2 January 2006, 15:04"),
		day: s.At.Format(time.DateOnly), turns: map[string]string{}}
	turns := make([]map[string]string, len(s.Turns))
	for i, t := range s.Turns {
		out.turns[t.ID] = t.Words()
		out.texts = append(out.texts, t.Speaker, t.Text, t.Caption, t.Query)
		turns[i] = map[string]string{"speaker": t.Speaker, "text": out.turns[t.ID]}
	}
	b, err := json.Marshal(M{"title": out.title, "date": out.day, "turns": turns})
	out.body = string(b)
	return out, err
}

// notMentioned is what the published evaluation wants to hear when a question is about something that nobody said.
const notMentioned = "No information available. The chats do not mention this."

// conversationOf turns a conversation of the data into sessions, oldest first, and questions. Those about something
// that nobody said come last.
func conversationOf(t *public.LoCoMoTalk) (*conversation, error) {
	out, chats := &conversation{id: t.ID}, slices.Clone(t.Sessions)
	slices.SortStableFunc(chats, func(a, b public.LoCoMoSession) int { return a.At.Compare(b.At) })
	for _, s := range chats {
		one, err := sessionOf(t.ID, s)
		if err != nil {
			return nil, err
		}
		out.sessions = append(out.sessions, one)
	}
	for _, q := range t.QA {
		if q.Kind() == "" {
			continue
		}
		x := question{kind: q.Kind(), text: q.Question, expected: fmt.Sprint(q.Answer)}
		if x.kind == public.Unsaid {
			x.expected = notMentioned
		}
		for _, id := range q.Turns() {
			x.rests(out.sessions, id)
		}
		out.questions = append(out.questions, x)
	}
	slices.SortStableFunc(out.questions, func(a, b question) int {
		return basic.Bit(a.kind == public.Unsaid) - basic.Bit(b.kind == public.Unsaid)
	})
	return out, nil
}

// rests notes a turn that holds the answer. A turn that the conversation does not have is left out.
func (q *question) rests(sessions []session, turn string) {
	for i, s := range sessions {
		if text, ok := s.turns[turn]; ok {
			q.last = max(q.last, i)
			q.evidence = append(q.evidence, quote{session: i, text: text})
		}
	}
}

// answerable are the questions whose answer was given in the first n sessions. A question that does not say where its
// answer is needs all of them.
func (c *conversation) answerable(n int) []question {
	var out []question
	for _, q := range c.questions {
		if n >= len(c.sessions) || len(q.evidence) > 0 && q.last < n {
			out = append(out, q)
		}
	}
	return out
}

// Loading: the sessions of a conversation go in one after the other, in the order in which they took place, and argus
// learns from each as it does from a file that a person drops on the workbench. After each the size of the ontology is
// written down with the moment argus had reached, so that questions can be asked as of that session. The other way
// stores all sessions first and learns from them together.

// step is what argus knew after a session.
type step struct {
	Session    string    `json:"session"`
	Day        string    `json:"day"`
	Classes    int       `json:"classes"`
	Properties int       `json:"properties"`
	Entities   int64     `json:"entities"`
	Facts      int64     `json:"facts"`
	CostUSD    float64   `json:"cost_usd"`
	added      []string  // the classes and properties that are new
	gone       []string  // and those that are no more
	knownAt    time.Time // asking as of this moment sees this session and none after it
}

// loader fills one argus.
type loader struct {
	p        *place
	log      func(step)
	docs     []string // where each session is stored
	steps    []step
	elements map[string]string // the classes and properties, id to label
}

// store stores a session, and stops the run when argus did not keep every text of it as it was published.
func (l *loader) store(ctx context.Context, s session) error {
	id, err := l.p.put(ctx, s)
	if err != nil {
		return err
	}
	l.docs = append(l.docs, id)
	body, err := l.p.body(ctx, id)
	if err != nil {
		return err
	}
	for _, text := range s.texts {
		if !strings.Contains(body, text) {
			return fmt.Errorf("%s was changed on its way in: %q is not in the document", s.ref, text)
		}
	}
	return nil
}

// inTurn loads the sessions one after the other and learns from each before the next.
func (l *loader) inTurn(ctx context.Context, all []session) error {
	for i, s := range all {
		if err := l.store(ctx, s); err != nil {
			return err
		}
		st := step{Session: s.ref, Day: s.day}
		runs, err := l.p.learn(ctx, l.docs[i])
		if err != nil {
			return err
		}
		for _, r := range runs {
			st.ran(r)
		}
		if err := l.keep(ctx, st); err != nil {
			return err
		}
	}
	return nil
}

// atOnce stores all sessions, proposes classes and properties from all of them, and then reads their facts.
func (l *loader) atOnce(ctx context.Context, all []session) error {
	for _, s := range all {
		if err := l.store(ctx, s); err != nil {
			return err
		}
	}
	st := step{Session: "all", Day: all[len(all)-1].day}
	for _, run := range []func(context.Context, []string) (*extractionv1.Run, error){l.p.discover, l.p.populate} {
		r, err := run(ctx, l.docs)
		if err != nil {
			return err
		}
		st.ran(r)
	}
	return l.keep(ctx, st)
}

// keep writes down what is known now.
func (l *loader) keep(ctx context.Context, st step) error {
	o, err := l.p.ontology(ctx)
	if err != nil {
		return err
	}
	if st.Entities, st.Facts, err = l.p.counts(ctx); err != nil {
		return err
	}
	st.Classes, st.Properties = len(o.GetClasses()), len(o.GetProperties())
	is := elements(o)
	st.added, st.gone = missing(is, l.elements), missing(l.elements, is)
	l.elements, l.steps = is, append(l.steps, st)
	l.log(st)
	return nil
}

// ran adds a finished run to a step.
func (s *step) ran(r *extractionv1.Run) {
	s.CostUSD += r.GetSpendUsd()
	if at := r.GetFinishedAt().AsTime(); at.After(s.knownAt) {
		s.knownAt = at
	}
}

// elements are the labels of the classes and properties by id.
func elements(o *registryv1.Ontology) map[string]string {
	out := map[string]string{}
	for _, c := range o.GetClasses() {
		out[c.GetId()] = c.GetLabel()
	}
	for _, p := range o.GetProperties() {
		out[p.GetId()] = p.GetLabel()
	}
	return out
}

// missing are the labels of a that b does not have by id, sorted.
func missing(a, b map[string]string) []string {
	var out []string
	for id, label := range a {
		if _, ok := b[id]; !ok {
			out = append(out, label)
		}
	}
	slices.Sort(out)
	return out
}

// The report: the share of right answers with its margin, by kind of question, why the others went wrong, what changed
// since the last run, and how the ontology grew. Questions about something that nobody said are counted on a line of
// their own and are in no other number, so that the scores measure what they always did.

// answersFile keeps every answer of the last run, reportFile is what people read.
const (
	answersFile = "answers.json"
	reportFile  = "report.md"
)

// z95 is how many standard errors a 95% margin is wide on each side.
const z95 = 1.959964

// part is one conversation done.
type part struct {
	id     string
	steps  []step
	rounds [][]answer // the answers of each time that the questions were asked
}

// report is a run over some conversations.
type report struct {
	setup string
	after int
	parts []*part
}

// every are the answers of all conversations when the questions were asked for the n-th time, from 0.
func (r *report) every(n int) []answer {
	var out []answer
	for _, p := range r.parts {
		out = append(out, p.rounds[n]...)
	}
	return out
}

// round is every without the questions about something that nobody said.
func (r *report) round(n int) []answer {
	return slices.DeleteFunc(r.every(n), func(a answer) bool { return a.Kind == public.Unsaid })
}

// refused counts the questions about something that nobody said, and as right those that argus did not answer.
func (r *report) refused() tally {
	_, by := counted(r.every(0))
	if t := by[public.Unsaid]; t != nil {
		return *t
	}
	return tally{}
}

// answers are those of the first time, which the tables are about.
func (r *report) answers() []answer { return r.round(0) }

// rounds is how often the questions were asked.
func (r *report) rounds() int {
	if len(r.parts) == 0 {
		return 0
	}
	return len(r.parts[0].rounds)
}

// spread is how the score moves when nothing but chance changes.
type spread struct {
	right    []int   // the right answers of each time
	mean     float64 // the mean share of right answers
	unsteady int     // the questions that were right at times and not at others
}

// spread compares the times that the questions were asked.
func (r *report) spread() spread {
	out, n, sum := spread{}, map[[2]string]int{}, 0
	for i := range r.rounds() {
		all, _ := counted(r.round(i))
		out.right, sum = append(out.right, all.right), sum+all.right
		for _, a := range r.round(i) {
			if a.Verdict == right {
				n[[2]string{a.Conversation, a.Question}]++
			}
		}
	}
	for _, k := range n {
		if k < r.rounds() {
			out.unsteady++
		}
	}
	out.mean = basic.Round(metrics.Div(float64(sum), float64(r.rounds()*len(r.answers()))), 4)
	return out
}

// text says it in a paragraph, or nothing when the questions were asked once.
func (s spread) text() string {
	if len(s.right) < 2 {
		return ""
	}
	return fmt.Sprintf("\nAsked %d times, %s were right. That is %.1f%% on average, from %d to %d. "+
		"%d questions were not right every time but at least once. The tables are about the first time.\n",
		len(s.right),
		strings.Trim(strings.ReplaceAll(fmt.Sprint(s.right), " ", ", "), "[]"), 100*s.mean, slices.Min(s.right),
		slices.Max(s.right), s.unsteady)
}

// tally counts answers.
type tally struct{ asked, right, partly int }

// counted counts the answers in all and by kind.
func counted(as []answer) (tally, map[string]*tally) {
	all, by := tally{}, map[string]*tally{}
	for _, a := range as {
		if by[a.Kind] == nil {
			by[a.Kind] = &tally{}
		}
		for _, t := range []*tally{&all, by[a.Kind]} {
			t.asked++
			switch a.Verdict {
			case right:
				t.right++
			case partly:
				t.partly++
			}
		}
	}
	return all, by
}

// share is the share of right answers.
func (t tally) share() float64 {
	return basic.Round(metrics.Div(float64(t.right), float64(t.asked)), 4)
}

// margin is Wilson's 95% interval of a share p of n questions.
func margin(p float64, n int) (low, high float64) {
	if n == 0 {
		return 0, 1
	}
	k, zz := float64(n), z95*z95
	mid := (p + zz/(2*k)) / (1 + zz/k)
	off := z95 / (1 + zz/k) * math.Sqrt(p*(1-p)/k+zz/(4*k*k))
	return max(0, mid-off), min(1, mid+off)
}

// cost is what the answers of the models are worth, the kept ones at their price.
func (r *report) cost() (loading, asking float64) {
	for _, p := range r.parts {
		for _, s := range p.steps {
			loading += s.CostUSD
		}
		for _, as := range p.rounds {
			for _, a := range as {
				asking += a.CostUSD
			}
		}
	}
	return loading, asking
}

// scores is the result without any words of the data, so that it can be committed.
func (r *report) scores() M {
	all, by := counted(r.answers())
	low, high := margin(all.share(), all.asked)
	kinds, growth := M{}, M{}
	for k, t := range by {
		kinds[k] = M{"questions": t.asked, "right": t.right, "partly": t.partly}
	}
	for _, p := range r.parts {
		growth[p.id] = p.steps
	}
	loading, asking := r.cost()
	s, no := r.spread(), r.refused()
	return M{"setup": r.setup, "headline": M{"right": s.mean}, "right_each_time": s.right, "unsteady": s.unsteady,
		"questions": all.asked, "right": all.right, "partly": all.partly,
		"worded_by_model": worded(r.answers()), "kinds": kinds,
		"refused_rightly": M{"questions": no.asked, "right": no.right},
		"margin_95":       []float64{basic.Round(low, 4), basic.Round(high, 4)}, "after_sessions": r.after,
		"growth": growth, "cost_usd": M{"loading": basic.Round(loading, 4), "asking": basic.Round(asking, 4)}}
}

// write puts the report and every answer in a folder, and compares with the answers that are there. It returns what
// changed in a line.
func (r *report) write(dir string) (string, error) {
	file := filepath.Join(filepath.Clean(dir), answersFile)
	was, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	var before []answer
	if err == nil {
		if err := json.Unmarshal(was, &before); err != nil {
			return "", err
		}
	}
	var every []answer
	for i := range r.rounds() {
		every = append(every, r.every(i)...)
	}
	b, err := json.MarshalIndent(every, "", " ")
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	return movedSince(before, r.answers()).news(), errors.Join(os.WriteFile(file, b, 0o600),
		os.WriteFile(filepath.Join(filepath.Clean(dir), reportFile), []byte(r.markdown(before)), 0o600))
}

// markdown writes the report.
func (r *report) markdown(before []answer) string {
	var b strings.Builder
	as := r.answers()
	all, by := counted(as)
	low, high := margin(all.share(), all.asked)
	fmt.Fprintf(&b, "# LoCoMo, answered by argus\n\n%d of %d answers are right, %.1f%% (between %.1f%% and %.1f%% "+
		"with 95%% confidence). %d more are partly right.\n", all.right, all.asked, 100*all.share(), 100*low, 100*high,
		all.partly)
	if no := r.refused(); no.asked > 0 {
		fmt.Fprintf(&b, "\nRefused rightly: %d of %d questions about something that nobody said (%.1f%%). They are in "+
			"no other number here.\n", no.right, no.asked, 100*no.share())
	}
	if r.setup == Standard {
		b.WriteString("\nSetup: standard, the prompts that argus is shipped with and no guidance.\n")
	} else {
		fmt.Fprintf(&b, "\nSetup: %s, with prompts or guidance of its own.\n", r.setup)
	}
	b.WriteString(r.spread().text())
	since := movedSince(before, as)
	if n := since.news(); n != "" {
		b.WriteString("\n" + n + "\n")
	}
	if r.after > 0 {
		fmt.Fprintf(&b, "\nAsked as argus knew it after %d sessions, and only what was said by then.\n", r.after)
	}
	fmt.Fprintf(&b, "\nA model worded %d of the answers, and rules the others.\n", worded(as))
	loading, asking := r.cost()
	fmt.Fprintf(&b, "\nThe answers of the models are worth $%.2f for loading and $%.2f for asking and "+
		"judging. What was paid is less when some of them were kept.\n\n"+
		"| Kind | Questions | Right | Partly |\n| --- | --- | --- | --- |\n", loading, asking)
	for _, k := range slices.Sorted(maps.Keys(by)) {
		fmt.Fprintf(&b, "| %s | %d | %d (%.0f%%) | %d |\n", k, by[k].asked, by[k].right, 100*by[k].share(),
			by[k].partly)
	}
	b.WriteString(causes(as) + notes(as) + since.list())
	for _, p := range r.parts {
		b.WriteString(p.growth())
	}
	return b.String()
}

// worded counts the answers that a model wrote. Rules write when argus finds nothing or the model fails.
func worded(as []answer) int {
	n := 0
	for _, a := range as {
		if a.Writer == "model" {
			n++
		}
	}
	return n
}

// causes counts why answers are not right.
func causes(as []answer) string {
	n := map[string]int{}
	for _, a := range as {
		n[a.Cause]++
	}
	var b strings.Builder
	b.WriteString("\n## Why the others are not right\n\n| Reason | Answers |\n| --- | --- |\n")
	for _, c := range []string{askedBack, neverRead, notFound, misread, unknown} {
		fmt.Fprintf(&b, "| %s | %d |\n", c, n[c])
	}
	return b.String()
}

// notes counts why rules wrote answers that a model was asked for, the most frequent reason first.
func notes(as []answer) string {
	n := map[string]int{}
	for _, a := range as {
		if a.Note != "" {
			n[a.Note]++
		}
	}
	if len(n) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## Why rules wrote an answer and not the model\n\n| Reason | Answers |\n| --- | --- |\n")
	for _, k := range slices.SortedFunc(maps.Keys(n), func(x, y string) int {
		return cmp.Or(cmp.Compare(n[y], n[x]), cmp.Compare(x, y))
	}) {
		fmt.Fprintf(&b, "| %s | %d |\n", k, n[k])
	}
	return b.String()
}

// moved are the questions of the last run that got another verdict.
type moved struct {
	asked         int // how many were asked in both runs
	better, worse []string
}

// movedSince compares the answers with those of the last run, each the first time it was asked.
func movedSince(before, now []answer) moved {
	was, out := map[[2]string]string{}, moved{}
	for _, a := range before {
		if a.Again == 0 {
			was[[2]string{a.Conversation, a.Question}] = a.Verdict
		}
	}
	for _, a := range now {
		old, ok := was[[2]string{a.Conversation, a.Question}]
		if ok {
			out.asked++
		}
		switch {
		case !ok || (old == right) == (a.Verdict == right):
		case a.Verdict == right:
			out.better = append(out.better, a.Question)
		default:
			out.worse = append(out.worse, a.Question)
		}
	}
	return out
}

// news says in a line how many answers changed sides, and whether that is more than chance. When both runs are equally
// good, an answer that changes goes either way. This is McNemar's test at 95%, corrected for small counts.
func (m moved) news() string {
	up, down := len(m.better), len(m.worse)
	if m.asked == 0 {
		return ""
	}
	if up+down == 0 {
		return "No answer changed sides since the last run."
	}
	word := "That can be chance"
	if diff := math.Abs(float64(up-down)) - 1; up != down && diff*diff > z95*z95*float64(up+down) {
		word = "That is more than chance"
	}
	return fmt.Sprintf("Since the last run %d of %d answers changed sides: %d are now right, %d no longer. %s.",
		up+down, m.asked, up, down, word)
}

// list names the questions that changed sides.
func (m moved) list() string {
	if len(m.better)+len(m.worse) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## Since the last run\n")
	for _, x := range []struct {
		title string
		qs    []string
	}{{"No longer right", m.worse}, {"Now right", m.better}} {
		fmt.Fprintf(&b, "\n%s: %d\n\n", x.title, len(x.qs))
		for _, q := range x.qs {
			fmt.Fprintf(&b, "- %s\n", q)
		}
	}
	return b.String()
}

// growth writes how the ontology of a conversation grew, session by session.
func (p *part) growth() string {
	var b strings.Builder
	fmt.Fprintf(&b, "\n## How the ontology of %s grew\n\n| Session | Day | Classes | Properties | Entities | Facts | "+
		"New | Gone |\n| --- | --- | --- | --- | --- | --- | --- | --- |\n", p.id)
	for _, s := range p.steps {
		fmt.Fprintf(&b, "| %s | %s | %d | %d | %d | %d | %s | %s |\n", s.Session, s.Day, s.Classes, s.Properties,
			s.Entities, s.Facts, strings.Join(s.added, ", "), strings.Join(s.gone, ", "))
	}
	return b.String()
}
