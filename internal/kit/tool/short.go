// Short answers: what an agent needs of an answer, without the numbers and ids that only argus needs, without empty
// fields and with long lists cut. An agent that wants all of it asks for detail "full".

package tool

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"unicode/utf8"
)

const (
	// Full is the detail that leaves nothing out.
	Full = "full"
	// shortRows is how many entries of a list are shown, and shortText how much of a text in a list.
	shortRows, shortText = 25, 800
)

// inner are fields that say how an answer was found, or say again what another field says.
var inner = []string{"explain", "by_kind", "anchors", "recipe", "score", "vid", "prev_vid"}

// source are the fields of a piece of evidence that an agent needs.
var source = []string{"quote", "doc_id", "doc_title", "speaker", "url"}

// shortening is the state of one answer being cut.
type shortening struct {
	rows int
	cuts []string
}

// Short is an answer cut to what an agent needs, and what was cut from it, one line for each. rows is how many entries
// of a list the agent asked for, 0 when it did not say.
func Short(answer any, rows int) (any, []string, error) {
	b, err := json.Marshal(answer)
	if err != nil {
		return nil, nil, err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, nil, err
	}
	s := &shortening{rows: max(rows, shortRows)}
	return s.value(v, "", 0), s.cuts, nil
}

// value cuts one value. listed says how many lists it is in.
func (s *shortening) value(v any, name string, listed int) any {
	switch x := v.(type) {
	case map[string]any:
		return s.object(x, name, listed)
	case []any:
		if len(x) > s.rows {
			s.cuts = append(s.cuts, fmt.Sprintf("%s: %d of %d are shown", orList(name), s.rows, len(x)))
			x = x[:s.rows]
		}
		for i := range x {
			x[i] = s.value(x[i], name, listed+1)
		}
		return x
	case string:
		if listed > 0 && len(x) > shortText {
			end := shortText
			for !utf8.RuneStart(x[end]) {
				end--
			}
			return x[:end] + " …"
		}
	}
	return v
}

// orList is the name of a list, which the answer itself does not have.
func orList(name string) string {
	if name == "" {
		return "the list"
	}
	return name
}

// object cuts the fields of an object. Empty fields go when it is one of several, since they say little there.
func (s *shortening) object(m map[string]any, name string, listed int) any {
	_, quoted := m["quote"]
	_, version := m["vid"]
	out := make(map[string]any, len(m))
	for k, v := range m {
		switch {
		case slices.Contains(inner, k), listed > 0 && empty(v), quoted && listed > 0 && !slices.Contains(source, k),
			version && k == "fact" && m["label"] != nil, k == "text" && v == m["label"]:
			continue
		}
		path := k
		if name != "" && listed == 0 {
			path = name + "." + k
		}
		out[k] = s.value(v, path, listed)
	}
	return out
}

// empty tells whether a value says nothing. False and zero say something.
func empty(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return x == ""
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	return false
}
