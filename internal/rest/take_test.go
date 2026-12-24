// Taking properties and kinds of a standard over, over the routes: one change of the ontology, each part matched, and
// undone as one.

package rest

import (
	"strings"
	"testing"
)

// TestTakingOverFromAStandard adds a property and a kind of schema.org's Organization to a class.
func TestTakingOverFromAStandard(t *testing.T) {
	l, _ := seats(t)
	l.obj("POST", "/ui/align/decide", nil, map[string]any{"id": "cls_account", "vocab": "schema", "action": "accept",
		"term": "schema:Organization"})
	body := map[string]any{"id": "cls_account", "vocab": "schema", "reviewer": "dana", "terms": []any{
		map[string]any{"term": "schema:legalName"}, map[string]any{"term": "schema:NGO"},
		map[string]any{"term": "schema:taxID", "label": "seats", "range": "string"}}}
	out := l.obj("POST", "/ui/align/take", nil, body)
	l.want(len(out["added"].([]any)) == 2 && len(out["matched"].([]any)) == 0, "added: %v", out)
	l.want(len(out["failed"].([]any)) == 1, "a second property called seats: %v", out["failed"])
	var id string
	for _, x := range out["added"].([]any) {
		if m := x.(map[string]any); m["term"] == "schema:legalName" {
			id = m["element"].(string)
		}
	}
	l.want(strings.HasPrefix(id, "prp"), "legal name is %q", id)
	el := l.obj("GET", "/ui/elements/"+id, nil, nil)["element"].(map[string]any)
	l.want(el["label"] == "legal name" && el["domain"] == "cls_account" && el["definition"] != "", "it is %v", el)
	hist := string(l.do(200, "GET", "/ui/align/history?id="+id, nil, nil))
	l.want(strings.Contains(hist, `"accepted"`) && strings.Contains(hist, `"dana"`), "history: %s", hist)
	offers := string(l.do(200, "GET", "/ui/align/offers?id=cls_account&vocab=schema", nil, nil))
	l.want(strings.Contains(offers, `"label":"legal name"`), "legal name is not known to be there")

	l.do(200, "POST", "/changesets/"+out["changeset_id"].(string)+"/revert", nil, nil)
	offers = string(l.do(200, "GET", "/ui/align/offers?id=cls_account&vocab=schema", nil, nil))
	l.want(!strings.Contains(offers, `"label":"legal name"`), "legal name is still there after the undo")
	body["terms"] = []any{map[string]any{"term": "schema:legalName"}, map[string]any{"term": "schema:Ticket"}}
	l.do(400, "POST", "/ui/align/take", nil, body)
	offers = string(l.do(200, "GET", "/ui/align/offers?id=cls_account&vocab=schema", nil, nil))
	l.want(!strings.Contains(offers, `"label":"legal name"`), "a refused call left something behind")
	l.do(422, "POST", "/ui/align/take", nil, map[string]any{"id": "cls_account"})
}
