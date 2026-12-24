// What a source may bring that no store can hold: NUL characters, broken UTF-8 and dates that are no days. All three
// are taken out before anything is stored, so that a source is never refused for them.

package ingest

import (
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-core/internal/ingest/parse"
	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"
)

// nul is the one character that a Postgres text cannot hold.
const nul = "\x00"

// cleanText leaves NUL characters out and puts the replacement character for every byte that is not UTF-8.
func cleanText(s string) string {
	if !utf8.ValidString(s) {
		s = string([]rune(s))
	}
	return strings.ReplaceAll(s, nul, "")
}

// cleanValue cleans every text inside a JSON value. It changes a copy.
func cleanValue(v any) any {
	switch x := v.(type) {
	case string:
		return cleanText(x)
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = cleanValue(item)
		}
		return out
	case map[string]any:
		return cleanMeta(x)
	}
	return v
}

// cleanMeta cleans the names and the values of metadata. It changes a copy.
func cleanMeta(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[cleanText(k)] = cleanValue(v)
	}
	return out
}

// cleaned is a parsed source without what no store can hold. A document whose date is left out is valid from the day
// it was stored.
func cleaned(raw parse.RawDoc) parse.RawDoc {
	gone := nulsOf(raw.Body)
	raw.Body, raw.Title, raw.SourceRef = cleanText(raw.Body), cleanText(raw.Title), cleanText(raw.SourceRef)
	raw.SourceType = cleanText(raw.SourceType)
	raw.Meta = cleanMeta(raw.Meta)
	cleanDate(raw.Meta)
	cleanPeriod(raw.SourceRef, raw.Meta)
	segs := make([]parse.Segment, len(raw.Segments))
	for i, s := range raw.Segments {
		s.Start, s.End = s.Start-countBefore(gone, s.Start), s.End-countBefore(gone, s.End)
		s.Kind, s.Speaker, s.Role = cleanText(s.Kind), cleanText(s.Speaker), cleanText(s.Role)
		s.Heading, s.TStart = cleanText(s.Heading), cleanText(s.TStart)
		s.Meta = cleanMeta(s.Meta)
		segs[i] = s
	}
	raw.Segments = segs
	return raw
}

// cleanDate turns a date that is a month or a year into its first day, and leaves one out that is no day.
func cleanDate(meta map[string]any) {
	given, ok := meta["date"].(string)
	if !ok || given == "" {
		return
	}
	day := dayOf(given)
	switch {
	case day == "":
		delete(meta, "date")
	case !realDay(given):
		meta["date"] = day
	}
}

// nulsOf lists where the NUL characters of a text are, in code points.
func nulsOf(s string) []int {
	if !strings.Contains(s, nul) {
		return nil
	}
	var at []int
	for i, r := range []rune(s) {
		if r == 0 {
			at = append(at, i)
		}
	}
	return at
}

// countBefore counts the positions of a sorted list that come before one.
func countBefore(sorted []int, at int) int {
	return sort.SearchInts(sorted, at)
}

// dayOf is the day that a date, a month, a year or an instant begins with, as the source wrote it. It is empty for
// anything that is not on the calendar.
func dayOf(v any) string {
	if !loose.Present(v) {
		return ""
	}
	given := strings.TrimSpace(fmt.Sprint(v))
	norm, err := bitemporal.NormTime(given)
	if err != nil || !realDay(norm) {
		return ""
	}
	if realDay(given) {
		return given[:len(time.DateOnly)]
	}
	return norm[:len(time.DateOnly)]
}

// realDay tells whether a text begins with a day between the years 1 and 9999.
func realDay(s string) bool {
	if len(s) < len(time.DateOnly) {
		return false
	}
	t, err := time.Parse(time.DateOnly, s[:len(time.DateOnly)])
	return err == nil && t.Year() >= 1
}
