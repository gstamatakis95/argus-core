// Loading: the sessions of a conversation go in one after the other, in the order in which they took place, and argus
// learns from each as it does from a file that a person drops on the workbench. After each the size of the ontology is
// written down with the moment argus had reached, so that questions can be asked as of that session. The other way
// stores all sessions first and learns from them together.

package locomo

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	extractionv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/extraction/v1"
	registryv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
)

// step is what argus knew after a session.
type step struct {
	Session    string    `json:"session"`
	Day        string    `json:"day"`
	Classes    int       `json:"classes"`
	Properties int       `json:"properties"`
	Entities   int64     `json:"entities"`
	Facts      int64     `json:"facts"`
	CostUSD    float64   `json:"cost_usd"`
	added      []string  // the classes and properties that are new
	gone       []string  // and those that are no more
	knownAt    time.Time // asking as of this moment sees this session and none after it
}

// loader fills one argus.
type loader struct {
	p        *place
	log      func(step)
	docs     []string // where each session is stored
	steps    []step
	elements map[string]string // the classes and properties, id to label
}

// store stores a session, and stops the run when argus did not keep every text of it as it was published.
func (l *loader) store(ctx context.Context, s session) error {
	id, err := l.p.put(ctx, s)
	if err != nil {
		return err
	}
	l.docs = append(l.docs, id)
	body, err := l.p.body(ctx, id)
	if err != nil {
		return err
	}
	for _, text := range s.texts {
		if !strings.Contains(body, text) {
			return fmt.Errorf("%s was changed on its way in: %q is not in the document", s.ref, text)
		}
	}
	return nil
}

// inTurn loads the sessions one after the other and learns from each before the next.
func (l *loader) inTurn(ctx context.Context, all []session) error {
	for i, s := range all {
		if err := l.store(ctx, s); err != nil {
			return err
		}
		st := step{Session: s.ref, Day: s.day}
		runs, err := l.p.learn(ctx, l.docs[i])
		if err != nil {
			return err
		}
		for _, r := range runs {
			st.ran(r)
		}
		if err := l.keep(ctx, st); err != nil {
			return err
		}
	}
	return nil
}

// atOnce stores all sessions, proposes classes and properties from all of them, and then reads their facts.
func (l *loader) atOnce(ctx context.Context, all []session) error {
	for _, s := range all {
		if err := l.store(ctx, s); err != nil {
			return err
		}
	}
	st := step{Session: "all", Day: all[len(all)-1].day}
	for _, run := range []func(context.Context, []string) (*extractionv1.Run, error){l.p.discover, l.p.populate} {
		r, err := run(ctx, l.docs)
		if err != nil {
			return err
		}
		st.ran(r)
	}
	return l.keep(ctx, st)
}

// keep writes down what is known now.
func (l *loader) keep(ctx context.Context, st step) error {
	o, err := l.p.ontology(ctx)
	if err != nil {
		return err
	}
	if st.Entities, st.Facts, err = l.p.counts(ctx); err != nil {
		return err
	}
	st.Classes, st.Properties = len(o.GetClasses()), len(o.GetProperties())
	is := elements(o)
	st.added, st.gone = missing(is, l.elements), missing(l.elements, is)
	l.elements, l.steps = is, append(l.steps, st)
	l.log(st)
	return nil
}

// ran adds a finished run to a step.
func (s *step) ran(r *extractionv1.Run) {
	s.CostUSD += r.GetSpendUsd()
	if at := r.GetFinishedAt().AsTime(); at.After(s.knownAt) {
		s.knownAt = at
	}
}

// elements are the labels of the classes and properties by id.
func elements(o *registryv1.Ontology) map[string]string {
	out := map[string]string{}
	for _, c := range o.GetClasses() {
		out[c.GetId()] = c.GetLabel()
	}
	for _, p := range o.GetProperties() {
		out[p.GetId()] = p.GetLabel()
	}
	return out
}

// missing are the labels of a that b does not have by id, sorted.
func missing(a, b map[string]string) []string {
	var out []string
	for id, label := range a {
		if _, ok := b[id]; !ok {
			out = append(out, label)
		}
	}
	slices.Sort(out)
	return out
}
