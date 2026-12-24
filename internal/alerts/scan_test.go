// What a scan must never do: lose a change, tell it twice, change the graph from another moment, or run when nothing
// changed.

package alerts

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	alertsv1 "github.com/gstamatakis95/argus-core/gen/go/argus/alerts/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/ports/access"
	"github.com/gstamatakis95/argus-core/ports/telemetry"
)

// flaky is a team whose notifications fail while fail is set.
type flaky struct {
	*memTeam
	fail bool
}

// Notify fails, or notifies.
func (f *flaky) Notify(ctx context.Context, n Notification) (string, error) {
	if f.fail {
		return "", errors.New("boom")
	}
	return f.memTeam.Notify(ctx, n)
}

// link writes that an account uses a feature, as one call to the knowledge domain in the context given.
func (w *world) link(ctx context.Context, account, feature string) {
	w.t.Helper()
	sid, _ := must2(w.t)(w.k.ResolveEntity(ctx, knowledge.NewEntity{ClassID: "Account", Name: account}))
	oid, _ := must2(w.t)(w.k.ResolveEntity(ctx, knowledge.NewEntity{ClassID: "Feature", Name: feature}))
	w.docs.Put(knowledge.Document{ID: "doc_link", Title: "link", SourceRef: "link", Date: dayN(-1)})
	must(w.k.WriteFact(ctx, knowledge.FactIn{SubjectID: sid, PropertyID: "uses",
		ObjectID: oid, ValidFrom: dayN(-1), Confidence: 0.9, Evidence: []knowledge.Span{{DocID: "doc_link", Start: 0,
			End: 5, Quote: feature}}}, knowledge.WriteStats{}))
}

// merge merges an entity into a new one of a class and returns the id of the new one.
func (w *world) merge(from, class, into string) string {
	w.t.Helper()
	dst, _ := must2(w.t)(w.k.ResolveEntity(w.ctx, knowledge.NewEntity{ClassID: class, Name: into}))
	if err := w.k.MergeEntities(w.ctx, store.Str(w.ent(from), "id"), dst, "human", "Maria"); err != nil {
		w.t.Fatal(err)
	}
	return dst
}

// TestAFailedScanLosesNothing: what a scan found and could not deliver is delivered by the next one, a fact that ended
// included, and nobody is notified twice.
func TestAFailedScanLosesNothing(t *testing.T) {
	w := baseWorld(t)
	team := &flaky{memTeam: w.team}
	w.al.team = team
	w.watch("George", "Acme Corp", "")
	w.watch("George", "Globex", "")
	w.scan(ScanOptions{})
	w.say(dayN(-3), stmt{s: "Acme Corp", p: "subscribesTo", o: "Scale"})
	w.say(dayN(-2), stmt{s: "Globex", p: "subscribesTo", o: "Summit", until: dayN(5)})
	w.al.sh.clock = func() string { return dayN(6) }
	team.fail = true
	if _, err := w.al.Scan(w.ctx, ScanOptions{}); err == nil {
		t.Fatal("the scan did not fail")
	}
	eq(t, "raised", must(w.al.st.Count(w.ctx, alertRows, nil)), 0)
	team.fail = false
	names := w.eventNames("George")
	if !slices.Contains(names, "replaced") || !slices.Contains(names, "expired") {
		t.Fatalf("events %v", names)
	}
	eq(t, "notifications", len(w.team.Notifications("George")), len(names))
	eq(t, "closed", must(w.k.Store().Count(w.ctx, knowledge.Assertions, expr.And(expr.Eq("status", "committed"),
		expr.NotNull("valid_to"), expr.Le("valid_to", dayN(6))))), 0)
}

// TestAnActionThatWritesLateIsNotPassed: an action that began before another write and a scan, and writes after them,
// is heard about.
func TestAnActionThatWritesLateIsNotPassed(t *testing.T) {
	w := baseWorld(t)
	w.watch("George", "Acme Corp", "")
	w.scan(ScanOptions{})
	late := w.k.Store().Acting(w.ctx, "human", "Maria", "add", true)
	w.say(dayN(-3), stmt{s: "Globex", p: "uses", o: "Audit Log"})
	w.scan(ScanOptions{})
	w.link(late, "Acme Corp", "Smart Routing")
	eq(t, "George", w.events("George"), []string{"added|New: Acme Corp uses Smart Routing"})
}

// TestAWriteUnderWayIsNotPassed: a scan waits for an action that has its transaction time and is not committed, though
// a later write is there already. In memory a write keeps every reader out, so there is no later write.
func TestAWriteUnderWayIsNotPassed(t *testing.T) {
	w := baseWorld(t)
	w.watch("George", "Acme Corp", "")
	w.scan(ScanOptions{})
	wrote, other, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	st, id := w.k.Store(), w.fact("Acme Corp", "seatCount", "")["id"]
	go func() {
		done <- st.InTx(st.Acting(w.ctx, "human", "Maria", "edit", true), func(ctx context.Context) error {
			_, err := st.Update(ctx, knowledge.Assertions, expr.Eq("id", id), "", store.Row{"value_norm": "41",
				"value": "41"})
			close(wrote)
			<-other
			time.Sleep(50 * time.Millisecond)
			return err
		})
	}()
	<-wrote
	if st.DB().Engine() != "memory" {
		if err := st.KVSet(w.ctx, "something", "else"); err != nil {
			t.Error(err)
		}
	}
	close(other)
	w.scan(ScanOptions{})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	eq(t, "George", w.events("George"), []string{"corrected|Corrected: Acme Corp: seat count 41 (was 40)"})
}

// TestASlowWriteHoldsUpNoOtherScope: while a write of one scope is under way, a scan of that scope gives up waiting and
// remembers that it has news to read, and a scan of another scope is not held up at all.
func TestASlowWriteHoldsUpNoOtherScope(t *testing.T) {
	w := baseWorld(t)
	st := w.k.Store()
	if st.DB().Engine() == "memory" {
		t.Skip("writers take turns in memory")
	}
	other := must(w.al.For(w.ctx, scope.Scope{Tenant: "other", Namespace: "one"}))
	must(other.Scan(w.ctx, ScanOptions{}))
	w.watch("George", "Acme Corp", "")
	w.scan(ScanOptions{})
	wrote, finish, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- st.InTx(w.ctx, func(ctx context.Context) error {
			err := st.KVSet(ctx, "slow", "write")
			close(wrote)
			<-finish
			return err
		})
	}()
	<-wrote
	w.link(w.ctx, "Acme Corp", "Smart Routing")
	began, looked := time.Now(), make(chan ScanResult, 1)
	go func() { looked <- must(w.al.Scan(w.ctx, ScanOptions{IfChanged: true})) }()
	time.Sleep(50 * time.Millisecond)
	must(other.Scan(w.ctx, ScanOptions{}))
	if took := time.Since(began); took > 200*time.Millisecond {
		t.Errorf("the other scope waited for %v", took)
	}
	eq(t, "alerts while the write is under way", (<-looked).Alerts, 0)
	close(finish)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if len(w.events("George")) > 0 {
			break
		}
	}
	eq(t, "George", w.events("George"), []string{"added|New: Acme Corp uses Smart Routing"})
}

// TestVersionsOfOneMomentAreReadOnce: an action whose versions share a transaction time and fill several pages of the
// log is read whole, and once.
func TestVersionsOfOneMomentAreReadOnce(t *testing.T) {
	was := logPage
	logPage = 2
	t.Cleanup(func() { logPage = was })
	w := baseWorld(t)
	w.watch("George", "Acme Corp", "")
	w.scan(ScanOptions{})
	st := w.k.Store()
	before := must(w.al.newest(w.ctx))
	if err := st.InTx(st.Acting(w.ctx, "agent", "x", "add", true), func(ctx context.Context) error {
		for _, f := range []string{"One", "Two", "Three", "Four", "Five"} {
			w.link(ctx, "Acme Corp", f)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, v := range must(w.al.news(w.ctx, before, must(w.al.newest(w.ctx)))) {
		seen[store.Str(v, "vid")]++
	}
	eq(t, "versions", len(seen), 10)
	for vid, n := range seen {
		eq(t, vid, n, 1)
	}
	eq(t, "alerts", len(w.events("George")), 5)
	eq(t, "nothing after", len(must(w.al.news(w.ctx, must(w.al.newest(w.ctx)), must(w.al.newest(w.ctx))))), 0)
}

// TestTwoProcessesNotifyOnce: two processes that scan one scope at once raise each alert once, with one notification.
func TestTwoProcessesNotifyOnce(t *testing.T) {
	w := baseWorld(t)
	w.watch("George", "Acme Corp", "")
	w.scan(ScanOptions{})
	twin := *w.al
	twin.sh = newShared()
	for i, f := range []string{"One", "Two", "Three"} {
		w.say(dayN(-3+i), stmt{s: "Acme Corp", p: "uses", o: f})
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, a := range []*Alerts{w.al, &twin} {
		wg.Go(func() {
			_, errs[i] = a.Scan(w.ctx, ScanOptions{})
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	eq(t, "notifications", len(w.team.Notifications("George")), 3)
	eq(t, "alerts", len(w.events("George")), 3)
	l := must(w.al.lookups(w.ctx))
	ev, err := w.al.mkEvent(w.ctx, "added", evIn{fact: w.fact("Acme Corp", "uses", "One"), key: "same"}, l)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "first", must(w.al.raise(w.ctx, ev, hearer{member: "George"})), true)
	eq(t, "second", must(twin.raise(w.ctx, ev, hearer{member: "George"})), false)
	eq(t, "one more", len(w.team.Notifications("George")), 4)
}

// TestAMergeIsNoCorrection: merging what a fact points at, and taking that back, says nothing new about the fact.
func TestAMergeIsNoCorrection(t *testing.T) {
	w := baseWorld(t)
	w.watch("George", "Acme Corp", "")
	w.scan(ScanOptions{})
	w.merge("Audit Log", "Feature", "Audit Trail")
	eq(t, "merged", len(w.events("George")), 0)
	dst, _ := must2(t)(w.k.ResolveEntity(w.ctx, knowledge.NewEntity{ClassID: "Feature", Name: "Audit Book"}))
	done, err := w.k.MergeByPerson(w.ctx, dst, []string{store.Str(w.ent("Audit Trail"), "id")}, "Maria")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "merged again", len(w.events("George")), 0)
	if _, _, err := w.k.UndoMerge(w.ctx, done.MergeIDs[0], "Maria"); err != nil {
		t.Fatal(err)
	}
	eq(t, "taken back", len(w.events("George")), 0)
}

// TestAWatchFollowsAMerge: a watch on an entity that was merged hears about the one it became, is shown there, and is
// changed rather than doubled when the person watches that one.
func TestAWatchFollowsAMerge(t *testing.T) {
	w := baseWorld(t)
	w.watch("George", "Acme Corp", "")
	w.scan(ScanOptions{})
	dst := w.merge("Acme Corp", "Account", "Acme Corporation")
	eq(t, "merged", w.eventNames("George"), []string{"merged"})
	w.say(dayN(-1), stmt{s: "Acme Corporation", p: "seatCount", v: "99"})
	eq(t, "changed", w.eventNames("George"), []string{"replaced", "merged"})
	info := must(w.al.Watching(w.ctx, "George", "entity", dst))
	if info.Watch == nil {
		t.Fatal("the watch is not shown on the merged entity")
	}
	eq(t, "others", must(w.al.Watching(w.ctx, "Maria", "entity", dst)).Others, []string{"George"})
	w.watch("George", "Acme Corporation", "key")
	mine := must(w.al.MyWatches(w.ctx, "George"))
	eq(t, "one watch", len(mine), 1)
	eq(t, "moved", []any{mine[0]["target_id"], mine[0]["scope"]}, []any{dst, "key"})
}

// TestAnUnchangedScanIsSkipped: a scan is skipped when nothing was written, and runs again for a new watch, changed
// preferences, a new day and a stated end that passes during the day.
func TestAnUnchangedScanIsSkipped(t *testing.T) {
	w := baseWorld(t)
	noon := dayN(5) + "T12:00:00.000000+00:00"
	w.say(dayN(-1), stmt{s: "Globex", p: "subscribesTo", o: "Scale", until: noon})
	skipped := func() string { return w.scan(ScanOptions{IfChanged: true}).Skipped }
	w.scan(ScanOptions{})
	eq(t, "unchanged", skipped(), "nothing new")
	w.watch("George", "Globex", "")
	eq(t, "a new watch", w.eventNames("George"), []string{"expiring"})
	eq(t, "unchanged again", skipped(), "nothing new")
	soon := 3
	must(w.al.SetPrefs(w.ctx, "George", PrefsIn{SoonDays: &soon}))
	eq(t, "preferences", skipped(), "")
	at := dayN(5) + "T11:00:00.000000+00:00"
	w.al.sh.clock = func() string { return at }
	eq(t, "a new day", skipped(), "")
	eq(t, "the same day", skipped(), "nothing new")
	at = dayN(5) + "T12:30:00.000000+00:00"
	eq(t, "after the end", skipped(), "")
	eq(t, "George", w.eventNames("George"), []string{"expired", "expiring"})
}

// TestAnotherMomentChangesNothing: a scan with a moved clock or a replay closes no fact and leaves the changes for the
// next scan, and a scan that leaves events out does not lose them.
func TestAnotherMomentChangesNothing(t *testing.T) {
	w := baseWorld(t)
	w.watch("George", "Globex", "")
	w.scan(ScanOptions{})
	w.say(dayN(-1), stmt{s: "Globex", p: "subscribesTo", o: "Scale", until: dayN(10)})
	versions := func() int { return must(w.k.Store().Count(w.ctx, store.Versions, nil)) }
	n := versions()
	w.scan(ScanOptions{Today: "2099-01-01"})
	w.scan(ScanOptions{Since: "2000-01-01"})
	w.scan(ScanOptions{Since: "2099-01-01"})
	eq(t, "versions", versions(), n)
	w.say(dayN(-1), stmt{s: "Globex", p: "uses", o: "Bulk Export"})
	eq(t, "left out", w.scan(ScanOptions{Skip: []string{"added"}}).Alerts, 0)
	if got := w.events("George"); !slices.Contains(got, "added|New: Globex uses Bulk Export") {
		t.Fatalf("events %v", got)
	}
	if _, err := w.al.Scan(w.ctx, ScanOptions{Since: "last week"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("since: %v", err)
	}
}

// only allows the actions it lists.
type only []string

// Check looks the action up.
func (o only) Check(_ context.Context, _ access.Principal, action string, _ access.Resource) (bool, string, error) {
	return slices.Contains(o, action), "you need " + action, nil
}

// TestWhoMayScanFromAnotherMoment: reading alerts is not enough to move the clock or to replay the log.
func TestWhoMayScanFromAnotherMoment(t *testing.T) {
	w := baseWorld(t)
	h := &Handler{A: w.al}
	reads := access.WithAuthorizer(w.ctx, only{access.WorkspaceRead})
	edits := access.WithAuthorizer(w.ctx, only{access.WorkspaceRead, access.ReviewDecide})
	for name, c := range map[string]struct {
		ctx context.Context
		req *alertsv1.ScanRequest
		ok  bool
	}{
		"a plain scan":    {reads, &alertsv1.ScanRequest{}, true},
		"a reader ahead":  {reads, &alertsv1.ScanRequest{Today: "2099-01-01"}, false},
		"a reader back":   {reads, &alertsv1.ScanRequest{Since: "2000-01-01"}, false},
		"an editor ahead": {edits, &alertsv1.ScanRequest{Today: dayN(1)}, true},
		"a viewer ahead":  {WithReader(w.ctx), &alertsv1.ScanRequest{Today: "2099-01-01"}, false},
		"nobody named":    {w.ctx, &alertsv1.ScanRequest{Since: "2000-01-01"}, true},
	} {
		_, err := h.Scan(c.ctx, connect.NewRequest(c.req))
		if (err == nil) != c.ok || (err != nil && connect.CodeOf(err) != connect.CodePermissionDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for who, ok := range map[string]bool{"Lena": false, "Tom": true, "": true} {
		if err := w.al.MayMove(w.ctx, who); (err == nil) != ok {
			t.Errorf("%q: %v", who, err)
		}
	}
}

// TestAFactThatEndsTwice: a fact that ends, holds again and ends again is told about both times.
func TestAFactThatEndsTwice(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	w := baseWorld(t)
	w.watch("George", "Globex", "")
	w.scan(ScanOptions{})
	id := expr.Eq("id", w.fact("Globex", "uses", "Smart Routing")["id"])
	for _, status := range []string{"superseded", "committed", "superseded"} {
		must(w.k.Store().Update(w.ctx, knowledge.Assertions, id, "", store.Row{"status": status}))
		w.scan(ScanOptions{})
	}
	eq(t, "George", w.eventNames("George"), []string{"ended", "restored", "ended"})
	eq(t, "counted", mem.Total("argus.alerts.raised", map[string]string{"kind": "change"}), 3.0)
}

// TestNamesAreTheTeams: a person is known by the name the team has, however the caller writes it.
func TestNamesAreTheTeams(t *testing.T) {
	w := baseWorld(t)
	c := client(t, w)
	acme := store.Str(w.ent("Acme Corp"), "id")
	wd := call(t, c.Watch, &alertsv1.PutWatchRequest{Watch: &alertsv1.WatchDef{MemberId: " george ",
		TargetKind: "entity", TargetId: acme}})
	eq(t, "member", wd.GetMemberId(), "George")
	call(t, c.Scan, &alertsv1.ScanRequest{})
	w.say(dayN(-3), stmt{s: "Acme Corp", p: "subscribesTo", o: "Scale"})
	for _, who := range []string{"GEORGE", "George"} {
		l := call(t, c.ListAlerts, &alertsv1.ListAlertsRequest{MemberId: who})
		eq(t, who, len(l.GetAlerts()), 1)
	}
	eq(t, "a stranger", must(w.al.Person(w.ctx, "Somebody")), "Somebody")
	if got := must(w.al.Watch(w.ctx, "TOM", WatchIn{Kind: "entity", ID: acme})); !strings.EqualFold("Tom",
		store.Str(got, "member")) || store.Str(got, "member") != "Tom" {
		t.Fatalf("watch %v", got)
	}
}
