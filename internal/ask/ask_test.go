// Tests of ask on the dated world: every recorded answer (tests/test_ask.py questions, the starter
// questions and their follow-ups) compared field by field on the rules path, and the starter questions.

package ask_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/ask"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search/searchtest"
)

// expected is the part of the first version's answers file the ask tests read.
type expected struct {
	Today       string           `json:"today"`
	Suggestions []map[string]any `json:"suggestions"`
	Cases       []struct {
		Q   string         `json:"q"`
		Kw  map[string]any `json:"kw"`
		Out map[string]any `json:"out"`
	} `json:"cases"`
}

// open loads the world and binds an asker to it.
func open(t *testing.T) (*searchtest.Env, *ask.Asker) {
	t.Helper()
	env := searchtest.Load(t)
	svc := search.New(search.Options{Knowledge: env.K, Registry: search.StaticRegistry{S: env.Schema},
		Docs: env.Library})
	b, err := svc.For(env.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	return env, &ask.Asker{B: b}
}

// requestOf is a recorded case as a request.
func requestOf(q string, kw map[string]any, today time.Time) ask.Request {
	r := ask.Request{Question: q, Today: today, Mode: "rules"}
	str := func(k string) string { v, _ := kw[k].(string); return v }
	strs := func(k string) []string {
		var out []string
		xs, _ := kw[k].([]any)
		for _, x := range xs {
			out = append(out, x.(string))
		}
		return out
	}
	r.ValidAt, r.TxAt, r.World, r.KnownAt = str("valid_at"), str("tx_at"), str("world"), str("known_at")
	r.CtxEntities, r.CtxProperties = strs("ctx_entities"), strs("ctx_properties")
	return r
}

// normal is a value as JSON reads it back.
func normal(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// diff lists the paths where two JSON values differ.
func diff(path string, a, b any, out *[]string) {
	am, aok := a.(map[string]any)
	bm, bok := b.(map[string]any)
	if aok && bok {
		keys := map[string]bool{}
		for k := range am {
			keys[k] = true
		}
		for k := range bm {
			keys[k] = true
		}
		names := make([]string, 0, len(keys))
		for k := range keys {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			diff(path+"."+k, am[k], bm[k], out)
		}
		return
	}
	al, aok := a.([]any)
	bl, bok := b.([]any)
	if aok && bok && len(al) == len(bl) {
		for i := range al {
			diff(fmt.Sprintf("%s[%d]", path, i), al[i], bl[i], out)
		}
		return
	}
	if !reflect.DeepEqual(a, b) {
		*out = append(*out, fmt.Sprintf("%s: got %s, recorded %s", path, short(a), short(b)))
	}
}

// short writes a value in at most 400 characters.
func short(v any) string {
	b, _ := json.Marshal(v)
	if len(b) > 400 {
		return string(b[:400]) + "…"
	}
	return string(b)
}

// TestAnswersMatchTheRecording asks every recorded question and compares the whole answer but its timings.
func TestAnswersMatchTheRecording(t *testing.T) {
	env, a := open(t)
	var exp expected
	searchtest.ReadJSON(t, "expected.json", &exp)
	today, _ := time.Parse("2006-01-02", exp.Today)
	for i, c := range exp.Cases {
		got, err := a.Ask(env.Ctx, requestOf(c.Q, c.Kw, today))
		if err != nil {
			t.Errorf("#%d %q: %v", i, c.Q, err)
			continue
		}
		g := normal(t, got).(map[string]any)
		st := g["stats"].(map[string]any)
		delete(st, "took_ms")
		delete(st, "reads")
		delete(st, "engine")
		var out []string
		diff("", g, c.Out, &out)
		if len(out) > 0 {
			t.Errorf("#%d %q %v:\n  %s", i, c.Q, c.Kw, strings.Join(out, "\n  "))
		}
	}
}

// TestNamesInOtherAlphabets asks about names with accents, in another case and misspelt.
func TestNamesInOtherAlphabets(t *testing.T) {
	env, a := open(t)
	class := env.Schema.ActiveClasses()[0].ID
	for _, n := range []string{"Θεσσαλονίκη", "Γιώργος Παπαδόπουλος", "Café Zürich"} {
		if _, err := env.K.AddEntity(env.Ctx, knowledge.NewEntity{ClassID: class, Name: n}); err != nil {
			t.Fatal(err)
		}
	}
	for q, name := range map[string]string{"What do you know about Θεσσαλονίκη?": "Θεσσαλονίκη",
		"What do you know about ΘΕΣΣΑΛΟΝΙΚΗ?": "Θεσσαλονίκη", "Tell me about Θεσσαλονικι": "Θεσσαλονίκη",
		"Tell me about παπαδοπουλος": "Γιώργος Παπαδόπουλος", "Tell me about cafe zurich": "Café Zürich"} {
		out, err := a.Ask(env.Ctx, ask.Request{Question: q, Mode: "rules"})
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := json.Marshal(out); !strings.Contains(string(b), `"name":"`+name+`"`) {
			t.Errorf("%s: %s is not in the answer: %s", q, name, b)
		}
	}
}

// TestSuggestionsMatchTheRecording compares the starter questions.
func TestSuggestionsMatchTheRecording(t *testing.T) {
	env, a := open(t)
	var exp expected
	searchtest.ReadJSON(t, "expected.json", &exp)
	got, err := a.Suggestions(env.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	diff("", normal(t, got.Questions), normal(t, exp.Suggestions), &out)
	if len(out) > 0 {
		t.Error(strings.Join(out, "\n"))
	}
}
