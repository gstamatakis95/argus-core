// Tests that taking something back never leaves facts or entities without what they are about, and that the reasoner
// builds only on what is stated.

package rest

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/reasoner"
)

// kept makes a change as the workbench does, and returns the body of the answer and what undoes the change.
func (l client) kept(path string, body any) ([]byte, string) {
	l.t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		l.t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(l.t.Context(), "POST", l.srv.URL+path, bytes.NewReader(b))
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(undoHeader, "1")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		l.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	change := res.Header.Get(undoHeader)
	l.want(err == nil && res.StatusCode < 300 && change != "", "%s answered %d: %s", path, res.StatusCode, raw)
	return raw, change
}

// TestUndoneAdditionsThatAreInUseStay undoes an entity with a fact stated since, and a class with an entity filed
// since.
func TestUndoneAdditionsThatAreInUseStay(t *testing.T) {
	l, _ := seats(t)
	raw, change := l.kept("/ui/entities", map[string]any{"name": "Borealis", "class_id": "cls_account"})
	id := idRe.FindString(string(raw))
	l.state(201, id, "10", "2026-01-01", "")
	was := l.line(id)
	l.do(http.StatusConflict, "POST", changesPath+"/"+change+"/undo", nil, map[string]any{})
	l.want(l.line(id) == was, "after the refusal: %s", l.line(id))
	l.do(http.StatusOK, "POST", changesPath+"/"+change+"/undo", nil, map[string]any{"force": true})

	_, change = l.kept("/ontology/ops", map[string]any{"ops": []any{map[string]any{"op": "add_class", "id": "cls_x",
		"label": "site"}}})
	one := idRe.FindString(string(l.do(201, "POST", "/ui/entities", nil, map[string]any{"name": "One",
		"class_id": "cls_x"})))
	l.do(http.StatusConflict, "POST", changesPath+"/"+change+"/undo", nil, map[string]any{})
	l.want(l.wb().o.Classes["cls_x"] != nil, "the class is gone")
	l.do(200, "POST", "/ui/entities/retype", nil, map[string]any{"ids": []any{one}, "class_id": "cls_account"})
	l.do(http.StatusOK, "POST", changesPath+"/"+change+"/undo", nil, map[string]any{})
	l.want(l.wb().o.Classes["cls_x"] == nil, "the class stayed")
}

// TestRevertedAdditionsThatAreInUseStay does the same with the change set of a class.
func TestRevertedAdditionsThatAreInUseStay(t *testing.T) {
	l, _ := seats(t)
	out := l.ops(map[string]any{"op": "add_class", "id": "cls_x", "label": "site"})
	l.do(201, "POST", "/ui/entities", nil, map[string]any{"name": "One", "class_id": "cls_x"})
	path := "/changesets/" + store.Str(out, "changeset_id") + "/revert"
	l.do(http.StatusConflict, "POST", path, nil, nil)
	l.want(l.wb().o.Classes["cls_x"] != nil, "the class is gone")
	back := l.obj("POST", path, map[string]string{"force": "true"}, nil)
	l.want(back["reverted"] == true && l.wb().o.Classes["cls_x"] == nil, "with force: %v", back)
}

// TestTheReasonerBuildsOnStatedFactsOnly asks the reasoner about facts that a source states, denies and only imagines.
func TestTheReasonerBuildsOnStatedFactsOnly(t *testing.T) {
	l, a := seats(t)
	l.ops(map[string]any{"op": "add_property", "id": "prp_owns", "label": "owns", "domain": "cls_account",
		"range": "cls_account", "kind": "object"})
	for status, want := range map[string]bool{"asserted": true, "negated": false, "hypothetical": false,
		"requested": false} {
		b := idRe.FindString(string(l.do(201, "POST", "/ui/entities", nil, map[string]any{"name": "Firm " + status,
			"class_id": "cls_account"})))
		l.do(201, "POST", "/ui/facts", nil, map[string]any{"subject_id": a, "property_id": "prp_owns", "object_id": b,
			"assertion_status": status})
		r, err := l.d.Reasoner.Ask(t.Context(), connect.NewRequest(&reasonerv1.AskRequest{Statement: reasoner.Linked(a,
			"prp_owns", b), Scope: &commonv1.Scope{Tenant: scope.Default.Tenant, Namespace: scope.Default.Namespace}}))
		if err != nil {
			t.Fatal(err)
		}
		if got := r.Msg.GetTruth() == reasonerv1.Truth_TRUTH_YES; got != want {
			t.Errorf("%s: %s", status, r.Msg.GetText())
		}
	}
}
