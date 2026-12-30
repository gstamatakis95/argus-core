// The header row of a long table. Such a table is cut into several passages, and only the first has the row that names
// the columns. The reader gives it to the others beside their text, which stays the exact words of the document.

package docs

import (
	"context"
	"regexp"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// rule is the line below the header row of a table.
var rule = regexp.MustCompile(`^\|[\s:|-]*-[\s:|-]*$`)

// HeaderAbove is the header row of the table that a position lies in, counted in code points. It is empty outside a
// table and where one starts. Two tables may follow each other without a line between them.
func HeaderAbove(body string, pos int) string {
	at := bytesOf(body, pos)
	top := strings.LastIndexByte(body[:at], '\n') + 1
	if !strings.HasPrefix(body[top:], "|") {
		return ""
	}
	line, rest, _ := strings.Cut(body[top:], "\n")
	next, _, _ := strings.Cut(rest, "\n")
	for !ruled(next) && top > 0 {
		above := strings.LastIndexByte(body[:top-1], '\n') + 1
		if body[above] != '|' {
			break
		}
		next, line, top = line, body[above:top-1], above
	}
	if top == at {
		return ""
	}
	return strings.TrimSpace(line)
}

// ruled tells whether a line is the one below a header row.
func ruled(line string) bool { return rule.MatchString(strings.TrimSpace(line)) }

// bytesOf is where in the bytes of a text its n-th code point starts.
func bytesOf(text string, n int) int {
	for at := range text {
		if n <= 0 {
			return at
		}
		n--
	}
	return len(text)
}

// withHeaders fills in the header rows. The bodies are read only of documents with a passage that may start inside a
// table. What the caller may read was settled before, and a document that ended still has its text.
func (r Reader) withHeaders(ctx context.Context, ps []*documents.Passage) error {
	offsets := r.Store.Capabilities().Offsets
	var in []*documents.Passage
	seen, ids := map[string]bool{}, []string{}
	for _, p := range ps {
		row, _, _ := strings.Cut(p.Text, "\n")
		if !strings.Contains(row, "|") || offsets && p.Start == 0 {
			continue
		}
		in = append(in, p)
		if !seen[p.DocID] {
			seen[p.DocID], ids = true, append(ids, p.DocID)
		}
	}
	if len(in) == 0 {
		return nil
	}
	got, err := r.Store.List(ctx, scope.Of(ctx), documents.Query{IDs: ids, Body: true,
		At: documents.At{Recorded: at(ctx).Recorded}})
	if err != nil {
		return err
	}
	bodies := map[string]string{}
	for _, d := range got {
		bodies[d.ID] = d.Body
	}
	for _, p := range in {
		start := p.Start
		if !offsets {
			start = max(documents.Find(bodies[p.DocID], p.Text), 0)
		}
		p.TableHeader = HeaderAbove(bodies[p.DocID], start)
	}
	return nil
}
