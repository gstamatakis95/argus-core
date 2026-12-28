// Tests of how a document is cut into passages where a row of a table is longer than one.

package ingest

import (
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse"
)

// TestALongRowIsCutBetweenCells checks that a row over the size of a passage is cut after a whole cell, that the rest
// does not begin like a row of its own, and that nothing is lost.
func TestALongRowIsCutBetweenCells(t *testing.T) {
	body := "| Site | Notes |\n| Oslo | " + strings.Repeat("a few words | ", 12) + "\n| Lyon | short |\n"
	n := len(body)
	raw := parse.RawDoc{SourceType: "page", Body: body, Segments: []parse.Segment{{End: n, Kind: "section"}}}
	at := 0
	for i, s := range makeChunks(raw, 60) {
		text := body[s.Start:s.End]
		if s.Start != at {
			t.Errorf("part %d starts at %d, the last one ended at %d", i, s.Start, at)
		}
		at = s.End
		mid := s.Start > 0 && body[s.Start-1] != '\n'
		if mid && strings.HasPrefix(text, "|") {
			t.Errorf("part %d begins like a row: %q", i, text)
		}
		if !strings.HasSuffix(strings.TrimSpace(text), "|") {
			t.Errorf("part %d ends inside a cell: %q", i, text)
		}
	}
	if at != n {
		t.Errorf("the parts end at %d of %d", at, n)
	}
}
