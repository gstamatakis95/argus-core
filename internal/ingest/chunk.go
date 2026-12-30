// Chunking: structure-aware spans of a document body that extraction reads one at a time. Offsets count code
// points, as everywhere else in a document.

package ingest

import (
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
)

// maxChunkChars is the default longest chunk, about 1,200 tokens.
const maxChunkChars = 4800

// span is one chunk's [Start, End) in the body.
type span struct {
	Start, End int
}

// makeChunks cuts a document into spans: whole speaker turns up to maxChars with one turn of overlap, or one page
// section per chunk. A turn or a section over maxChars, and a body with no structure, is cut into several.
func makeChunks(raw parse.RawDoc, maxChars int) []span {
	body := []rune(raw.Body)
	var spans []span
	if raw.SourceType == "transcript" {
		spans = turnChunks(raw.Segments, body, maxChars, 1)
	} else {
		spans = sectionChunks(raw.Segments, body, maxChars)
	}
	if len(spans) == 0 {
		return cutUp(nil, body, 0, len(body), maxChars)
	}
	return spans
}

// cutUp adds [a, end) to the spans, in parts of at most maxChars that end at the last line break that fits, else at
// the last space, else where the room is used up. A row of a table that is too long is cut between two cells, and in a
// way that the rest does not begin like a row, because its first cell is not what the row is about.
func cutUp(spans []span, body []rune, a, end, maxChars int) []span {
	line := -1
	for end-a > maxChars {
		room := slice(body, a, a+maxChars)
		cut := lastIn(room, isBreak)
		if cut <= 0 {
			if line < 0 {
				line = lastIn(body[:a], isBreak) + 1
			}
			cut = cellEnd(body, line, a, len(room))
		} else {
			line = a + cut + 1
		}
		if cut <= 0 {
			cut = lastIn(room, isSpace)
		}
		if cut <= 0 {
			cut = maxChars - 1
		}
		spans = append(spans, span{a, a + cut + 1})
		a += cut + 1
	}
	if !blank(slice(body, a, end)) {
		spans = append(spans, span{a, end})
	}
	return spans
}

// cellEnd is where the last whole cell in the room ends when the room lies in a row of a table, -1 when it does not.
// row is where the line of the room starts.
func cellEnd(body []rune, row, a, room int) int {
	if row >= len(body) || body[row] != '|' {
		return -1
	}
	return lastIn(body[a:a+room], func(r rune) bool { return r == '|' })
}

// turnChunks groups whole turns into chunks that start at the beginning of a line.
func turnChunks(segs []parse.Segment, body []rune, maxChars, overlap int) []span {
	var turns []parse.Segment
	for _, s := range segs {
		if s.Kind == "turn" {
			turns = append(turns, s)
		}
	}
	var spans []span
	for i := 0; i < len(turns); {
		j := i
		lineStart := lastIn(slice(body, 0, turns[i].Start), isBreak) + 1
		for j+1 < len(turns) && turns[j+1].End-lineStart <= maxChars {
			j++
		}
		spans = cutUp(spans, body, lineStart, min(len(body), turns[j].End+1), maxChars+1)
		if j+1 >= len(turns) {
			break
		}
		i = max(i+1, j+1-overlap)
	}
	return spans
}

// sectionChunks gives each section, and the fields of a record, a chunk, or several when it is long.
func sectionChunks(segs []parse.Segment, body []rune, maxChars int) []span {
	var spans []span
	for _, s := range segs {
		if s.Kind == "section" || s.Kind == record.Kind {
			spans = cutUp(spans, body, s.Start, s.End, maxChars)
		}
	}
	return spans
}

// lastIn is the place of the last code point of a kind, -1 when there is none.
func lastIn(text []rune, kind func(rune) bool) int {
	for i := len(text) - 1; i >= 0; i-- {
		if kind(text[i]) {
			return i
		}
	}
	return -1
}

// isBreak tells whether a code point ends a line.
func isBreak(r rune) bool { return r == '\n' }

// slice is a part of a text by code points, with its bounds clamped.
func slice(body []rune, a, b int) []rune {
	a, b = max(0, min(a, len(body))), max(0, min(b, len(body)))
	if a >= b {
		return nil
	}
	return body[a:b]
}

// blank tells whether text is empty or only whitespace.
func blank(text []rune) bool {
	for _, r := range text {
		if !isSpace(r) {
			return false
		}
	}
	return true
}

// isSpace tells whether a code point is whitespace.
func isSpace(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\v', '\f', '\r', 0x1c, 0x1d, 0x1e, 0x1f, 0x85, 0xa0, 0x1680, 0x2028, 0x2029, 0x202f,
		0x205f, 0x3000:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}
