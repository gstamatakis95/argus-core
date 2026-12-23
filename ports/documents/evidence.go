// Evidence that stands alone: a quote keeps enough to be shown without the store, and to be checked with it. A store
// that cannot show the revision that was read makes a check impossible, which is not the same as a wrong quote.

package documents

import (
	"context"
	"errors"
	"strings"
)

// Verdict is the outcome of checking a quote.
type Verdict string

// The verdicts.
const (
	Holds       Verdict = "holds"        // the document says it where the evidence points
	Moved       Verdict = "moved"        // the document says it somewhere else
	Missing     Verdict = "missing"      // the document does not say it
	CannotCheck Verdict = "cannot_check" // the store cannot show the text that was read
)

// Quote cuts a span of characters out of a text, empty when the span is not inside it.
func Quote(body string, start, end int) string {
	r := []rune(body)
	if start < 0 || end > len(r) || start >= end {
		return ""
	}
	return string(r[start:end])
}

// Find is where a quote starts in a text, counted in characters, -1 when the text does not contain it.
func Find(body, quote string) int {
	before, _, ok := strings.Cut(body, quote)
	if !ok {
		return -1
	}
	return len([]rune(before))
}

// Check compares a quote with what the document says from start on.
func Check(ctx context.Context, st Store, s Scope, docID, quote string, start int) (Verdict, error) {
	d, err := st.Get(ctx, s, docID, At{})
	switch {
	case errors.Is(err, ErrNotFound) || errors.Is(err, ErrUnsupported):
		return CannotCheck, nil
	case err != nil:
		return "", err
	case d.Body == "":
		return CannotCheck, nil
	case st.Capabilities().Offsets && Quote(d.Body, start, start+len([]rune(quote))) == quote:
		return Holds, nil
	case !strings.Contains(d.Body, quote):
		if st.Capabilities().Revisions {
			return Missing, nil
		}
		return CannotCheck, nil
	case !st.Capabilities().Offsets:
		return Holds, nil
	}
	return Moved, nil
}
