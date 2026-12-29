// The names of topics. The telling words of a topic are its name, which needs no model. As an extra that somebody
// turns on, a language model reads the telling words and a few short examples, and gives every topic a name and a
// sentence. It also says which topics are about the same subject. It never moves a document: the groups are the same
// with it.

package clusters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/guidance"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

const (
	// NameStep is the step of the LLM Gateway that names topics.
	NameStep = "name_topics"

	mostTitle   = 80 // characters of a name that a model gives
	mostSummary = 300
)

// told is what a namer is told about a topic: its words, and the beginnings of a few documents.
type told struct {
	Words    []string
	Examples []string
}

// said is what a namer says about a topic.
type said struct {
	Name    string `json:"name"`
	Summary string `json:"summary"`
	SameAs  int    `json:"same_as"` // the number of an earlier topic about the same subject, 0 for none
}

// namer gives topics names.
type namer interface {
	// Asks tells how many topics it names at once and how many examples of each it wants. It names none with 0.
	Asks() (topics, examples int)
	// Name says something about the topics from one number up to another. Topics are counted from 1. The others are
	// there to compare with.
	Name(ctx context.Context, all []told, from, to int) (map[int]said, error)
}

// namers are the algorithms that name topics.
var namers = algo.NewStage[llmgateway.Generator, namer]("cluster_names", "words")

// byWords leaves the telling words as the names.
type byWords struct{}

// Asks is nothing.
func (byWords) Asks() (topics, examples int) { return 0, 0 }

// Name is never needed.
func (byWords) Name(context.Context, []told, int, int) (map[int]said, error) { return nil, nil }

// byModel has a language model name topics.
type byModel struct {
	AtOnce   int `json:"at_once"`
	Examples int `json:"examples"`
	Chars    int `json:"chars"` // of an example
	gen      llmgateway.Generator
}

// Check refuses calls that are too small to compare topics or too large to pay for.
func (m byModel) Check() error {
	if m.AtOnce < 1 || m.AtOnce > mostTopics {
		return fmt.Errorf("at_once must be between 1 and %d", mostTopics)
	}
	if m.Examples < 1 || m.Examples > 10 {
		return errors.New("examples must be between 1 and 10")
	}
	if m.Chars < 50 || m.Chars > 4000 {
		return errors.New("chars must be between 50 and 4000")
	}
	return nil
}

// init registers the algorithms.
func init() {
	algo.Register(namers, "words", "Calls a topic by the words that tell it from the others. Needs no model.",
		struct{}{}, func(llmgateway.Generator, struct{}) (namer, error) { return byWords{}, nil })
	algo.Register(namers, "model", "A language model gives topics a name and a sentence, and says which are about the "+
		"same subject. It moves no document.", byModel{AtOnce: 20, Examples: 3, Chars: 300},
		func(g llmgateway.Generator, m byModel) (namer, error) {
			m.gen = g
			return m, nil
		})
}

// canName tells whether a language model could name topics here.
func (s *Service) canName(ctx context.Context) bool { return s.LLM != nil && kset.LLMOn(ctx, NameStep) }

// namer is the algorithm the settings choose. Without a language model it is the one that needs none.
func (s *Service) namer(ctx context.Context) (namer, error) {
	spec := kset.Algorithm(ctx, namers.Name())
	if !s.canName(ctx) {
		spec = algo.Spec{Name: "words"}
	}
	return namers.Build(s.LLM, spec, nil)
}

// Asks are the topics of one call and the examples of each.
func (m byModel) Asks() (topics, examples int) { return m.AtOnce, m.Examples }

// Name makes one call.
func (m byModel) Name(ctx context.Context, all []told, from, to int) (map[int]said, error) {
	list, about := make([]string, len(all)), make([]string, 0, to-from+1)
	for i, t := range all {
		list[i] = fmt.Sprintf("%d. %s", i+1, topicName(t.Words))
		if i+1 < from || i+1 > to {
			continue
		}
		b, err := json.Marshal(map[string]any{"number": i + 1, "words": t.Words, "examples": m.cut(t.Examples)})
		if err != nil {
			return nil, err
		}
		about = append(about, string(b))
	}
	out, err := m.ask(ctx, prompts.Fill("clusters/name_topics_message", "all", strings.Join(list, "\n"), "topics",
		strings.Join(about, "\n")))
	if err != nil {
		return nil, err
	}
	return readSaid(out, from, to, len(all))
}

// cut shortens examples to what the model is shown.
func (m byModel) cut(texts []string) []string {
	out := make([]string, len(texts))
	for i, t := range texts {
		out[i] = grouping.Short(strings.Join(strings.Fields(t), " "), m.Chars)
	}
	return out
}

// readSaid reads the answer of a model. What it says about topics it was not asked about is passed over.
func readSaid(out *structpb.Struct, from, to, all int) (map[int]said, error) {
	b, err := json.Marshal(out.AsMap()["topics"])
	if err != nil {
		return nil, err
	}
	var list []struct {
		Number int `json:"number"`
		said
	}
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("the names of the model are not readable: %w", err)
	}
	good := map[int]said{}
	for _, x := range list {
		x.Name = grouping.Short(strings.Join(strings.Fields(x.Name), " "), mostTitle)
		x.Summary = grouping.Short(strings.Join(strings.Fields(x.Summary), " "), mostSummary)
		if x.Number < from || x.Number > to || x.Name == "" {
			continue
		}
		if x.SameAs < 1 || x.SameAs > all || x.SameAs == x.Number {
			x.SameAs = 0
		}
		good[x.Number] = x.said
	}
	if len(good) == 0 {
		return nil, errors.New("the model gave no names")
	}
	return good, nil
}

// nameSchema is the shape of the answer.
func nameSchema() (*structpb.Struct, error) {
	text, number := map[string]any{"type": "string"}, map[string]any{"type": "integer"}
	topic := map[string]any{"type": "object", "additionalProperties": false,
		"required":   []any{"number", "name", "summary", "same_as"},
		"properties": map[string]any{"number": number, "name": text, "summary": text, "same_as": number}}
	return structpb.NewStruct(map[string]any{"type": "object", "additionalProperties": false,
		"required": []any{"topics"}, "properties": map[string]any{"topics": map[string]any{"type": "array",
			"items": topic}}})
}

// ask sends the message with what people say about the namespace.
func (m byModel) ask(ctx context.Context, text string) (*structpb.Struct, error) {
	schema, err := nameSchema()
	if err != nil {
		return nil, err
	}
	call := &gatewayv1.CallContext{Step: NameStep}
	if s, ok := scope.From(ctx); ok {
		call.Scope = &commonv1.Scope{Tenant: s.Tenant, Namespace: s.Namespace}
	}
	spec := llmgateway.Resolve(ctx, NameStep, nil)
	resp, err := m.gen.Generate(ctx, &gatewayv1.GenerateRequest{Context: call, Model: spec,
		System: guidance.Add(ctx, prompts.Text("clusters/name_topics")), MaxTokens: spec.GetMaxTokens(),
		OutputSchema: schema, Messages: []*gatewayv1.Message{{Role: "user",
			Content: []*gatewayv1.ContentPart{{Part: &gatewayv1.ContentPart_Text{Text: text}}}}}})
	if err != nil {
		return nil, err
	}
	if resp.GetStructured() == nil {
		return nil, errors.New("the model gave no names")
	}
	return resp.GetStructured(), nil
}
