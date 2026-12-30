// Tests of what people and programs write by hand: what is refused, what happens when two write the same at once, and
// what the errors say.

package rest

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/mem"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/pg"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// TestWhatPeopleWriteIsChecked writes retired classes and properties, a status nobody knows, and names and values that
// are too long, empty or hold a zero byte.
func TestWhatPeopleWriteIsChecked(t *testing.T) {
	l, id := seats(t)
	l.ops(map[string]any{"op": "add_class", "id": "cls_old", "label": "old"}, map[string]any{"op": "add_property",
		"id": "prp_gone", "label": "gone", "domain": "cls_account", "range": "string", "kind": "data"})
	l.ops(map[string]any{"op": "deprecate", "target": "cls_old"}, map[string]any{"op": "deprecate",
		"target": "prp_gone"})
	l.state(201, id, "10", "2026-01-01", "")
	fact := l.obj("GET", "/ui/facts", nil, nil)["items"].([]any)[0].(map[string]any)["id"].(string)
	long := strings.Repeat("x", 3<<20)
	edit := func(e map[string]any) map[string]any { return map[string]any{"edit": e} }
	for name, c := range map[string]struct {
		method, path string
		body         map[string]any
	}{
		"an entity of a retired class": {"POST", "/ui/entities", map[string]any{"name": "Z", "class_id": "cls_old"}},
		"a retired class for an entity": {"POST", "/ui/entities/retype", map[string]any{"ids": []any{id},
			"class_id": "cls_old"}},
		"a fact of a retired property": {"POST", "/ui/facts", map[string]any{"subject_id": id,
			"property_id": "prp_gone", "value": "x"}},
		"an unknown status": {"POST", "/ui/facts", map[string]any{"subject_id": id, "property_id": "prp_seats",
			"value": "7", "assertion_status": "nonsense"}},
		"an unknown status in a correction": {"POST", "/ui/facts/" + fact + "/edit",
			edit(map[string]any{"assertion_status": "nonsense"})},
		"a correction without a value": {"POST", "/ui/facts/" + fact + "/edit", edit(map[string]any{"value": ""})},
		"a long value": {"POST", "/ui/facts", map[string]any{"subject_id": id, "property_id": "prp_seats",
			"value": long}},
		"a long name":     {"POST", "/ui/entities", map[string]any{"name": long, "class_id": "cls_account"}},
		"a long new name": {"PATCH", "/ui/entities/" + id, map[string]any{"name": long}},
		"a zero byte":     {"POST", "/ui/entities", map[string]any{"name": "a\x00b", "class_id": "cls_account"}},
	} {
		if code, _, b := send(t, l.srv.URL, step{Method: c.method, Path: c.path, JSON: c.body}, nil); code != 400 {
			t.Errorf("%s was answered with %d %.200s", name, code, b)
		}
	}
	l.want(l.line(id) == "10 [2026-01-01,) committed", "the fact is now %s", l.line(id))
}

// lagging is a database that takes a moment to begin.
type lagging struct{ db.DB }

// InTx waits, then runs the transaction.
func (d lagging) InTx(ctx context.Context, s scope.Scope, fn func(context.Context, db.Tx) error) error {
	time.Sleep(2 * time.Millisecond)
	return d.DB.InTx(ctx, s, fn)
}

// layered puts a layer around every database that the test opens, in memory and on Postgres.
func layered(t *testing.T, wrap func(db.DB) db.DB) {
	t.Helper()
	register := func(wrap func(db.DB) db.DB) {
		db.Register("memory", func(_ context.Context, u, schema string) (db.DB, error) {
			return wrap(mem.Open(u, schema)), nil
		})
		db.Register("postgres", func(ctx context.Context, u, schema string) (db.DB, error) {
			d, err := pg.Open(ctx, u, schema)
			if err != nil {
				return nil, err
			}
			return wrap(d), nil
		})
	}
	register(wrap)
	t.Cleanup(func() { register(func(d db.DB) db.DB { return d }) })
}

// TestTheSameEntityAtOnce lets four people add one entity at the same time.
func TestTheSameEntityAtOnce(t *testing.T) {
	layered(t, func(d db.DB) db.DB { return lagging{d} })
	l, _ := seats(t)
	var all sync.WaitGroup
	for range 4 {
		all.Go(func() {
			send(t, l.srv.URL, step{Method: "POST", Path: "/ui/entities", JSON: map[string]any{"name": "Dup Inc",
				"class_id": "cls_account"}}, nil)
		})
	}
	all.Wait()
	n := len(l.items("/ui/entities", map[string]string{"q": "Dup Inc"}))
	l.want(n == 1, "%d entities called Dup Inc", n)
}

// TestRetypeManyIsWholeOrNothing names one entity that is there and one that is not.
func TestRetypeManyIsWholeOrNothing(t *testing.T) {
	l, id := seats(t)
	l.ops(map[string]any{"op": "add_class", "id": "cls_customer", "label": "customer"})
	l.do(404, "POST", "/ui/entities/retype", nil, map[string]any{"ids": []any{id, "ent_nope"},
		"class_id": "cls_customer"})
	got := l.items("/ui/entities", map[string]string{"q": "Acme"})[0]["class_id"]
	l.want(got == "cls_account", "refused, and the entity is a %v", got)
}

// TestForgettingARule takes a rule back in the name of a person, and one that is not there.
func TestForgettingARule(t *testing.T) {
	l, _ := seats(t)
	l.do(404, "DELETE", "/rules/rul_nope", nil, nil)
	l.do(200, "DELETE", "/rules/"+l.list("/ui/rules", nil)[0]["id"].(string)+"?reviewer=Ada", nil, nil)
	r, err := l.d.ReviewIn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	vs, err := r.Store().Learned(t.Context(), "rules", "", "", 0)
	l.want(err == nil && len(vs) > 0 && vs[len(vs)-1]["author"] == "Ada", "the log says %v %v", vs, err)
}

// TestServerFaults checks that an error nobody foresaw keeps its words to the log, and that a domain that is not
// reachable for a moment says so.
func TestServerFaults(t *testing.T) {
	for _, c := range []struct {
		err  error
		code int
		says string
	}{
		{errors.New("relation secret does not exist"), 500,
			`{"detail":"something went wrong on the server (request r1)"}`},
		{connect.NewError(connect.CodeInternal, errors.New("secret")), 500,
			`{"detail":"something went wrong on the server (request r1)"}`},
		{connect.NewError(connect.CodeUnavailable, errors.New("try again")), 503,
			`{"detail":"try again (request r1)"}`},
	} {
		w := httptest.NewRecorder()
		w.Header().Set(requestID, "r1")
		writeError(w, httptest.NewRequest(http.MethodGet, "/", nil), c.err)
		if w.Code != c.code || w.Body.String() != c.says {
			t.Errorf("%v is answered with %d %s", c.err, w.Code, w.Body)
		}
	}
}
