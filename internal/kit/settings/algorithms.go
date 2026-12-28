// The algorithms of the settings: which one each stage of the work runs in a namespace or for a request, and how the
// layers combine.

package settings

import (
	"context"
	"fmt"
	"strings"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
)

// Algorithm is the algorithm the effective settings choose for a stage. It is empty when they choose none.
func Algorithm(ctx context.Context, stage string) algo.Spec {
	a, ok := Effective(ctx).GetAlgorithms()[stage]
	if !ok {
		return algo.Spec{}
	}
	return specOf(a)
}

// WithAlgorithms returns a context whose work runs the chosen algorithms, as a request's settings do.
func WithAlgorithms(ctx context.Context, c algo.Choices) (context.Context, error) {
	if len(c) == 0 {
		return ctx, nil
	}
	m, err := messagesOf(c)
	if err != nil {
		return ctx, err
	}
	return WithOverrides(ctx, &settingsv1.Settings{Algorithms: m}), nil
}

// Chosen lists every algorithm the effective settings choose.
func Chosen(ctx context.Context) algo.Choices {
	return choicesOf(Effective(ctx).GetAlgorithms())
}

// CheckDeployment reports what is wrong with the operator's settings, so that a typo stops the start and not the first
// run. Parameters without a name must fit the algorithm that the other settings pick, or else the standard one.
func CheckDeployment(st *settingsv1.Settings) error {
	if err := Validate(st); err != nil {
		return err
	}
	reader := st.GetExtraction().GetBackend()
	if reader == "llm" || reader == "claude" {
		reader = "model"
	}
	err := choicesOf(st.GetAlgorithms()).CheckAlone(map[string]string{"reader": reader,
		"contradiction": st.GetKnowledge().GetContradiction(), "summaries": st.GetKnowledge().GetSummaries(),
		"reranker": st.GetSearch().GetReranker()})
	if err != nil {
		return fmt.Errorf("algorithms: %w", err)
	}
	return nil
}

// specOf turns a stored choice into the registry's form.
func specOf(a *settingsv1.Algorithm) algo.Spec {
	return algo.Spec{Name: a.GetName(), Params: a.GetParams().AsMap()}
}

// choicesOf turns stored choices into the registry's form.
func choicesOf(m map[string]*settingsv1.Algorithm) algo.Choices {
	out := algo.Choices{}
	for stage, a := range m {
		out[stage] = specOf(a)
	}
	return out
}

// messagesOf turns choices into the form the settings store.
func messagesOf(c algo.Choices) (map[string]*settingsv1.Algorithm, error) {
	if len(c) == 0 {
		return nil, nil
	}
	out := map[string]*settingsv1.Algorithm{}
	for stage, spec := range c {
		a := &settingsv1.Algorithm{}
		if spec.Name != "" {
			a.Name = new(spec.Name)
		}
		if len(spec.Params) > 0 {
			p, err := structpb.NewStruct(spec.Params)
			if err != nil {
				return nil, fmt.Errorf("algorithm %s: %w", stage, err)
			}
			a.Params = p
		}
		out[stage] = a
	}
	return out, nil
}

// mergeAlgorithm puts one layer's choice for a stage on the choice below it. Parameters merge by name. A layer that
// names the algorithm starts afresh, since the parameters below it may belong to another one.
func mergeAlgorithm(dst, src *settingsv1.Algorithm, path, layer string, sources map[string]string) {
	if src.Name != nil {
		dst.Name, dst.Params = new(src.GetName()), nil
		for k := range sources {
			if strings.HasPrefix(k, path+".params.") {
				delete(sources, k)
			}
		}
		note(sources, path+".name", layer)
	}
	for k, v := range src.GetParams().GetFields() {
		if dst.Params == nil {
			dst.Params = &structpb.Struct{}
		}
		if dst.Params.Fields == nil {
			dst.Params.Fields = map[string]*structpb.Value{}
		}
		dst.Params.Fields[k] = proto.CloneOf(v)
		note(sources, path+".params."+k, layer)
	}
}
