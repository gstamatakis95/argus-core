// Package entries is the port through which a large body of dated entries comes in: events, summaries of a channel,
// records of another system. Whoever knows how to fetch them implements Source, in Go, or prints them as lines of JSON
// for argus load, in any language. Argus does the rest: it stores each entry as a document, works out when it holds and
// what it cancels, and reads its facts.
//
// An entry says when it holds and which earlier entries it cancels. Neither depends on the order in which entries come,
// and the same entry may come again.
package entries

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// Entry is one entry. Only ID and one of Text and Data are needed. Every time is a day, or an instant with its zone, in
// ISO-8601.
type Entry struct {
	ID         string         `json:"id"`
	Kind       string         `json:"kind,omitempty"` // event, channel summary or another word of yours
	Title      string         `json:"title,omitempty"`
	Text       string         `json:"text"`
	People     []string       `json:"people,omitempty"`      // who was involved
	Tags       []string       `json:"tags,omitempty"`        //
	HappenedAt string         `json:"happened_at,omitempty"` // when it happened, "yesterday" in the text counts from it
	RecordedAt string         `json:"recorded_at,omitempty"` // when it was written down, used when HappenedAt is empty
	ValidFrom  string         `json:"valid_from,omitempty"`  // from when it holds, HappenedAt when empty
	ValidTo    string         `json:"valid_to,omitempty"`    // the first moment it no longer holds, open when empty
	Cancels    []Cancel       `json:"cancels,omitempty"`     // the entries it cancels
	Data       map[string]any `json:"data,omitempty"`        // its fields, each of them can be searched and filtered
}

// Cancel says what an entry does to another one: end it from a day, or take it back as if it had never been said.
type Cancel struct {
	ID   string `json:"id"`
	From string `json:"from,omitempty"` // the day the other one ends, by default when the cancelling entry starts
	Void bool   `json:"void,omitempty"` // the other one was wrong and never held
}

// UnmarshalJSON also reads a bare id.
func (c *Cancel) UnmarshalJSON(b []byte) error {
	if json.Unmarshal(b, &c.ID) == nil {
		return nil
	}
	type plain Cancel
	return json.Unmarshal(b, (*plain)(c))
}

// UnmarshalJSON keeps the digits of the numbers in Data, since a long id is no float.
func (e *Entry) UnmarshalJSON(b []byte) error {
	type plain Entry
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	return d.Decode((*plain)(e))
}

// Source fetches entries. It decides how: pages of an API, a queue, files.
type Source interface {
	// Name tells the entries of this source from those of others. It is part of the reference of every document.
	Name() string
	// Entries yields the entries after a cursor, which is the ID of the last one that was stored, or empty for all of
	// them. A source that cannot resume yields all of them again, which changes nothing. An error with an entry is
	// about that entry only, and an error with a zero entry ends the load.
	Entries(ctx context.Context, after string) iter.Seq2[Entry, error]
}

// Ref is the source reference of the document that an entry becomes.
func Ref(source, id string) string {
	return source + "/" + id
}

// Check refuses an entry that cannot be stored as it is meant: one without an id, or without a text and data, a time
// that is none, and an end that is not after the start.
func (e Entry) Check() error {
	if strings.TrimSpace(e.ID) == "" {
		return errors.New("the entry has no id")
	}
	if strings.TrimSpace(e.Text) == "" && len(e.Data) == 0 {
		return errors.New("the entry has no text and no data")
	}
	at := map[string]string{"happened_at": e.HappenedAt, "recorded_at": e.RecordedAt, "valid_from": e.ValidFrom,
		"valid_to": e.ValidTo}
	for i, c := range e.Cancels {
		if strings.TrimSpace(c.ID) == "" {
			return fmt.Errorf("cancels[%d] has no id", i)
		}
		at[fmt.Sprintf("cancels[%d].from", i)] = c.From
	}
	for name, v := range at {
		n, err := bitemporal.NormTime(v)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		at[name] = bitemporal.Day(n)
	}
	from := cmp.Or(at["valid_from"], at["happened_at"], at["recorded_at"])
	if to := at["valid_to"]; to != "" && to <= from {
		return fmt.Errorf("valid_to %s is not after the start %s", e.ValidTo, from)
	}
	return nil
}

// Body is the text of the document: who was involved and the tags in a line each, then the text. The times are not in
// it, so that nobody takes them for facts. They are in Meta.
func (e Entry) Body() string {
	var b strings.Builder
	for _, l := range []struct {
		name string
		of   []string
	}{{"People", e.People}, {"Tags", e.Tags}} {
		if len(l.of) > 0 {
			fmt.Fprintf(&b, "%s: %s\n", l.name, strings.Join(l.of, ", "))
		}
	}
	if b.Len() > 0 {
		b.WriteString("\n")
	}
	b.WriteString(strings.TrimSpace(e.Text))
	b.WriteString("\n")
	return b.String()
}

// Meta is what the document says about itself, under the names that ports/documents gives them.
func (e Entry) Meta(source string) map[string]any {
	out := map[string]any{"entry": map[string]any{"source": source, "id": e.ID, "kind": e.Kind}}
	for k, v := range map[string]string{documents.MetaDate: cmp.Or(e.HappenedAt, e.RecordedAt),
		"recorded_at": e.RecordedAt, documents.MetaFrom: e.ValidFrom, documents.MetaTo: e.ValidTo} {
		if v != "" {
			out[k] = v
		}
	}
	if len(e.Tags) > 0 {
		out["tags"] = anys(e.Tags)
	}
	if len(e.People) > 0 {
		out["people"] = anys(e.People)
	}
	var cancels []any
	for _, c := range e.Cancels {
		cancels = append(cancels, map[string]any{documents.CancelRef: Ref(source, c.ID), documents.CancelFrom: c.From,
			documents.CancelVoid: c.Void})
	}
	if cancels != nil {
		out[documents.MetaCancels] = cancels
	}
	return out
}

// anys turns texts into JSON values.
func anys(xs []string) []any {
	return slices.Collect(func(yield func(any) bool) {
		for _, x := range xs {
			if !yield(x) {
				return
			}
		}
	})
}
