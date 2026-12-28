// Tests of who may undo what an agent changed.

package rest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// TestUndoNeedsTheRightsOfTheChange asks for the rights that making the change took.
func TestUndoNeedsTheRightsOfTheChange(t *testing.T) {
	for _, c := range []struct {
		kinds []string
		who   string
		needs []string
	}{
		{[]string{"assertions", "evidence"}, "Hermes", []string{access.ReviewDecide}},
		{[]string{"class", "change_sets", "entities"}, "Ann", []string{access.OntologyEdit, access.ReviewDecide}},
		{[]string{"team_comments"}, "Hermes", []string{access.OntologyRead}},
		{[]string{"team_comments"}, "Vera", []string{access.ReviewDecide}},
		{[]string{"something_new"}, "Hermes", []string{access.ReviewDecide}},
		{[]string{"assertions", "rules"}, "Vera", []string{access.ReviewDecide}},
		{[]string{"rules"}, "Hermes", []string{access.OntologyEdit}},
		{[]string{"change_ops", "rules"}, "Hermes", []string{access.OntologyEdit}},
		{[]string{"entities", "change_sets", "rules"}, "Vera", []string{access.ReviewDecide, access.OntologyEdit}},
	} {
		if got := undoNeeds(&core.AgentChange{By: "Hermes", Kinds: c.kinds}, c.who); !slices.Equal(got, c.needs) {
			t.Errorf("%s undoes %v with %v, not %v", c.who, c.kinds, got, c.needs)
		}
	}
}

// TestPeopleUndoWhatTheyDid rejects a fact in the workbench and takes that back. The list of agents' changes leaves it
// out.
func TestPeopleUndoWhatTheyDid(t *testing.T) {
	l, id := seats(t)
	l.state(201, id, "10", "2026-01-01", "")
	was := l.line(id)
	facts := l.obj("GET", "/ui/facts", nil, nil)["items"].([]any)
	fact := facts[0].(map[string]any)["id"]
	req, err := http.NewRequestWithContext(t.Context(), "POST", l.srv.URL+tagsPath,
		strings.NewReader(fmt.Sprintf(`{"kind":"fact","id":%q,"review":"REJECTED"}`, fact)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(undoHeader, "1")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	change := res.Header.Get(undoHeader)
	l.want(res.StatusCode == http.StatusOK && change != "", "status %d, change %q", res.StatusCode, change)
	l.want(strings.HasSuffix(l.line(id), "rejected"), "rejected: %s", l.line(id))
	l.want(len(l.obj("GET", changesPath, nil, nil)["items"].([]any)) == 0, "it is listed as an agent's change")
	l.do(http.StatusOK, "POST", changesPath+"/"+change+"/undo", nil, map[string]any{})
	l.want(l.line(id) == was, "undone: %s", l.line(id))
	rules, err := l.wb().r.ActiveRules(l.wb().ctx, "block_fact")
	l.want(err == nil && len(rules) == 0, "the rule against the fact stayed: %v %v", rules, err)
}

// changes makes a change with a token as the workbench does, and returns what undoes it.
func (l client) changes(token, path string, body any) string {
	l.t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		l.t.Fatal(err)
	}
	req, err := http.NewRequest("POST", l.srv.URL+path, strings.NewReader(string(b)))
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set(undoHeader, "1")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		l.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	change := res.Header.Get(undoHeader)
	l.want(res.StatusCode < 300 && change != "", "POST %s: status %d, change %q", path, res.StatusCode, change)
	return changesPath + "/" + change + "/undo"
}

// TestACuratorUndoesWhatTheyDid lets Ann, who reviews and does not edit the ontology, take back each of her decisions,
// also those that taught the agents a rule. She does not get to take back what only an editor may do.
func TestACuratorUndoesWhatTheyDid(t *testing.T) {
	l, id := seats(t)
	l.state(201, id, "10", "2026-01-01", "")
	fact := l.obj("GET", "/ui/facts", nil, nil)["items"].([]any)[0].(map[string]any)["id"]
	l.team()
	ann := l.token("Ann")
	for _, c := range []struct {
		path string
		body map[string]any
	}{
		{"/ui/entities", map[string]any{"name": "Borealis", "class_id": "cls_account"}},
		{"/ui/entities/retype", map[string]any{"ids": []any{id}, "class_id": "cls_account"}},
		{tagsPath, map[string]any{"kind": "fact", "id": fact, "review": "ACCEPTED"}},
		{tagsPath, map[string]any{"kind": "fact", "id": fact, "review": "REJECTED"}},
	} {
		code, out := l.signed(ann, "", "POST", l.changes(ann, c.path, c.body), "{}")
		l.want(code == http.StatusOK, "undo of %s %v: %d %v", c.path, c.body, code, out)
	}
	stu := l.token("Stu")
	ops := map[string]any{"ops": []any{map[string]any{"op": "deprecate", "target": "prp_seats"}}}
	code, out := l.signed(ann, "", "POST", l.changes(stu, "/ontology/ops", ops), "{}")
	l.want(code == http.StatusForbidden, "undo of a retired property: %d %v", code, out)
}

// TestAReleasedSummaryComesBack gives a summary that a person wrote back to the agents, and undoes that.
func TestAReleasedSummaryComesBack(t *testing.T) {
	l, id := seats(t)
	l.state(201, id, "10", "2026-01-01", "")
	l.team()
	path := "/entities/" + id + "/summary"
	l.do(http.StatusOK, "PUT", path, nil, map[string]any{"text": "Ten seats, says Ann."})
	ann := l.token("Ann")
	undo := l.changes(ann, path+"/release", map[string]any{})
	l.want(l.obj("GET", path, nil, nil)["text"] != "Ten seats, says Ann.", "the summary was not released")
	code, out := l.signed(ann, "", "POST", undo, "{}")
	l.want(code == http.StatusOK, "undo: %d %v", code, out)
	l.want(l.obj("GET", path, nil, nil)["text"] == "Ten seats, says Ann.", "the summary is not what Ann wrote")
}
