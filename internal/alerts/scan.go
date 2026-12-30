// Who hears about an event, delivering the alerts, and the scan that finds the events.

package alerts

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"sort"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// reasons are why each person hears about an event, in the order they were first named.
type reasons struct {
	order []string
	why   map[string][]Why
}

// add gives a person a reason.
func (r *reasons) add(member string, w Why) {
	if _, ok := r.why[member]; !ok {
		r.order = append(r.order, member)
	}
	r.why[member] = append(r.why[member], w)
}

// Why is one reason a person hears about an event: a watch, or what they did with the fact, its entity or its class.
type Why struct {
	Type       string `json:"type"`
	Text       string `json:"text"`
	WatchID    string `json:"watch_id,omitempty"`
	TargetKind string `json:"target_kind,omitempty"`
	TargetID   string `json:"target_id,omitempty"`
}

// hearer is one person who hears about an event, with why.
type hearer struct {
	member string
	why    []Why
}

// watchHit tells whether a watch covers an event.
func (l *look) watchHit(w store.Row, ev *event, path []string) bool {
	k, t := store.Str(w, "target_kind"), store.Str(w, "target_id")
	switch k {
	case "entity":
		return l.about(ev, t) || (t != "" && l.resolveEntity(k, t) == ev.ObjectID && store.Str(w, "scope") == "all" &&
			ev.Event != "added")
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

// about tells whether an event is about a watched entity, or about the one it was merged into.
func (l *look) about(ev *event, t string) bool {
	ids := ev.entIDs()
	return ids[t] || ids[l.resolveEntity("entity", t)]
}

// isState tells whether an event is a state that every scan checks, rather than news from the log.
func isState(name string) bool {
	return name == "conflict" || name == "expiring" || name == "expired"
}

// covers tells whether a watch covers an event: its target, its kinds, its start and its scope.
func (l *look) covers(w store.Row, ev *event, path []string) bool {
	if !l.watchHit(w, ev, path) {
		return false
	}
	if kinds := store.Strings(w, "kinds"); len(kinds) > 0 && !slices.Contains(kinds, ev.Kind) {
		return false
	}
	if !isState(ev.Event) && store.Str(w, "created_at") > ev.At {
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
func (l *look) watchWhy(w store.Row, ev *event, path []string, ent store.Row) (Why, bool) {
	k, t := store.Str(w, "target_kind"), store.Str(w, "target_id")
	if !l.covers(w, ev, path) {
		return Why{}, false
	}
	label := "this fact"
	if lab, ok := l.label(t); ok && (k == "class" || k == "property") {
		label = lab
	} else if k == "entity" {
		label = nameOr(ent)
	}
	if k == "entity" && !l.about(ev, t) {
		label = nameOr(l.Resolve(t))
	}
	text := "You watch " + label
	if k == "class" {
		text = "You watch every " + label
	}
	return Why{Type: "watch", WatchID: store.Str(w, "id"), TargetKind: k, TargetID: t, Text: text}, true
}

// nameOr is an entity's name, "None" when there is no entity.
func nameOr(e store.Row) string {
	if e == nil {
		return "None"
	}
	return store.Str(e, "name")
}

// audience is who hears about an event and why.
func (a *Alerts) audience(ev *event, l *look) []hearer {
	r := &reasons{why: map[string][]Why{}}
	ent := l.Entities[ev.EntityID]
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
		pf := preferencesOf(l.prefs[m])
		var why []Why
		for _, w := range r.why[m] {
			if w.Type == "watch" || pf.wants(w.Type) {
				why = append(why, w)
			}
		}
		if days := ev.Payload.Days; ev.Event == "expiring" && days != nil && *days > pf.SoonDays {
			continue
		}
		if len(why) > 0 {
			out = append(out, hearer{member: m, why: why})
		}
	}
	return out
}

// reviewers adds who confirmed or edited the fact, who has it or its entity assigned and the class owner.
func (l *look) reviewers(ev *event, path []string, r *reasons) {
	if tag, ok := l.tagged[ev.FactID]; ok && tag.By != "" {
		text := "You edited this fact"
		if tag.Tag == "ACCEPTED" {
			text = "You confirmed this fact"
		}
		r.add(tag.By, Why{Type: "reviewed", Text: text})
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
		r.add(x, Why{Type: "assigned", Text: "It is assigned to you"})
	}
	if ev.Kind != "contradiction" && ev.Kind != "expiry" {
		return
	}
	for _, cid := range path {
		if o, ok := l.owners[cid]; ok {
			c, _ := l.o.Class(cid)
			r.add(o, Why{Type: "owned", Text: "You own " + c.Label})
			return
		}
	}
}

// Preferences say which reasons besides their watches a person wants to hear about, and how many days ahead of its
// end a fact is news.
type Preferences struct {
	Reviewed bool `json:"reviewed"`
	Assigned bool `json:"assigned"`
	Owned    bool `json:"owned"`
	SoonDays int  `json:"soon_days"`
}

// wants tells whether a person hears about events for a reason.
func (p Preferences) wants(reason string) bool {
	switch reason {
	case "reviewed":
		return p.Reviewed
	case "assigned":
		return p.Assigned
	case "owned":
		return p.Owned
	}
	return false
}

// preferencesOf reads a stored preferences row. What a person did not set has its default.
func preferencesOf(row store.Row) Preferences {
	out := Preferences{Reviewed: true, Assigned: true, Owned: true, SoonDays: 14}
	for k, to := range map[string]*bool{"reviewed": &out.Reviewed, "assigned": &out.Assigned, "owned": &out.Owned} {
		if row[k] != nil {
			*to = store.Bool(row, k)
		}
	}
	if row["soon_days"] != nil {
		out.SoonDays = int(store.Int(row, "soon_days"))
	}
	return out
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
		for _, h := range a.audience(ev, l) {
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
		fresh, err := a.raise(ctx, w.ev, w.h)
		if err != nil {
			return nil, err
		}
		if fresh {
			made[w.ev.Kind]++
			telemetry.Count("argus.alerts.raised", 1, map[string]string{"kind": w.ev.Kind})
		}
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
		rows, err := a.st.Rows(ctx, alertRows, store.Query{Where: expr.In("dedupe", list[k:min(len(list), k+300)]...),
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

// raise writes one alert and its notification, both or neither. It returns false when another process raised the same
// alert first, and then notifies nobody.
func (a *Alerts) raise(ctx context.Context, ev *event, h hearer) (bool, error) {
	aid, nid := textutil.NewID("alr"), textutil.NewID("not")
	err := a.st.InTx(ctx, func(ctx context.Context) error {
		if _, err := a.st.Insert(ctx, alertRows, store.Row{"id": aid, "member": h.member, "kind": ev.Kind,
			"event": ev.Event, "title": ev.Title, "fact_id": loose.NilIfBlank(ev.FactID),
			"other_fact_id": loose.NilIfBlank(ev.OtherFactID), "entity_id": loose.NilIfBlank(ev.EntityID),
			"property_id": loose.NilIfBlank(ev.PropertyID), "payload": store.Normalize(ev.Payload),
			"why": store.Normalize(h.why), "dedupe": ev.Dedupe,
			"notification_id": nid, "state": "open", "event_at": ev.At}); err != nil {
			return err
		}
		_, err := a.team.Notify(ctx, Notification{ID: nid, Member: h.member, Kind: "alert", Text: ev.Title,
			Link: "#/alerts/" + aid, Actor: cmp.Or(ev.By, "Change alerts")})
		return err
	})
	if errors.Is(err, db.ErrDuplicate) {
		return false, nil
	}
	return err == nil, err
}

// ScanOptions say how a scan runs: Today moves the clock for end dates, Since replays the version log from a past
// transaction time (alerts already raised are not raised again), Skip leaves events out, IfChanged skips the scan
// when nothing was written since the last one. A scan with Today or Since raises alerts and closes no fact, and what
// Skip leaves out is still news for the next scan.
type ScanOptions struct {
	Today     string
	Since     string
	Skip      []string
	IfChanged bool
}

// moved tells whether the scan looks from another moment than now.
func (o ScanOptions) moved() bool {
	return o.Today != "" || o.Since != ""
}

// ScanResult is what a scan did.
type ScanResult struct {
	Events  int
	Alerts  int
	ByKind  map[string]int
	Skipped string
}

// stamp is the newest version, the day, the open contradictions, the watches and the preferences, which say whether
// a scan can find anything the last one did not. It is read on every look at the bell, so it stays a few small reads.
func (a *Alerts) stamp(ctx context.Context) (string, error) {
	n, err := a.newest(ctx)
	if err != nil {
		return "", err
	}
	open, err := a.openConflicts(ctx)
	if err != nil {
		return "", err
	}
	watches, err := a.st.Rows(ctx, Watches, store.Query{Order: []expr.Order{expr.Asc("id")}})
	if err != nil {
		return "", err
	}
	prefs, err := a.st.Rows(ctx, Prefs, store.Query{Order: []expr.Order{expr.Asc("member")}})
	if err != nil {
		return "", err
	}
	h := sha256.New()
	err = json.NewEncoder(h).Encode([]any{n, a.sh.clock()[:10], open, watches, prefs})
	return hex.EncodeToString(h.Sum(nil)), err
}

// unscanned says why nothing is looked for in a context, empty when it is.
func unscanned(ctx context.Context) string {
	switch {
	case store.ViewOf(ctx) != nil:
		return "looking at the past"
	case scope.Visiting(ctx):
		return "nobody made this namespace"
	}
	return ""
}

// Scan finds what changed since the last scan and tells the people concerned. It remembers the state from before
// the scan, so a write that lands while it runs is looked at by the next one.
func (a *Alerts) Scan(ctx context.Context, o ScanOptions) (_ ScanResult, err error) {
	ctx, done := telemetry.Work(ctx, "alerts", "scan")
	defer func() { done(err) }()
	if why := unscanned(ctx); why != "" {
		return ScanResult{Skipped: why}, nil
	}
	for _, at := range []*string{&o.Today, &o.Since} {
		t, err := bitemporal.NormTime(*at)
		if err != nil {
			return ScanResult{}, fault.Invalid("%v", err)
		}
		*at = t
	}
	at := a.sh.of(a.st.Scope())
	at.mu.Lock()
	defer at.mu.Unlock()
	s, err := a.stamp(ctx)
	if err != nil {
		return ScanResult{}, err
	}
	if o.IfChanged && !o.moved() && at.last.stamp == s && (at.last.due == "" || a.sh.clock() < at.last.due) {
		return ScanResult{Skipped: "nothing new"}, nil
	}
	l, err := a.lookups(ctx)
	if err != nil {
		return ScanResult{}, err
	}
	res, whole, err := a.scan(ctx, l, o)
	if err == nil && whole && !o.moved() {
		at.last = seen{stamp: s, due: l.due}
	}
	return res, err
}

// scan runs one scan under the lock and tells whether it was whole, with no news left out or still to be read.
func (a *Alerts) scan(ctx context.Context, l *look, o ScanOptions) (ScanResult, bool, error) {
	events, read, err := a.found(ctx, l, o)
	if err != nil {
		return ScanResult{}, false, err
	}
	kept, whole := leaveOut(events, o.Skip)
	whole = whole && !read.behind
	made := map[string]int{}
	if len(l.members) > 0 {
		if made, err = a.deliver(ctx, kept, l); err != nil {
			return ScanResult{}, false, err
		}
	}
	if !o.moved() {
		if err := a.closeEnded(ctx, kept); err != nil {
			return ScanResult{}, false, err
		}
	}
	if read.cursor != nil && whole {
		if err := a.st.KVSet(ctx, cursorKey, *read.cursor); err != nil {
			return ScanResult{}, false, err
		}
	}
	n := 0
	for _, v := range made {
		n += v
	}
	return ScanResult{Events: len(kept), Alerts: n, ByKind: made}, whole, nil
}

// found collects the events of a scan, and how far it read the log.
func (a *Alerts) found(ctx context.Context, l *look, o ScanOptions) ([]*event, progress, error) {
	events, err := a.expiries(ctx, l, cmp.Or(o.Today, a.sh.clock()))
	if err != nil {
		return nil, progress{}, err
	}
	logged, read, err := a.fromLog(ctx, l, o.Since)
	if err != nil {
		return nil, progress{}, err
	}
	open, err := a.conflicts(ctx, l)
	if err != nil {
		return nil, progress{}, err
	}
	events, err = a.tidy(ctx, append(append(events, logged...), open...), l)
	return events, read, err
}

// leaveOut drops the events of some names and tells whether all news from the log stayed. States come back with the
// next scan by themselves.
func leaveOut(events []*event, skip []string) ([]*event, bool) {
	kept, whole := events[:0:0], true
	for _, e := range events {
		if !slices.Contains(skip, e.Event) {
			kept = append(kept, e)
			continue
		}
		whole = whole && isState(e.Event)
	}
	return kept, whole
}
