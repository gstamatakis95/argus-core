// Tests of the registry: how parameters are layered, what is refused, and that the text form reads back.

package algo

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// greeter is the interface of the test stage.
type greeter interface{ Greet() string }

// polite greets with a word, some times over.
type polite struct {
	Word  string  `json:"word"`
	Times int     `json:"times"`
	Pitch float64 `json:"pitch"`
	who   string
}

// Check refuses a greeting said less than never.
func (p polite) Check() error {
	if p.Times < 0 {
		return errors.New("times must be 0 or more")
	}
	return nil
}

// Greet returns the greeting.
func (p polite) Greet() string { return strings.Repeat(p.Word+" ", p.Times) + p.who }

// rude says nothing but a name.
type rude string

// Greet returns the name.
func (r rude) Greet() string { return string(r) }

var greetings = NewStage[string, greeter]("test_greeting", "polite")

// init registers the test algorithms.
func init() {
	Register(greetings, "polite", "Says a word first.", polite{Word: "hello", Times: 1, Pitch: 0.5},
		func(who string, p polite) (greeter, error) {
			p.who = who
			return p, nil
		})
	Register(greetings, "rude", "Says the name alone.", struct {
		Loud bool `json:"loud"`
	}{}, func(who string, p struct {
		Loud bool `json:"loud"`
	}) (greeter, error) {
		if p.Loud {
			who = strings.ToUpper(who)
		}
		return rude(who), nil
	})
}

// TestBuildLayers checks the order of the values of a parameter: defaults, then the caller's, then the spec's.
func TestBuildLayers(t *testing.T) {
	under := map[string]any{"word": "good day", "times": 2, "unknown_here": 1}
	for want, spec := range map[string]Spec{
		"good day good day Ann": {},
		"hi hi Ann":             {Name: "polite", Params: map[string]any{"word": "hi"}},
		"good day Ann":          {Params: map[string]any{"times": 1.0}},
		"ANN":                   {Name: "rude", Params: map[string]any{"loud": true}},
	} {
		g, err := greetings.Build("Ann", spec, under)
		if err != nil {
			t.Fatal(err)
		}
		if g.Greet() != want {
			t.Errorf("%v greets %q, want %q", spec, g.Greet(), want)
		}
	}
	if g, _ := greetings.Build("Ann", Spec{}, nil); g.Greet() != "hello Ann" {
		t.Errorf("the defaults were changed by an earlier build: %q", g.Greet())
	}
}

// TestRefused checks that a wrong stage, name, parameter or value is an error that names it.
func TestRefused(t *testing.T) {
	for text, want := range map[string]string{
		"nope=x":                           `unknown stage "nope"`,
		"test_greeting=kind":               "known: polite, rude",
		"test_greeting=polite:loud=true":   `unknown field "loud"`,
		"test_greeting=polite:times=many":  "times",
		"test_greeting=polite:times=1.5":   "times",
		"test_greeting=rude,test_greeting": "not stage=algorithm",
		"test_greeting=rude:loud":          "not parameter=value",
		"test_greeting=a,test_greeting=b":  "set twice",
		"times=2":                          "unknown stage",
		"test_greeting=polite:times=-1":    "0 or more",
		"test_greeting=:times=1,times=3":   "set twice",
		"test_greeting=:word=a,Word=b":     "set twice",
	} {
		if _, err := Parse(text); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want an error with %s", text, err, want)
		}
	}
	if _, err := greetings.Build("Ann", Spec{Name: "rude", Params: map[string]any{"word": "x"}}, nil); err == nil {
		t.Error("a parameter of another algorithm was accepted")
	}
	if err := (Choices{"test_greeting": {Params: map[string]any{"loud": true}}}).Check(); err != nil {
		t.Errorf("parameters without a name may be meant for any algorithm: %v", err)
	}
}

// TestTextForm checks that the text form is sorted and reads back as the same choices.
func TestTextForm(t *testing.T) {
	c, err := Parse(" test_greeting=polite:word=hey, times=3,pitch=0.25 ")
	if err != nil {
		t.Fatal(err)
	}
	const want = "test_greeting=polite:pitch=0.25,times=3,word=hey"
	if c.String() != want {
		t.Fatalf("text %s, want %s", c, want)
	}
	again, err := Parse(c.String())
	if err != nil || !reflect.DeepEqual(c, again) {
		t.Fatalf("%v read back as %v (%v)", c, again, err)
	}
	if c, err := Parse(""); err != nil || c.String() != "" {
		t.Fatalf("no choices: %v %v", c, err)
	}
}

// TestTextValuesReadBack checks that text which looks like something else, or holds a separator, survives.
func TestTextValuesReadBack(t *testing.T) {
	for _, word := range []string{"123", "true", "null", "", "a,b", "a:b=c", ` "x" `, `say "hi"`, "[1", "[1,2]",
		`"open`, `\`, "é, ü"} {
		c := Choices{"test_greeting": {Name: "polite", Params: map[string]any{"word": word, "times": 2.0}}}
		again, err := Parse(c.String())
		if err != nil || !reflect.DeepEqual(c, again) {
			t.Errorf("%q: %s read back as %v (%v)", word, c, again, err)
		}
	}
}

// TestCheckAlone checks that parameters without a name must fit the algorithm that runs when nothing else names one.
func TestCheckAlone(t *testing.T) {
	loud := Choices{"test_greeting": {Params: map[string]any{"loud": true}}}
	if err := loud.CheckAlone(nil); err == nil || !strings.Contains(err.Error(), "loud") {
		t.Errorf("the standard algorithm has no such parameter: %v", err)
	}
	if err := loud.CheckAlone(map[string]string{"test_greeting": "rude"}); err != nil {
		t.Errorf("an older setting picks the algorithm that has it: %v", err)
	}
	if err := loud.CheckAlone(map[string]string{"test_greeting": "off"}); err == nil {
		t.Error("a setting that names no algorithm leaves the standard one")
	}
	named := Choices{"test_greeting": {Name: "rude", Params: map[string]any{"loud": true}}}
	if err := named.CheckAlone(nil); err != nil {
		t.Error(err)
	}
}

// TestList checks that the standard algorithm comes first, with its parameters.
func TestList(t *testing.T) {
	l := List()
	if len(l) != 2 || l[0].Name != "polite" || !l[0].Default || l[1].Default {
		t.Fatalf("listed %v", l)
	}
	if !reflect.DeepEqual(l[0].Params, map[string]any{"word": "hello", "times": 1.0, "pitch": 0.5}) {
		t.Fatalf("parameters %v", l[0].Params)
	}
}
