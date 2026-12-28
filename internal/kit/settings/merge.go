// Package settings resolves the settings every feature reads, per namespace, in layers: built-in defaults, the
// operator's settings (argus.yaml), the tenant's, the namespace's stored settings and the request's overrides. Each
// set field of a layer overrides the layers below it. Unset fields never do. The request's overrides travel in
// the context (the RPC interceptor reads them from the Argus-Settings header).
package settings

import (
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
)

// Merge copies every set field of src onto dst, descending into messages and maps, and records in sources (when
// not nil) the layer each scalar or list field came from, keyed by its dotted path.
func Merge(dst, src proto.Message, layer string, sources map[string]string) {
	if src == nil || dst == nil {
		return
	}
	mergeMsg(dst.ProtoReflect(), src.ProtoReflect(), "", layer, sources)
}

// mergeMsg merges one message level.
func mergeMsg(dst, src protoreflect.Message, prefix, layer string, sources map[string]string) {
	if !src.IsValid() {
		return
	}
	src.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		path := prefix + string(fd.Name())
		switch {
		case fd.IsMap():
			mergeMap(dst, fd, v.Map(), path, layer, sources)
		case fd.IsList():
			dst.Set(fd, v)
			note(sources, path, layer)
		case isGuide(v, fd):
			mergeGuide(dst.Mutable(fd).Message().Interface().(*settingsv1.Guide),
				v.Message().Interface().(*settingsv1.Guide), path, layer, sources)
		case fd.Kind() == protoreflect.MessageKind:
			mergeMsg(dst.Mutable(fd).Message(), v.Message(), path+".", layer, sources)
		default:
			dst.Set(fd, v)
			note(sources, path, layer)
		}
		return true
	})
}

// mergeMap merges map entries key by key, message values merge field by field.
func mergeMap(dst protoreflect.Message, fd protoreflect.FieldDescriptor, src protoreflect.Map, path, layer string,
	sources map[string]string) {
	out := dst.Mutable(fd).Map()
	src.Range(func(k protoreflect.MapKey, v protoreflect.Value) bool {
		key := path + "." + k.String()
		if fd.MapValue().Kind() != protoreflect.MessageKind {
			out.Set(k, v)
			note(sources, key, layer)
			return true
		}
		if a, ok := v.Message().Interface().(*settingsv1.Algorithm); ok {
			mergeAlgorithm(out.Mutable(k).Message().Interface().(*settingsv1.Algorithm), a, key, layer, sources)
			return true
		}
		mergeMsg(out.Mutable(k).Message(), v.Message(), key+".", layer, sources)
		return true
	})
}

// note records where a field came from.
func note(sources map[string]string, path, layer string) {
	if sources != nil {
		sources[path] = layer
	}
}
