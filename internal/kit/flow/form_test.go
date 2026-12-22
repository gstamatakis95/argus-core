// Tests of forms: files that a form can show come back the same, and all others are left to the text.

package flow

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// TestFormFiles reads every example of this package and of the rules service as a form.
func TestFormFiles(t *testing.T) {
	files, _ := filepath.Glob("../../rules/examples/*.yaml")
	mine, _ := filepath.Glob("testdata/*.yaml")
	shown := []string{}
	for _, f := range slices.Concat(files, mine) {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		form := ReadForm(string(b))
		if form == nil {
			continue
		}
		shown = append(shown, filepath.Base(f))
		again, err := WriteForm(*form)
		if err != nil || !reflect.DeepEqual(ReadForm(again), form) {
			t.Errorf("%s: %v\n%s", f, err, again)
		}
	}
	if len(files) != 4 || !slices.Equal(shown[:4], []string{"1-ownership.yaml", "2-conflict.yaml", "3-contract.yaml",
		"4-nobody.yaml"}) {
		t.Errorf("the examples to start from do not all fit the form: %v", shown)
	}
}

// TestWriteForm writes a form with everything in it, and the file is right.
func TestWriteForm(t *testing.T) {
	f := Form{Name: "new-owner", Title: "New owner: told", Kinds: []string{EntityAdded, Replaced, Added},
		Class: "Service", When: " .subject.name != \"x\" ", Steps: []FormStep{{Name: "pause", Wait: "PT5M"},
			{Name: "look", Tool: "ask-model:1.0.0@default", Keep: "look", With: map[string]any{"question": "Why?"}},
			{Name: "ticket", Tool: RemoteTool("https://mcp.example.com/", "create"), If: ".look.unsure",
				With: map[string]any{"title": "${ .subject.name }", "urgent": true, "level": 2}}}}
	src, err := WriteForm(f)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"title: 'New owner: told'", "type: argus.(fact.added|fact.replaced|entity.added)",
		"data: ${ .subject.name != \"x\" }", "endpoint: https://mcp.example.com", "if: ${ .look.unsure }",
		"wait: PT5M", "level: 2", "urgent: true"} {
		if !strings.Contains(src, want) {
			t.Errorf("no %s in\n%s", want, src)
		}
	}
	got := ReadForm(src)
	if got == nil || got.Class != "Service" || !slices.Equal(got.Kinds, []string{Added, Replaced, EntityAdded}) ||
		got.Steps[2].Tool != f.Steps[2].Tool || got.Steps[1].Keep != "look" || got.When != `.subject.name != "x"` {
		t.Errorf("%+v", got)
	}
}

// TestNoForm leaves files alone that say more than a form can show, or that are not right.
func TestNoForm(t *testing.T) {
	src := read(t, "1-ownership")
	at := strings.Index(src, "do:")
	for name, s := range map[string]string{
		"a comment":       strings.Replace(src, "schedule:", "# why\nschedule:", 1),
		"another step":    src[:at] + "do:\n  - a: { set: { x: 1 } }\n",
		"a nested value":  src[:at] + "do:\n  - a: { call: 'log:1.0.0@default', with: { text: { a: 1 } } }\n",
		"an own output":   src[:at] + "do:\n  - a: { call: 'log:1.0.0@default', output: { as: '${ .x }' } }\n",
		"another way out": src[:at] + "do:\n  - a: { wait: PT5M, then: end }\n",
		"a wait in parts": src[:at] + "do:\n  - a: { wait: { days: 1 } }\n",
		"another input":   strings.Replace(src, ".[0] }", ".[0].subject }", 1),
		"no YAML":         "do: [",
	} {
		if f := ReadForm(s); f != nil {
			t.Errorf("%s: %+v", name, f)
		}
	}
}
