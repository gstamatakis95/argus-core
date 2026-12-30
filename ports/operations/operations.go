// Package operations says what an agent can do in argus besides the tools made for agents. An operation is a route
// or a call over a contract, with a name, a sentence on what it does and the JSON schema of its arguments. A catalogue
// is a JSON file that names the operations by area. It holds no schemas: those come from the OpenAPI document and the
// protobuf contracts, so they cannot differ from what is served.
//
// Core's catalogue is in internal/operations. A host adds its own with server.Options.Operations.
package operations

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// Catalogue is some operations by area, and what is served without being one.
type Catalogue struct {
	Areas []*Area `json:"areas"`
	// Same names, for a route or call that is no operation, the operation or agent tool that does the same.
	Same map[string]string `json:"same"`
	// LeftOut says for the others why agents have no use for them.
	LeftOut map[string]string `json:"left_out"`
}

// Area is the operations on one subject.
type Area struct {
	Name       string       `json:"name"`
	About      string       `json:"about"`
	Past       bool         `json:"past"` // what only reads answers for any point in time
	Operations []*Operation `json:"operations"`
}

// Operation is one thing to do.
type Operation struct {
	Name string `json:"name"`
	// At is "METHOD /path" of a route or "package.Service/Method" of a call.
	At   string `json:"at"`
	Does string `json:"does"`
	// Reads marks a POST route or a call that changes nothing. A GET route never does.
	Reads bool `json:"reads"`
	// File marks a route whose body is a file.
	File bool `json:"file"`
	// Tries marks an operation that changes nothing but versioned rows of core's own domains. It can be tried first and
	// taken back, and undone later. A host's operation is one only when a route of core does all of its work.
	Tries bool `json:"tries"`
	// Undo says how to undo an operation that Tries does not mark, or that nothing can.
	Undo string `json:"undo"`
	// Input is the schema of the arguments. A catalogue gives it for a route whose contract does not say what the body
	// holds. For a call it gives only which fields are required, and words on some of them.
	Input map[string]any `json:"input"`
	// Handler answers the operation. Without one the server that offers it does.
	Handler http.Handler `json:"-"`

	method, path string
	places       map[string]place
}

// place is the part of a request an argument goes in.
type place int

// The places. An author is who acts, which the server fills in, and is no argument.
const (
	inBody place = iota
	inPath
	inQuery
	inHeader
	authorBody
	authorQuery
	authorMessage
)

// nameRe is what an operation may be called.
var nameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{2,60}$`)

// Load reads a catalogue. The routes are looked up in an OpenAPI document (none when nil) and the calls among the
// contracts linked into the program.
func Load(raw, openAPI []byte) (*Catalogue, error) {
	c, doc := &Catalogue{}, &document{}
	if err := json.Unmarshal(raw, c); err != nil {
		return nil, fmt.Errorf("the catalogue: %w", err)
	}
	if openAPI != nil {
		if err := json.Unmarshal(openAPI, doc); err != nil {
			return nil, fmt.Errorf("the contract: %w", err)
		}
	}
	seen := map[string]bool{}
	for _, a := range c.Areas {
		for _, o := range a.Operations {
			if !nameRe.MatchString(o.Name) || seen[o.Name] || o.Does == "" {
				return nil, fmt.Errorf("operation %q needs a name of its own and a description", o.Name)
			}
			seen[o.Name] = true
			if err := o.resolve(doc, a.Past); err != nil {
				return nil, fmt.Errorf("operation %s: %w", o.Name, err)
			}
		}
	}
	return c, nil
}

// MustLoad is Load for a catalogue that is part of the program.
func MustLoad(raw, openAPI []byte) *Catalogue {
	c, err := Load(raw, openAPI)
	if err != nil {
		panic(err)
	}
	return c
}

// HandledBy makes h answer every operation, and returns the catalogue.
func (c *Catalogue) HandledBy(h http.Handler) *Catalogue {
	for _, a := range c.Areas {
		for _, o := range a.Operations {
			o.Handler = h
		}
	}
	return c
}

// resolve finds out how the operation is called and what it takes.
func (o *Operation) resolve(doc *document, past bool) error {
	o.places = map[string]place{}
	o.method, o.path = Route(o.At)
	if !strings.Contains(o.At, " ") {
		return o.fromContract(past && o.Reads)
	}
	o.Reads = o.Reads || o.method == http.MethodGet
	return o.fromRoute(doc, past && o.method == http.MethodGet)
}

// From the arguments of an agent to the request that carries out an operation.

// ErrArguments marks arguments that do not fit an operation.
var ErrArguments = errors.New("the arguments do not fit")

// unfit is an ErrArguments that says what is wrong.
func unfit(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrArguments, fmt.Sprintf(format, args...))
}

// Request makes the request that carries out the operation, recorded under the name by where the operation takes one.
// Only names are checked here: whether a value makes sense is for the route or call to say.
func (o *Operation) Request(ctx context.Context, args []byte, by string) (*http.Request, error) {
	in, err := object(args)
	if err != nil {
		return nil, err
	}
	if err := o.fits(in); err != nil {
		return nil, err
	}
	path, query, head, body, err := o.spread(in)
	if err != nil {
		return nil, err
	}
	o.sign(query, body, by)
	content, kind, err := o.body(body)
	if err != nil {
		return nil, err
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	r, err := http.NewRequestWithContext(ctx, o.method, path, content)
	if err != nil {
		return nil, unfit("%v", err)
	}
	r.Header = head
	if kind != "" {
		r.Header.Set("Content-Type", kind)
	}
	return r, nil
}

// spread puts each argument where the route takes it: into the path, the query, the header or
// the body.
func (o *Operation) spread(in map[string]any) (string, url.Values, http.Header, map[string]any, error) {
	path, query, head, body := o.path, url.Values{}, http.Header{}, map[string]any{}
	for name, v := range in {
		switch o.places[name] {
		case inPath:
			s := text(v)
			if s == "" || s == "." || s == ".." {
				return "", nil, nil, nil, unfit("%s must be an id or a name", name)
			}
			path = strings.Replace(path, "{"+name+"}", url.PathEscape(s), 1)
		case inQuery:
			if v != nil {
				query.Set(name, text(v))
			}
		case inHeader:
			head.Set("x-"+strings.ReplaceAll(name, "_", "-"), text(v))
		default:
			body[name] = v
		}
	}
	return path, query, head, body, nil
}

// object reads the arguments, numbers as they are written.
func object(args []byte) (map[string]any, error) {
	in := map[string]any{}
	if len(bytes.TrimSpace(args)) == 0 {
		return in, nil
	}
	d := json.NewDecoder(bytes.NewReader(args))
	d.UseNumber()
	if err := d.Decode(&in); err != nil {
		return nil, unfit("they must be a JSON object")
	}
	return in, nil
}

// fits refuses arguments the operation does not have, which the route would ignore, and says which ones are missing.
func (o *Operation) fits(in map[string]any) error {
	props, _ := o.Input["properties"].(map[string]any)
	for name := range in {
		if _, ok := props[name]; !ok {
			return unfit("%s has no argument %q%s", o.Name, name, meant(name, named(props)))
		}
	}
	for _, name := range o.Required() {
		if _, ok := in[name]; !ok {
			return unfit("%s needs %q", o.Name, name)
		}
	}
	return nil
}

// meant asks for the name that was probably meant, empty when none is alike.
func meant(name string, names []string) string {
	if s := textutil.Meant(name, textutil.Names(names)); s != "" {
		return ". " + s
	}
	return ""
}

// named are the names in a schema's properties, sorted.
func named(props map[string]any) []string {
	return slices.Sorted(maps.Keys(props))
}

// Required are the names of the arguments that must be there.
func (o *Operation) Required() []string {
	var out []string
	switch list := o.Input["required"].(type) {
	case []string:
		out = slices.Clone(list)
	case []any:
		for _, x := range list {
			out = append(out, text(x))
		}
	}
	return out
}

// sign records who acts wherever the operation has room for it.
func (o *Operation) sign(query url.Values, body map[string]any, by string) {
	for name, p := range o.places {
		switch p {
		case authorQuery:
			query.Set(name, by)
		case authorBody:
			body[name] = by
		case authorMessage:
			body[name] = map[string]any{"kind": "AUTHOR_KIND_AGENT", "id": by}
		}
	}
}

// body writes the body of the request and says what it is.
func (o *Operation) body(fields map[string]any) (io.Reader, string, error) {
	if o.File {
		b, err := file(fields)
		return bytes.NewReader(b), "application/octet-stream", err
	}
	if o.method == http.MethodGet {
		return http.NoBody, "", nil
	}
	b, err := json.Marshal(fields)
	return bytes.NewReader(b), "application/json", err
}

// file is the content of a file argument.
func file(fields map[string]any) ([]byte, error) {
	plain, coded := text(fields[fileText]), text(fields[fileBase64])
	if (plain == "") == (coded == "") {
		return nil, unfit("give the file as %s or as %s", fileText, fileBase64)
	}
	if plain != "" {
		return []byte(plain), nil
	}
	b, err := base64.StdEncoding.DecodeString(coded)
	if err != nil {
		return nil, unfit("%s is not base64", fileBase64)
	}
	return b, nil
}

// text writes a value as it stands in an address. A list is separated by commas.
func text(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = text(e)
		}
		return strings.Join(parts, ",")
	}
	return fmt.Sprint(v)
}

// The arguments of an operation as a JSON schema, read from the OpenAPI document or the protobuf contract.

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
	if past {
		in.past(inQuery)
	}
	if err := in.body(doc, rt); err != nil {
		return err
	}
	o.Input = in.schema()
	return in.pathIsKnown()
}

// past adds the point in time to answer for, unless the operation takes one by itself.
func (in *input) past(p place) {
	for name, help := range map[string]string{
		"valid_at": "The day or instant in the world to answer for. Now when left out.",
		"tx_at":    "Answer from what was known at this instant. Now when left out."} {
		if _, ok := in.props[name]; !ok {
			in.o.places[name], in.props[name] = p, map[string]any{"type": "string", "description": help}
		}
	}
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
func (o *Operation) fromContract(past bool) error {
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
		if f.Message() != nil && f.Message().FullName() == scopeMessage || ofCaller(f) {
			continue
		}
		if err := in.add(string(f.Name()), placeOf(f), fieldSchema(f, in.defs), false); err != nil {
			return err
		}
	}
	if past {
		in.past(inHeader)
	}
	if err := in.told(o.Input); err != nil {
		return err
	}
	o.Input = in.schema()
	return nil
}

// told adds what the catalogue says of the fields of a call, which a contract has no room for: which must be there, and
// words on how to fill some in.
func (in *input) told(schema map[string]any) error {
	props, _ := schema["properties"].(map[string]any)
	for name, more := range props {
		s, known := in.props[name].(map[string]any)
		words, ok := more.(map[string]any)
		if !known || !ok {
			return fmt.Errorf("the catalogue speaks of %s, which the call does not take", name)
		}
		maps.Copy(s, words)
	}
	required, _ := schema["required"].([]any)
	for _, x := range required {
		if in.props[text(x)] == nil {
			return fmt.Errorf("the catalogue asks for %s, which the call does not take", text(x))
		}
		in.required = append(in.required, text(x))
	}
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

// ofCaller tells whether a field names the person whose things a call is about. An agent reaches those of whoever it
// came for.
func ofCaller(f protoreflect.FieldDescriptor) bool {
	return f.Name() == "member" && f.Kind() == protoreflect.StringKind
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
