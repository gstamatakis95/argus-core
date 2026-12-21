// Chunking: structure-aware spans of a document body that extraction reads one at a time. Offsets count code
// points, as everywhere else in a document.

package ingest

import (
	"github.com/gstamatakis95/argus-core/internal/ingest/parse"
)

// MaxChunkChars is the default longest chunk, about 1,200 tokens.
const MaxChunkChars = 4800

// Span is one chunk's [Start, End) in the body.
type Span struct {
	Start, End int
}

// MakeChunks cuts a document into spans: whole speaker turns up to maxChars with one turn of overlap, or one page
// section per chunk, long sections split on line breaks. A body with no structure is one chunk.
func MakeChunks(raw parse.RawDoc, maxChars int) []Span {
	body := []rune(raw.Body)
	var spans []Span
	if raw.SourceType == "transcript" {
		spans = turnChunks(raw.Segments, body, maxChars, 1)
	} else {
		spans = sectionChunks(raw.Segments, body, maxChars)
	}
	if len(spans) == 0 && !blank(body) {
		return []Span{{0, len(body)}}
	}
	return spans
}

// turnChunks groups whole turns into chunks that start at the beginning of a line.
func turnChunks(segs []parse.Segment, body []rune, maxChars, overlap int) []Span {
	var turns []parse.Segment
	for _, s := range segs {
		if s.Kind == "turn" {
			turns = append(turns, s)
		}
	}
	var spans []Span
	for i := 0; i < len(turns); {
		j := i
		lineStart := rfind(body, 0, turns[i].Start) + 1
		for j+1 < len(turns) && turns[j+1].End-lineStart <= maxChars {
			j++
		}
		spans = append(spans, Span{lineStart, min(len(body), turns[j].End+1)})
		if j+1 >= len(turns) {
			break
		}
		i = max(i+1, j+1-overlap)
	}
	return spans
}

// sectionChunks gives each section a chunk, cutting long ones at the last line break that fits.
func sectionChunks(segs []parse.Segment, body []rune, maxChars int) []Span {
	var spans []Span
	for _, s := range segs {
		if s.Kind != "section" {
			continue
		}
		a := s.Start
		for s.End-a > maxChars {
			cut := rfind(body, a, min(a+maxChars, len(body)))
			if cut > a {
				cut++
			} else {
				cut = a + maxChars
			}
			spans = append(spans, Span{a, cut})
			a = cut
		}
		if !blank(slice(body, a, s.End)) {
			spans = append(spans, Span{a, s.End})
		}
	}
	return spans
}

// rfind is Python's str.rfind of a newline within [lo, hi), -1 when there is none.
func rfind(body []rune, lo, hi int) int {
	hi = min(hi, len(body))
	for i := hi - 1; i >= max(lo, 0); i-- {
		if body[i] == '\n' {
			return i
		}
	}
	return -1
}

// slice is Python's clamped slicing of code points.
func slice(body []rune, a, b int) []rune {
	a, b = max(0, min(a, len(body))), max(0, min(b, len(body)))
	if a >= b {
		return nil
	}
	return body[a:b]
}

// blank tells whether text is empty or only whitespace, as Python's strip sees it.
func blank(text []rune) bool {
	for _, r := range text {
		if !isSpace(r) {
			return false
		}
	}
	return true
}

// isSpace is Python's str.isspace for one code point.
func isSpace(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\v', '\f', '\r', 0x1c, 0x1d, 0x1e, 0x1f, 0x85, 0xa0, 0x1680, 0x2028, 0x2029, 0x202f,
		0x205f, 0x3000:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}
