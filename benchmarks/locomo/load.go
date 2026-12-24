// Loading: the sessions of a conversation go in one after the other, in the order in which they took place. Each is
// stored, then classes and properties are proposed from all sessions so far, since a class needs more than one that
// speaks of it, then facts are read from the new one. After each the size of the ontology is written down with the
// moment argus had reached, so that questions can be asked as of that session. At the end facts are read from every
// session once more, for the classes that were not known yet when it came in.

package locomo

import (
	"context"
	"slices"
	"time"

	extractionv1 "github.com/gstamatakis95/argus-core/gen/go/argus/extraction/v1"
	registryv1 "github.com/gstamatakis95/argus-core/gen/go/argus/registry/v1"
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
	document   string    // where the session is stored
	knownAt    time.Time // asking as of this moment sees this session and none after it
}

// loader fills one argus.
type loader struct {
	p        *place
	steps    []step
	waiting  []string          // stored while there was no ontology to read them with
	elements map[string]string // the classes and properties, id to label
	last     step              // what argus knew after the second reading
}

// load stores a session, learns from it and writes down what is known then.
func (l *loader) load(ctx context.Context, s session) error {
	id, err := l.p.put(ctx, s)
	if err != nil {
		return err
	}
	st := step{Session: s.ref, Day: s.day, document: id}
	if err := l.learn(ctx, &st); err != nil {
		return err
	}
	if err := l.count(ctx, &st); err != nil {
		return err
	}
	l.steps = append(l.steps, st)
	return nil
}

// again reads facts from every session with the ontology as it is at the end.
func (l *loader) again(ctx context.Context) error {
	if len(l.elements) == 0 {
		return nil
	}
	r, err := l.p.populate(ctx, l.documents())
	if err != nil {
		return err
	}
	l.last = step{Session: "all, read again", Day: l.steps[len(l.steps)-1].Day}
	l.last.ran(r)
	return l.count(ctx, &l.last)
}

// documents are the sessions loaded so far.
func (l *loader) documents() []string {
	out := make([]string, len(l.steps))
	for i, s := range l.steps {
		out[i] = s.document
	}
	return out
}

// count writes down what is known now.
func (l *loader) count(ctx context.Context, st *step) error {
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
	l.elements = is
	return nil
}

// learn proposes classes and reads facts. While there is no class to read with, sessions wait for the first.
func (l *loader) learn(ctx context.Context, st *step) error {
	l.waiting = append(l.waiting, st.document)
	r, err := l.p.discover(ctx, append(l.documents(), st.document))
	if err != nil {
		return err
	}
	st.ran(r)
	o, err := l.p.ontology(ctx)
	if err != nil || len(o.GetClasses()) == 0 {
		return err
	}
	if r, err = l.p.populate(ctx, l.waiting); err != nil {
		return err
	}
	st.ran(r)
	l.waiting = nil
	return nil
}

// ran adds a finished run to a step.
func (s *step) ran(r *extractionv1.Run) {
	s.CostUSD += r.GetSpendUsd()
	s.knownAt = r.GetFinishedAt().AsTime()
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
