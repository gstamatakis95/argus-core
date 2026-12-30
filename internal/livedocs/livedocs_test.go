// Tests of the domain with a made-up world in the place of Ask: writing, what a change touches, budgets and failures, a
// person's words, time, deleted sources and clones.

package livedocs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	askv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ask/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/livedocs/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	_ "github.com/gstamatakis95/argus-knowledge-base/internal/adapters"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// world is what there is to write about: the facts of each topic by id. A section asks for a topic.
type world struct {
	topics map[string]map[string]string
	model  bool
	fail   string // what the model fails with
	passes bool   // whether that goes away by itself
	during func() // runs while a section is written
	tasks  []Task
	looks  int
}

// marks are the facts of a topic in order.
func (w *world) marks(t Task) []Mark {
	var out []Mark
	for id, text := range w.topics[t.Asks] {
		out = append(out, Mark{Kind: "fact", ID: id, Sum: text, Text: text, Docs: []string{"doc_" + id}})
	}
	slices.SortFunc(out, func(a, b Mark) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// Write writes one statement per fact.
func (w *world) Write(_ context.Context, t Task) (*Draft, error) {
	w.tasks = append(w.tasks, t)
	x := &pb.Section{Writer: byRules}
	out := &Draft{Section: x, Read: w.marks(t)}
	if w.model && t.UseModel {
		out.Failed, out.Passing, out.SpendUSD = w.fail, w.passes, 0.1
		if w.fail == "" {
			x.Writer, x.Model = byModel, "m1"
		}
	}
	for i, m := range out.Read {
		n := int32(i + 1)
		x.Statements = append(x.Statements, &askv1.Statement{Text: m.Text, Citations: []int32{n}})
		x.Sources = append(x.Sources, &pb.Source{N: n, Kind: m.Kind, Id: m.ID, Text: m.Text,
			Quotes: []*pb.Quote{{Quote: m.Text, DocId: m.Docs[0]}}})
	}
	if w.during != nil {
		w.during()
	}
	return out, nil
}

// Look reads the facts.
func (w *world) Look(_ context.Context, t Task) ([]Mark, error) {
	w.looks++
	return w.marks(t), nil
}

// Standing finds the cited facts in every topic.
func (w *world) Standing(_ context.Context, _ Task, cited []Mark) ([]Mark, error) {
	var out []Mark
	for _, c := range cited {
		for _, facts := range w.topics {
			if text, ok := facts[c.ID]; ok {
				c.Sum = text
				out = append(out, c)
			}
		}
	}
	return out, nil
}

// lab is the service over a fresh store with a world.
type lab struct {
	*testing.T
	ctx context.Context
	s   *Service
	w   *world
}

// newLab opens a service.
func newLab(t *testing.T) *lab {
	t.Helper()
	st, err := store.Open(t.Context(), dbtest.Schema(t, Migrations()...), scope.Default, Tables...)
	if err != nil {
		t.Fatal(err)
	}
	q, err := jobs.Open(t.Context(), "memory://"+t.Name())
	if err != nil {
		t.Fatal(err)
	}
	w := &world{topics: map[string]map[string]string{"plans": {"p1": "Acme is on Summit"},
		"people": {"q1": "Dana leads the account"}}}
	return &lab{T: t, ctx: t.Context(), s: &Service{Home: st, Jobs: q, Writer: w}, w: w}
}

// ok fails the test on an error.
func (l *lab) ok(err error) {
	l.Helper()
	if err != nil {
		l.Fatal(err)
	}
}

// dana is a person.
var dana = &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN, Id: "Dana"}

// brief is a document of two sections.
func brief() *pb.Definition {
	return &pb.Definition{Name: "Acme", Prompt: "Everything about Acme", Sections: []*pb.SectionDefinition{
		{Id: "a", Title: "Plan", Prompt: "plans"}, {Id: "b", Title: "People", Prompt: "people"}}}
}

// put makes or changes a document.
func (l *lab) put(id string, d *pb.Definition) *pb.Document {
	l.Helper()
	x, err := l.s.Put(l.ctx, scope.Default, id, d, dana)
	l.ok(err)
	return x
}

// work runs every job that waits, those for later too.
func (l *lab) work() {
	l.Helper()
	for range 20 {
		n, err := (&jobs.Worker{Store: l.s.Jobs, Kinds: []string{WriteKind}, Handler: l.s.Handle,
			Backoff: func(int) time.Duration { return 0 }}).RunOnce(l.ctx)
		l.ok(err)
		if n == 0 {
			return
		}
	}
	l.Fatal("the queue never empties")
}

// check looks for what changed, as the job does.
func (l *lab) check() {
	l.Helper()
	_, err := l.s.Check(l.ctx, jobs.Job{Kind: CheckKind, Scope: scope.Default})
	l.ok(err)
}

// get reads a document.
func (l *lab) get(id, at string) *pb.Document {
	l.Helper()
	d, err := l.s.Get(l.ctx, scope.Default, id, at)
	l.ok(err)
	return d
}

// reads joins the words of a document.
func reads(t *pb.Text) string {
	var out []string
	for _, x := range t.GetSections() {
		words := x.OwnWords
		for _, s := range x.Statements {
			words += s.Text + ". "
		}
		out = append(out, strings.TrimSpace(x.Title+": "+words))
	}
	return strings.Join(out, " | ")
}

// want compares the words of a document.
func (l *lab) want(id, text string) *pb.Document {
	l.Helper()
	d := l.get(id, "")
	if got := reads(d.Text); got != text {
		l.Fatalf("reads %q, want %q", got, text)
	}
	return d
}

// written makes the brief and has it written.
func (l *lab) written() string {
	l.Helper()
	id := l.put("", brief()).Id
	l.work()
	l.w.tasks = nil
	return id
}

const firstText = "Plan: Acme is on Summit. | People: Dana leads the account."

// TestAFirstText waits until the document is written, and says who wrote it.
func TestAFirstText(t *testing.T) {
	l := newLab(t)
	d := l.put("", brief())
	if d.State.Status != pb.Status_STATUS_WAITING || d.Text != nil {
		t.Fatalf("a new document is %v with text %v", d.State.Status, d.Text)
	}
	l.work()
	was := l.want(d.Id, firstText)
	if was.State.Status != pb.Status_STATUS_READY || was.State.Writer != byRules || was.State.WrittenAt == nil {
		t.Fatalf("state %v", was.State)
	}
}

// TestOnlyWhatChangedIsWrittenAgain changes one topic and leaves the other section and its time alone.
func TestOnlyWhatChangedIsWrittenAgain(t *testing.T) {
	l := newLab(t)
	d := l.put("", brief())
	l.work()
	was := l.want(d.Id, firstText)
	l.w.tasks = nil
	l.check()
	l.work()
	if len(l.w.tasks) != 0 {
		t.Fatal("nothing changed and it was written again")
	}
	l.w.topics["plans"] = map[string]string{"p2": "Acme is on Everest"}
	l.check()
	if s := l.get(d.Id, "").State; !s.Stale || len(s.Reasons) != 2 || s.Reasons[0].Change != isNew ||
		s.Reasons[1].Change != isGone || s.Reasons[0].SectionId != "a" || s.Status != pb.Status_STATUS_WAITING {
		t.Fatalf("state %v", s)
	}
	l.work()
	now := l.want(d.Id, "Plan: Acme is on Everest. | People: Dana leads the account.")
	if now.State.Stale || len(now.State.Reasons) != 0 || len(l.w.tasks) != 1 ||
		l.w.tasks[0].Before != "Acme is on Summit" {
		t.Fatalf("state %v, %d sections written", now.State, len(l.w.tasks))
	}
	if !now.Text.Sections[1].WrittenAt.AsTime().Equal(was.Text.Sections[1].WrittenAt.AsTime()) {
		t.Error("the other section was written again")
	}
}

// TestVersions reads a document as it was before a change.
func TestVersions(t *testing.T) {
	l := newLab(t)
	id := l.written()
	before := bitemporal.Micros(time.Now())
	l.w.topics["plans"]["p1"] = "Acme is on Everest"
	l.check()
	l.work()
	l.want(id, "Plan: Acme is on Everest. | People: Dana leads the account.")
	if old := l.get(id, before); reads(old.Text) != firstText || old.KnownAt == "" {
		t.Fatalf("it read %q", reads(old.Text))
	}
	vs, err := l.s.Versions(l.ctx, scope.Default, id)
	l.ok(err)
	var got []string
	for _, v := range vs {
		got = append(got, fmt.Sprint(v.Changed, " by ", v.By.Id, ", ", v.Reason))
	}
	if !slices.Equal(got, []string{"[Plan] by argus, its sources changed: 1 changed",
		"[Plan People] by argus, first written"}) {
		t.Fatalf("versions %q", got)
	}
	if _, err := l.s.Get(l.ctx, scope.Default, id, "2001-01-01"); !errors.Is(err, fault.ErrNotFound) {
		t.Errorf("before it was made: %v", err)
	}
}

// TestADescriptionChanges writes only the sections that ask for something else, and drops those that are gone.
func TestADescriptionChanges(t *testing.T) {
	l := newLab(t)
	id := l.written()
	d := brief()
	d.Sections[0].Prompt = "people"
	l.put(id, d)
	l.work()
	l.want(id, "Plan: Dana leads the account. | People: Dana leads the account.")
	if len(l.w.tasks) != 1 {
		t.Fatalf("%d sections written", len(l.w.tasks))
	}
	d.Sections = d.Sections[1:]
	d.Name = "Acme Corp"
	if x := l.put(id, d); reads(x.Text) != "People: Dana leads the account." ||
		x.State.Status != pb.Status_STATUS_READY || x.Definition.Name != "Acme Corp" {
		t.Fatalf("%v", x)
	}
}

// TestOwnWordsStay never overwrites a person and marks their section instead.
func TestOwnWordsStay(t *testing.T) {
	l := newLab(t)
	id := l.written()
	_, err := l.s.Edit(l.ctx, scope.Default, id, "a", "Acme is our oldest customer.", dana)
	l.ok(err)
	l.w.topics["plans"]["p1"] = "Acme is on Everest"
	l.check()
	l.work()
	d := l.want(id, "Plan: Acme is our oldest customer. | People: Dana leads the account.")
	if !d.State.Stale || d.State.Writer != byMixed || d.Text.Sections[0].By.Id != "Dana" {
		t.Fatalf("state %v", d.State)
	}
	if _, err := l.s.Refresh(l.ctx, scope.Default, id, "a"); !errors.Is(err, fault.ErrInvalid) {
		t.Errorf("refreshing a person's words: %v", err)
	}
	_, err = l.s.Edit(l.ctx, scope.Default, id, "a", "", dana)
	l.ok(err)
	l.work()
	if d := l.want(id, "Plan: Acme is on Everest. | People: Dana leads the account."); d.State.Stale {
		t.Errorf("state %v", d.State)
	}
}

// TestManualDocumentsWait marks a document and writes it when asked.
func TestManualDocumentsWait(t *testing.T) {
	l := newLab(t)
	d := brief()
	d.Refresh = pb.RefreshMode_REFRESH_MODE_MANUAL
	id := l.put("", d).Id
	l.work()
	l.w.topics["plans"]["p1"] = "Acme is on Everest"
	l.check()
	l.work()
	if d := l.want(id, firstText); !d.State.Stale || d.State.Reasons[0].Change != isChanged {
		t.Fatalf("state %v", d.State)
	}
	_, err := l.s.Refresh(l.ctx, scope.Default, id, "")
	l.ok(err)
	l.work()
	l.want(id, "Plan: Acme is on Everest. | People: Dana leads the account.")
}

// TestAModelStaysInItsLimits shares the budget among the sections and waits between refreshes.
func TestAModelStaysInItsLimits(t *testing.T) {
	l := newLab(t)
	l.w.model = true
	d := brief()
	d.BudgetUsd = 0.1
	id := l.put("", d).Id
	l.work()
	if a, b := l.w.tasks[0], l.w.tasks[1]; !a.UseModel || b.UseModel || a.Budget != 0.1 {
		t.Fatalf("tasks %+v", l.w.tasks)
	}
	l.w.topics["plans"]["p1"] = "Acme is on Everest"
	l.check()
	l.work()
	if x := l.want(id, firstText); x.State.Status != pb.Status_STATUS_WAITING || !x.State.Stale {
		t.Fatalf("it did not wait: %v", x.State)
	}
}

// TestAModelThatFails keeps the text of a model, and has rules write what was never written.
func TestAModelThatFails(t *testing.T) {
	l := newLab(t)
	l.w.model, l.w.fail = true, "the budget is spent"
	id := l.put("", brief()).Id
	l.work()
	if d := l.want(id, firstText); d.State.Writer != byRules ||
		!strings.Contains(d.Text.Sections[0].Note, "the budget is spent") {
		t.Fatalf("%v", d)
	}
	l.w.fail = ""
	for range 2 {
		_, err := l.s.Refresh(l.ctx, scope.Default, id, "")
		l.ok(err)
		l.work()
		l.w.fail, l.w.passes = "too many requests", true
		l.w.topics["plans"]["p1"] = "Acme is on Everest"
		l.w.tasks = nil
	}
	d := l.want(id, firstText)
	if d.State.Status != pb.Status_STATUS_FAILED || !strings.Contains(d.State.Note, "too many requests") {
		t.Fatalf("state %v", d.State)
	}
}

// TestABudgetThatIsUsedUp keeps the text of a model for the sections that nothing is left for, and says so.
func TestABudgetThatIsUsedUp(t *testing.T) {
	l := newLab(t)
	l.w.model = true
	id := l.put("", brief()).Id
	l.work()
	d := l.get(id, "").Definition
	d.BudgetUsd = 0.1
	l.put(id, d)
	l.w.topics["plans"]["p1"] = "Acme is on Everest"
	l.w.topics["people"]["q1"] = "Kim leads the account"
	_, err := l.s.Refresh(l.ctx, scope.Default, id, "")
	l.ok(err)
	l.work()
	x := l.want(id, "Plan: Acme is on Everest. | People: Dana leads the account.")
	if x.Text.Sections[1].Writer != byModel || !strings.Contains(x.State.Note, "budget") {
		t.Fatalf("by %s, note %q", x.Text.Sections[1].Writer, x.State.Note)
	}
}

// TestARepeatedTryPaysOnce does not write again what an earlier try of the same refresh wrote, and counts what every
// try cost.
func TestARepeatedTryPaysOnce(t *testing.T) {
	l := newLab(t)
	l.w.model = true
	id := l.put("", brief()).Id
	l.work()
	l.w.tasks = nil
	l.w.during = func() {
		l.w.fail, l.w.passes = "", false
		if len(l.w.tasks) == 1 {
			l.w.fail, l.w.passes = "too many requests", true
		}
	}
	_, err := l.s.Refresh(l.ctx, scope.Default, id, "")
	l.ok(err)
	l.work()
	var asked []string
	for _, x := range l.w.tasks {
		asked = append(asked, x.Asks)
	}
	if x := l.get(id, ""); !slices.Equal(asked, []string{"plans", "people", "people"}) || x.State.SpendUsd < 0.29 {
		t.Fatalf("wrote %v for %v dollars", asked, x.State.SpendUsd)
	}
}

// TestATryThatFailsEarlyForgetsNoCost: a try that cannot even read the settings keeps what the tries before it spent,
// so the next one has only the rest of the budget.
func TestATryThatFailsEarlyForgetsNoCost(t *testing.T) {
	l := newLab(t)
	l.w.model, l.w.fail, l.w.passes = true, "too many requests", true
	id := l.put("", brief()).Id
	prev := kset.Current()
	defer kset.Install(prev)
	w := &jobs.Worker{Store: l.s.Jobs, Kinds: []string{WriteKind}, Backoff: func(int) time.Duration { return 0 },
		Handler: func(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
			kset.Install(prev)
			if j.Attempts == 2 {
				away := func(context.Context, scope.Scope) (*settingsv1.Settings, error) {
					return nil, errors.New("the database is away")
				}
				kset.Install(&kset.Resolver{Namespace: away})
			}
			return l.s.Handle(ctx, j)
		}}
	for try, want := range []float64{0.1, 0.1, 0.2} {
		n, err := w.RunOnce(l.ctx)
		l.ok(err)
		if got := l.get(id, "").State.SpendUsd; n != 1 || got != want {
			t.Errorf("after try %d the refresh has cost %v, want %v", try+1, got, want)
		}
	}
}

// TestNewGuidance writes the text of a model anew at the next refresh, without the old words to go by.
func TestNewGuidance(t *testing.T) {
	l := newLab(t)
	l.w.model = true
	id := l.put("", brief()).Id
	l.work()
	l.w.tasks = nil
	l.ctx = kset.WithOverrides(l.ctx, &settingsv1.Settings{Guidance: &settingsv1.Guidance{
		Documents: &settingsv1.Guide{Text: new("In Greek.")}}})
	l.check()
	l.work()
	if len(l.w.tasks) != 0 {
		t.Fatal("guidance alone started a refresh")
	}
	_, err := l.s.Refresh(l.ctx, scope.Default, id, "")
	l.ok(err)
	l.work()
	if len(l.w.tasks) != 2 || l.w.tasks[0].Before != "" {
		t.Fatalf("tasks %+v", l.w.tasks)
	}
}

// TestARefreshThatChangesNothing makes no version and still says what it cost.
func TestARefreshThatChangesNothing(t *testing.T) {
	l := newLab(t)
	l.w.model = true
	id := l.put("", brief()).Id
	l.work()
	_, err := l.s.Refresh(l.ctx, scope.Default, id, "b")
	l.ok(err)
	l.work()
	vs, err := l.s.Versions(l.ctx, scope.Default, id)
	l.ok(err)
	if d := l.want(id, firstText); len(vs) != 1 || d.Text.SpendUsd != 0.2 || d.State.SpendUsd != 0.1 {
		t.Fatalf("%d versions, the text cost %v, the last refresh %v", len(vs), d.Text.SpendUsd, d.State.SpendUsd)
	}
}

// TestChangesDuringTheWriting lets a person's words and a new order win over what was being written.
func TestChangesDuringTheWriting(t *testing.T) {
	l := newLab(t)
	id := l.put("", brief()).Id
	l.w.during = func() {
		l.w.during = nil
		_, err := l.s.Edit(l.ctx, scope.Default, id, "a", "Mine.", dana)
		l.ok(err)
		_, err = l.s.Refresh(l.ctx, scope.Default, id, "b")
		l.ok(err)
		l.w.topics["people"]["q1"] = "Eli leads the account"
	}
	l.work()
	l.want(id, "Plan: Mine. | People: Eli leads the account.")
}

// TestDeletedSources lets go of the words at once, in the past only when purged, and of a section that was being
// written.
func TestDeletedSources(t *testing.T) {
	l := newLab(t)
	id := l.written()
	before := bitemporal.Micros(time.Now())
	l.ok(l.s.Gone(l.ctx, scope.Default, []string{"doc_p1"}, false))
	l.want(id, "Plan: | People: Dana leads the account.")
	if old := l.get(id, before); reads(old.Text) != firstText {
		t.Fatalf("it read %q", reads(old.Text))
	}
	l.ok(l.s.Gone(l.ctx, scope.Default, []string{"doc_p1"}, true))
	if old := l.get(id, before); reads(old.Text) != "Plan: | People: Dana leads the account." ||
		!old.Text.Sections[0].Erased {
		t.Fatalf("after the purge it read %q", reads(old.Text))
	}
	_, err := l.s.Refresh(l.ctx, scope.Default, id, "")
	l.ok(err)
	l.work()
	l.want(id, "Plan: | People: Dana leads the account.")
	l.ok(l.s.Returned(l.ctx, scope.Default, []string{"doc_p1"}))
	_, err = l.s.Refresh(l.ctx, scope.Default, id, "")
	l.ok(err)
	l.work()
	l.want(id, firstText)
}

// TestAPurgeErasesReasonsAndMarks leaves no words of a purged source in what is kept to compare a section with its
// sources, be it one that the section cites or one that is only a reason to write it again.
func TestAPurgeErasesReasonsAndMarks(t *testing.T) {
	l := newLab(t)
	id := l.written()
	_, err := l.s.Edit(l.ctx, scope.Default, id, "a", "Our own words.", dana)
	l.ok(err)
	l.w.topics["plans"]["p2"] = "Acme owes us money"
	l.check()
	if rs := l.get(id, "").State.Reasons; len(rs) != 1 || rs[0].Text != "Acme owes us money" {
		t.Fatalf("reasons %v", rs)
	}
	l.ok(l.s.Gone(l.ctx, scope.Default, []string{"doc_p1", "doc_p2"}, true))
	ctx, st, err := l.s.Home.In(l.ctx, scope.Default)
	l.ok(err)
	r, err := st.Get(ctx, states, id)
	l.ok(err)
	bases, err := basesOf(r)
	l.ok(err)
	if rs := l.get(id, "").State.Reasons; rs[0].Text != purgedText || bases["a"].Cited[0].Text != purgedText ||
		bases["b"].Cited[0].Text != "Dana leads the account" {
		t.Errorf("reasons %v, marks %v", rs, bases)
	}
}

// TestPreview writes for another day and keeps nothing.
func TestPreview(t *testing.T) {
	l := newLab(t)
	id := l.written()
	x, err := l.s.Preview(l.ctx, scope.Default, &pb.PreviewDocumentRequest{Id: id, AsOf: "2026-01-02",
		KnownAt: "2026-02-03"})
	l.ok(err)
	if reads(x) != firstText || !strings.HasPrefix(l.w.tasks[0].AsOf, "2026-01-02") ||
		!strings.HasPrefix(l.w.tasks[0].KnownAt, "2026-02-03T23:59") {
		t.Fatalf("%v for %+v", x, l.w.tasks[0])
	}
	if vs, err := l.s.Versions(l.ctx, scope.Default, id); err != nil || len(vs) != 1 {
		t.Fatalf("%d versions, %v", len(vs), err)
	}
	if _, err := l.s.Preview(l.ctx, scope.Default, &pb.PreviewDocumentRequest{}); !errors.Is(err, fault.ErrInvalid) {
		t.Errorf("a preview of nothing: %v", err)
	}
}

// TestDeleting leaves nothing to list and nothing to write.
func TestDeleting(t *testing.T) {
	l := newLab(t)
	id := l.written()
	other := l.put("", &pb.Definition{Name: "Whole", Prompt: "plans"}).Id
	l.ok(l.s.Delete(l.ctx, scope.Default, other, dana))
	l.work()
	ds, err := l.s.List(l.ctx, scope.Default)
	l.ok(err)
	if len(ds) != 1 || ds[0].Id != id || ds[0].Text != nil || ds[0].State.Writer != byRules || len(l.w.tasks) != 0 {
		t.Fatalf("documents %v", ds)
	}
	if err := l.s.Delete(l.ctx, scope.Default, other, dana); !errors.Is(err, fault.ErrNotFound) {
		t.Errorf("deleting twice: %v", err)
	}
}

// TestChangedFilesOneCheck files one job however often it is called, and none where there is no document.
func TestChangedFilesOneCheck(t *testing.T) {
	l := newLab(t)
	filed := func() int64 {
		st, err := l.s.Jobs.Stats(l.ctx)
		l.ok(err)
		return st[jobs.Ready].Depth
	}
	l.ok(l.s.Changed(l.ctx, scope.Default))
	if n := filed(); n != 0 {
		t.Fatalf("%d jobs without a document", n)
	}
	l.written()
	for range 5 {
		l.ok(l.s.fileCheck(l.ctx, scope.Default, 1, false))
	}
	if n := filed(); n != 1 {
		t.Fatalf("%d jobs", n)
	}
}

// TestANewDayIsChecked has a document that somebody opens checked when it was last checked before today.
func TestANewDayIsChecked(t *testing.T) {
	l := newLab(t)
	id := l.written()
	_, st, err := l.s.Home.In(l.ctx, scope.Default)
	l.ok(err)
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format(time.RFC3339Nano)
	_, err = st.Update(l.ctx, states, expr.Eq("id", id), "", store.Row{"checked_at": yesterday,
		"written_at": yesterday})
	l.ok(err)
	l.get(id, "")
	if stats, err := l.s.Jobs.Stats(l.ctx); err != nil || stats[jobs.Ready].Depth != 1 {
		t.Fatalf("jobs %v, %v", stats, err)
	}
}

// TestAClone keeps what the text of today rests on, and forgets it for a text of before.
func TestAClone(t *testing.T) {
	l := newLab(t)
	id := l.written()
	before := bitemporal.Micros(time.Now())
	l.w.topics["plans"]["p1"] = "Acme is on Everest"
	l.check()
	l.work()
	l.w.tasks = nil
	for name, at := range map[string]string{"now": bitemporal.Micros(time.Now()), "then": before} {
		sc := scope.Scope{Tenant: scope.Default.Tenant, Namespace: name}
		to, err := l.s.Home.For(l.ctx, sc)
		l.ok(err)
		_, err = to.CloneFrom(l.ctx, scope.Default, store.CloneOptions{AsOf: at})
		l.ok(err)
		l.ok(CloseCloned(l.ctx, l.s.Home, to))
		_, err = l.s.Check(l.ctx, jobs.Job{Scope: sc})
		l.ok(err)
		d, err := l.s.Get(l.ctx, sc, id, "")
		l.ok(err)
		if d.State.Stale != (name == "then") || (reads(d.Text) == firstText) != (name == "then") {
			t.Errorf("the clone of %s is %v and reads %q", name, d.State, reads(d.Text))
		}
	}
}

// TestRefusals names what cannot be described.
func TestRefusals(t *testing.T) {
	l := newLab(t)
	no := false
	for name, change := range map[string]func(*pb.Definition){
		"no name":        func(d *pb.Definition) { d.Name = " " },
		"no prompt":      func(d *pb.Definition) { d.Prompt = "" },
		"a long prompt":  func(d *pb.Definition) { d.Prompt = strings.Repeat("x", maxPrompt+1) },
		"too many":       func(d *pb.Definition) { d.Sections = make([]*pb.SectionDefinition, maxSections+1) },
		"a budget":       func(d *pb.Definition) { d.BudgetUsd = -1 },
		"a wait":         func(d *pb.Definition) { d.MinMinutes = -1 },
		"a confidence":   func(d *pb.Definition) { d.Include = &askv1.Include{MinConfidence: 2} },
		"a day":          func(d *pb.Definition) { d.AsOf = "someday" },
		"no title":       func(d *pb.Definition) { d.Sections[0].Title = "" },
		"a long section": func(d *pb.Definition) { d.Sections[0].Prompt = strings.Repeat("x", maxPrompt+1) },
		"two of one id":  func(d *pb.Definition) { d.Sections[0].Id = "b" },
		"nothing to go on": func(d *pb.Definition) {
			d.Include = &askv1.Include{Facts: &no, Passages: &no, Summaries: &no, Inferred: &no}
		},
	} {
		d := brief()
		change(d)
		if _, err := l.s.Put(l.ctx, scope.Default, "", d, dana); !errors.Is(err, fault.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := l.s.Put(l.ctx, scope.Default, "ldo_x", brief(), dana); !errors.Is(err, fault.ErrNotFound) {
		t.Errorf("changing nothing: %v", err)
	}
	if _, err := l.s.Edit(l.ctx, scope.Default, l.written(), "x", "y", dana); !errors.Is(err, fault.ErrNotFound) {
		t.Errorf("no such section: %v", err)
	}
}

// TestTemplates are documents that can be made as they are.
func TestTemplates(t *testing.T) {
	seen := map[string]bool{}
	for _, x := range templates() {
		if _, err := checked(x.Definition); err != nil || x.Id == "" || x.About == "" || seen[x.Id] {
			t.Errorf("template %q: %v", x.Id, err)
		}
		seen[x.Id] = true
	}
	if len(seen) < 3 {
		t.Error(fmt.Sprint("only these templates: ", seen))
	}
}

// TestEverySectionSaysWhy keeps the reasons of a later section when an earlier one has many, and lists one refresh as
// one version.
func TestEverySectionSaysWhy(t *testing.T) {
	l := newLab(t)
	id := l.written()
	for i := range maxReasons + 5 {
		l.w.topics["plans"][fmt.Sprint("n", i)] = "More"
	}
	l.w.topics["people"]["q1"] = "Eli leads the account"
	l.check()
	rs := l.get(id, "").State.Reasons
	if len(rs) != maxReasons+1 || rs[len(rs)-1].SectionId != "b" {
		t.Fatalf("%d reasons", len(rs))
	}
	l.work()
	vs, err := l.s.Versions(l.ctx, scope.Default, id)
	l.ok(err)
	if len(vs) != 2 || vs[0].Reason != "its sources changed" || len(vs[0].Changed) != 2 {
		t.Fatalf("versions %v", vs)
	}
}
