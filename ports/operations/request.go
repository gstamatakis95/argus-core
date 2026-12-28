// From the arguments of an agent to the request that carries out an operation.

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
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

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
	path, query, body, err := o.spread(in)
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
	if kind != "" {
		r.Header.Set("Content-Type", kind)
	}
	return r, nil
}

// spread puts each argument where the route takes it: into the path, the query or the body.
func (o *Operation) spread(in map[string]any) (string, url.Values, map[string]any, error) {
	path, query, body := o.path, url.Values{}, map[string]any{}
	for name, v := range in {
		switch o.places[name] {
		case inPath:
			s := text(v)
			if s == "" || s == "." || s == ".." {
				return "", nil, nil, unfit("%s must be an id or a name", name)
			}
			path = strings.Replace(path, "{"+name+"}", url.PathEscape(s), 1)
		case inQuery:
			if v != nil {
				query.Set(name, text(v))
			}
		default:
			body[name] = v
		}
	}
	return path, query, body, nil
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
