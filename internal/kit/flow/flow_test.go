// Tests of the rules: the six example rules read, checked, matched and run, and a run cut short at every step.

package flow

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jq"
)

// words is the ontology of the tests.
type words struct{}

// parents are the classes with the class above each.
var parents = map[string]string{"Person": "", "Team": "", "Service": "", "Api": "Service", "Contract": "",
	"Account": ""}

// Classes lists the classes.
func (words) Classes() []string {
	return slices.Sorted(maps.Keys(parents))
}

// Properties lists the properties.
func (words) Properties() []Property {
	return []Property{
		{ID: "ownedBy", Domain: "Service", Range: "Person", Value: ThingValue},
		{ID: "tier", Domain: "Service", Value: WordValue, Words: []string{"critical", "standard"}},
		{ID: "dependsOn", Domain: "Service", Range: "Service", Value: ThingValue, Many: true},
		{ID: "endDate", Domain: "Contract", Value: TimeValue},
		{ID: "seatCount", Domain: "Account", Value: NumberValue},
		{ID: "worksFor", Domain: "Person", Range: "Team", Value: ThingValue},
	}
}

// Under lists a class and those below it.
func (words) Under(class string) []string {
	out := []string{class}
	for c, p := range parents {
		if p == class {
			out = append(out, c)
		}
	}
	return out
}

// Above lists a class and those above it.
func (words) Above(class string) []string {
	var out []string
	for ; class != ""; class = parents[class] {
		out = append(out, class)
	}
	return out
}

// result is a tool result of one type.
func result(t *jq.Type) func(map[string]*jq.Type) *jq.Type {
	return func(map[string]*jq.Type) *jq.Type { return t }
}

// remote is the tool of another server in the tests.
var remote = RemoteTool("https://tickets.example.com/mcp", "create_ticket")

// world is the ontology with the tools of the tests.
func world() World {
	text := jq.StringType
	in := func(fields map[string]*jq.Type) *jq.Type { return jq.Record(fields) }
	answer := jq.Record(map[string]*jq.Type{"summary": text, "unsure": jq.BoolType})
	return World{Vocabulary: words{}, Tools: []Tool{
		{Name: "log:1.0.0@default", Input: in(map[string]*jq.Type{"text": text}), Repeatable: true},
		{Name: "slack-post:1.0.0@default", Input: in(map[string]*jq.Type{"channel": text, "text": text})},
		{Name: "ask-model:1.0.0@default", Input: in(map[string]*jq.Type{"question": text}), Repeatable: true,
			Output: result(answer)},
		{Name: "investigate:1.0.0@default", Input: in(map[string]*jq.Type{"question": text}), Repeatable: true,
			Output: result(answer)},
		{Name: "graph-facts:1.0.0@default", Input: in(map[string]*jq.Type{"entity": text}), Repeatable: true,
			Output: func(with map[string]*jq.Type) *jq.Type { return FactsType(words{}, with["entity"].Of) }},
		{Name: "graph-incoming:1.0.0@default", Repeatable: true, Output: result(ThingsType(words{})),
			Input: in(map[string]*jq.Type{"entity": text, "property": text.Optional()})},
		{Name: remote, Input: in(map[string]*jq.Type{"title": text}), Output: result(jq.AnyType)},
	}}
}

// host answers the calls of the tests.
type host struct {
	calls   []Request
	answers map[string]any
	fail    func(Request) error
}

// Repeatable tells whether a tool may be called twice.
func (h *host) Ready(context.Context) error { return nil }

// Repeatable is what the test says of a tool.
func (h *host) Repeatable(tool string) bool {
	return slices.ContainsFunc(world().Tools, func(t Tool) bool { return t.Name == tool && t.Repeatable })
}

// Call answers from the list of answers.
func (h *host) Call(_ context.Context, r Request) (any, error) {
	h.calls = append(h.calls, r)
	if h.fail != nil {
		if err := h.fail(r); err != nil {
			return nil, err
		}
	}
	name, _, _ := strings.Cut(r.Tool, ":")
	return h.answers[name], nil
}

// told lists the texts posted.
func (h *host) told() []string {
	var out []string
	for _, c := range h.calls {
		if t, ok := c.With["text"].(string); ok {
			out = append(out, t)
		}
	}
	return out
}

// thing is an entity of the tests.
func thing(id, name, class string) map[string]any {
	return map[string]any{"id": id, "name": name, "class": class, "classes": []any{class}}
}

// side is one side of a change.
func side(v any) map[string]any {
	return map[string]any{"id": "f", "value": v, "from": nil, "until": nil}
}

// start is the moment of the change in the tests.
var start = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// event is a change of the tests.
func event(kind, class, property string, before, after any) Change {
	d := map[string]any{"id": "c1", "kind": kind, "at": start.Format(time.RFC3339),
		"subject": thing("s1", "Billing", class)}
	if kind != EntityAdded {
		d["property"], d["before"], d["after"] = property, nil, nil
		if before != nil {
			d["before"] = side(before)
		}
		if after != nil {
			d["after"] = side(after)
		}
	}
	return Change{Kind: kind, Classes: words{}.Above(class), Property: property, At: start,
		Data: func(context.Context) (map[string]any, error) { return d, nil }}
}

// example is one of the example rules with a change that starts it and one that does not.
type example struct {
	file    string
	fits    Change
	not     Change
	answers map[string]any
	waits   time.Duration
	told    string
}

// examples are the six example rules.
func examples() []example {
	george, maria, team := thing("p1", "George", "Person"), thing("p2", "Maria", "Person"), thing("t1", "Core", "Team")
	yes := map[string]any{"summary": "two sources disagree", "unsure": true}
	return []example{
		{file: "1-ownership", fits: event(Replaced, "Api", "ownedBy", george, maria),
			not: event(Replaced, "Service", "ownedBy", george, team), waits: 5 * time.Minute,
			told: "Billing moved from George to Maria"},
		{file: "2-conflict", fits: event(Disputed, "Service", "ownedBy", george, maria), waits: 5 * time.Minute,
			not: event(Added, "Service", "ownedBy", nil, maria), told: "Billing: two sources disagree",
			answers: map[string]any{"graph-facts": map[string]any{"tier": "critical"}, "ask-model": yes}},
		{file: "3-contract", fits: event(Added, "Contract", "endDate", nil, "2027-01-31T00:00:00Z"),
			not:   event(Ended, "Contract", "endDate", "2027-01-31T00:00:00Z", nil),
			waits: 30*24*time.Hour + 15*time.Hour,
			told:  "Billing ends in 30 days"},
		{file: "4-seats", fits: event(Replaced, "Account", "seatCount", 100, 79),
			not: event(Replaced, "Account", "seatCount", 100, 80), told: "Billing lost seats"},
		{file: "5-leaver", fits: event(Ended, "Person", "worksFor", team, nil),
			not: event(Ended, "Service", "ownedBy", george, nil), told: "Billing left and still owns 2 things",
			answers: map[string]any{"graph-incoming": []any{thing("a", "A", "Service"), thing("b", "B", "Service")}}},
		{file: "6-nobody", fits: event(EntityAdded, "Service", "", nil, nil), waits: 7 * 24 * time.Hour,
			not: event(EntityAdded, "Person", "", nil, nil), told: "Nobody owns Billing",
			answers: map[string]any{"graph-facts": map[string]any{"ownedBy": nil}}},
	}
}

// read reads an example rule.
func read(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", file+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// checked reads and checks a rule that is right.
func checked(t *testing.T, src string) *Rule {
	t.Helper()
	r, err := Check(src, world())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// clock is a clock the tests move.
type clock struct{ t time.Time }

// now gives the time.
func (c *clock) now() time.Time {
	return c.t
}

// finish runs a rule until it does not wait any more.
func finish(t *testing.T, r *Rule, c Change, j Journal, h Host, k *clock) Result {
	t.Helper()
	data, _ := c.Data(context.Background())
	for range 50 {
		res, err := Run(context.Background(), r, Start{ID: "run1", At: start, Event: data}, j, h, k.now)
		if err != nil {
			t.Fatal(err)
		}
		if res.Outcome != Asleep {
			return res
		}
		k.t = res.Until
	}
	t.Fatal("the rule never ends")
	return Result{}
}

// TestExamples takes the six example rules from the file to the message.
func TestExamples(t *testing.T) {
	for _, x := range examples() {
		t.Run(x.file, func(t *testing.T) {
			r := checked(t, read(t, x.file))
			set, err := NewSet(r.Defs(x.file, 1))
			if err != nil {
				t.Fatal(err)
			}
			hits, err := set.Match(context.Background(), x.fits)
			if err != nil || len(hits) != 1 || hits[0].Fault != "" {
				t.Fatalf("hits %+v %v", hits, err)
			}
			if hits, err = set.Match(context.Background(), x.not); err != nil || len(hits) != 0 {
				t.Fatalf("hits of another change %+v %v", hits, err)
			}
			h, k := &host{answers: x.answers}, &clock{t: start}
			res := finish(t, r, x.fits, &MemJournal{}, h, k)
			if res.Outcome != Finished || strings.Join(h.told(), "|") != x.told || k.t.Sub(start) != x.waits {
				t.Fatalf("%+v %v, told %v after %v", res, res.Fault, h.told(), k.t.Sub(start))
			}
		})
	}
}

// errCrash stands for a process that dies.
var errCrash = errors.New("the process died")

// crashing is a journal that fails at one write.
type crashing struct {
	*MemJournal
	at int
}

// Put fails when its turn has come.
func (c *crashing) Put(ctx context.Context, e Entry) error {
	if c.at--; c.at == 0 {
		return errCrash
	}
	return c.MemJournal.Put(ctx, e)
}

// TestCutShort stops a run at each write of its journal, and goes on. No message is ever sent twice: either it is
// sent once, or the run asks a person because nobody knows.
func TestCutShort(t *testing.T) {
	x := examples()[1]
	r := checked(t, read(t, x.file))
	data, _ := x.fits.Data(context.Background())
	asked, crashes := 0, 0
	for at := 1; at < 10; at++ {
		h, k, j := &host{answers: x.answers}, &clock{t: start}, &crashing{MemJournal: &MemJournal{}, at: at}
		for {
			res, err := Run(context.Background(), r, Start{ID: "run1", At: start, Event: data}, j, h, k.now)
			if errors.Is(err, errCrash) {
				crashes++
				continue
			}
			if res.Outcome == Asleep {
				k.t = res.Until
				continue
			}
			if err != nil || len(h.told()) > 1 {
				t.Fatalf("crash %d: %v, told %v", at, err, h.told())
			}
			if res.Outcome == Asks {
				asked++
			}
			break
		}
	}
	if asked != 1 || crashes != 6 {
		t.Errorf("%d asked, %d crashes", asked, crashes)
	}
}

// rule puts steps into a rule on a new owner.
func rule(do string) string {
	return `document: { dsl: '1.1.0', namespace: demo, name: test, version: '1.0.0' }
schedule:
  on: { one: { with: { type: argus.fact.replaced, class: Service, property: ownedBy } } }
input: { from: '${ .[0] }' }
do:
` + do
}

// owner is the change those rules start from.
func owner() Change {
	return event(Replaced, "Service", "ownedBy", thing("p1", "George", "Person"), thing("p2", "Maria", "Person"))
}

// TestRetry tries a failed call again with a growing pause, and then takes the other way.
func TestRetry(t *testing.T) {
	src := rule(`
  - safe:
      try:
        - tell: { call: 'slack-post:1.0.0@default', with: { channel: '#ops', text: hello } }
      catch:
        errors: { with: { status: 503 } }
        retry: { delay: PT1M, backoff: { exponential: {} }, limit: { attempt: { count: 3 } } }
        do:
          - note: { call: 'log:1.0.0@default', with: { text: '${ "gave up: \($error.title)" }' } }
  - end: { set: { ok: true } }
`)
	src = strings.Replace(src, "- end:", "- last:", 1)
	r := checked(t, src)
	h, k := &host{}, &clock{t: start}
	h.fail = func(q Request) error {
		if strings.HasPrefix(q.Tool, "slack") {
			return Fault("communication", 503, "Slack is away", "")
		}
		return nil
	}
	res := finish(t, r, owner(), &MemJournal{}, h, k)
	if res.Outcome != Finished || len(h.calls) != 5 || h.told()[4] != "gave up: Slack is away" ||
		k.t.Sub(start) != 7*time.Minute {
		t.Errorf("%+v %v %v", res, h.told(), k.t.Sub(start))
	}
	h.fail = func(Request) error { return Fault("authorization", 401, "Slack said no", "") }
	if res = finish(t, r, owner(), &MemJournal{}, h, k); res.Outcome != Broken || res.Fault.Status != 401 {
		t.Errorf("%+v", res)
	}
}

// TestUncertain asks a person when nobody knows whether a message was sent, and tries later when it surely was not.
func TestUncertain(t *testing.T) {
	r := checked(t, rule(`
  - tell: { call: 'slack-post:1.0.0@default', with: { channel: '#ops', text: hello } }
`))
	h, k, j := &host{}, &clock{t: start}, &MemJournal{}
	h.fail = func(Request) error { return &Error{Title: "The line is dead", Later: true} }
	if res := finish(t, r, owner(), j, h, k); res.Outcome != Later || res.Key != "/do/0/tell" {
		t.Fatalf("%+v", res)
	}
	h.fail = func(Request) error { return &Error{Title: "No answer", Unsure: true} }
	for range 2 {
		if res := finish(t, r, owner(), j, h, k); res.Outcome != Asks || res.Fault.Title != "No answer" {
			t.Fatalf("%+v", res)
		}
	}
	if len(h.calls) != 2 {
		t.Errorf("%d calls", len(h.calls))
	}
	if err := j.Drop(context.Background(), "/do/0/tell"); err != nil {
		t.Fatal(err)
	}
	h.fail = nil
	if res := finish(t, r, owner(), j, h, k); res.Outcome != Finished || len(h.calls) != 3 {
		t.Errorf("%+v", res)
	}
}

// TestFlow follows switch, jumps, exit and end, and stops a rule that goes in circles.
func TestFlow(t *testing.T) {
	r := checked(t, rule(`
  - which:
      switch:
        - maria: { when: '${ .after.value.name == "Maria" }', then: inner }
        - other: { then: last }
  - inner:
      do:
        - a: { call: 'log:1.0.0@default', with: { text: a }, then: exit }
  - c: { if: '${ true }', call: 'log:1.0.0@default', with: { text: c }, then: end }
  - last: { call: 'log:1.0.0@default', with: { text: d } }
`))
	h := &host{}
	if res := finish(t, r, owner(), &MemJournal{}, h, &clock{t: start}); res.Outcome != Finished ||
		strings.Join(h.told(), "") != "ac" {
		t.Errorf("%+v %v", res, h.told())
	}
	r = checked(t, rule(`
  - a: { set: { n: 1 } }
  - b: { wait: PT1S, then: a }
`))
	data, _ := owner().Data(context.Background())
	k, j := &clock{t: start}, &MemJournal{}
	for {
		res, err := Run(context.Background(), r, Start{ID: "x", At: start, Event: data}, j, h, k.now)
		if err != nil {
			t.Fatal(err)
		}
		if res.Outcome != Asleep {
			if res.Outcome != Broken || !strings.Contains(res.Fault.Title, "circles") {
				t.Errorf("%+v", res)
			}
			break
		}
		k.t = res.Until
	}
}

// TestMistakes refuses rules with a mistake, and names the line.
func TestMistakes(t *testing.T) {
	six := map[string]string{}
	for _, x := range examples() {
		six[x.file[:1]] = read(t, x.file)
	}
	for _, x := range []struct{ rule, old, now, want string }{
		{six["1"], "class: Service", "class: Servise", `line 7: there is no class "Servise", did you mean "Service"?`},
		{six["1"], "property: ownedBy", "property: ownedby", `did you mean "ownedBy"`},
		{six["1"], "fact.replaced", "fact.replacd", `did you mean "argus.fact.replaced"`},
		{six["1"], `(.before.value.classes | index("Person"))`, `(.before.value.classes | index("Persn"))`, `"Person"`},
		{six["1"], "PT5M", "5 minutes", "line 13: \"5 minutes\" is not a duration"},
		{six["1"], "slack-post:1.0.0@default", "slack-post", `with its version, write slack-post:1.0.0@default`},
		{six["1"], "channel:", "chanel:", `did you mean "channel"`},
		{six["1"], "        channel: '#ops'\n", "", "needs channel"},
		{six["1"], "fact.replaced", "fact.added", ".value cannot be read, there is never a value here"},
		{six["1"], "wait: PT5M", "fork: {}", `Argus does not run "fork"`},
		{six["1"], "wait: PT5M", "wate: PT5M", `did you mean "wait"`},
		{six["1"], "wait: PT5M", "wait: PT5M\n      then: tel", `then goes to "tel"`},
		{six["1"], "wait: PT5M", "wait: PT5M\n      then: end", `the step "tell" is never reached`},
		{six["1"], "wait: PT5M", "wait: PT5M\n      set: { a: 1 }", "does two things"},
		{six["1"], "${ \"\\(.subject.name) moved", "It ${ \"\\(.subject.name) moved", "the whole value"},
		{six["1"], "dsl: '1.1.0'", "dsl: '1.0.0'", "Argus reads version 1.1.0"},
		{six["1"], "input: { from: '${ .[0] }' }\n", "", ".subject cannot be read from a list"},
		{six["2"], "$context.facts.tier", "$context.facts.teir", "did you mean .tier"},
		{six["2"], `"critical" }`, `"critcal" }`, `did you mean "critical"`},
		{six["2"], "$context.look.unsure", "$context.lok.unsure", "did you mean .look"},
		{six["4"], ".before.value * 0.8", `"80"`, "cannot be compared"},
		{six["6"], ".facts.ownedBy == null", ".facts.ownedBy.name < \"b\"", "may be missing"},
		{six["6"], "argus.entity.added, class: Service", "argus.entity.added, class: Service, property: tier",
			"no property"},
		{"document: [", "", "", "not valid YAML"},
		{"do: []", "", "", "a rule needs document"},
	} {
		src := strings.Replace(x.rule, x.old, x.now, 1)
		if x.old != "" && src == x.rule {
			t.Errorf("%q is not in the rule", x.old)
		}
		if _, err := Check(src, world()); err == nil || !strings.Contains(err.Error(), x.want) {
			t.Errorf("%s -> %s: %v\nwant %s", x.old, x.now, err, x.want)
		}
	}
}

// TestRemote calls the tool of another server, as the specification writes it.
func TestRemote(t *testing.T) {
	src := rule(`
  - ticket:
      call: mcp
      with:
        method: tools/call
        parameters: { name: create_ticket, arguments: { title: '${ "New owner of \(.subject.name)" }' } }
        transport: { http: { endpoint: https://tickets.example.com/mcp } }
`)
	h := &host{}
	r := checked(t, src)
	finish(t, r, owner(), &MemJournal{}, h, &clock{t: start})
	if len(h.calls) != 1 || h.calls[0].Tool != remote || h.calls[0].With["title"] != "New owner of Billing" ||
		!slices.Equal(r.Tools(), []string{remote}) {
		t.Errorf("%+v", h.calls)
	}
	if _, err := Check(strings.Replace(src, "tickets.", "other.", 1), world()); err == nil {
		t.Error("a server nobody connected was accepted")
	}
}

// TestFaultyCondition keeps a change whose condition fails, so that it is seen.
func TestFaultyCondition(t *testing.T) {
	set, err := NewSet([]Def{{Rule: "r", Version: 1, Type: Replaced, Property: "seatCount",
		When: ".after.value * 2 > 1"}})
	if err != nil {
		t.Fatal(err)
	}
	hits, err := set.Match(context.Background(), event(Replaced, "Account", "seatCount", 1, map[string]any{"a": 1}))
	if err != nil || len(hits) != 1 || hits[0].Fault == "" {
		t.Errorf("%+v %v", hits, err)
	}
}

// BenchmarkMatch matches a change against a thousand rules, ten of them on its property.
func BenchmarkMatch(b *testing.B) {
	var defs []Def
	for i := range 1000 {
		d := Def{Rule: strings.Repeat("r", 1+i%7) + time.Duration(i).String(), Version: 1, Type: Replaced,
			Class: "Account", Property: "p" + time.Duration(i).String(), When: ".after.value < .before.value * 0.8"}
		if i%100 == 0 {
			d.Property = "seatCount"
		}
		defs = append(defs, d)
	}
	set, err := NewSet(defs)
	if err != nil {
		b.Fatal(err)
	}
	c := event(Replaced, "Account", "seatCount", 100, 79)
	for b.Loop() {
		if hits, err := set.Match(context.Background(), c); err != nil || len(hits) != 10 {
			b.Fatal(len(hits), err)
		}
	}
}
