// Package answertests is the answer tests domain: datasets of questions with what a right answer looks like, runs of a
// dataset against a namespace, and comparisons of two runs.
//
// A dataset belongs to a tenant, so everything is kept in the tenant's default namespace. A run names the namespace it
// tests. It files one job per question in that namespace. A worker asks the question (Answerer), checks the answer
// without a model, and lets a model grade what is left (Grader). The three are ports, so each has a fake in the tests
// and another way to answer or grade can take the place of core's.
package answertests

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// Asked is one question put to a namespace, which is the scope of the call's context. AsOf is a day and KnownAt an
// instant, each empty for now.
type Asked struct {
	Text     string
	AsOf     string
	KnownAt  string
	UseModel bool
	Models   *commonv1.Models
	Run      string  // the run whose budget pays for a model
	Budget   float64 // in dollars
	Options  *pb.AskOptions
}

// Reply is an answer, the documents it quotes and what it cost.
type Reply struct {
	Answer   *pb.Answer
	Docs     []string
	SpendUSD float64
}

// Answerer answers questions the way a user of the namespace gets them answered.
type Answerer interface {
	Answer(ctx context.Context, q Asked) (*Reply, error)
	// Check refuses options that no question can be asked with. The error is fault.ErrInvalid.
	Check(o *pb.AskOptions) error
}

// Querier runs a SPARQL query over the graph of the context's scope and returns its rows as text, sorted. A query that
// does not parse is fault.ErrInvalid.
type Querier interface {
	Rows(ctx context.Context, query, asOf, knownAt string) ([]string, error)
}

// Sheet is what a grader reads: the question, the answer, and what is expected of it.
type Sheet struct {
	Run        string
	Question   string
	Answer     string
	Expected   string
	Statements []string
	Models     *commonv1.Models
	BudgetUSD  float64
}

// Marks are a grader's verdicts: one for the expected answer, when there is one, and one per statement.
type Marks struct {
	Answer     *pb.CheckResult
	Statements []*pb.CheckResult
	SpendUSD   float64
}

// Grader grades answers with a model.
type Grader interface {
	// Model names the model that would grade in the context's scope, empty when none may.
	Model(ctx context.Context, models *commonv1.Models) string
	Grade(ctx context.Context, s Sheet) (*Marks, error)
}

// Service is the domain. Home is any store of the schema.
type Service struct {
	Home     *store.Store
	Jobs     jobs.Store
	Answerer Answerer
	Querier  Querier
	Grader   Grader

	mu    sync.Mutex
	swept map[string]time.Time // when lost questions of a run were last looked for
}

// home is the store that holds a tenant's tests, and a context that reads the present.
func (s *Service) home(ctx context.Context, tenant string) (context.Context, *store.Store, error) {
	sc, err := scope.New(tenant, scope.DefaultNamespace)
	if err != nil {
		return ctx, nil, fault.Invalid("%s", err.Error())
	}
	st, err := s.Home.For(ctx, sc)
	return store.Live(ctx), st, err
}

// acting is ctx with who writes.
func acting(ctx context.Context, st *store.Store, by *commonv1.Author) context.Context {
	kind := "human"
	if by.GetKind() == commonv1.AuthorKind_AUTHOR_KIND_AGENT {
		kind = "agent"
	}
	return st.Acting(ctx, kind, by.GetId(), "answer tests", false)
}

// sight answers which namespaces of a tenant the caller may ask in, once per namespace.
type sight struct {
	tenant string
	known  map[string]bool
}

// sees makes the sight of a call.
func sees(tenant string) *sight {
	return &sight{tenant: tenant, known: map[string]bool{"": true}}
}

// may says whether the caller may ask in a namespace. The empty one stands for everybody in the tenant.
func (v *sight) may(ctx context.Context, namespace string) (bool, error) {
	if ok, hit := v.known[namespace]; hit {
		return ok, nil
	}
	ok, _, err := access.May(ctx, access.AskQuery, access.Resource{Tenant: v.tenant, Namespace: namespace})
	if err == nil {
		v.known[namespace] = ok
	}
	return ok, err
}

// decides refuses a caller who may not review in the namespace of a run.
func decides(ctx context.Context, tenant, namespace string) error {
	ok, _, err := access.May(ctx, access.ReviewDecide, access.Resource{Tenant: tenant, Namespace: namespace})
	if err == nil && !ok {
		err = fault.Forbidden("you may not review in %s, where this run asked its questions", namespace)
	}
	return err
}

// toJSON is a message as a JSON column holds it.
func toJSON(m proto.Message) (any, error) {
	b, err := protojson.Marshal(m)
	if err != nil {
		return nil, err
	}
	var out any
	return out, json.Unmarshal(b, &out)
}

// fromJSON reads a message from a JSON column.
func fromJSON(v any, m proto.Message) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(b, m)
}
