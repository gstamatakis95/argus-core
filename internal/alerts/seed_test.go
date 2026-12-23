// The port of test_demo_seed_raises_one_of_each_kind, with a pipeline that reads the demo's sentences by pattern
// in place of the extraction domain.

package alerts

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
)

// fakePipeline reads the demo's sentences by pattern and accepts facts as a person.
type fakePipeline struct {
	w *world
}

// sentences are the demo's wordings.
var sentences = []struct {
	re   *regexp.Regexp
	stmt func(m []string) stmt
}{
	{regexp.MustCompile(`^(.+) is on (.+) until (\d{4}-\d\d-\d\d)$`), func(m []string) stmt {
		return stmt{s: m[1], p: "subscribesTo", o: m[2], until: m[3]}
	}},
	{regexp.MustCompile(`^(.+) is on (.+)$`), func(m []string) stmt {
		return stmt{s: m[1], p: "subscribesTo", o: m[2]}
	}},
	{regexp.MustCompile(`^(.+) does not use (.+)$`), func(m []string) stmt {
		return stmt{s: m[1], p: "uses", o: m[2], neg: true}
	}},
	{regexp.MustCompile(`^(.+) uses (.+) until (\d{4}-\d\d-\d\d)$`), func(m []string) stmt {
		return stmt{s: m[1], p: "uses", o: m[2], until: m[3]}
	}},
	{regexp.MustCompile(`^(.+) has (\d+) seats$`), func(m []string) stmt {
		return stmt{s: m[1], p: "seatCount", v: m[2]}
	}},
}

// Read writes the statements of a call.
func (p fakePipeline) Read(_ context.Context, c DemoCall) error {
	var ss []stmt
	for s := range strings.SplitSeq(strings.TrimSuffix(c.Text, "."), ". ") {
		for _, x := range sentences {
			if m := x.re.FindStringSubmatch(s); m != nil {
				ss = append(ss, x.stmt(m))
				break
			}
		}
	}
	p.w.say(c.Date, ss...)
	return nil
}

// Accept confirms a fact as a person.
func (p fakePipeline) Accept(ctx context.Context, factID, by string) error {
	if _, err := p.w.k.EditFact(ctx, factID, knowledge.FactEdit{}, by, ""); err != nil {
		return err
	}
	p.w.team.SetTag(factID, "ACCEPTED", by)
	return nil
}

// TestDemoSeedRaisesOneOfEachKind: the demo seeds six watches and six calls, and George sees every kind.
func TestDemoSeedRaisesOneOfEachKind(t *testing.T) {
	w := newWorld(t)
	w.team = NewMemTeam().AddMember("George", "admin").AddMember("Maria Keller", "steward").
		AddMember("Tomás Ortiz", "curator").AddMember("Priya Nair", "viewer")
	w.al.team = w.team
	w.say(dayN(-90), stmt{s: "Acme Corp", p: "subscribesTo", o: "Launch"}, stmt{s: "Acme Corp", p: "seatCount",
		v: "40"}, stmt{s: "Acme Corp", p: "uses", o: "Audit Log"}, stmt{s: "Acme Corp", p: "uses", o: "Smart Routing"})
	w.say(dayN(-80), stmt{s: "Globex", p: "subscribesTo", o: "Scale"}, stmt{s: "Globex", p: "seatCount", v: "30"},
		stmt{s: "Globex", p: "uses", o: "Smart Routing"}, stmt{s: "Globex", p: "uses", o: "Bulk Export"})
	w.say(dayN(-70), stmt{s: "Initech", p: "subscribesTo", o: "Scale"}, stmt{s: "Initech", p: "seatCount", v: "20"},
		stmt{s: "Initech", p: "uses", o: "Audit Log"})
	must(w.k.AddEntity(w.ctx, knowledge.NewEntity{ClassID: "Plan", Name: "Summit"}))
	out := must(w.al.SeedDemo(w.ctx, fakePipeline{w}))
	eq(t, "watches", out["watches"], 6)
	eq(t, "calls", out["calls"], 6)
	items := must(w.al.List(w.ctx, "George", ListQuery{})).Items
	kinds, events := map[string]bool{}, map[string]bool{}
	for _, a := range items {
		kinds[store.Str(a, "kind")] = true
		events[store.Str(a, "event")] = true
	}
	eq(t, "kinds", kinds, map[string]bool{"contradiction": true, "expiry": true, "change": true})
	for _, e := range []string{"conflict", "retired", "replaced", "expiring", "ended"} {
		if !events[e] {
			t.Fatalf("no %s in %v", e, events)
		}
	}
	eq(t, "once", must(w.al.SeedDemo(w.ctx, fakePipeline{w})), map[string]any{})
}
