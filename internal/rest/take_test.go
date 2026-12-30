// Taking properties and kinds of a standard over, over the contract: one change of the ontology, each part matched, and
// undone as one. Then what holds around every call: rights, names, points in time, Undo and stale changes.

package rest

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// standards is where the calls of the standards are.
const standards = "/argus.align.v1.AlignService/"

// TestTakingOverFromAStandard adds a property and a kind of schema.org's Organization to a class.
func TestTakingOverFromAStandard(t *testing.T) {
	l, _ := seats(t)
	account := map[string]any{"id": "cls_account", "vocab": "schema"}
	l.obj("POST", standards+"Decide", nil, map[string]any{"id": "cls_account", "vocab": "schema", "action": "accept",
		"term": "schema:Organization"})
	body := map[string]any{"id": "cls_account", "vocab": "schema", "reviewer": "dana", "terms": []any{
		map[string]any{"term": "schema:legalName"}, map[string]any{"term": "schema:NGO"},
		map[string]any{"term": "schema:taxID", "label": "seats", "range": "string"}}}
	out := l.obj("POST", standards+"Take", nil, body)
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
	hist := string(l.do(200, "POST", standards+"History", nil, map[string]any{"id": id}))
	l.want(strings.Contains(hist, `"accepted"`) && strings.Contains(hist, `"dana"`), "history: %s", hist)
	offers := string(l.do(200, "POST", standards+"Offers", nil, account))
	l.want(strings.Contains(offers, `"label":"legal name"`), "legal name is not known to be there")

	l.do(200, "POST", "/changesets/"+out["changeset_id"].(string)+"/revert", nil, nil)
	offers = string(l.do(200, "POST", standards+"Offers", nil, account))
	l.want(!strings.Contains(offers, `"label":"legal name"`), "legal name is still there after the undo")
	body["terms"] = []any{map[string]any{"term": "schema:legalName"}, map[string]any{"term": "schema:Ticket"}}
	l.do(400, "POST", standards+"Take", nil, body)
	offers = string(l.do(200, "POST", standards+"Offers", nil, account))
	l.want(!strings.Contains(offers, `"label":"legal name"`), "a refused call left something behind")
	l.do(400, "POST", standards+"Take", nil, map[string]any{"id": "cls_account"})
}

// decides sends a decision about the class of accounts with more headers, and returns the answer.
func (l client) decides(who, action string, head map[string]string) (int, http.Header) {
	l.t.Helper()
	req, err := http.NewRequestWithContext(l.t.Context(), "POST", l.srv.URL+standards+"Decide", strings.NewReader(
		`{"id":"cls_account","vocab":"schema","term":"schema:Organization","action":"`+action+`","reviewer":"Bob"}`))
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-argus-actor", url.PathEscape(who))
	for k, v := range head {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		l.t.Fatal(err)
	}
	_ = res.Body.Close()
	return res.StatusCode, res.Header
}

// TestWhatHoldsAroundACall decides on a match as people with and without the right to, over a change that somebody
// else made, and at a point in time.
func TestWhatHoldsAroundACall(t *testing.T) {
	l, _ := seats(t)
	l.team()
	code, _ := l.decides("Vera", "accept", nil)
	l.want(code == http.StatusForbidden, "a viewer decides: %d", code)
	before := tick()
	code, h := l.decides("Stu", "accept", map[string]string{undoHeader: "1"})
	l.want(code == http.StatusOK && h.Get(undoHeader) != "", "a steward decides: %d %v", code, h)
	hist := string(l.do(200, "POST", standards+"History", nil, map[string]any{"id": "cls_account"}))
	l.want(strings.Contains(hist, `"Stu"`) && !strings.Contains(hist, "Bob"), "it was Stu: %s", hist)

	code, _ = l.as("Stu", "POST", "/review/tags", `{"kind":"class","id":"cls_account","review":"ACCEPTED"}`)
	l.want(code == http.StatusOK, "tag: %d", code)
	code, conflict := l.decides("Ada", "no_match", map[string]string{seenHeader: before})
	said, err := url.PathUnescape(conflict.Get(conflictHeader))
	l.want(code == http.StatusConflict && err == nil && strings.Contains(said, "Stu"), "stale: %d %q", code, said)
	code, _ = l.decides("Ada", "no_match", map[string]string{"x-tx-at": before})
	l.want(code == http.StatusBadRequest, "the past is changed: %d", code)
	code, _ = l.decides("Ada", "no_match", map[string]string{seenHeader: before, forceHeader: "1"})
	l.want(code == http.StatusOK, "forced: %d", code)

	code, _ = l.as("Stu", "POST", "/agent-changes/"+h.Get(undoHeader)+"/undo", `{}`)
	l.want(code == http.StatusConflict, "an undo over what came later: %d", code)
}
