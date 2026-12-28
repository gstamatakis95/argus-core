// The temporal demo: dated calls read one at a time, either now or each on the morning after it took place, so that
// what was known has a past.

package demo

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// temporalCalls are the calls of the temporal world by date, the five oldest moved to the end (found late).
func temporalCalls() ([]evals.Call, error) {
	calls, _, err := evals.BuildTemporalWorld(11, 8)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(calls, func(i, j int) bool {
		if calls[i].Date != calls[j].Date {
			return calls[i].Date < calls[j].Date
		}
		return calls[i].Ref < calls[j].Ref
	})
	late := min(5, len(calls))
	return append(calls[late:], calls[:late]...), nil
}

// seedTemporalSchema puts the saas_support gold ontology on record (evals/temporal.Run).
func (d seeder) seedTemporalSchema(ctx context.Context) error {
	reg, err := d.RegistryIn(ctx)
	if err != nil {
		return err
	}
	g, err := evals.LoadGold("saas_support", "")
	if err != nil {
		return err
	}
	return (&pipeline.World{Ctx: ctx, Reg: reg}).SeedGold(g)
}

// readCall ingests one call and runs population on it.
func (d seeder) readCall(ctx context.Context, ref, date, speaker, role, text string) error {
	g, err := d.IngestIn(ctx)
	if err != nil {
		return err
	}
	b, _ := json.Marshal(map[string]any{"id": ref, "date": date, "title": ref,
		"turns": []any{map[string]any{"speaker": speaker, "role": role, "text": text}}})
	id, err := g.Content(ctx, string(b), "transcript_json", ref, "", nil)
	if err != nil {
		return err
	}
	r, err := d.Extraction.Run(ctx, nil, "population", []string{id}, &extraction.RunParams{})
	if err == nil && store.Str(r, "status") != "done" {
		err = fmt.Errorf("population of %s: %s", ref, store.Str(r, "error"))
	}
	return err
}

// temporal reads the dated calls one at a time, seeds the team and adds people's corrections.
func (d seeder) temporal(ctx context.Context) error {
	calls, err := temporalCalls()
	if err != nil {
		return err
	}
	if err := d.seedTemporalSchema(ctx); err != nil {
		return err
	}
	for _, c := range calls {
		if err := d.readCall(ctx, c.Ref, c.Date, "Dana Agent", "agent", c.Text); err != nil {
			return err
		}
	}
	if err := d.team(ctx); err != nil {
		return err
	}
	if err := d.seedStory(ctx); err != nil {
		return err
	}
	n, err := d.versionCount(ctx)
	d.o.Log("%d dated calls read one at a time, %d versions on record", len(calls), n)
	return err
}

// morningAfter is 09:00 UTC on a day, plus days.
func morningAfter(day string, days int) time.Time {
	t, _ := time.Parse(time.DateOnly, day)
	return t.Add(9*time.Hour).AddDate(0, 0, days)
}

// backdated reads the dated calls each on the morning after it took place (evals/replay.read_dated).
func (d seeder) backdated(ctx context.Context) error {
	calls, err := temporalCalls()
	if err != nil {
		return err
	}
	first := calls[0].Date
	for _, c := range calls {
		first = min(first, c.Date)
	}
	at := morningAfter(first, -5)
	if err := d.seedTemporalSchema(store.Backdated(ctx, "replay", bitemporal.Micros(at))); err != nil {
		return err
	}
	from := at
	for _, c := range calls {
		at = maxTime(morningAfter(c.Date, 1), at.Add(time.Hour))
		cctx := store.Backdated(ctx, "replay", bitemporal.Micros(at))
		if err := d.readCall(cctx, c.Ref, c.Date, "Dana Agent", "agent", c.Text); err != nil {
			return err
		}
	}
	if err := d.team(ctx); err != nil {
		return err
	}
	n, err := d.versionCount(ctx)
	d.o.Log("%d dated calls, learned between %s and %s, with %d versions on record", len(calls),
		from.Format(time.DateOnly), at.Format(time.DateOnly), n)
	return err
}

// maxTime is the later of two times.
func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// versionCount counts the versions on record in the knowledge domain.
func (d seeder) versionCount(ctx context.Context) (int, error) {
	k, err := d.KnowledgeIn(ctx)
	if err != nil {
		return 0, err
	}
	return k.Store().Count(ctx, store.Versions, nil)
}

// seedStory adds three things on top of the temporal demo (film.seed_story): a late source that disagrees about
// a seat count, a start date moved by a steward, and the least certain link rejected.
func (d seeder) seedStory(ctx context.Context) error {
	k, err := d.KnowledgeIn(ctx)
	if err != nil {
		return err
	}
	rows, err := sortedFacts(ctx, k)
	if err != nil {
		return err
	}
	if seats := firstSeats(rows); seats != nil {
		if err := d.recount(ctx, k, seats); err != nil {
			return err
		}
		if rows, err = sortedFacts(ctx, k); err != nil {
			return err
		}
	}
	redated := ""
	if a := firstRedate(rows); a != nil {
		vf, _ := time.Parse(time.DateOnly, store.Str(a, "valid_from")[:10])
		redated = store.Str(a, "id")
		if _, err := k.SetValidity(ctx, redated, vf.AddDate(0, 0, -9).Format(time.DateOnly),
			store.Str(a, "valid_to"), "Maria Keller", "start date checked against the signed order form"); err != nil {
			return err
		}
	}
	return d.rejectDoubt(ctx, k, rows, redated)
}

// sortedFacts lists every fact by id.
func sortedFacts(ctx context.Context, k *knowledge.Knowledge) ([]store.Row, error) {
	rows, err := k.Store().Rows(ctx, knowledge.Assertions, store.Query{})
	sort.SliceStable(rows, func(i, j int) bool { return store.Str(rows[i], "id") < store.Str(rows[j], "id") })
	return rows, err
}

// valueText is a fact's normalised value, else its value, as text.
func valueText(a store.Row) string {
	if v := loose.String(a["value_norm"]); v != "" {
		return v
	}
	return loose.String(a["value"])
}

// firstSeats is the first open committed seat count with a start date and a number for a value.
func firstSeats(rows []store.Row) store.Row {
	for _, a := range rows {
		v := valueText(a)
		_, err := strconv.Atoi(v)
		if store.Str(a, "status") == "committed" && store.Str(a, "property_id") == "seatCount" &&
			store.Str(a, "valid_from") != "" && store.Str(a, "valid_to") == "" && err == nil &&
			!strings.ContainsAny(v, "+-") {
			return a
		}
	}
	return nil
}

// recount reads a late call that gives another seat count for the same day.
func (d seeder) recount(ctx context.Context, k *knowledge.Knowledge, seats store.Row) error {
	who, err := k.Entity(ctx, store.Str(seats, "subject_id"))
	if err != nil {
		return err
	}
	n, _ := strconv.Atoi(valueText(seats))
	text := fmt.Sprintf("%s has %d seats.", store.Str(who, "name"), n+35)
	return d.readCall(ctx, "tcall-recount", store.Str(seats, "valid_from")[:10], "Sam Customer", "customer", text)
}

// firstRedate is the first superseded link with a proper closed interval.
func firstRedate(rows []store.Row) store.Row {
	for _, a := range rows {
		vf, vt := store.Str(a, "valid_from"), store.Str(a, "valid_to")
		if store.Str(a, "status") == "superseded" && store.Str(a, "object_id") != "" && vf != "" && vt != "" &&
			store.Str(a, "assertion_status") == "asserted" && vf < vt {
			return a
		}
	}
	return nil
}

// leastCertain is the committed link of a many-valued property with the least confidence, other than the redated one.
func leastCertain(o *registry.Ontology, rows []store.Row, redated string) store.Row {
	var doubt store.Row
	best := 0.0
	for _, a := range rows {
		p := o.Properties[store.Str(a, "property_id")]
		if store.Str(a, "status") != "committed" || store.Str(a, "object_id") == "" ||
			store.Str(a, "assertion_status") != "asserted" || store.Str(a, "id") == redated ||
			(p != nil && p.Cardinality == "one") {
			continue
		}
		c := 1.0
		if f, ok := a["confidence"].(float64); ok {
			c = f
		}
		if doubt == nil || c < best {
			doubt, best = a, c
		}
	}
	return doubt
}

// rejectDoubt rejects the least certain committed link of a many-valued property.
func (d seeder) rejectDoubt(ctx context.Context, k *knowledge.Knowledge, rows []store.Row, redated string) error {
	reg, err := d.RegistryIn(ctx)
	if err != nil {
		return err
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return err
	}
	doubt := leastCertain(o, rows, redated)
	if doubt == nil {
		return nil
	}
	r, err := d.ReviewIn(ctx)
	if err != nil {
		return err
	}
	actx := k.Store().Acting(ctx, "human", "Tomás Ortiz", "the speaker was talking about a different account", false)
	_, err = r.Tag(actx, "fact", store.Str(doubt, "id"), "REJECTED", "Tomás Ortiz")
	return err
}
