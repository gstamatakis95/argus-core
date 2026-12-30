// The author a request message names. Whoever proved who they are writes under their own name: a message that says
// somebody else, or nobody, gets the caller's. An agent with an account of its own is an agent, whatever it says.

package rpc

import (
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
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
		r.Set(f, protoreflect.ValueOfMessage((&commonv1.Author{Kind: kindOf(p)}).ProtoReflect()))
	}
	ActFor(m, p.Subject, true)
	rename(r, p)
}

// ActFor writes a name into the reviewer of a message, when it has one. One that names somebody already keeps them,
// unless the name is sure.
func ActFor(m proto.Message, name string, sure bool) {
	r := m.ProtoReflect()
	f := r.Descriptor().Fields().ByName(reviewerField)
	if f != nil && f.Kind() == protoreflect.StringKind && !f.IsList() && (sure || !r.Has(f)) {
		r.Set(f, protoreflect.ValueOfString(name))
	}
}

// kindOf is the kind of author that a caller is.
func kindOf(p Principal) commonv1.AuthorKind {
	if p.Kind == access.Agent {
		return commonv1.AuthorKind_AUTHOR_KIND_AGENT
	}
	return commonv1.AuthorKind_AUTHOR_KIND_HUMAN
}

// authorOf tells whether a field is one author.
func authorOf(f protoreflect.FieldDescriptor) bool {
	return f.Message() != nil && !f.IsList() && !f.IsMap() &&
		f.Message().FullName() == (&commonv1.Author{}).ProtoReflect().Descriptor().FullName()
}

// rename puts the caller in the place of every author in a message, however deep they are. A person may say that an
// agent of theirs did it, an agent never that a person did.
func rename(m protoreflect.Message, p Principal) {
	if a, ok := m.Interface().(*commonv1.Author); ok {
		a.Id = p.Subject
		if p.Kind == access.Agent {
			a.Kind = kindOf(p)
		}
		return
	}
	m.Range(func(f protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case f.Message() == nil:
		case f.IsList():
			for i := range v.List().Len() {
				rename(v.List().Get(i).Message(), p)
			}
		case f.IsMap():
			if f.MapValue().Message() == nil {
				return true
			}
			v.Map().Range(func(_ protoreflect.MapKey, x protoreflect.Value) bool {
				rename(x.Message(), p)
				return true
			})
		default:
			rename(v.Message(), p)
		}
		return true
	})
}
