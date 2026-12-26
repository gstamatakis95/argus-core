// Tests of who may undo what an agent changed.

package rest

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/core"
	"github.com/gstamatakis95/argus-core/ports/access"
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
