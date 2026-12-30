// A reader for texts that were read before: it hands out the facts somebody wrote down for a document, each with the
// sentence that says it. The samples use it, because their documents are written for people and the rules find little
// in them. Everything after the reading is the same as for any other source, the check of the quotes included.

package extraction

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"unicode/utf8"
)

// Kept is what was written down about one text: its facts, and the names of the ontology's things in it, each with
// the label of its class.
type Kept struct {
	Facts []RawFact
	Names map[string]string
}

// keptReader is a backend that reads nothing. It does the other steps by rules.
type keptReader struct {
	*Heuristic
	kept Kept
}

// Name is the name of the backend.
func (r *keptReader) Name() string { return "kept" }

// Extract hands out the facts whose quote is in the chunk, and marks every place where it says a known name.
func (r *keptReader) Extract(_ context.Context, ch Chunk, _ *SchemaView, _ map[string]any) (*Extraction, error) {
	out := &Extraction{Mentions: r.mentions(ch.Text)}
	for _, f := range r.kept.Facts {
		at := find(ch.Text, f.Quote, 0)
		if at < 0 {
			continue
		}
		f.Start, f.End = at, at+utf8.RuneCountInString(f.Quote)
		out.Facts = append(out.Facts, &f)
	}
	return out, nil
}

// mentions are the places of the known names in a text. The longest name wins, so that Artemis II is not read as
// Artemis I.
func (r *keptReader) mentions(text string) []Mention {
	names := make([]string, 0, len(r.kept.Names))
	for n := range r.kept.Names {
		names = append(names, n)
	}
	if len(names) == 0 {
		return nil
	}
	slices.SortFunc(names, func(a, b string) int {
		return cmp.Or(utf8.RuneCountInString(b)-utf8.RuneCountInString(a), strings.Compare(a, b))
	})
	for i, n := range names {
		names[i] = escape(n)
	}
	var out []Mention
	for _, m := range compile(`(?<!\w)(?:`+strings.Join(names, "|")+`)(?!\w)`, 0).finditer(text) {
		out = append(out, Mention{Text: m.group(0), Start: m.start(), End: m.end(),
			TypeLabel: r.kept.Names[m.group(0)]})
	}
	return out
}
