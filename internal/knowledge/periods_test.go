// Facts that follow the periods of their sources, against a plain model of what should hold when.

package knowledge

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// source stores a document with a period.
func (e *env) source(id, date string, p documents.Period) {
	e.docs.Put(Document{ID: id, SourceRef: id, Title: id, Date: date, Period: p})
}

// timed tells knowledge that the period of a document changed.
func (e *env) timed(id, date string, p documents.Period) {
	e.t.Helper()
	e.source(id, date, p)
	must(e.k.SourceTimed(e.ctx, []string{id}, id, "agent", "test"))
}

// say writes what a document says, as population does.
func (e *env) say(doc, s, p, o, status string) string {
	e.t.Helper()
	d := must(e.docs.Documents(e.ctx, []string{doc}))[doc]
	f := FactIn{SubjectID: e.ids[s], PropertyID: p, ObjectID: e.ids[o], AssertionStatus: status, ValidFrom: d.Start(),
		Confidence: 0.9, Evidence: []Span{{DocID: doc, End: 5, Quote: doc, Dated: true}}}
	if d.Period.Set() {
		f.Source = &d
	}
	return must(e.k.WriteFact(e.ctx, f, WriteStats{}))
}

// held lists when a believed statement holds, joined and in order.
func (e *env) held(s, p, o, status string) []bitemporal.Interval {
	e.t.Helper()
	var out []bitemporal.Interval
	for _, a := range e.all(Assertions) {
		st := store.Str(a, "status")
		if (st == "committed" || st == "superseded") && store.Str(a, "subject_id") == e.ids[s] &&
			store.Str(a, "property_id") == p && store.Str(a, "object_id") == e.ids[o] &&
			store.Str(a, "assertion_status") == status {
			out = append(out, bitemporal.Interval{From: store.Str(a, "valid_from"), To: store.Str(a, "valid_to")})
		}
	}
	return bitemporal.Coalesce(out)
}

// acme is an environment with an account, features and plans.
func acme(t *testing.T) *env {
	e := newEnv(t, nil)
	e.entity("Acme", "c_acc")
	for _, f := range []string{"Export", "Search"} {
		e.entity(f, "c_feature")
	}
	for _, p := range []string{"Summit", "Launch", "Scale"} {
		e.entity(p, "c_plan")
	}
	return e
}

// want compares when a statement holds.
func (e *env) want(what, s, p, o, status string, want ...bitemporal.Interval) {
	e.t.Helper()
	if got := e.held(s, p, o, status); !slices.Equal(got, want) {
		e.t.Errorf("%s: %s %s holds %v, want %v", what, s, o, got, want)
	}
}

// jan is a day of January 2024.
func jan(n int) string { return fmt.Sprintf("2024-01-%02d", n) }

// TestAFactHoldsAsLongAsASourceSaysSo makes random documents about one fact and random changes of their periods. After
// each, the fact holds on exactly the days on which one of the documents does.
func TestAFactHoldsAsLongAsASourceSaysSo(t *testing.T) {
	for seed := range uint64(25) {
		e, r := acme(t), rand.New(rand.NewPCG(seed, 7))
		period := func(start int) documents.Period {
			p := documents.Period{Void: r.IntN(5) == 0}
			if r.IntN(2) == 0 {
				p.To = jan(start + 1 + r.IntN(6))
			}
			if r.IntN(3) == 0 {
				p.Ended = jan(max(1, start-1+r.IntN(6)))
			}
			return p
		}
		docs := map[string]Document{}
		check := func(step string) {
			var want []bitemporal.Interval
			for _, d := range docs {
				if to := d.Period.Until(); !d.Never() {
					want = append(want, bitemporal.Interval{From: d.Start(), To: to})
				}
			}
			e.want(fmt.Sprintf("seed %d, %s", seed, step), "Acme", "p_uses", "Export", "asserted",
				bitemporal.Coalesce(want)...)
		}
		for i := range 5 {
			id, start := fmt.Sprintf("d%d", i), 1+r.IntN(20)
			docs[id] = Document{ID: id, Date: jan(start), Period: period(start)}
			e.source(id, jan(start), docs[id].Period)
			e.say(id, "Acme", "p_uses", "Export", "asserted")
			check("written " + id)
		}
		for i := range 8 {
			id := fmt.Sprintf("d%d", r.IntN(5))
			d, start := docs[id], 0
			must(fmt.Sscanf(d.Date, "2024-01-%d", &start))
			d.Period = period(start)
			docs[id] = d
			e.timed(id, d.Date, d.Period)
			check(fmt.Sprintf("change %d, %s is %+v", i, id, d.Period))
		}
		if t.Failed() {
			return
		}
	}
}

// TestAPlanFollowsItsTimeline checks a single-valued property: a cancelled value gives the time back to the one before
// it, and an entry that is over ends its value.
func TestAPlanFollowsItsTimeline(t *testing.T) {
	e := acme(t)
	iv := func(from, to string) bitemporal.Interval { return bitemporal.Interval{From: from, To: to} }
	plan := func(what, plan string, want ...bitemporal.Interval) {
		t.Helper()
		e.want(what, "Acme", "p_sub", plan, "asserted", want...)
	}
	e.source("a", jan(1), documents.Period{})
	e.source("b", jan(5), documents.Period{To: jan(20)})
	e.source("c", jan(10), documents.Period{})
	e.say("a", "Acme", "p_sub", "Summit", "asserted")
	e.say("b", "Acme", "p_sub", "Launch", "asserted")
	plan("the next value ends the first", "Summit", iv(jan(1), jan(5)))
	plan("the entry ends its value", "Launch", iv(jan(5), jan(20)))
	e.say("c", "Acme", "p_sub", "Scale", "asserted")
	plan("a later value comes first", "Launch", iv(jan(5), jan(10)))
	e.timed("c", jan(10), documents.Period{Void: true})
	plan("taken back", "Scale")
	plan("the own end is back", "Launch", iv(jan(5), jan(20)))
	e.timed("b", jan(5), documents.Period{Void: true})
	plan("both taken back", "Launch")
	plan("the first is open again", "Summit", iv(jan(1), ""))
	e.timed("b", jan(5), documents.Period{Ended: jan(8)})
	plan("back for three days", "Launch", iv(jan(5), jan(8)))
	plan("cut again", "Summit", iv(jan(1), jan(5)))
	e.timed("c", jan(10), documents.Period{})
	plan("back too", "Scale", iv(jan(10), ""))
}

// TestADenialThatIsTakenBack checks that what a denial ended is open again once the denial's document is taken back.
func TestADenialThatIsTakenBack(t *testing.T) {
	e := acme(t)
	e.source("a", jan(1), documents.Period{To: jan(25)})
	e.source("b", jan(5), documents.Period{})
	e.say("a", "Acme", "p_uses", "Export", "asserted")
	e.say("b", "Acme", "p_uses", "Export", "negated")
	e.want("denied", "Acme", "p_uses", "Export", "asserted", bitemporal.Interval{From: jan(1), To: jan(5)})
	e.timed("b", jan(5), documents.Period{Void: true})
	e.want("denial gone", "Acme", "p_uses", "Export", "asserted", bitemporal.Interval{From: jan(1), To: jan(25)})
}

// TestAPersonsFactStays checks that a cancelled source moves nothing a person locked, and asks about it.
func TestAPersonsFactStays(t *testing.T) {
	e := acme(t)
	e.source("a", jan(1), documents.Period{})
	id := e.say("a", "Acme", "p_uses", "Export", "asserted")
	must(e.k.SetValidity(e.ctx, id, jan(2), "", "George", ""))
	e.timed("a", jan(1), documents.Period{Void: true})
	e.want("locked", "Acme", "p_uses", "Export", "asserted", bitemporal.Interval{From: jan(2)})
	if items := must(e.review.Items(e.ctx, "orphaned")); len(items) != 1 || items[0].TargetID != id {
		t.Errorf("the reviewers were asked %+v", items)
	}
}
