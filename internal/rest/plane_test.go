// Tests of the plane of one property, which the changelog of a fact is read from.

package rest

import (
	"testing"
)

// rectsOf lists the versions of the values of the seats of an entity.
func (l client) rectsOf(id string) (map[string]any, []map[string]any) {
	l.t.Helper()
	out := l.obj("GET", "/temporal/plane/"+id+"/prp_seats", nil, nil)
	var rects []map[string]any
	for _, r := range out["rects"].([]any) {
		rects = append(rects, r.(map[string]any))
	}
	return out, rects
}

// TestPlaneHasEveryValue changes and corrects a value. The plane holds each belief, who had it and nothing of another
// entity.
func TestPlaneHasEveryValue(t *testing.T) {
	l, id := seats(t)
	l.state(201, id, "10", "2024-01-01", "")
	l.state(201, id, "20", "2025-01-01", "")
	l.state(201, l.entity("Borealis Ltd"), "99", "2025-01-01", "")
	_, rects := l.rectsOf(id)
	last := rects[len(rects)-1]
	for _, r := range rects {
		if r["value"] == "20" {
			last = r
		}
	}
	l.do(200, "POST", "/ui/facts/"+last["id"].(string)+"/edit", nil,
		map[string]any{"edit": map[string]any{"value": "25"}, "reviewer": "Ann"})
	out, rects := l.rectsOf(id)
	got := map[string]string{}
	for _, r := range rects {
		l.want(r["here"] == true && r["value"] != "99", "a version of something else: %v", r)
		if r["tx_to"] == nil {
			got[r["value"].(string)] = r["state"].(string)
		}
		if r["value"] == "25" {
			l.want(r["author"] == "Ann" && r["author_kind"] == "human", "corrected by %v", r)
		}
	}
	l.want(got["10"] == "superseded" && got["20"] == "rejected" && got["25"] == "committed", "states %v", got)
	l.want(out["cardinality"] == "one" && out["truncated"] == false && len(out["sources"].([]any)) == 0, "%v", out)
	empty, none := l.rectsOf("ent_nope")
	l.want(len(none) == 0 && len(empty["sources"].([]any)) == 0, "of nothing: %v", empty)
}

// TestPlaneFollowsAMerge merges an entity into another. Its fact brings the versions from before the merge along.
func TestPlaneFollowsAMerge(t *testing.T) {
	l, a := seats(t)
	b := l.entity("Beta")
	l.state(201, b, "10", "2024-01-01", "")
	l.do(200, "POST", "/ui/entities/merge", nil, map[string]any{"target": a, "sources": []string{b}})
	_, rects := l.rectsOf(a)
	before, after := 0, 0
	for _, r := range rects {
		if r["here"] == true {
			after++
		} else {
			before++
		}
	}
	l.want(before > 0 && after > 0, "%d versions before the merge, %d after: %v", before, after, rects)
}
