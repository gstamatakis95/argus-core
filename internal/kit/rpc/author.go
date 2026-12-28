// The author a request message names. Whoever proved who they are writes under their own name: a message that says
// somebody else, or nobody, gets the caller's.

package rpc

import (
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
)

// The fields of a request that say who acts.
const (
	authorField   = "author"
	reviewerField = "reviewer"
)

// signed writes the name of a caller who proved who they are over every author a message names.
func signed(p Principal, msg any) {
	m, ok := msg.(proto.Message)
	if !ok || !p.IsPerson() || p.Subject == "" {
		return
	}
	r := m.ProtoReflect()
	fields := r.Descriptor().Fields()
	if f := fields.ByName(authorField); f != nil && authorOf(f) && !r.Has(f) {
		r.Set(f, protoreflect.ValueOfMessage((&commonv1.Author{
			Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN}).ProtoReflect()))
	}
	if f := fields.ByName(reviewerField); f != nil && f.Kind() == protoreflect.StringKind && !f.IsList() {
		r.Set(f, protoreflect.ValueOfString(p.Subject))
	}
	rename(r, p.Subject)
}

// authorOf tells whether a field is one author.
func authorOf(f protoreflect.FieldDescriptor) bool {
	return f.Message() != nil && !f.IsList() && !f.IsMap() &&
		f.Message().FullName() == (&commonv1.Author{}).ProtoReflect().Descriptor().FullName()
}

// rename gives every author in a message a name, however deep they are.
func rename(m protoreflect.Message, name string) {
	if a, ok := m.Interface().(*commonv1.Author); ok {
		a.Id = name
		return
	}
	m.Range(func(f protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case f.Message() == nil:
		case f.IsList():
			for i := range v.List().Len() {
				rename(v.List().Get(i).Message(), name)
			}
		case f.IsMap():
			if f.MapValue().Message() == nil {
				return true
			}
			v.Map().Range(func(_ protoreflect.MapKey, x protoreflect.Value) bool {
				rename(x.Message(), name)
				return true
			})
		default:
			rename(v.Message(), name)
		}
		return true
	})
}
