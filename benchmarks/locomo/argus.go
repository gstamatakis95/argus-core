// An argus of its own for one conversation, in this process and in memory, and the clients of its public API.

package locomo

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http/httptest"
	"sync/atomic"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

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
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway/hash"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/server"
)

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
	gw.Register(hash.New(0))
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
	r, err := p.ingest.PutDocument(ctx, connect.NewRequest(&ingestv1.PutDocumentRequest{Document: &ingestv1.Document{
		Title: s.title, SourceRef: s.ref, Body: s.body, Metadata: map[string]string{"format": "transcript_json"}}}))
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
	one := &commonv1.PageRequest{Size: 1}
	e, err := p.knowledge.ListEntities(ctx, connect.NewRequest(&knowledgev1.ListEntitiesRequest{Page: one}))
	if err != nil {
		return 0, 0, err
	}
	f, err := p.knowledge.ListFacts(ctx, connect.NewRequest(&knowledgev1.ListFactsRequest{Page: one}))
	if err != nil {
		return 0, 0, err
	}
	return e.Msg.GetPage().GetTotal(), f.Msg.GetPage().GetTotal(), nil
}

// quotes are the words that facts rest on, by document.
func (p *place) quotes(ctx context.Context) (map[string][]string, error) {
	out, next := map[string][]string{}, ""
	for {
		r, err := p.knowledge.ListFacts(ctx, connect.NewRequest(&knowledgev1.ListFactsRequest{
			Page: &commonv1.PageRequest{Size: 200, Cursor: next}}))
		if err != nil {
			return nil, err
		}
		for _, f := range r.Msg.GetFacts() {
			for _, e := range f.GetProvenance().GetEvidence() {
				out[e.GetDocId()] = append(out[e.GetDocId()], e.GetQuote())
			}
		}
		if next = r.Msg.GetPage().GetNext(); next == "" {
			return out, nil
		}
	}
}
