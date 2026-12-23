// Reading facts at a point of the plane through the search domain's read models, with a record of every read, and
// the numbered citations of an answer.

package ask

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/search"
)

// usable are the fact states an answer may use.
var usable = map[string]bool{"committed": true, "superseded": true, "pending": true}

// maxCited is the most facts listed in one answer.
const maxCited = 8

// reader reads fact views at a point and records each read.
type reader struct {
	x     *search.Explorer
	reads []map[string]any
}

// facts reads the fact views of a query at (validAt, txAt) in a state (live, all or one status).
func (r *reader) facts(ctx context.Context, validAt, txAt, state string, limit int, q search.FactQuery) ([]Fact,
	error) {
	t0 := time.Now()
	q.State, q.Limit = state, limit
	items, total, err := r.x.Facts(store.WithView(ctx, bitemporal.Point{ValidAt: validAt, TxAt: txAt}), q)
	if err != nil {
		return nil, err
	}
	rd := map[string]any{"step": "facts", "valid_at": nullable(validAt), "tx_at": nullable(txAt), "state": state,
		"found": total, "ms": float64(time.Since(t0).Microseconds()) / 1000}
	if q.EntityID != "" {
		rd["entity_id"] = q.EntityID
	}
	if q.PropertyID != "" {
		rd["property_id"] = q.PropertyID
	}
	if q.ClassID != "" {
		rd["class_id"] = q.ClassID
	}
	r.reads = append(r.reads, rd)
	return items, nil
}

// byIDs reads fact views by id as believed at txAt, leaving out those that do not exist.
func (r *reader) byIDs(ctx context.Context, ids []string, txAt string) ([]Fact, error) {
	ctx = store.WithView(ctx, bitemporal.Point{TxAt: txAt})
	var out []Fact
	for _, id := range ids {
		f, err := r.x.Fact(ctx, id)
		if err != nil {
			return nil, err
		}
		if f != nil {
			out = append(out, f)
		}
	}
	return out, nil
}

// nullable is nil for an empty string.
func nullable(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// holdsNow tells whether a fact is live and still true on the day.
func holdsNow(f Fact, today string) bool {
	st := s(f["state"])
	vt := s(f["valid_to"])
	return (st == "committed" || st == "pending") && (vt == "" || isoDate(vt) > today)
}

// overlapsWindow tells whether a usable fact held at some time in [from, to).
func overlapsWindow(f Fact, from, to string) bool {
	return usable[s(f["state"])] && bitemporal.Overlaps(s(f["valid_from"]), s(f["valid_to"]), from, to)
}

// isoDate is the date of a date or an instant.
func isoDate(at string) string {
	return at[:min(len(at), len(time.DateOnly))]
}

// boldRe finds the bold marks of a sentence.
var boldRe = regexp.MustCompile(`\*\*`)

// pick copies some keys of a map, nil stays nil.
func pick(v map[string]any, keys ...string) any {
	if v == nil {
		return nil
	}
	out := map[string]any{}
	for _, k := range keys {
		out[k] = v[k]
	}
	return out
}

// cite is the citation of a fact.
func cite(f Fact, n int, role string) map[string]any {
	var ev []any
	for i, e := range evidenceOf(f) {
		if i == 3 {
			break
		}
		ev = append(ev, pick(e, "quote", "doc_id", "doc_title", "start", "end", "speaker", "context"))
	}
	if ev == nil {
		ev = []any{}
	}
	count := f["evidence_count"]
	if c, ok := count.(int); !ok || c == 0 {
		count = len(evidenceOf(f))
	}
	return map[string]any{"n": n, "kind": "fact", "role": role, "id": f["id"],
		"text": boldRe.ReplaceAllString(Sentence(f, false), ""), "subject": pick(subj(f), "id", "name", "class"),
		"property": pick(prop(f), "id", "label", "kind"), "object": pick(obj(f), "id", "name", "class"),
		"value": value(f), "stance": f["assertion_status"], "state": f["state"], "review": f["review"],
		"confidence": f["confidence"], "locked": f["locked"], "valid_from": f["valid_from"], "valid_to": f["valid_to"],
		"learned_at": f["created_at"], "evidence": ev, "evidence_count": count}
}

// evidenceOf is the evidence list of a fact view.
func evidenceOf(f Fact) []map[string]any {
	switch e := f["evidence"].(type) {
	case []map[string]any:
		return e
	case []any:
		out := make([]map[string]any, 0, len(e))
		for _, x := range e {
			out = append(out, m(x))
		}
		return out
	}
	return nil
}

// cites numbers citations in order of first use.
type cites struct {
	list []map[string]any
	byID map[string]int
}

// n is the number of a fact, citing it on first use. A fact that was changed in place since the moment asked about is
// cited again as it is today, since the card of the first citation shows what it was.
func (c *cites) n(f Fact, role string) int {
	if c.byID == nil {
		c.byID = map[string]int{}
	}
	id := s(f["id"])
	x := cite(f, len(c.list)+1, role)
	if n, ok := c.byID[id]; ok && (role != "today" || sameCard(c.list[n-1], x)) {
		return n
	}
	c.byID[id] = len(c.list) + 1
	c.list = append(c.list, x)
	return c.byID[id]
}

// sameCard tells whether two citations of one fact say the same about it.
func sameCard(a, b map[string]any) bool {
	return a["text"] == b["text"] && s(a["valid_from"]) == s(b["valid_from"]) && s(a["valid_to"]) == s(b["valid_to"])
}

// passage cites a source passage around the first of the words it contains.
func (c *cites) passage(r map[string]any, words []string) int {
	text := s(r["text"])
	runes := []rune(text)
	low := strings.ToLower(text)
	at := -1
	for _, w := range words {
		if before, _, ok := strings.Cut(low, w); ok {
			p := len([]rune(before))
			if at < 0 || p < at {
				at = p
			}
		}
	}
	at = max(at, 0)
	a := max(0, at-80)
	snip := strings.TrimSpace(string(runes[a:min(len(runes), a+300)]))
	if a > 0 {
		snip = "…" + snip
	}
	if a+300 < len(runes) {
		snip += "…"
	}
	start := intOf(r["start"])
	label := s(r["label"])
	text0 := label
	if text0 == "" {
		text0 = "source"
	}
	c.list = append(c.list, map[string]any{"n": len(c.list) + 1, "kind": "passage", "role": "context", "id": r["id"],
		"text": text0, "evidence": []any{map[string]any{"quote": snip, "doc_id": r["doc_id"],
			"doc_title": nullable(label),
			"start":     start + a, "end": start + min(len(runes), a+300)}}, "evidence_count": 1})
	return len(c.list)
}

// intOf reads a number as an int.
func intOf(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int32:
		return int(x)
	case int64:
		return int(x)
	case float64:
		return int(x)
	}
	return 0
}
