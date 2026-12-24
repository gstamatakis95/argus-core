// Package algo is where the algorithms that find and maintain the ontology and its facts are registered, so that one
// can be swapped for another, or run with other parameters, by name. Each step of the work is a Stage: one Go
// interface, the input it is built from, and the algorithms that implement it. The domain that owns a step declares
// its stage and its own algorithms. An experiment adds one with Register and is then picked in the settings, in
// ARGUS_ALGORITHMS or by a benchmark, with no change to the code that runs the step.
package algo

import (
	"bytes"
	"encoding/json"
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
