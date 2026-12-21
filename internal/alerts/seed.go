// The demo seed: watches for the demo team, then a few new calls read through the normal pipeline, so the alerts
// screen opens with real alerts in it (a plan change, a denial of a fact someone had confirmed, a denial of one
// nobody had, a new seat count, a subscription that ends in a few days and a fact that ended). Reading a call is
// the ingest and extraction domains' work, so it comes in through the Pipeline seam.

package alerts

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/config"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
)

// DemoEnabled tells whether the demo seeds watches and alerts (ARGUS_DEMO_ALERTS, on by default).
func DemoEnabled() bool {
	return config.Bool("DEMO_ALERTS", true)
}

// DemoCall is one call the demo reads: a transcript of one agent turn.
type DemoCall struct {
	Ref, Date, Title, Speaker, Role, Text string
}

// Pipeline reads a call into the knowledge graph (ingest, then population and the knowledge passes) and accepts a
// fact on a person's word (the review domain).
type Pipeline interface {
	Read(ctx context.Context, c DemoCall) error
	Accept(ctx context.Context, factID, by string) error
}

// demo is the state of one seeding.
type demo struct {
	a    *Alerts
	l    *look
	live []store.Row
	ents []store.Row
}

// prop is the first accepted property whose label or id holds one of the words.
func (d *demo) prop(words ...string) *knowledge.Property {
	for _, p := range d.l.o.Properties() {
		if p.Status != "accepted" {
			continue
		}
		for _, w := range words {
			if strings.Contains(strings.ToLower(p.Label), w) || strings.Contains(strings.ToLower(p.ID), w) {
				return &p
			}
		}
	}
	return nil
}

// cur lists an entity's current, open-ended statements of a property.
func (d *demo) cur(eid string, p *knowledge.Property) []store.Row {
	var out []store.Row
	if p == nil {
		return nil
	}
	for _, f := range d.live {
		if store.Str(f, "subject_id") == eid && store.Str(f, "property_id") == p.ID &&
			store.Str(f, "status") == "committed" && store.Str(f, "assertion_status") == "asserted" &&
			f["valid_to"] == nil {
			out = append(out, f)
		}
	}
	return out
}

// busiest lists the active entities by how many key details they have, most first.
func (d *demo) busiest() []string {
	n := map[string]int{}
	var order []string
	for _, f := range d.live {
		sid := store.Str(f, "subject_id")
		if !d.l.isKey(store.Str(f, "property_id")) || store.Str(d.l.ents[sid], "status") != "active" {
			continue
		}
		if n[sid] == 0 {
			order = append(order, sid)
		}
		n[sid]++
	}
	sort.SliceStable(order, func(i, j int) bool { return n[order[i]] > n[order[j]] })
	return order
}

// name is an entity's name.
func (d *demo) name(eid string) string {
	return store.Str(d.l.ents[eid], "name")
}

// SeedDemo seeds the demo watches and, when the graph has what it needs, reads the demo calls. It does nothing
// without a team, or when watches already exist.
func (a *Alerts) SeedDemo(ctx context.Context, p Pipeline) (map[string]any, error) {
	ms, err := a.team.Members(ctx)
	if err != nil {
		return nil, err
	}
	nw, err := a.st.Count(ctx, Watches, nil)
	if err != nil || len(ms) == 0 || nw > 0 {
		return map[string]any{}, err
	}
	d, err := a.newDemo(ctx)
	if err != nil {
		return nil, err
	}
	plan, uses := d.prop("subscribes"), d.prop("uses", "relies on")
	full, top := d.pick(plan, uses)
	if len(top) == 0 {
		return map[string]any{}, nil
	}
	if err := a.demoWatches(ctx, top); err != nil {
		return nil, err
	}
	nw, err = a.st.Count(ctx, Watches, nil)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"watches": nw}
	if plan == nil || uses == nil || len(full) == 0 {
		_, err = a.Scan(ctx, ScanOptions{})
		return out, err
	}
	calls, err := d.calls(ctx, p, full, top, plan, uses)
	if err != nil {
		return nil, err
	}
	if err := a.readCalls(ctx, p, calls); err != nil {
		return nil, err
	}
	n, err := a.st.Count(ctx, AlertRows, nil)
	out["calls"], out["alerts"] = len(calls), n
	return out, err
}

// readCalls reads the demo calls one at a time, scanning after each.
func (a *Alerts) readCalls(ctx context.Context, p Pipeline, calls []DemoCall) error {
	for i, c := range calls {
		c.Ref, c.Speaker, c.Role = fmt.Sprintf("alerts-demo-%d", i+1), "Dana Agent", "agent"
		if err := p.Read(ctx, c); err != nil {
			return err
		}
		if _, err := a.Scan(ctx, ScanOptions{}); err != nil {
			return err
		}
	}
	return nil
}

// pick lists the busiest entities with a current plan and a current use, and the four busiest with those first.
func (d *demo) pick(plan, uses *knowledge.Property) ([]string, []string) {
	busy := d.busiest()
	var full, top []string
	for _, e := range busy {
		if plan != nil && len(d.cur(e, plan)) > 0 && len(d.cur(e, uses)) > 0 {
			full = append(full, e)
		}
	}
	top = append(top, full...)
	for _, e := range busy {
		if !containsStr(full, e) {
			top = append(top, e)
		}
	}
	return full, top[:min(4, len(top))]
}

// newDemo reads what the seed works from.
func (a *Alerts) newDemo(ctx context.Context) (*demo, error) {
	l, err := a.base(ctx)
	if err != nil {
		return nil, err
	}
	live, err := a.k.Store().Rows(ctx, knowledge.Assertions, store.Query{Where: expr.In("status", "committed",
		"superseded"), Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	ents, err := a.k.Store().Rows(ctx, knowledge.Entities, store.Query{Order: []expr.Order{expr.Asc("created_at"),
		expr.Asc("id")}})
	return &demo{a: a, l: l, live: live, ents: ents}, err
}

// containsStr tells whether a list holds a string.
func containsStr(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// demoWatches has the demo team watch the busiest entities.
func (a *Alerts) demoWatches(ctx context.Context, top []string) error {
	at := func(i int) string { return top[i%len(top)] }
	for _, w := range []struct{ who, eid, scope string }{{"George", at(0), "all"}, {"George", at(1), "all"},
		{"George", at(2), "key"}, {"Maria Keller", at(0), "all"}, {"Tomás Ortiz", at(1), "key"},
		{"Priya Nair", at(0), "key"}} {
		m, err := memberOf(ctx, a.team, w.who)
		if err != nil {
			return err
		}
		if m == nil {
			continue
		}
		n, err := a.st.Count(ctx, Watches, expr.And(expr.Eq("member", w.who), expr.Eq("target_id", w.eid)))
		if err != nil {
			return err
		}
		if n == 0 {
			if _, err := a.Watch(ctx, w.who, WatchIn{Kind: "entity", ID: w.eid, Scope: w.scope}); err != nil {
				return err
			}
		}
	}
	return nil
}

// day is today moved by n days.
func day(n int) string {
	return time.Now().AddDate(0, 0, n).Format("2006-01-02")
}

// calls accepts the fact the first call will deny (after the baseline scan) and writes the demo calls.
func (d *demo) calls(ctx context.Context, p Pipeline, full, top []string, plan, uses *knowledge.Property) (
	[]DemoCall, error) {
	pick := append(append(append([]string{}, full...), top...), top...)
	a1, a2, a3 := pick[0], pick[1], pick[2]
	used := d.cur(a1, uses)[0]
	if err := p.Accept(ctx, store.Str(used, "id"), "George"); err != nil {
		return nil, err
	}
	if _, err := d.a.Scan(ctx, ScanOptions{}); err != nil {
		return nil, err
	}
	curPlan := store.Str(d.cur(a1, plan)[0], "object_id")
	newPlan := d.otherPlan(curPlan)
	calls := []DemoCall{
		d.call(a1, day(-3), fmt.Sprintf("Thanks for the update. %s is on %s.", d.name(a1), newPlan)),
		d.call(a1, day(-2), fmt.Sprintf("We checked with their admin. %s does not use %s.", d.name(a1),
			d.name(store.Str(used, "object_id"))))}
	if seat := d.prop("seat"); seat != nil && len(d.cur(a2, seat)) > 0 {
		v, err := strconv.ParseFloat(firstNonEmpty(store.Str(d.cur(a2, seat)[0], "value_norm"), "100"), 64)
		if err != nil {
			v = 100
		}
		calls = append(calls, d.call(a2, day(-2), fmt.Sprintf("They are growing fast. %s has %d seats.",
			d.name(a2), int(v)+85)))
	}
	if cp := d.cur(a3, plan); len(cp) > 0 && a3 != a1 {
		calls = append(calls, d.call(a3, day(-1), fmt.Sprintf("%s is on %s until %s.", d.name(a3),
			d.name(store.Str(cp[0], "object_id")), day(6))))
	}
	return d.denials(calls, used, uses, a1, a2, a3), nil
}

// denials adds a fact that ends today and a denial of a fact nobody confirmed, which the later call ends.
func (d *demo) denials(calls []DemoCall, used store.Row, uses *knowledge.Property, a1, a2, a3 string) []DemoCall {
	verb := "uses"
	if uses.Label == "uses" || uses.Label == "relies on" {
		verb = uses.Label
	}
	skip := map[string]bool{store.Str(used, "id"): true}
	f2 := d.firstUse([]string{a2, a3}, uses, skip)
	if f2 != nil {
		skip[store.Str(f2, "id")] = true
		sid := store.Str(f2, "subject_id")
		calls = append(calls, d.call(sid, day(-1), fmt.Sprintf("%s %s %s until %s.", d.name(sid), verb,
			d.name(store.Str(f2, "object_id")), day(0))))
	}
	if f3 := d.firstUse([]string{a2, a1, a3}, uses, skip); f3 != nil {
		sid := store.Str(f3, "subject_id")
		c := d.call(sid, day(-2), fmt.Sprintf("I asked about that. %s does not use %s.", d.name(sid),
			d.name(store.Str(f3, "object_id"))))
		calls = append(calls[:2], append([]DemoCall{c}, calls[2:]...)...)
	}
	return calls
}

// call is a demo call about an entity on a day.
func (d *demo) call(eid, date, text string) DemoCall {
	return DemoCall{Date: date, Title: "Call with " + d.name(eid), Text: text}
}

// firstUse is the first current use of the entities, in order, not skipped.
func (d *demo) firstUse(eids []string, uses *knowledge.Property, skip map[string]bool) store.Row {
	for _, e := range eids {
		for _, f := range d.cur(e, uses) {
			if !skip[store.Str(f, "id")] {
				return f
			}
		}
	}
	return nil
}

// otherPlan is the name of another active plan of the same class, the last by name.
func (d *demo) otherPlan(curPlan string) string {
	cls := store.Str(d.l.ents[curPlan], "class_id")
	var names []store.Row
	for _, e := range d.ents {
		if store.Str(e, "status") == "active" && store.Str(e, "class_id") == cls && store.Str(e, "id") != curPlan {
			names = append(names, e)
		}
	}
	sort.SliceStable(names, func(i, j int) bool { return store.Str(names[i], "name") > store.Str(names[j], "name") })
	if len(names) == 0 {
		return d.name(curPlan)
	}
	return store.Str(names[0], "name")
}
