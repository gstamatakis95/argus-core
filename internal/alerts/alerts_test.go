// The port of tests/test_alerts.py: who is told what when a fact is contradicted, ends, or changes on something
// they watch. Dated calls are written one at a time and the knowledge passes run after each, no model call.

package alerts

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// eq fails the test when two values differ.
func eq(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: got %#v, want %#v", what, got, want)
	}
}

// whyTexts lists the reasons of an alert.
func whyTexts(a store.Row) []string {
	var out []string
	for _, w := range store.List(a, "why") {
		out = append(out, strOf(w.(map[string]any), "text"))
	}
	return out
}

// TestBaselineAndAChangedKeyDetail: what was already there is not news, and a watcher hears about a changed key
// detail once, in the alerts and in the inbox.
func TestBaselineAndAChangedKeyDetail(t *testing.T) {
	w := baseWorld(t)
	w.watch("George", "Acme Corp", "")
	eq(t, "baseline", w.scan(ScanOptions{}).Alerts, 0)
	eq(t, "nothing yet", len(w.events("George")), 0)
	w.say(dayN(-2), stmt{s: "Acme Corp", p: "subscribesTo", o: "Scale"})
	got := w.mine("George", ListQuery{})
	eq(t, "events", w.eventNames("George"), []string{"replaced"})
	a := got.Items[0]
	eq(t, "kind", store.Str(a, "kind"), "change")
	eq(t, "title", store.Str(a, "title"), "Changed: Acme Corp subscribes to Scale (was Launch)")
	p := store.Map(a, "payload")
	eq(t, "before", store.Map(p, "before")["value"], "Launch")
	eq(t, "after", store.Map(p, "after")["value"], "Scale")
	if q := strOf(store.Map(store.Map(p, "after"), "quote"), "text"); !strings.Contains(q, "Scale") {
		t.Fatalf("quote %q", q)
	}
	eq(t, "why", whyTexts(a)[0], "You watch Acme Corp")
	eq(t, "counts", got.Counts.Open, map[string]int{"all": 1, "contradiction": 0, "expiry": 0, "change": 1})
	eq(t, "unread", got.Counts.Unread, 1)
	eq(t, "again", w.scan(ScanOptions{}).Alerts, 0)
	eq(t, "once", len(w.mine("George", ListQuery{}).Items), 1)
	eq(t, "Maria", len(w.events("Maria")), 0)
	note := w.team.Notifications("George")[0]
	eq(t, "note", [3]any{note.Kind, note.Link, note.Read}, [3]any{"alert", "#/alerts/" + store.Str(a, "id"), false})
}

// TestScopeNarrowsAWatch: key details only, picked properties only, and a later watch does not replay the past.
func TestScopeNarrowsAWatch(t *testing.T) {
	w := baseWorld(t)
	acme := store.Str(w.ent("Acme Corp"), "id")
	w.watch("George", "Acme Corp", "key")
	w.watch("Maria", "Acme Corp", "")
	info := must(w.al.Watching(w.ctx, "Tom", "entity", acme))
	seats := ""
	for _, p := range info.Properties {
		if p.Label == "seat count" {
			seats = p.ID
		}
	}
	w.watch("Tom", "Acme Corp", "custom", seats)
	w.scan(ScanOptions{})
	w.say(dayN(-3), stmt{s: "Acme Corp", p: "uses", o: "Bulk Export"})
	w.say(dayN(-2), stmt{s: "Acme Corp", p: "seatCount", v: "55"})
	eq(t, "George", w.eventNames("George"), []string{"replaced"})
	m := w.eventNames("Maria")
	slices.Sort(m)
	eq(t, "Maria", m, []string{"added", "replaced"})
	eq(t, "Tom", w.events("Tom"), []string{"replaced|Changed: Acme Corp: seat count 55 (was 40)"})
	w.watch("Lena", "Acme Corp", "")
	w.scan(ScanOptions{})
	eq(t, "Lena", len(w.events("Lena")), 0)
	info = must(w.al.Watching(w.ctx, "Lena", "entity", acme))
	eq(t, "scope", store.Str(info.Watch, "scope"), "all")
	eq(t, "others", info.Others, []string{"George", "Maria", "Tom"})
}

// TestDeniedFactRetiredUnlessConfirmed: nobody stands behind a denied fact, so it ends and the watcher and the
// class owner are told. A confirmed one is not ended, its reviewer is asked.
func TestDeniedFactRetiredUnlessConfirmed(t *testing.T) {
	w := baseWorld(t)
	w.say(dayN(-20), stmt{s: "Globex", p: "uses", o: "Bulk Export"})
	f := w.fact("Acme Corp", "uses", "Audit Log")
	g := w.fact("Globex", "uses", "Smart Routing")
	for _, x := range []store.Row{f, g} {
		must(w.k.EditFact(w.ctx, store.Str(x, "id"), knowledge.FactEdit{}, "Tom", ""))
		w.team.SetTag(store.Str(x, "id"), "ACCEPTED", "Tom")
	}
	w.team.Own("Account", "Maria")
	w.watch("George", "Globex", "")
	w.scan(ScanOptions{})
	w.say(dayN(-2), stmt{s: "Globex", p: "uses", o: "Bulk Export", neg: true})
	got := w.mine("George", ListQuery{}).Items
	eq(t, "George", len(got), 1)
	eq(t, "retired", []string{store.Str(got[0], "kind"), store.Str(got[0], "event"), store.Str(got[0], "title")},
		[]string{"contradiction", "retired", "No longer true: Globex uses Bulk Export"})
	p := store.Map(got[0], "payload")
	eq(t, "reason", p["reason"], "denial")
	eq(t, "negated", store.Map(p, "after")["negated"], true)
	if q := strOf(store.Map(store.Map(p, "after"), "quote"), "text"); !strings.Contains(q, "does not use") {
		t.Fatalf("quote %q", q)
	}
	var maria []string
	for _, a := range w.mine("Maria", ListQuery{}).Items {
		maria = append(maria, whyTexts(a)[0])
	}
	eq(t, "owner", maria, []string{"You own account"})
	w.say(dayN(-1), stmt{s: "Acme Corp", p: "uses", o: "Audit Log", neg: true})
	tom := w.mine("Tom", ListQuery{}).Items
	eq(t, "Tom", len(tom), 1)
	eq(t, "conflict", []string{store.Str(tom[0], "kind"), store.Str(tom[0], "event"), store.Str(tom[0], "title")},
		[]string{"contradiction", "conflict", "Sources disagree: Acme Corp uses Audit Log"})
	eq(t, "why", store.List(tom[0], "why"), []any{map[string]any{"type": "reviewed",
		"text": "You confirmed this fact"}})
	if strOf(store.Map(tom[0], "payload"), "item_id") == "" {
		t.Fatal("no item id")
	}
	eq(t, "kept", store.Str(must(w.al.fact(w.ctx, store.Str(f, "id"))), "status"), "committed")
	off := false
	eq(t, "prefs", must(w.al.SetPrefs(w.ctx, "Tom", PrefsIn{Reviewed: &off})).Reviewed, false)
	w.say(dayN(-1), stmt{s: "Globex", p: "uses", o: "Smart Routing", neg: true})
	eq(t, "counts", []int{len(w.mine("Tom", ListQuery{}).Items), len(w.mine("Maria", ListQuery{}).Items),
		len(w.mine("George", ListQuery{}).Items)}, []int{1, 3, 2})
}

// TestNobodyIsToldAboutTheirOwnChange: an edit is one correction, told to the others, and a rename likewise.
func TestNobodyIsToldAboutTheirOwnChange(t *testing.T) {
	w := baseWorld(t)
	w.watch("George", "Acme Corp", "")
	w.watch("Maria", "Acme Corp", "")
	w.scan(ScanOptions{})
	f := w.fact("Acme Corp", "seatCount", "")
	must(w.k.EditFact(w.ctx, store.Str(f, "id"), knowledge.FactEdit{Value: "48", HasValue: true}, "George", ""))
	eq(t, "George", len(w.events("George")), 0)
	eq(t, "Maria", w.eventNames("Maria"), []string{"corrected"})
	eq(t, "by", store.Map(w.mine("Maria", ListQuery{}).Items[0], "payload")["by"], "George")
	e := w.ent("Acme Corp")
	st := w.k.Store()
	must(st.Update(st.Acting(w.ctx, "human", "Maria", "rename", false), knowledge.Entities,
		expr.Eq("id", e["id"]), "", store.Row{"name": "Acme Corporation"}))
	eq(t, "renamed", w.events("George"), []string{"renamed|Acme Corp is now called Acme Corporation"})
	eq(t, "Maria", len(w.mine("Maria", ListQuery{}).Items), 1)
}

// TestEndDatesWarnAheadThenCloseTheFact: a stated end warns within each person's notice period, then closes the
// fact, which a curator can keep.
func TestEndDatesWarnAheadThenCloseTheFact(t *testing.T) {
	w := baseWorld(t)
	w.watch("George", "Globex", "")
	w.watch("Maria", "Globex", "")
	three := 3
	eq(t, "soon", must(w.al.SetPrefs(w.ctx, "Maria", PrefsIn{SoonDays: &three})).SoonDays, 3)
	w.scan(ScanOptions{})
	w.say(dayN(-1), stmt{s: "Globex", p: "subscribesTo", o: "Scale", until: dayN(10)})
	f := w.fact("Globex", "subscribesTo", "")
	eq(t, "valid_to", store.Str(f, "valid_to"), dayN(10))
	eq(t, "George", w.events("George"), []string{"expiring|Ends in 10 days: Globex subscribes to Scale"})
	eq(t, "Maria", len(w.events("Maria")), 0)
	eq(t, "two days before", w.scan(ScanOptions{Today: dayN(8)}).Alerts, 1)
	eq(t, "Maria", w.events("Maria"), []string{"expiring|Ends in 2 days: Globex subscribes to Scale"})
	fid := store.Str(f, "id")
	w.al.sh.clock = func() string { return dayN(11) }
	w.scan(ScanOptions{IfChanged: true})
	w.al.sh.clock = bitemporal.Today
	eq(t, "closed", store.Str(must(w.al.fact(w.ctx, fid)), "status"), "superseded")
	got := w.mine("George", ListQuery{Kind: "expiry"}).Items
	eq(t, "expiry", []string{store.Str(got[0], "event"), store.Str(got[1], "event")}, []string{"expired", "expiring"})
	w.watch("Lena", "Globex", "")
	aid := store.Str(got[0], "id")
	if _, _, err := w.al.Extend(w.ctx, "Lena", aid, ""); !errors.Is(err, fault.ErrNotFound) {
		t.Fatalf("Lena: %v", err)
	}
	if _, _, err := w.al.Extend(w.ctx, "George", aid, dayN(-5)); !errors.Is(err, fault.ErrInvalid) {
		t.Fatalf("past: %v", err)
	}
	if _, _, err := w.al.Extend(w.ctx, "George", aid, dayN(90)); err != nil {
		t.Fatal(err)
	}
	now := must(w.al.fact(w.ctx, fid))
	eq(t, "kept", []any{now["status"], now["valid_to"], now["locked"]}, []any{"committed", dayN(90), true})
	var done []string
	for _, a := range w.mine("George", ListQuery{State: "done"}).Items {
		done = append(done, store.Str(a, "state"))
	}
	eq(t, "done", done, []string{"done"})
	var reasons []string
	for _, v := range must(w.k.Store().VersionsOf(w.ctx, "assertions", fid)) {
		reasons = append(reasons, store.Str(v, "reason"))
	}
	if !slices.Contains(reasons, expiredReason) || !slices.ContainsFunc(reasons, func(r string) bool {
		return strings.HasPrefix(r, "still holds")
	}) {
		t.Fatalf("reasons %v", reasons)
	}
}

// TestAnOpenContradictionIsAnAlert: until someone decides, an open contradiction stays an alert, raised once.
func TestAnOpenContradictionIsAnAlert(t *testing.T) {
	w := baseWorld(t)
	w.watch("George", "Acme Corp", "")
	nf, old := w.fact("Acme Corp", "uses", "Audit Log"), w.fact("Acme Corp", "subscribesTo", "")
	must(w.review.AddItem(w.ctx, knowledge.Item{Kind: "contradiction", TargetID: store.Str(old, "id"),
		Status: "open", Confidence: 0.5, Priority: 0.7, Payload: map[string]any{"pair": []any{store.Str(nf, "id"),
			store.Str(old, "id")}, "reason": "denial", "detail": "asserted and denied with no dates to order them",
			"note": ""}}))
	eq(t, "George", w.events("George"), []string{"conflict|Sources disagree: Acme Corp subscribes to Launch"})
	eq(t, "again", w.scan(ScanOptions{}).Alerts, 0)
}

// TestReadDoneSnoozeAndCounts: one read state with the inbox, snoozing, done and the counts.
func TestReadDoneSnoozeAndCounts(t *testing.T) {
	w := baseWorld(t)
	w.watch("George", "Acme Corp", "")
	w.scan(ScanOptions{})
	w.say(dayN(-3), stmt{s: "Acme Corp", p: "subscribesTo", o: "Scale"})
	w.say(dayN(-2), stmt{s: "Acme Corp", p: "seatCount", v: "61"})
	w.scan(ScanOptions{IfChanged: true})
	open, unread, latest := must3(t)(w.al.Count(w.ctx, "George"))
	eq(t, "count", []int{open, unread, len(latest)}, []int{2, 2, 2})
	items := w.mine("George", ListQuery{}).Items
	a, b := items[0], items[1]
	eq(t, "read", must(w.team.MarkRead(w.ctx, []string{store.Str(a, "notification_id")})), 1)
	var reads []bool
	for _, x := range w.mine("George", ListQuery{}).Items {
		reads = append(reads, store.Bool(x, "read"))
	}
	eq(t, "reads", reads, []bool{true, false})
	must(w.al.Snooze(w.ctx, "George", store.Str(b, "id"), 2))
	ids := func(q ListQuery) []string {
		var out []string
		for _, x := range w.mine("George", q).Items {
			out = append(out, store.Str(x, "id"))
		}
		return out
	}
	eq(t, "open", ids(ListQuery{}), []string{store.Str(a, "id")})
	eq(t, "snoozed", ids(ListQuery{State: "snoozed"}), []string{store.Str(b, "id")})
	if err := w.al.SetState(w.ctx, "George", store.Str(a, "id"), "done"); err != nil {
		t.Fatal(err)
	}
	got := w.mine("George", ListQuery{})
	eq(t, "after", []int{len(got.Items), got.Counts.Done, got.Counts.Snoozed, got.Counts.Unread}, []int{0, 1, 1, 0})
	if err := w.al.SetState(w.ctx, "Maria", store.Str(a, "id"), "done"); !errors.Is(err, fault.ErrNotFound) {
		t.Fatalf("Maria: %v", err)
	}
}

// must3 fails the test on the error of Count.
func must3(t *testing.T) func(int, int, []store.Row, error) (int, int, []store.Row) {
	return func(a, b int, c []store.Row, err error) (int, int, []store.Row) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return a, b, c
	}
}

// TestWatchesOnAClassAPropertyAndAFact: the other watch targets, refusals, the watch list and unwatching.
func TestWatchesOnAClassAPropertyAndAFact(t *testing.T) {
	w := baseWorld(t)
	seat := w.fact("Globex", "subscribesTo", "")
	must(w.al.Watch(w.ctx, "George", WatchIn{Kind: "class", ID: "Organization", Scope: "key"}))
	must(w.al.Watch(w.ctx, "Maria", WatchIn{Kind: "property", ID: "uses"}))
	must(w.al.Watch(w.ctx, "Tom", WatchIn{Kind: "fact", ID: store.Str(seat, "id")}))
	if _, err := w.al.Watch(w.ctx, "Tom", WatchIn{Kind: "entity", ID: "ent_nope"}); !errors.Is(err, fault.ErrNotFound) {
		t.Fatalf("nope: %v", err)
	}
	if _, err := w.al.Watch(w.ctx, "Somebody Else", WatchIn{Kind: "entity",
		ID: store.Str(w.ent("Globex"), "id")}); !errors.Is(err, fault.ErrForbidden) {
		t.Fatalf("stranger: %v", err)
	}
	w.scan(ScanOptions{})
	w.say(dayN(-1), stmt{s: "Globex", p: "subscribesTo", o: "Summit"}, stmt{s: "Globex", p: "uses",
		o: "Bulk Export"})
	eq(t, "George", w.eventNames("George"), []string{"replaced"})
	eq(t, "why", whyTexts(w.mine("George", ListQuery{}).Items[0])[0], "You watch every organization")
	eq(t, "Maria", w.events("Maria"), []string{"added|New: Globex uses Bulk Export"})
	eq(t, "Tom", w.eventNames("Tom"), []string{"replaced"})
	mine := must(w.al.MyWatches(w.ctx, "George"))
	eq(t, "mine", len(mine), 1)
	eq(t, "listed", []any{mine[0]["label"], mine[0]["scope"], mine[0]["alerts"]}, []any{"organization", "key", 1})
	if err := w.al.Unwatch(w.ctx, "Maria", store.Str(mine[0], "id")); !errors.Is(err, fault.ErrNotFound) {
		t.Fatalf("Maria: %v", err)
	}
	if err := w.al.Unwatch(w.ctx, "George", store.Str(mine[0], "id")); err != nil {
		t.Fatal(err)
	}
	w.say(dayN(0), stmt{s: "Globex", p: "subscribesTo", o: "Apex"})
	eq(t, "still one", len(w.mine("George", ListQuery{}).Items), 1)
}
