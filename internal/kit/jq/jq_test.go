// Tests of the checked jq: what it gives, the mistakes it finds and what it refuses.

package jq

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"
)

// thing is the type of an entity in the tests.
func thing(class string) *Type {
	return Record(map[string]*Type{"id": {Kind: String, Of: class}, "name": StringType,
		"classes": List(OneOf("Person", "Service", "Team"))})
}

// change is the type of a change in the tests.
func change() *Type {
	return Record(map[string]*Type{"subject": thing("Service"), "seats": NumberType, "tier": OneOf("critical", "low"),
		"note": StringType.Optional(), "before": Record(map[string]*Type{"value": thing("Person")}),
		"tags": List(StringType), "ends": StringType})
}

// value is a change in the tests.
var value = map[string]any{"subject": map[string]any{"id": "s1", "name": "Billing", "classes": []string{"Service"}},
	"seats": int64(12), "tier": "critical", "note": nil, "tags": []string{"b", "a"}, "ends": "2026-12-31T00:00:00Z",
	"before": map[string]any{"value": map[string]any{"id": "p1", "name": "George", "classes": []any{"Person"}}}}

// now is the clock of the tests.
var now = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// TestRun evaluates expressions that are right.
func TestRun(t *testing.T) {
	for src, want := range map[string]any{
		`.subject.name`:                                                  "Billing",
		`.seats < 20 * 0.8`:                                              true,
		`.before.value.classes | index("Person")`:                        0,
		`.before.value.classes | index("Team") == null`:                  true,
		`"\(.subject.name) has \(.seats)"`:                               "Billing has 12",
		`.note // "none"`:                                                "none",
		`[(.ends | fromdateiso8601) - 7 * 86400 - now | floor, 0] | max`: 23.0 * 86400,
		`{tier} + {n: 1}`:                                                map[string]any{"tier": "critical", "n": 1},
		`$context.x + 1`:                                                 3,
		`.tags | sort | join(", ")`:                                      "a, b",
		`if .tier == "low" then 1 else 2 end`:                            2,
		`.tags | map(select(. != "a"))`:                                  []any{"b"},
		`.tags | any(startswith("a"))`:                                   true,
		`.subject.name | test("^B")`:                                     true,
		`.tags[0]`:                                                       "b",
	} {
		e, err := Compile(src, change(), Vars{"$context": Record(map[string]*Type{"x": NumberType})})
		if err != nil {
			t.Errorf("%s: %v", src, err)
			continue
		}
		got, err := e.Run(context.Background(), value, map[string]any{"$context": map[string]any{"x": 2}}, now)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v (%T) %v, want %v", src, got, got, err, want)
		}
	}
}

// TestMistakes refuses expressions with a mistake, and says what it is.
func TestMistakes(t *testing.T) {
	for src, want := range map[string]string{
		`.subjct.name`:                           "did you mean .subject",
		`.before.value.classes | index("Persn")`: `did you mean "Person"`,
		`.tier == "critcal"`:                     `did you mean "critical"`,
		`.tier == 3`:                             "never equal",
		`.seats < "20"`:                          "cannot be compared",
		`.note < "b"`:                            "may be missing",
		`"note: \(.note)"`:                       "may be missing",
		`"\(.subject)"`:                          "name one of its fields",
		`.seats.name`:                            "cannot be read from a number",
		`.tags | lengt`:                          "did you mean length",
		`$contxt.x`:                              "did you mean $context",
		`$context.y`:                             "there is no field .y",
		`.subject.name | test("(")`:              "missing closing",
		`.seats + "a"`:                           "cannot be added",
		`.seats |`:                               "not a valid jq expression",
		`.tags | map(.name)`:                     "cannot be read from a text",
		`.seats, .tier`:                          "comma",
	} {
		refused(t, src, want)
	}
}

// refused fails the test unless an expression is refused with a message.
func refused(t *testing.T, src, want string) {
	t.Helper()
	_, err := Compile(src, change(), Vars{"$context": Record(map[string]*Type{"x": NumberType})})
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s: %v, want %q", src, err, want)
	}
}

// TestLeftOut refuses what could run for long or read something else.
func TestLeftOut(t *testing.T) {
	for _, src := range []string{`def f: f; f`, `repeat(.)`, `[range(1000000000)]`, `env`, `$ENV`, `input`, `..`,
		`recurse`, `reduce .tags[] as $x (0; . + 1)`, `foreach .tags[] as $x (0; . + 1)`, `.tags as $x | $x`,
		`.seats = 1`,
		`try error("x")`, `.subject?`, `label $f | break $f`, `@base64`, `until(false; .)`, `limit(3; .tags[])`,
		`import "a" as a; .`, `.subject["na" + "me"]`, `getpath(["subject"])`, `error`, `halt`, `debug`, `now | . + `} {
		refused(t, src, "")
	}
	refused(t, "."+strings.Repeat(" | [., .]", 13), "too many times")
	refused(t, strings.Repeat(" ", 3000)+".", "characters long")
}

// TestUnion joins what is known on two paths.
func TestUnion(t *testing.T) {
	u := Union(Record(map[string]*Type{"a": NumberType, "b": OneOf("x")}),
		Record(map[string]*Type{"a": NumberType, "b": OneOf("y"), "c": StringType}))
	want := Record(map[string]*Type{"a": NumberType, "b": OneOf("x", "y"), "c": StringType.Optional()})
	if !u.Equal(want) {
		t.Errorf("%+v", u)
	}
	if Union(NumberType, StringType).Kind != Any || !Union(NullType, NumberType).Maybe {
		t.Error("kinds")
	}
}
