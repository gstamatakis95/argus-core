// Guidance in the settings: what people tell the models about each part of the work, and how the layers combine. A
// layer adds to what the layers below it say, or takes its place.

package settings

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"google.golang.org/protobuf/reflect/protoreflect"

	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// LongestGuide is how many characters one layer may say about one part. The text goes into every call of its steps.
const LongestGuide = 4000

// GuidanceLayers is the guidance of a scope, apart and together.
type GuidanceLayers struct {
	Above *settingsv1.Guidance // of the deployment and the tenant
	Own   *settingsv1.Guidance // of the namespace
	All   *settingsv1.Guidance // what counts, with the overrides of the request
}

// Guidance reads the guidance that counts in the context's scope and where it comes from.
func (r *Resolver) Guidance(ctx context.Context) (GuidanceLayers, error) {
	tenant, namespace, err := r.stored(ctx, scope.Of(ctx))
	if err != nil {
		return GuidanceLayers{}, err
	}
	above := &settingsv1.Settings{}
	Merge(above, r.Deployment, LayerDeployment, nil)
	Merge(above, tenant, LayerTenant, nil)
	all, _, err := r.Resolve(ctx, nil)
	return GuidanceLayers{Above: above.GetGuidance(), Own: namespace.GetGuidance(), All: all.GetGuidance()}, err
}

// isGuide tells whether a field holds a guide, which merges in its own way.
func isGuide(v protoreflect.Value, fd protoreflect.FieldDescriptor) bool {
	if fd.Kind() != protoreflect.MessageKind {
		return false
	}
	_, ok := v.Message().Interface().(*settingsv1.Guide)
	return ok
}

// mergeGuide puts one layer's words about a part below or in the place of those that are there. Settings that are
// saved have no layer: the new words are the ones to keep. The same words are not added twice, since a request may
// carry its overrides through more than one call.
func mergeGuide(dst, src *settingsv1.Guide, path, layer string, sources map[string]string) {
	text := strings.TrimSpace(src.GetText())
	if layer == "" {
		dst.Text, dst.Replace = src.Text, src.Replace
		return
	}
	was := dst.GetText()
	switch {
	case src.GetReplace():
		dst.Text, dst.Replace = new(text), new(true)
	case text == "" || was == text || strings.HasSuffix(was, "\n\n"+text):
		return
	case was == "":
		dst.Text = new(text)
	default:
		dst.Text = new(was + "\n\n" + text)
	}
	note(sources, path+".text", layer)
}

// validateGuidance checks the length of every text.
func validateGuidance(g *settingsv1.Guidance) []error {
	var errs []error
	g.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		guide, ok := v.Message().Interface().(*settingsv1.Guide)
		if n := utf8.RuneCountInString(guide.GetText()); ok && n > LongestGuide {
			errs = append(errs, fmt.Errorf("guidance.%s has %d characters, at most %d are allowed", fd.Name(), n,
				LongestGuide))
		}
		return true
	})
	return errs
}
