// Who hears about an event, delivering the alerts, and the scan that finds the events.

package alerts

import (
	"context"
	"slices"
	"sort"
	"strconv"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
)

// reasons are why each person hears about an event, in the order they were first named.
type reasons struct {
	order []string
	why   map[string][]map[string]any
}

// add gives a person a reason.
func (r *reasons) add(member string, w map[string]any) {
	if _, ok := r.why[member]; !ok {
		r.order = append(r.order, member)
	}
	r.why[member] = append(r.why[member], w)
}

// hearer is one person who hears about an event, with why.
type hearer struct {
	member string
	why    []map[string]any
}

// watchHit tells whether a watch covers an event.
func (l *look) watchHit(w store.Row, ev *event, path []string) bool {
	k, t := store.Str(w, "target_kind"), store.Str(w, "target_id")
	ids := ev.entIDs()
	switch k {
	case "entity":
		return ids[t] || (t == ev.ObjectID && t != "" && store.Str(w, "scope") == "all" && ev.Event != "added")
	case "class":
		return slices.Contains(path, t)
	case "property":
		return t == ev.PropertyID
	case "fact":
		return t != "" && (t == ev.FactID || t == ev.OtherFactID)
	}
	return false
}

// entIDs are the entities whose watchers hear about an event.
func (ev *event) entIDs() map[string]bool {
	if ev.watchIDs != nil {
		return ev.watchIDs
	}
	return map[string]bool{ev.EntityID: true}
}

// covers tells whether a watch covers an event: its target, its kinds, its start and its scope.
func (l *look) covers(w store.Row, ev *event, path []string) bool {
	if !l.watchHit(w, ev, path) {
		return false
	}
	if kinds := store.Strings(w, "kinds"); len(kinds) > 0 && !slices.Contains(kinds, ev.Kind) {
		return false
	}
	state := ev.Event == "conflict" || ev.Event == "expiring" || ev.Event == "expired"
	if !state && store.Str(w, "created_at") > ev.At {
		return false
	}
	k := store.Str(w, "target_kind")
	if entityEvents[ev.Event] || (k != "entity" && k != "class") {
		return true
	}
	switch store.Str(w, "scope") {
	case "key":
		return l.isKey(ev.PropertyID)
	case "custom":
		return slices.Contains(store.Strings(w, "properties"), ev.PropertyID)
	}
	return true
}

// watchWhy is the reason a watch gives, false when the watch does not cover the event.
func (l *look) watchWhy(w store.Row, ev *event, path []string, ent store.Row) (map[string]any, bool) {
	k, t := store.Str(w, "target_kind"), store.Str(w, "target_id")
	if !l.covers(w, ev, path) {
		return nil, false
	}
	label := "this fact"
	if lab, ok := l.label(t); ok && (k == "class" || k == "property") {
		label = lab
	} else if k == "entity" {
		label = nameOr(ent)
	}
	if k == "entity" && t == ev.ObjectID && !ev.entIDs()[t] {
		label = nameOr(l.ents[t])
	}
	text := "You watch " + label
	if k == "class" {
		text = "You watch every " + label
	}
	return map[string]any{"type": "watch", "watch_id": w["id"], "target_kind": k, "target_id": t, "text": text},
		true
}

// nameOr is an entity's name, "None" when there is no entity (as Python writes it).
func nameOr(e store.Row) string {
	if e == nil {
		return "None"
	}
	return store.Str(e, "name")
}

// audience is who hears about an event and why.
func (a *Alerts) audience(ctx context.Context, ev *event, l *look) ([]hearer, error) {
	r := &reasons{why: map[string][]map[string]any{}}
	ent := l.ents[ev.EntityID]
	path := l.classPath(store.Str(ent, "class_id"))
	for _, w := range l.watches {
		if why, ok := l.watchWhy(w, ev, path, ent); ok {
			r.add(store.Str(w, "member"), why)
		}
	}
	if endsAFact[ev.Event] {
		l.reviewers(ev, path, r)
	}
	var out []hearer
	for _, m := range r.order {
		if !l.members[m] || m == ev.By {
			continue
		}
		pf := l.prefsOf(m)
		var why []map[string]any
		for _, w := range r.why[m] {
			if t := w["type"].(string); t == "watch" || pf[t] == true {
				why = append(why, w)
			}
		}
		if days, ok := ev.Payload["days"].(int); ev.Event == "expiring" && ok && days > pf["soon_days"].(int) {
			continue
		}
		if len(why) > 0 {
			out = append(out, hearer{member: m, why: why})
		}
	}
	return out, nil
}

// reviewers adds who confirmed or edited the fact, who has it or its entity assigned and the class owner.
func (l *look) reviewers(ev *event, path []string, r *reasons) {
	if tag, ok := l.tagged[ev.FactID]; ok && tag.By != "" {
		text := "You edited this fact"
		if tag.Tag == "ACCEPTED" {
			text = "You confirmed this fact"
		}
		r.add(tag.By, map[string]any{"type": "reviewed", "text": text})
	}
	who := map[string]bool{}
	for _, x := range append(slices.Clone(l.assigned[ev.FactID]), l.assigned[ev.EntityID]...) {
		who[x] = true
	}
	names := make([]string, 0, len(who))
	for x := range who {
		names = append(names, x)
	}
	sort.Strings(names)
	for _, x := range names {
		r.add(x, map[string]any{"type": "assigned", "text": "It is assigned to you"})
	}
	if ev.Kind != "contradiction" && ev.Kind != "expiry" {
		return
	}
	for _, cid := range path {
		if o, ok := l.owners[cid]; ok {
			c, _ := l.o.Class(cid)
			r.add(o, map[string]any{"type": "owned", "text": "You own " + c.Label})
			return
		}
	}
}

// defaultPrefs are the preferences of a person who set none.
func defaultPrefs() map[string]any {
	return map[string]any{"reviewed": true, "assigned": true, "owned": true, "soon_days": 14}
}

// mergePrefs lays a stored preferences row over the defaults.
func mergePrefs(row store.Row) map[string]any {
	out := defaultPrefs()
	for k := range out {
		if row == nil || row[k] == nil {
			continue
		}
		if k == "soon_days" {
			out[k] = int(store.Int(row, k))
		} else {
			out[k] = store.Bool(row, k)
		}
	}
	return out
}

// prefsOf is a person's preferences from the scan's lookups.
func (l *look) prefsOf(m string) map[string]any {
	return mergePrefs(l.prefs[m])
}

// deliver raises each event's alerts, once per person and event, with an in-app notification each.
func (a *Alerts) deliver(ctx context.Context, events []*event, l *look) (map[string]int, error) {
	made := map[string]int{}
	type todo struct {
		ev *event
		h  hearer
	}
	var work []todo
	for _, ev := range events {
		hs, err := a.audience(ctx, ev, l)
		if err != nil {
			return nil, err
		}
		for _, h := range hs {
			work = append(work, todo{ev, h})
		}
	}
	if len(work) == 0 {
		return made, nil
	}
	have, err := a.raised(ctx, events)
	if err != nil {
		return nil, err
	}
	for _, w := range work {
		k := w.h.member + "\x00" + w.ev.Dedupe
		if have[k] {
			continue
		}
		have[k] = true
		if err := a.raise(ctx, w.ev, w.h); err != nil {
			return nil, err
		}
		made[w.ev.Kind]++
	}
	return made, nil
}

// raised returns the (member, dedupe) pairs already raised for these events.
func (a *Alerts) raised(ctx context.Context, events []*event) (map[string]bool, error) {
	keys := map[string]bool{}
	for _, ev := range events {
		keys[ev.Dedupe] = true
	}
	list := make([]any, 0, len(keys))
	for k := range keys {
		list = append(list, k)
	}
	have := map[string]bool{}
	for k := 0; k < len(list); k += 300 {
		rows, err := a.st.Rows(ctx, AlertRows, store.Query{Where: expr.In("dedupe", list[k:min(len(list), k+300)]...),
			Cols: []string{"member", "dedupe"}})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			have[store.Str(r, "member")+"\x00"+store.Str(r, "dedupe")] = true
		}
	}
	return have, nil
}

// raise writes one alert and its notification.
func (a *Alerts) raise(ctx context.Context, ev *event, h hearer) error {
	aid := textutil.NewID("alr")
	actor := firstNonEmpty(ev.By, "Change alerts")
	nid, err := a.team.Notify(ctx, Notification{Member: h.member, Kind: "alert", Text: ev.Title,
		Link: "#/alerts/" + aid, Actor: actor})
	if err != nil {
		return err
	}
	payload := map[string]any{}
	for k, v := range ev.Payload {
		payload[k] = v
	}
	payload["by"] = nullable(ev.By)
	why := make([]any, len(h.why))
	for i, w := range h.why {
		why[i] = w
	}
	_, err = a.st.Insert(ctx, AlertRows, store.Row{"id": aid, "member": h.member, "kind": ev.Kind,
		"event": ev.Event, "title": ev.Title, "fact_id": nullable(ev.FactID),
		"other_fact_id": nullable(ev.OtherFactID), "entity_id": nullable(ev.EntityID),
		"property_id": nullable(ev.PropertyID), "payload": payload, "why": why, "dedupe": ev.Dedupe,
		"notification_id": nid, "state": "open", "event_at": ev.At})
	return err
}

// nullable maps the empty string to nil.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// ScanOptions say how a scan runs: Today moves the clock for end dates, Since replays the version log from a past
// transaction time (alerts already raised are not raised again), Skip leaves events out, IfChanged skips the scan
// when nothing was written since the last one.
type ScanOptions struct {
	Today     string
	Since     string
	Skip      []string
	IfChanged bool
}

// ScanResult is what a scan did.
type ScanResult struct {
	Events  int
	Alerts  int
	ByKind  map[string]int
	Skipped string
}

// stamp is the newest version, the day and the number of open contradictions, which say whether anything
// changed since the last scan.
func (a *Alerts) stamp(ctx context.Context) (string, error) {
	n, err := a.newest(ctx)
	if err != nil {
		return "", err
	}
	c, err := a.openConflicts(ctx)
	return n + "|" + bitemporal.Today() + "|" + strconv.Itoa(c), err
}

// Scan finds what changed since the last scan and tells the people concerned. It remembers the state from before
// the scan, so a write that lands while it runs is looked at by the next one.
func (a *Alerts) Scan(ctx context.Context, o ScanOptions) (ScanResult, error) {
	if store.ViewOf(ctx) != nil {
		return ScanResult{Skipped: "looking at the past"}, nil
	}
	if o.Today != "" {
		t, err := bitemporal.NormTime(o.Today)
		if err != nil {
			return ScanResult{}, invalid("%v", err)
		}
		o.Today = t
	}
	a.sh.mu.Lock()
	defer a.sh.mu.Unlock()
	sc := a.st.Scope()
	s, err := a.stamp(ctx)
	if err != nil {
		return ScanResult{}, err
	}
	if o.IfChanged && a.sh.seen[sc] == s {
		return ScanResult{Skipped: "nothing new"}, nil
	}
	res, err := a.scan(ctx, o)
	if err == nil {
		a.sh.seen[sc] = s
	}
	return res, err
}

// scan runs one scan under the lock.
func (a *Alerts) scan(ctx context.Context, o ScanOptions) (ScanResult, error) {
	l, err := a.lookups(ctx)
	if err != nil {
		return ScanResult{}, err
	}
	events, err := a.expiries(ctx, l, o.Today)
	if err != nil {
		return ScanResult{}, err
	}
	logged, err := a.fromLog(ctx, l, o.Since)
	if err != nil {
		return ScanResult{}, err
	}
	open, err := a.conflicts(ctx, l)
	if err != nil {
		return ScanResult{}, err
	}
	events, err = a.tidy(ctx, append(append(events, logged...), open...), l)
	if err != nil {
		return ScanResult{}, err
	}
	kept := events[:0:0]
	for _, e := range events {
		if !slices.Contains(o.Skip, e.Event) {
			kept = append(kept, e)
		}
	}
	made := map[string]int{}
	if len(l.members) > 0 {
		if made, err = a.deliver(ctx, kept, l); err != nil {
			return ScanResult{}, err
		}
	}
	n := 0
	for _, v := range made {
		n += v
	}
	return ScanResult{Events: len(kept), Alerts: n, ByKind: made}, nil
}
