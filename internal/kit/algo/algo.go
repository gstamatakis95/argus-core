// Package algo is where the algorithms that find and maintain the ontology and its facts are registered, so that one
// can be swapped for another, or run with other parameters, by name. Each step of the work is a Stage: one Go
// interface, the input it is built from, and the algorithms that implement it. The domain that owns a step declares
// its stage and its own algorithms. An experiment adds one with Register and is then picked in the settings, in
// argus.yaml or by a benchmark, with no change to the code that runs the step.
package algo

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
)

// Info describes one registered algorithm: its stage, name, what it does and its parameters with their defaults.
type Info struct {
	Stage string `json:"stage"`
	Name  string `json:"name"`
	Label
	Doc     string         `json:"doc"`
	Default bool           `json:"default"`
	Params  map[string]any `json:"params"`
}

// Label is how an algorithm is shown to people: its title, the name when it has none, and whether it is still on trial.
type Label struct {
	Title        string `json:"title"`
	Experimental bool   `json:"experimental"`
}

// listed is what the catalogue knows of a stage, whatever its types are.
type listed interface {
	infos() []Info
	check(Spec) error
	checkAlone(spec Spec, older string) error
}

// checked is implemented by a parameter struct that can tell values it cannot work with. They are refused wherever
// parameters are read, so also when the settings are saved and at the start.
type checked interface {
	Check() error
}

var (
	catalogueMu sync.RWMutex
	catalogue   = map[string]listed{}
)

// Stage is one step of the work with its algorithms: D is what an algorithm is built from, A is the interface it
// implements.
type Stage[D, A any] struct {
	name, standard string
	mu             sync.RWMutex
	by             map[string]entry[D, A]
}

// entry is one registered algorithm.
type entry[D, A any] struct {
	doc      string
	label    Label
	defaults any
	build    func(d D, under, over map[string]any) (A, error)
	check    func(over map[string]any) error
}

// NewStage declares a stage and names the algorithm it runs when none is chosen. A stage is declared once, in a
// package variable, and declaring the same name twice panics.
func NewStage[D, A any](name, standard string) *Stage[D, A] {
	s := &Stage[D, A]{name: name, standard: standard, by: map[string]entry[D, A]{}}
	catalogueMu.Lock()
	defer catalogueMu.Unlock()
	if _, ok := catalogue[name]; ok {
		panic("algo: stage " + name + " is declared twice")
	}
	catalogue[name] = s
	return s
}

// Register adds an algorithm to a stage. C is a struct with the algorithm's parameters: the json tags are their
// names and defaults holds their values. When C is Checked, values it refuses are an error. Registering a name twice
// panics.
func Register[D, A, C any](s *Stage[D, A], name, doc string, defaults C, build func(D, C) (A, error),
	label ...Label) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.by[name]; ok {
		panic("algo: " + s.name + " " + name + " is registered twice")
	}
	params := func(under, over map[string]any) (C, error) {
		c := defaults
		if err := fill(&c, under, false); err != nil {
			return c, err
		}
		if err := fill(&c, over, true); err != nil {
			return c, err
		}
		if v, ok := any(c).(checked); ok {
			return c, v.Check()
		}
		return c, nil
	}
	shown := Label{Title: name}
	if len(label) > 0 {
		shown = label[0]
	}
	s.by[name] = entry[D, A]{doc: doc, label: shown, defaults: defaults,
		build: func(d D, under, over map[string]any) (A, error) {
			c, err := params(under, over)
			if err != nil {
				var none A
				return none, s.wrong(name, err)
			}
			return build(d, c)
		},
		check: func(over map[string]any) error {
			if _, err := params(nil, over); err != nil {
				return s.wrong(name, err)
			}
			return nil
		}}
}

// wrong words an error about an algorithm's parameters.
func (s *Stage[D, A]) wrong(name string, err error) error {
	return fmt.Errorf("algorithm %s=%s: %w", s.name, name, err)
}

// fill sets the named parameters on c. With strict, a parameter c does not have is an error.
func fill(c any, params map[string]any, strict bool) error {
	if len(params) == 0 {
		return nil
	}
	b, err := json.Marshal(params)
	if err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	if strict {
		d.DisallowUnknownFields()
	}
	return d.Decode(c)
}

// Name is the stage's name.
func (s *Stage[D, A]) Name() string { return s.name }

// Build makes the chosen algorithm, or the standard one when spec names none. under holds values the caller already
// has for parameters, such as older settings: they come before the algorithm's defaults, after the ones in spec, and
// those the algorithm does not know are skipped.
func (s *Stage[D, A]) Build(d D, spec Spec, under map[string]any) (A, error) {
	e, err := s.find(spec.Name)
	if err != nil {
		var none A
		return none, err
	}
	return e.build(d, under, spec.Params)
}

// Known is the registered name behind a choice: the standard one for an empty name, and "unknown" for a name that
// nobody registered. So what it returns is one of a few words, fit for a metric.
func (s *Stage[D, A]) Known(name string) string {
	if name == "" {
		name = s.standard
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, ok := s.by[name]; !ok {
		return "unknown"
	}
	return name
}

// find looks an algorithm up, the standard one for an empty name.
func (s *Stage[D, A]) find(name string) (entry[D, A], error) {
	if name == "" {
		name = s.standard
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.by[name]
	if !ok {
		return e, fmt.Errorf("unknown algorithm %s=%s (known: %s)", s.name, name,
			strings.Join(slices.Sorted(maps.Keys(s.by)), ", "))
	}
	return e, nil
}

// check tells whether a spec names a known algorithm with known parameters. A spec with parameters and no name may
// be meant for whichever algorithm another settings layer names, so it passes when any of them takes it.
func (s *Stage[D, A]) check(spec Spec) error {
	e, err := s.find(spec.Name)
	if err != nil {
		return err
	}
	first := e.check(spec.Params)
	if first == nil || spec.Name != "" {
		return first
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, other := range s.by {
		if other.check(spec.Params) == nil {
			return nil
		}
	}
	return first
}

// checkAlone is check for a spec that no other layer adds a name to. Without a name its parameters must fit the
// algorithm an older setting picks, or the standard one when that setting is empty or names none of the stage's.
func (s *Stage[D, A]) checkAlone(spec Spec, older string) error {
	if spec.Name == "" {
		if _, err := s.find(older); err == nil {
			spec.Name = older
		}
	}
	e, err := s.find(spec.Name)
	if err != nil {
		return err
	}
	return e.check(spec.Params)
}

// Algorithms describes what is registered for the stage, the standard one first.
func (s *Stage[D, A]) Algorithms() []Info { return s.infos() }

// infos lists the stage's algorithms, the standard one first and the others by name.
func (s *Stage[D, A]) infos() []Info {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Info
	for _, name := range slices.Sorted(maps.Keys(s.by)) {
		e := s.by[name]
		i := Info{Stage: s.name, Name: name, Label: e.label, Doc: e.doc, Default: name == s.standard,
			Params: ParamsOf(e.defaults)}
		if i.Default {
			out = slices.Insert(out, 0, i)
			continue
		}
		out = append(out, i)
	}
	return out
}

// ParamsOf turns a parameter struct into the map form Build and Spec take.
func ParamsOf(c any) map[string]any {
	b, err := json.Marshal(c)
	if err != nil {
		panic(err)
	}
	out := map[string]any{}
	if err := json.Unmarshal(b, &out); err != nil {
		panic(err)
	}
	return out
}

// List describes every algorithm of every stage linked into the program, by stage.
func List() []Info {
	catalogueMu.RLock()
	defer catalogueMu.RUnlock()
	var out []Info
	for _, name := range slices.Sorted(maps.Keys(catalogue)) {
		out = append(out, catalogue[name].infos()...)
	}
	return out
}

// Stages names every stage linked into the program.
func Stages() []string {
	catalogueMu.RLock()
	defer catalogueMu.RUnlock()
	return slices.Sorted(maps.Keys(catalogue))
}

// Choices: which algorithm each stage runs and with which parameters, their text form and their checks.

// Spec names an algorithm and sets some of its parameters. An empty name is the stage's standard algorithm, and
// parameters left out keep their defaults.
type Spec struct {
	Name   string         `json:"name,omitempty"`
	Params map[string]any `json:"params,omitempty"`
}

// Choices is a spec per stage. Stages left out run their standard algorithm.
type Choices map[string]Spec

// Check reports every stage, algorithm and parameter in the choices that does not exist, joined.
func (c Choices) Check() error {
	return c.each(func(s listed, _ string, spec Spec) error { return s.check(spec) })
}

// CheckAlone is Check for choices that no other settings layer completes. Parameters without an algorithm's name must
// fit the one that then runs: the one older names for the stage, or else the standard one.
func (c Choices) CheckAlone(older map[string]string) error {
	return c.each(func(s listed, stage string, spec Spec) error { return s.checkAlone(spec, older[stage]) })
}

// each runs a check on every stage's spec and joins the errors, with one for every stage that does not exist.
func (c Choices) each(check func(s listed, stage string, spec Spec) error) error {
	var errs []error
	for _, stage := range slices.Sorted(maps.Keys(c)) {
		catalogueMu.RLock()
		s, ok := catalogue[stage]
		catalogueMu.RUnlock()
		if !ok {
			errs = append(errs, fmt.Errorf("unknown stage %q (known: %s)", stage, strings.Join(Stages(), ", ")))
			continue
		}
		errs = append(errs, check(s, stage, c[stage]))
	}
	return errors.Join(errs...)
}

// String is the text form Parse reads, sorted, so equal choices have equal text.
func (c Choices) String() string {
	var out []string
	for _, stage := range slices.Sorted(maps.Keys(c)) {
		spec := c[stage]
		var params []string
		for _, k := range slices.Sorted(maps.Keys(spec.Params)) {
			params = append(params, k+"="+wordOf(spec.Params[k]))
		}
		text := stage + "=" + spec.Name
		if len(params) > 0 {
			text += ":" + strings.Join(params, ",")
		}
		out = append(out, text)
	}
	return strings.Join(out, ",")
}

// wordOf writes a parameter value so that valueOf reads the same back. Text that would read as something else, or that
// holds a separator, is put in quotes.
func wordOf(v any) string {
	if s, ok := v.(string); ok && valueOf(s) == any(s) && !strings.ContainsAny(s, `,:="`) && strings.TrimSpace(s) == s {
		return s
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// Parse reads choices such as "reader=heuristic,resolution=weighted:merge_name=0.9,suggest=0.5" and checks them. The
// parameters follow the algorithm after a colon, and "resolution=:merge_name=0.9" sets one on the standard algorithm.
// A value in JSON quotes is text whatever it holds, as in word="a,b".
func Parse(text string) (Choices, error) {
	out := Choices{}
	stages := Stages()
	last := ""
	for _, part := range parts(text) {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		key, val, ok := strings.Cut(part, "=")
		if !ok {
			return nil, fmt.Errorf("algorithms: %q is not stage=algorithm or parameter=value", part)
		}
		if slices.Contains(stages, key) {
			if _, twice := out[key]; twice {
				return nil, fmt.Errorf("algorithms: stage %s is set twice", key)
			}
			last = key
			name, param, more := strings.Cut(val, ":")
			out[key] = Spec{Name: name, Params: map[string]any{}}
			if !more {
				continue
			}
			if key, val, ok = strings.Cut(param, "="); !ok {
				return nil, fmt.Errorf("algorithms: %q is not parameter=value", param)
			}
		}
		if last == "" {
			return nil, fmt.Errorf("algorithms: unknown stage %q (known: %s)", key, strings.Join(stages, ", "))
		}
		for k := range out[last].Params {
			if strings.EqualFold(k, key) {
				return nil, fmt.Errorf("algorithms: parameter %s of %s is set twice", key, last)
			}
		}
		out[last].Params[key] = valueOf(val)
	}
	return out, out.Check()
}

// parts splits choices at the commas, apart from those inside a value written as JSON text, a list or an object.
func parts(text string) []string {
	var out []string
	from := 0
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case '=':
			i += jsonLen(text[i+1:])
		case ',':
			out = append(out, text[from:i])
			from = i + 1
		}
	}
	return append(out, text[from:])
}

// jsonLen is the length of the JSON text, list or object that s starts with, 0 when it starts with none.
func jsonLen(s string) int {
	if s == "" || !strings.ContainsRune(`"[{`, rune(s[0])) {
		return 0
	}
	d := json.NewDecoder(strings.NewReader(s))
	var v any
	if d.Decode(&v) != nil {
		return 0
	}
	return int(d.InputOffset())
}

// valueOf reads a parameter value: a number, true, false, text in quotes or else the text itself.
func valueOf(s string) any {
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil || v == nil {
		return s
	}
	return v
}
