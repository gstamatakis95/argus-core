// Planned changes: ops that take effect in the world on a later day. An op that works today but not beside what is
// planned is refused when it is made, so the planned change wins and nothing is lost quietly when its day comes.

package registry

import (
	"context"
	"errors"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
)

// dayView is the ontology as readers will see it from a day on, until the next planned change.
type dayView struct {
	day     string
	base, o *Ontology
}

// agenda is today's view and one for each day on which something planned takes effect, in order. It is empty when
// nothing is planned.
type agenda struct {
	today string
	at    func(day string) (*state, error)
	views []*dayView
}

// agenda reads what is planned. The day of a view is a full instant, so that it compares right with the dates and
// instants of ops.
func (s *Store) agenda(ctx context.Context) (*agenda, error) {
	at := func(day string) (*state, error) { return s.stateAt(ctx, noLimit, day) }
	a := &agenda{today: bitemporal.Today(), at: at}
	st, err := a.at(a.today)
	if err != nil || st.to == "" {
		return a, err
	}
	for day := a.today; ; day = instant(st.to) {
		if st, err = a.at(day); err != nil {
			return nil, err
		}
		a.views = append(a.views, &dayView{day: day, base: st.o, o: st.o.Copy()})
		if st.to == "" {
			return a, nil
		}
	}
}

// include adds the view of a day, and today's when it is the first, with the ops applied so far.
func (a *agenda) include(day string, applied []Op, author string) error {
	for _, d := range []string{a.today, instant(day)} {
		if slices.ContainsFunc(a.views, func(v *dayView) bool { return v.day == d }) {
			continue
		}
		st, err := a.at(d)
		if err != nil {
			return err
		}
		v := &dayView{day: d, base: st.o}
		v.rebuild(applied, author)
		a.views = append(a.views, v)
	}
	slices.SortFunc(a.views, func(x, y *dayView) int {
		if x.day < y.day {
			return -1
		}
		return 1
	})
	return nil
}

// rebuild makes the view again from what is stored and the ops applied since, as folding the log will.
func (v *dayView) rebuild(applied []Op, author string) {
	v.o = v.base.Copy()
	for _, op := range applied {
		if str(op, "effective") <= v.day {
			_, _ = v.o.Apply(op, author)
		}
	}
}

// admit applies to every view an op that works today. It is refused when it works in some view but no longer in a
// later one, or in none. An op that has to wait for something planned, and works from then on, is fine.
func (a *agenda) admit(op Op, applied []Op, author string) error {
	eff := str(op, "effective")
	if eff > a.today {
		if err := a.include(eff, applied, author); err != nil {
			return err
		}
	}
	works := len(a.views) == 0
	var clash error
	for _, v := range a.views {
		if eff > v.day {
			continue
		}
		_, err := v.o.Apply(op, author)
		_, refused := errors.AsType[*OpError](err)
		switch {
		case err == nil:
			works, clash = true, nil
		case !refused:
			return err
		case works || clash == nil:
			clash = opErr("planned", "clashes with a change planned for %s: %s", bitemporal.Day(v.day), err)
		}
		if err != nil && works {
			break
		}
	}
	if clash == nil {
		return nil
	}
	for _, v := range a.views {
		v.rebuild(applied, author)
	}
	return clash
}
