// The arguments of an operation as a JSON schema, read from the OpenAPI document or the protobuf contract.

package operations

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

// The arguments of an operation that takes a file.
const (
	fileText   = "content"
	fileBase64 = "content_base64"
)

// The messages every contract shares that no agent fills in: the server knows the scope and the author.
const (
	scopeMessage  = "argus.common.v1.Scope"
	authorMsgName = "argus.common.v1.Author"
)

// document is what is read of an OpenAPI document.
type document struct {
	Paths      map[string]map[string]routeDoc `json:"paths"`
	Components struct {
		Schemas map[string]any `json:"schemas"`
	} `json:"components"`
}

// routeDoc is one route of the document.
type routeDoc struct {
	Parameters []struct {
		In          string         `json:"in"`
		Name        string         `json:"name"`
		Description string         `json:"description"`
		Required    bool           `json:"required"`
		Schema      map[string]any `json:"schema"`
	} `json:"parameters"`
	Body struct {
		Content map[string]struct {
			Schema map[string]any `json:"schema"`
		} `json:"content"`
	} `json:"requestBody"`
}

// input is a schema of arguments in the making.
type input struct {
	o        *Operation
	props    map[string]any
	required []string
	defs     map[string]any
}

// add puts an argument in. Two of one name could not be told apart.
func (in *input) add(name string, p place, schema map[string]any, required bool) error {
	if _, ok := in.o.places[name]; ok {
		return fmt.Errorf("two arguments are called %s", name)
	}
	in.o.places[name] = p
	if p >= authorBody {
		return nil
	}
	in.props[name] = schema
	if required {
		in.required = append(in.required, name)
	}
	return nil
}

// schema is the finished schema.
func (in *input) schema() map[string]any {
	slices.Sort(in.required)
	out := map[string]any{"type": "object", "properties": in.props, "additionalProperties": false}
	if len(in.required) > 0 {
		out["required"] = in.required
	}
	if len(in.defs) > 0 {
		out["$defs"] = in.defs
	}
	return out
}

// fromRoute reads the arguments of a route: those in its path and query, and the fields of its body.
func (o *Operation) fromRoute(doc *document, past bool) error {
	rt, ok := doc.Paths[o.path][strings.ToLower(o.method)]
	if !ok && o.Input == nil {
		return errors.New("the contract has no such route, and the catalogue does not say what it takes")
	}
	in := &input{o: o, props: map[string]any{}, defs: map[string]any{}}
	for _, p := range rt.Parameters {
		where := map[string]place{"path": inPath, "query": inQuery}[p.In]
		if where == 0 {
			continue
		}
		if p.Name == "reviewer" {
			where = authorQuery
		}
		s := doc.tidy(p.Schema, in.defs)
		if p.Description != "" {
			s["description"] = p.Description
		}
		if err := in.add(p.Name, where, s, p.Required); err != nil {
			return err
		}
	}
	for _, name := range []string{"valid_at", "tx_at"} {
		if _, ok := in.props[name]; past && !ok {
			if err := in.add(name, inQuery, map[string]any{"type": "string", "description": pastHelp[name]},
				false); err != nil {
				return err
			}
		}
	}
	if err := in.body(doc, rt); err != nil {
		return err
	}
	o.Input = in.schema()
	return in.pathIsKnown()
}

// pastHelp says what the two points in time mean.
var pastHelp = map[string]string{
	"valid_at": "The day or instant in the world to answer for. Now when left out.",
	"tx_at":    "Answer from what was known at this instant. Now when left out.",
}

// pathIsKnown checks that every part of the path has its argument.
func (in *input) pathIsKnown() error {
	for seg := range strings.SplitSeq(in.o.path, "/") {
		name, ok := strings.CutPrefix(seg, "{")
		if name = strings.TrimSuffix(name, "}"); ok && in.o.places[name] != inPath {
			return fmt.Errorf("nothing says what {%s} is", name)
		}
	}
	return nil
}

// body adds the fields of a route's body: a file, what the catalogue says, or what the contract says.
func (in *input) body(doc *document, rt routeDoc) error {
	schema := in.o.Input
	switch {
	case in.o.File:
		schema = map[string]any{"properties": map[string]any{
			fileText:   map[string]any{"type": "string", "description": "The file, when it is text."},
			fileBase64: map[string]any{"type": "string", "description": "The file in base64, when it is not text."}}}
	case schema == nil:
		schema = rt.Body.Content["application/json"].Schema
		if ref, ok := schema["$ref"].(string); ok {
			schema, _ = doc.Components.Schemas[refName(ref)].(map[string]any)
		}
		if schema != nil && schema["properties"] == nil {
			return errors.New("the contract does not say what the body holds, so the catalogue must")
		}
	}
	required, _ := schema["required"].([]any)
	props, _ := schema["properties"].(map[string]any)
	for _, name := range slices.Sorted(maps.Keys(props)) {
		p, s := inBody, doc.tidy(props[name], in.defs)
		switch {
		case name == "reviewer":
			p = authorBody
		case strings.Contains(in.o.path, "{"+name+"}"):
			p = inPath
		}
		if err := in.add(name, p, s, slices.Contains(required, any(name))); err != nil {
			return err
		}
	}
	return nil
}

// refName is the last part of a reference.
func refName(ref string) string {
	return ref[strings.LastIndex(ref, "/")+1:]
}

// tidy copies a schema without its titles, and moves what it refers to into defs.
func (doc *document) tidy(v any, defs map[string]any) map[string]any {
	out, _ := doc.copied(v, defs).(map[string]any)
	if out == nil {
		out = map[string]any{}
	}
	return out
}

// copied is tidy for any part of a schema.
func (doc *document) copied(v any, defs map[string]any) any {
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = doc.copied(e, defs)
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			if _, isText := e.(string); k == "title" && isText {
				continue
			}
			ref, isRef := e.(string)
			if k != "$ref" || !isRef {
				out[k] = doc.copied(e, defs)
				continue
			}
			name := refName(ref)
			out[k] = "#/$defs/" + name
			if _, done := defs[name]; !done {
				defs[name] = nil
				defs[name] = doc.copied(doc.Components.Schemas[name], defs)
			}
		}
		return out
	}
	return v
}

// fromContract reads the arguments of a call: the fields of its message.
func (o *Operation) fromContract() error {
	service, method, _ := strings.Cut(o.At, "/")
	d, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(service))
	if err != nil {
		return err
	}
	s, ok := d.(protoreflect.ServiceDescriptor)
	if !ok {
		return fmt.Errorf("%s is no service", service)
	}
	m := s.Methods().ByName(protoreflect.Name(method))
	if m == nil || m.IsStreamingClient() || m.IsStreamingServer() {
		return errors.New("the contract has no such call, or it is a stream")
	}
	in := &input{o: o, props: map[string]any{}, defs: map[string]any{}}
	fields := m.Input().Fields()
	for i := range fields.Len() {
		f := fields.Get(i)
		if f.Message() != nil && f.Message().FullName() == scopeMessage {
			continue
		}
		if err := in.add(string(f.Name()), placeOf(f), fieldSchema(f, in.defs), false); err != nil {
			return err
		}
	}
	o.Input = in.schema()
	return nil
}

// placeOf is where a field of a call goes. Who acts is not asked for, the server fills it in.
func placeOf(f protoreflect.FieldDescriptor) place {
	switch {
	case f.IsList() || f.IsMap():
		return inBody
	case f.Message() != nil && f.Message().FullName() == authorMsgName:
		return authorMessage
	case f.Name() == "reviewer" && f.Kind() == protoreflect.StringKind:
		return authorBody
	}
	return inBody
}

// fieldSchema is the schema of a field as protojson reads it.
func fieldSchema(f protoreflect.FieldDescriptor, defs map[string]any) map[string]any {
	switch {
	case f.IsMap():
		return map[string]any{"type": "object", "additionalProperties": valueSchema(f.MapValue(), defs)}
	case f.IsList():
		return map[string]any{"type": "array", "items": valueSchema(f, defs)}
	}
	return valueSchema(f, defs)
}

// valueSchema is the schema of one value of a field.
func valueSchema(f protoreflect.FieldDescriptor, defs map[string]any) map[string]any {
	switch f.Kind() {
	case protoreflect.BoolKind:
		return map[string]any{"type": "boolean"}
	case protoreflect.StringKind:
		return map[string]any{"type": "string"}
	case protoreflect.BytesKind:
		return map[string]any{"type": "string", "contentEncoding": "base64"}
	case protoreflect.FloatKind, protoreflect.DoubleKind:
		return map[string]any{"type": "number"}
	case protoreflect.EnumKind:
		names := []string{}
		for i := range f.Enum().Values().Len() {
			names = append(names, string(f.Enum().Values().Get(i).Name()))
		}
		return map[string]any{"type": "string", "enum": names}
	case protoreflect.MessageKind, protoreflect.GroupKind:
		return messageSchema(f.Message(), defs)
	}
	return map[string]any{"type": "integer"}
}

// wellKnown are the messages that protojson writes in a form of their own.
var wellKnown = map[protoreflect.FullName]map[string]any{
	"google.protobuf.Timestamp": {"type": "string", "format": "date-time"},
	"google.protobuf.Duration":  {"type": "string", "description": "Seconds, such as 1.5s."},
	"google.protobuf.Struct":    {"type": "object"},
	"google.protobuf.Value":     {},
	"google.protobuf.ListValue": {"type": "array"},
}

// messageSchema refers to a message, whose schema goes into defs. A message may hold itself.
func messageSchema(m protoreflect.MessageDescriptor, defs map[string]any) map[string]any {
	if s, ok := wellKnown[m.FullName()]; ok {
		return maps.Clone(s)
	}
	name := string(m.FullName())
	if _, done := defs[name]; !done {
		props := map[string]any{}
		s := map[string]any{"type": "object", "properties": props}
		defs[name] = s
		for i := range m.Fields().Len() {
			f := m.Fields().Get(i)
			props[string(f.Name())] = fieldSchema(f, defs)
		}
		if one := choices(m); one != "" {
			s["description"] = one
		}
	}
	return map[string]any{"$ref": "#/$defs/" + name}
}

// choices says which fields of a message exclude each other.
func choices(m protoreflect.MessageDescriptor) string {
	var out []string
	for i := range m.Oneofs().Len() {
		one := m.Oneofs().Get(i)
		if one.IsSynthetic() {
			continue
		}
		var names []string
		for j := range one.Fields().Len() {
			names = append(names, string(one.Fields().Get(j).Name()))
		}
		out = append(out, "Set one of: "+strings.Join(names, ", ")+".")
	}
	return strings.Join(out, " ")
}

// Route splits "METHOD /path" or "package.Service/Method" as a catalogue writes them.
func Route(at string) (method, path string) {
	if m, p, ok := strings.Cut(at, " "); ok {
		return m, p
	}
	return http.MethodPost, "/" + at
}
