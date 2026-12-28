// A projected document as OpenSearch stores it, and back.

package opensearch

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/ports/search"
)

// head are the fields a person types to find a document: names, labels, titles.
var head = map[string][]string{"entities": {"name", "aliases"}, "facts": {"subject_name", "object_name",
	"property_label"}, "chunks": {"title"}, "schema": {"label", "aliases"}, "documents": {"title"}}

// body are the fields with the rest of a document's text.
var body = map[string][]string{"entities": {"summary"}, "facts": {"text", "value_norm", "quotes"}, "chunks": {"text"},
	"schema": {"definition", "hint"}, "documents": {"body"}}

// opening is how much of a source's text a search result carries, in characters. The source is a row of its own.
const opening = 600

// keyword writes a scalar the way core compares filter values: every f_ field is a keyword, whatever its type.
func keyword(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case bool:
		if x {
			return "True", true
		}
		return "False", true
	case int:
		return strconv.Itoa(x), true
	case int64:
		return strconv.FormatInt(x, 10), true
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10), true
		}
		return strconv.FormatFloat(x, 'g', -1, 64), true
	}
	return "", false
}

// textOf joins the text of some fields.
func textOf(d search.Doc, fields []string) string {
	var out []string
	for _, f := range fields {
		if l := d.Strings(f); l != nil {
			out = append(out, l...)
		} else if s := d.Str(f); s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, " ")
}

// vectorField names the field of vectors of one size: tenants may use different embedders, and a field has one size.
func vectorField(dims int) string {
	return "vector_" + strconv.Itoa(dims)
}

// source makes the stored form of a document of a scope, gen marks the write that made it.
func source(s search.Scope, kind, gen string, d search.Doc) (map[string]any, error) {
	id := d.Str("id")
	if id == "" {
		return nil, fmt.Errorf("a document of kind %s has no id", kind)
	}
	p := map[string]any{"id": id, "head": textOf(d, head[kind]), "body": textOf(d, body[kind]), "gen": gen}
	kept := search.Doc{}
	for k, v := range d {
		if k == "vector" {
			continue
		}
		kept[k] = v
		if k == "view" || k == "body" || k == "id" {
			continue
		}
		if w, ok := keyword(v); ok {
			p["f_"+k] = w
		} else if l := d.Strings(k); len(l) > 0 {
			p["f_"+k] = l
		}
	}
	if r := []rune(d.Str("body")); kind == "documents" && len(r) > opening {
		kept["body"] = string(r[:opening])
	}
	p["doc"], p["f_tenant"], p["f_namespace"] = kept, s.Tenant, s.Namespace
	if v := d.Vector(); len(v) > 0 && search.HasVector(kind) {
		p[vectorField(len(v))] = v
	}
	return p, nil
}

// restore reads a stored document back, with its vector when it was asked for.
func restore(raw json.RawMessage, dims int) (search.Doc, error) {
	var all map[string]json.RawMessage
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, err
	}
	d := search.Doc{}
	if err := json.Unmarshal(all["doc"], &d); err != nil {
		return nil, err
	}
	if v, ok := all[vectorField(dims)]; ok {
		var vec []float32
		if err := json.Unmarshal(v, &vec); err != nil {
			return nil, err
		}
		d["vector"] = vec
	}
	return d, nil
}
