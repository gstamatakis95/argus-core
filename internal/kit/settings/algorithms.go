// The algorithms of the settings: which one each stage of the work runs in a namespace or for a request, and how the
// layers combine. ARGUS_ALGORITHMS is the deployment's layer, in the text form of the registry (internal/algo).

package settings

import (
	"context"
	"fmt"
	"strings"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	settingsv1 "github.com/gstamatakis95/argus-core/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-core/internal/algo"
	"github.com/gstamatakis95/argus-core/internal/kit/config"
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

// CheckDeployment reports what is wrong with ARGUS_ALGORITHMS, so that a typo stops the start and not the first run.
// Parameters without a name must fit the algorithm that ARGUS_BACKEND, ARGUS_CONTRADICTION, ARGUS_SUMMARIES or
// ARGUS_RERANKER picks, or else the standard one.
func CheckDeployment() error {
	c, err := algo.Parse(config.Get("ALGORITHMS", ""))
	if err == nil {
		reader := config.Get("BACKEND", "")
		if reader == "llm" || reader == "claude" {
			reader = "model"
		}
		err = c.CheckAlone(map[string]string{"reader": reader, "contradiction": config.Get("CONTRADICTION", ""),
			"summaries": config.Get("SUMMARIES", ""), "reranker": config.Get("RERANKER", "")})
	}
	if err != nil {
		return fmt.Errorf("ARGUS_ALGORITHMS: %w", err)
	}
	return nil
}

// deployed reads ARGUS_ALGORITHMS. Text that does not parse sets nothing, CheckDeployment has refused it before.
func deployed() map[string]*settingsv1.Algorithm {
	c, err := algo.Parse(config.Get("ALGORITHMS", ""))
	if err != nil {
		return nil
	}
	m, err := messagesOf(c)
	if err != nil {
		return nil
	}
	return m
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
			a.Name = proto.String(spec.Name)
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
		dst.Name, dst.Params = proto.String(src.GetName()), nil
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
