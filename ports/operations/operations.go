// Package operations says what an agent can do in argus besides the tools made for agents. An operation is a route
// or a call over a contract, with a name, a sentence on what it does and the JSON schema of its arguments. A catalogue
// is a JSON file that names the operations by area. The schema of a call comes from its protobuf contract, so it cannot
// differ from what is served. The few routes for files say in the catalogue what they take.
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
	// Input is the schema of the arguments. A catalogue gives it for a route. For a call it gives only which fields are
	// required, and words on some of them.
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

// Load reads a catalogue. The calls are looked up among the contracts linked into the program.
func Load(raw []byte) (*Catalogue, error) {
	c := &Catalogue{}
	if err := json.Unmarshal(raw, c); err != nil {
		return nil, fmt.Errorf("the catalogue: %w", err)
	}
	seen := map[string]bool{}
	for _, a := range c.Areas {
		for _, o := range a.Operations {
			if !nameRe.MatchString(o.Name) || seen[o.Name] || o.Does == "" {
				return nil, fmt.Errorf("operation %q needs a name of its own and a description", o.Name)
			}
			seen[o.Name] = true
			if err := o.resolve(a.Past); err != nil {
				return nil, fmt.Errorf("operation %s: %w", o.Name, err)
			}
		}
	}
	return c, nil
}

// MustLoad is Load for a catalogue that is part of the program.
func MustLoad(raw []byte) *Catalogue {
	c, err := Load(raw)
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
func (o *Operation) resolve(past bool) error {
	o.places = map[string]place{}
	o.method, o.path = Route(o.At)
	if !strings.Contains(o.At, " ") {
		return o.fromContract(past && o.Reads)
	}
	o.Reads = o.Reads || o.method == http.MethodGet
	return o.fromRoute(past && o.method == http.MethodGet)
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

// The arguments of an operation as a JSON schema, from the catalogue or the protobuf contract.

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

// fromRoute reads the arguments of a route from the catalogue. Those named in its path go there. Those of a route that
// reads or takes a file go in the query, and all others in the body.
func (o *Operation) fromRoute(past bool) error {
	if o.Input == nil {
		return errors.New("the catalogue does not say what the route takes")
	}
	in := &input{o: o, props: map[string]any{}, defs: map[string]any{}}
	rest, author := inBody, authorBody
	if o.method == http.MethodGet || o.File {
		rest, author = inQuery, authorQuery
	}
	required, _ := o.Input["required"].([]any)
	props, _ := o.Input["properties"].(map[string]any)
	for _, name := range slices.Sorted(maps.Keys(props)) {
		p := rest
		switch {
		case name == "reviewer":
			p = author
		case strings.Contains(o.path, "{"+name+"}"):
			p = inPath
		}
		s, _ := props[name].(map[string]any)
		if err := in.add(name, p, s, slices.Contains(required, any(name))); err != nil {
			return err
		}
	}
	if o.File {
		for name, about := range map[string]string{
			fileText: "The file, when it is text.", fileBase64: "The file in base64, when it is not text."} {
			in.props[name] = map[string]any{"type": "string", "description": about}
		}
	}
	if past {
		in.past(inQuery)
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
