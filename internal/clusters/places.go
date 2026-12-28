// The parts of documents that clusters quote: the line that a pattern is named after, or the beginning of a document.

package clusters

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
)

// quoteLong is the longest quote, in characters.
const quoteLong = 300

// places finds the part of each document to quote. fixed are the words of a pattern, nil for the beginning of the
// documents.
func (c *corpus) places(ctx context.Context, s *Service, ids []string, fixed map[int32]bool) (map[string]Place, error) {
	body, err := s.bodies(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[string]Place, len(ids))
	for id, d := range body {
		if fixed == nil {
			out[id] = opening(id, d.Body)
			continue
		}
		l := c.forest.Tell(d.Body, fixed, c.df)
		out[id] = placeOf(id, d.Body, l.Start, l.End)
	}
	return out, nil
}

// opening is the first line of a document that says something.
func opening(id, text string) Place {
	start := strings.IndexFunc(text, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })
	if start < 0 {
		return Place{DocID: id}
	}
	end := len(text)
	if i := strings.IndexAny(text[start:], "\r\n"); i >= 0 {
		end = start + i
	}
	return placeOf(id, text, start, end)
}

// placeOf is a part of a text, given in bytes. A long one is cut.
func placeOf(id, text string, start, end int) Place {
	quote := []rune(text[start:end])
	if len(quote) > quoteLong {
		quote = quote[:quoteLong]
	}
	at := utf8.RuneCountInString(text[:start])
	return Place{DocID: id, Start: at, End: at + len(quote), Quote: string(quote)}
}

// wordingOf are the words that the documents of a group share, by the leaves of the documents.
func (c *corpus) wordingOf(docs []int) map[int32]bool {
	g := grouping.Group{}
	seen := map[int]bool{}
	for _, d := range docs {
		if l := c.forest.Of[d]; !seen[l] {
			seen[l] = true
			g.Leaves = append(g.Leaves, l)
			g.Texts += len(c.forest.Leaves[l].Texts)
		}
	}
	return c.forest.Fixed(g)
}
