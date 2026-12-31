// Tests of the rules: what the check finds, how values compare, a run cut short at every step, and the files that
// version 0.3.0 kept.

package flow

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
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

// remote is the tool of another server in the tests.
var remote = RemoteTool("https://tickets.example.com/mcp", "create_ticket")

// world is the ontology with the tools of the tests.
func world() World {
	in := func(fields map[string]*Type) *Type { return Record(fields) }
	gives := func(t *Type) func(map[string]*Type) *Type { return func(map[string]*Type) *Type { return t } }
	asks := in(map[string]*Type{"question": StringType, "data": AnyType})
	answer := in(map[string]*Type{"summary": StringType, "unsure": BoolType})
	return World{Vocabulary: words{}, Tools: []Tool{
		{Name: "log", Input: in(map[string]*Type{"text": StringType}), Repeatable: true, Output: gives(NullType)},
		{Name: "slack-post", Input: in(map[string]*Type{"channel": StringType, "text": StringType}),
			Output: gives(AnyType)},
		{Name: "ask-model", Input: asks, Repeatable: true, Output: gives(answer),
			Default: map[string]any{"data": "{change}", "question": "What?"}},
		{Name: "investigate", Input: asks, Repeatable: true, Output: gives(answer)},
		{Name: "graph-facts", Input: in(map[string]*Type{"entity": StringType}), Repeatable: true,
			Output: func(with map[string]*Type) *Type { return FactsType(words{}, with["entity"].Of) }},
		{Name: remote, Input: in(map[string]*Type{"title": StringType, "urgent": BoolType.Optional()}),
			Output: gives(AnyType)},
	}}
}

// host answers the calls of the tests.
type host struct {
	calls []Request
	fail  error
}

// Tool finds a tool of the world.
func (h *host) Tool(name string) Tool {
	return world().Tools[slices.IndexFunc(world().Tools, func(t Tool) bool { return t.Name == name })]
}

// Ready is always yes.
func (h *host) Ready(context.Context) error { return nil }

// Call notes the call. A model is unsure, and nobody owns anything.
func (h *host) Call(_ context.Context, r Request) (any, error) {
	h.calls = append(h.calls, r)
	return map[string]any{"unsure": true, "summary": "They differ"}, h.fail
}

// start is when the change of the tests happened.
var start = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

// thing is an entity in a change.
func thing(id, name string, classes ...any) map[string]any {
	return map[string]any{"id": id, "name": name, "class": classes[0], "classes": classes}
}

// event is a change of the tests from one value to another.
func event(kind, property string, before, after any) map[string]any {
	return map[string]any{"id": "chg_1", "kind": kind, "at": "2026-03-01T12:00:00Z", "property": property,
		"subject": thing("e1", "Billing", "Api", "Service"), "before": map[string]any{"value": before},
		"after": map[string]any{"value": after}}
}

// owner is a rule on a new owner with the steps given.
func owner(steps ...Step) Rule {
	return Rule{Name: "owner", Trigger: Trigger{Kinds: []string{Replaced}, Class: "Service", Property: "ownedBy"},
		Steps: steps}
}

// say is a step that writes a log line.
func say(text string) Step {
	return Step{Name: "say", Tool: "log", With: map[string]any{"text": text}}
}

// TestKeptBefore reads the example rules of version 0.3.0, which people started theirs from, and refuses what says more
// than a rule can say today.
func TestKeptBefore(t *testing.T) {
	b, err := os.ReadFile("../../automation/rules/examples.json")
	if err != nil {
		t.Fatal(err)
	}
	var want []Rule
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"1-ownership", "2-conflict", "3-contract", "4-nobody"} {
		b, err := os.ReadFile("testdata/" + name + ".yaml")
		if err != nil {
			t.Fatal(err)
		}
		got, err := Read(string(b))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		for _, r := range []*Rule{&got, &want[i]} {
			for j := range r.Steps {
				for k, v := range r.Steps[j].With {
					s, _ := v.(string)
					r.Steps[j].With[k] = strings.ReplaceAll(s, ".name}", "}")
				}
			}
			r.Summary = ""
		}
		if got.Text() != want[i].Text() {
			t.Errorf("%s:\n%s\n%s", name, got.Text(), want[i].Text())
		}
	}
	b, _ = os.ReadFile("testdata/1-ownership.yaml")
	for old, instead := range map[string]string{
		"property: ownedBy":            "property: ownedBy\n        data: ${ .after.value | test(\"x\") }",
		"class: Service":               "class: Service|Team",
		"wait: PT5M":                   "set: { a: 1 }",
		"- pause:":                     "- first: { call: 'webhook:1.0.0@default' }\n  - pause:",
		"input: { from: '${ .[0] }' }": "",
		"channel: '#ops'":              "channel: '${ .subject.name | ascii_upcase }'",
	} {
		if got, err := Read(strings.Replace(string(b), old, instead, 1)); !errors.Is(err, ErrOld) {
			t.Errorf("%s was read as %s", instead, got.Text())
		}
	}
	got, err := Read(strings.Replace(string(b), "property: ownedBy", "property: ownedBy\n        data: "+
		"${ (.after.value.classes | index(\"Person\")) and .before.value.name != \"Ann\" and .after.from != null }", 1))
	conditions := []Condition{{"after.value.classes", Is, "Person"}, {"before.value.name", IsNot, "Ann"},
		{"after.from", NotEmpty, nil}}
	if err != nil || !reflect.DeepEqual(got.Conditions, conditions) {
		t.Errorf("%+v %v", got.Conditions, err)
	}
}

// TestCheck finds the mistakes of a rule, and none in a good one.
func TestCheck(t *testing.T) {
	facts := Step{Name: "facts", Tool: "graph-facts", Keep: "facts", With: map[string]any{"entity": "{subject.id}"}}
	good := owner(facts, Step{Name: "pause", Wait: "P1D", Before: "after.from"},
		say("{facts.tier} {change} {after.value}"),
		Step{Name: "ticket", Tool: remote, With: map[string]any{"title": "{subject}", "urgent": true},
			Conditions: []Condition{{"facts.tier", Is, "critical"}, {"facts.dependsOn", NotEmpty, nil}}})
	if ps := Check(good, world()); len(ps) != 0 {
		t.Errorf("a good rule: %v", ps)
	}
	when := func(c Condition) Rule {
		r := owner(say("hello"))
		r.Conditions = []Condition{c}
		return r
	}
	class, kind := owner(say("a")), owner(say("a"))
	class.Class, kind.Kinds = "Servic", []string{EntityAdded}
	for want, r := range map[string]Rule{
		`did you mean "Service"?`:      class,
		"a new thing has no property":  kind,
		`no value "nam", did you mean`: owner(say("{subject.nam}")),
		`no value "ownedby"`:           owner(facts, say("{facts.ownedby}")),
		"is not connected":             owner(Step{Name: "x", Tool: "mail"}),
		"needs text":                   owner(Step{Name: "x", Tool: "log"}),
		`no argument "tex"`: owner(Step{Name: "x", Tool: "log",
			With: map[string]any{"tex": "a", "text": "a"}}),
		"urgent has to be true or false": owner(Step{Name: "x", Tool: remote,
			With: map[string]any{"title": "a", "urgent": "a"}}),
		"is not a duration":       owner(Step{Name: "x", Wait: "5 days"}),
		"the name facts is taken": owner(facts, facts),
		"is not a number":         when(Condition{"subject.name", Over, 5.0}),
		"no comparison":           when(Condition{"subject.name", "like", "a"}),
		"say what":                when(Condition{"subject.name", Is, ""}),
		"it is one of critical": owner(facts, Step{Name: "x", Wait: "PT5M",
			Conditions: []Condition{{"facts.tier", Is, "gold"}}}),
		"the rule does nothing": owner(),
	} {
		if ps := Check(r, world()); len(ps) != 1 || !strings.Contains(ps.Error(), want) {
			t.Errorf("want %q, got %q", want, ps.Error())
		}
	}
	ended := owner(say("{after.value}"))
	ended.Kinds = []string{Ended}
	if ps := Check(ended, world()); len(ps) != 1 || !strings.Contains(ps[0].Message, "in this kind of change") {
		t.Errorf("%v", ps)
	}
}

// TestCompare works conditions out on every kind of value.
func TestCompare(t *testing.T) {
	ann, sum := thing("p1", "Ann", "Person"), map[string]any{"amount": 100.0, "currency": "EUR"}
	for _, x := range []struct {
		v     any
		is    string
		value any
		want  bool
	}{{ann, Is, "Ann", true}, {ann, Is, "p1", true}, {ann, IsNot, "Bob", true}, {sum, Over, 99.0, true},
		{sum, Is, 100.0, true}, {sum, Is, "100 EUR", true}, {5.0, Under, "6", true}, {5.0, Over, 5.0, false},
		{"2026-04-01T00:00:00Z", Is, "2026-04-01", true}, {nil, Empty, nil, true}, {nil, Over, 1.0, false},
		{[]any{}, Empty, nil, true}, {[]any{ann}, Is, "Ann", true}, {true, Is, true, true}, {"no", Over, 1.0, false},
		{nil, NotEmpty, nil, false}} {
		if got := (Condition{"after.value", x.is, x.value}).holds(event(Replaced, "", nil, x.v)); got != x.want {
			t.Errorf("%v %s %v: %v", x.v, x.is, x.value, got)
		}
	}
}

// TestMatch starts rules on their kinds, class, property and condition, and says what does not fit.
func TestMatch(t *testing.T) {
	data := event(Replaced, "ownedBy", "a", thing("p1", "Ann", "Person"))
	c := Change{Kind: Replaced, Classes: []string{"Api", "Service"}, Property: "ownedBy",
		Data: func(context.Context) (map[string]any, error) { return data, nil }}
	fits := owner().Trigger
	fits.Conditions = []Condition{{"after.value", Is, "Ann"}}
	for want, change := range map[string]func(*Trigger){"": func(*Trigger) {},
		"waits for argus.fact.added": func(t *Trigger) { t.Kinds = []string{Added} },
		"the class Team":             func(t *Trigger) { t.Class = "Team" },
		"the property tier":          func(t *Trigger) { t.Property = "tier" },
		"after.value is Bob":         func(t *Trigger) { t.Conditions = []Condition{{"after.value", Is, "Bob"}} }} {
		x := fits
		change(&x)
		why, err := x.Misfit(t.Context(), c)
		if err != nil || !strings.Contains(why, want) || (why == "") != (want == "") {
			t.Errorf("want %q, got %q %v", want, why, err)
		}
	}
	defs := []Def{{Rule: "a", Trigger: fits}, {Rule: "b", Trigger: Trigger{Kinds: []string{Ended}}}}
	if got, err := Match(t.Context(), defs, c); err != nil || len(got) != 1 || got[0].Rule != "a" {
		t.Errorf("%v %v", got, err)
	}
}

// TestRun takes a rule through waits, answers and a condition. It is started again at every wait, and no call is made
// twice.
func TestRun(t *testing.T) {
	r := owner(Step{Name: "pause", Wait: "PT5M"},
		Step{Name: "look", Tool: "ask-model", Keep: "look", With: map[string]any{"question": "Who?"}},
		Step{Name: "date", Wait: "P30D", Before: "after.from"},
		Step{Name: "skip", Tool: "log", Conditions: []Condition{{"look.unsure", Is, false}},
			With: map[string]any{"text": "sure"}},
		Step{Name: "tell", Tool: "slack-post", With: map[string]any{"channel": "#ops",
			"text": "{subject.name}: {after.value}, {look.summary}"}})
	e := event(Replaced, "ownedBy", nil, thing("p1", "Ann", "Person"))
	e["after"].(map[string]any)["from"] = "2026-05-01T00:00:00Z"
	h, j, now := &host{}, &MemJournal{}, start
	var naps []time.Time
	for range 5 {
		res, err := Run(t.Context(), r, Start{ID: "run_1", At: start, Event: e}, j, h, func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		if res.Outcome != Asleep {
			break
		}
		naps, now = append(naps, res.Until), res.Until
	}
	want := []time.Time{start.Add(5 * time.Minute), time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)}
	if !slices.Equal(naps, want) || len(h.calls) != 2 || h.calls[1].Key != "/do/4/tell" ||
		h.calls[1].With["text"] != "Billing: Ann, They differ" {
		t.Errorf("%v %+v", naps, h.calls)
	}
	about, _ := h.calls[0].With["data"].(map[string]any)
	if about["property"] != "ownedBy" || about["after"] == nil || h.calls[0].With["question"] != "Who?" {
		t.Errorf("what a step leaves out: %v", h.calls[0].With)
	}
	if e["look"] != nil {
		t.Error("the answer was written into the change")
	}
}

// TestUncertain tries again what was not carried out, and asks a person before a message goes out a second time.
func TestUncertain(t *testing.T) {
	r := owner(Step{Name: "tell", Tool: "slack-post", With: map[string]any{"channel": "#ops", "text": "hello"}})
	h, j := &host{}, &MemJournal{}
	run := func(want Outcome) {
		t.Helper()
		res, err := Run(t.Context(), r, Start{ID: "run_1", At: start}, j, h, time.Now)
		if err != nil || res.Outcome != want || want != Finished && res.Key != "/do/0/tell" {
			t.Fatalf("%+v %v", res, err)
		}
	}
	h.fail = &Error{Title: "The line is dead", Later: true}
	run(Later)
	h.fail = &Error{Title: "No answer", Unsure: true}
	run(Asks)
	run(Asks)
	if len(h.calls) != 2 {
		t.Errorf("%d calls", len(h.calls))
	}
	if err := j.Drop(t.Context(), "/do/0/tell"); err != nil {
		t.Fatal(err)
	}
	h.fail = nil
	if run(Finished); len(h.calls) != 3 {
		t.Errorf("%d calls", len(h.calls))
	}
}
