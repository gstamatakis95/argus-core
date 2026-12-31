// What a clone may replace: nothing that people put into its target, before or after the clone was asked for.

package namespaces

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
)

// notes is a domain that holds one text per namespace.
type notes struct {
	held map[string]string
	fail error
}

// Name is notes.
func (n *notes) Name() string { return "notes" }

// First is the same day for every namespace that holds something.
func (n *notes) First(_ context.Context, s scope.Scope) (string, error) {
	if n.held[s.Namespace] == "" {
		return "", nil
	}
	return "2026-01-01T00:00:00.000000+00:00", nil
}

// Clone replaces the text of a namespace, and can fail after that.
func (n *notes) Clone(_ context.Context, from, to scope.Scope, _ string) (int, error) {
	n.held[to.Namespace] = n.held[from.Namespace]
	return 1, n.fail
}

// Erase takes the text away.
func (n *notes) Erase(_ context.Context, s scope.Scope) error {
	delete(n.held, s.Namespace)
	return nil
}

// entryOf is the entry of a namespace in the list of its tenant, empty when there is none.
func entryOf(t *testing.T, s *Service, name string) Namespace {
	t.Helper()
	list, err := s.List(t.Context(), scope.DefaultTenant)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range list {
		if n.Name == name {
			return n
		}
	}
	return Namespace{}
}

// TestACloneReplacesNothingOfPeople: content that lands in the target while the clone waits makes the clone fail, also
// when it is asked for again, while what a failed clone left is replaced.
func TestACloneReplacesNothingOfPeople(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, dbtest.Schema(t, registry.Migrations()...), scope.Default,
		registry.Tables()...)
	if err != nil {
		t.Fatal(err)
	}
	part := &notes{held: map[string]string{"default": "source"}}
	s := &Service{Home: st, Jobs: jobs.NewMemory(), Layers: []Layer{{Name: "all", Parts: []Part{part}}}}
	w := &jobs.Worker{Store: s.Jobs, Kinds: []string{JobKind}, Handler: s.Copy,
		Backoff: func(int) time.Duration { return 0 }}
	clone := func(name string) error {
		_, err := s.Clone(ctx, scope.Default, []Target{{Name: name}}, "Ana")
		return err
	}
	entry := func(name string) Namespace { return entryOf(t, s, name) }
	run := func() {
		if _, err := w.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := clone("copy"); err != nil {
		t.Fatal(err)
	}
	part.held["copy"] = "written meanwhile"
	run()
	if e := entry("copy"); e.State != Failed || !strings.Contains(e.Error, "already has content") {
		t.Errorf("the clone is %+v", e)
	}
	if err := clone("copy"); !errors.Is(err, fault.ErrConflict) || part.held["copy"] != "written meanwhile" {
		t.Errorf("asked again: %v, it holds %q", err, part.held["copy"])
	}
	part.fail = jobs.Fatal(errors.New("disk on fire"))
	if err := clone("again"); err != nil {
		t.Fatal(err)
	}
	run()
	part.fail = nil
	if err := clone("again"); err != nil {
		t.Fatalf("a failed clone cannot be made again: %v", err)
	}
	run()
	if e := entry("again"); e.State != Ready || part.held["again"] != "source" {
		t.Errorf("the second clone is %+v and holds %q", e, part.held["again"])
	}
}

// sampling is a service whose samples hold a text, what its namespaces hold, and a function that runs its next job.
func sampling(t *testing.T) (*Service, *notes, func()) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, dbtest.Schema(t, registry.Migrations()...), scope.Default,
		registry.Tables()...)
	if err != nil {
		t.Fatal(err)
	}
	part := &notes{held: map[string]string{"default": "source"}}
	s := &Service{Home: st, Jobs: jobs.NewMemory(), Layers: []Layer{{Name: "all", Parts: []Part{part}}}}
	s.Fill = func(_ context.Context, sc scope.Scope, _, _ string) error {
		part.held[sc.Namespace] = "sample"
		return nil
	}
	w := &jobs.Worker{Store: s.Jobs, Kinds: []string{JobKind, SampleKind}, Handler: func(ctx context.Context,
		j jobs.Job) (json.RawMessage, error) {
		if j.Kind == SampleKind {
			return s.Load(ctx, j)
		}
		return s.Copy(ctx, j)
	}}
	return s, part, func() {
		if _, err := w.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// newEdition loads a new edition of a sample, which is made once and leaves the old one beside it.
func newEdition(t *testing.T, s *Service, run func()) {
	t.Helper()
	ctx := context.Background()
	next, err := s.LoadSample(ctx, scope.DefaultTenant, "moon", 2, "Moon", "Ana")
	if err != nil {
		t.Fatal(err)
	}
	if again, err := s.LoadSample(ctx, scope.DefaultTenant, "moon", 2, "Moon", "Ana"); err != nil ||
		again.Name != next.Name {
		t.Errorf("the new edition asked for twice is %+v, then %+v, %v", next, again, err)
	}
	run()
	list, err := s.List(ctx, scope.DefaultTenant)
	titles := map[string]State{}
	for _, n := range list {
		titles[n.Title] = n.State
	}
	if err != nil || titles["Moon"] != Ready || titles["Moon (older edition)"] != Ready {
		t.Errorf("beside a new edition the old one is lost or not told apart: %+v, %v", list, err)
	}
}

// TestASampleThatIsBeingDeletedIsNotCloned: a delete that fails half way leaves the sample marked, so that no clone of
// it starts and the next delete ends it. A clone whose source is empty by the time it runs fails.
func TestASampleThatIsBeingDeletedIsNotCloned(t *testing.T) {
	ctx := context.Background()
	s, part, run := sampling(t)
	broken := errors.New("disk on fire")
	made, err := s.LoadSample(ctx, scope.DefaultTenant, "moon", 1, "Moon", "Ana")
	if err != nil {
		t.Fatal(err)
	}
	run()
	sc := scope.Scope{Tenant: scope.DefaultTenant, Namespace: made.Name}
	s.Leaving = func(context.Context, scope.Scope) error { return broken }
	if err := s.RemoveSample(ctx, sc, "Ana"); !errors.Is(err, broken) {
		t.Fatal(err)
	}
	if _, err := s.Clone(ctx, sc, []Target{{Name: "copy"}}, "Ana"); !errors.Is(err, fault.ErrInvalid) {
		t.Errorf("cloning a sample that is being deleted gave %v", err)
	}
	if next, err := s.LoadSample(ctx, scope.DefaultTenant, "moon", 1, "Moon", "Ana"); err != nil ||
		next.Name == made.Name {
		t.Errorf("the sample asked for again is %+v, %v", next, err)
	}
	s.Leaving = nil
	if err := s.RemoveSample(ctx, sc, "Ana"); err != nil || part.held[made.Name] != "" {
		t.Errorf("the second delete gave %v and left %q", err, part.held[made.Name])
	}
	run()
	newEdition(t, s, run)
	if _, err := s.Clone(ctx, scope.Default, []Target{{Name: "late"}}, "Ana"); err != nil {
		t.Fatal(err)
	}
	delete(part.held, "default")
	run()
	if n, err := s.Current(ctx, scope.Scope{Tenant: scope.DefaultTenant, Namespace: "late"}); err != nil ||
		n.State != Failed {
		t.Errorf("a clone of nothing is %+v, %v", n, err)
	}
}

// Tests of deleting a namespace that somebody made.

// deleting is what the tests of deleting a namespace ask of a service: whose words a refusal has, and its next job.
type deleting struct {
	t    *testing.T
	s    *Service
	part *notes
	run  func()
}

// refused checks that deleting a namespace is refused with an error of a kind that says something.
func (d deleting) refused(name, confirm string, kind error, says string) {
	d.t.Helper()
	err := d.s.Delete(context.Background(), scope.DefaultTenant, name, confirm, "Ana")
	if !errors.Is(err, kind) || !strings.Contains(err.Error(), says) {
		d.t.Errorf("deleting %q with %q gave %v, want %q", name, confirm, err, says)
	}
}

// erased runs the delete jobs that are due, as often as it takes to give up on none.
func (d deleting) erased() {
	d.t.Helper()
	w := &jobs.Worker{Store: d.s.Jobs, Kinds: []string{DeleteKind}, Handler: d.s.Erase,
		Backoff: func(int) time.Duration { return 0 }}
	for n := 1; n > 0; {
		var err error
		if n, err = w.RunOnce(context.Background()); err != nil {
			d.t.Fatal(err)
		}
	}
}

// must fails the test when something that has to work did not.
func (d deleting) must(err error) {
	d.t.Helper()
	if err != nil {
		d.t.Fatal(err)
	}
}

// deletions is a service with the namespace claims, which somebody made and filled.
func deletions(t *testing.T) deleting {
	t.Helper()
	s, part, run := sampling(t)
	d := deleting{t, s, part, run}
	_, err := s.Create(context.Background(), scope.DefaultTenant, "claims", "Claims", "Ana")
	d.must(err)
	part.held["claims"] = "ours"
	return d
}

// claims is the namespace that the tests delete.
var claims = scope.Scope{Tenant: scope.DefaultTenant, Namespace: "claims"}

// TestWhatIsNotDeleted goes through every refusal, each of which leaves everything as it was.
func TestWhatIsNotDeleted(t *testing.T) {
	d, ctx := deletions(t), context.Background()
	d.refused("", "", fault.ErrInvalid, "which namespace")
	d.refused("default", "default", fault.ErrInvalid, "the default namespace cannot be deleted")
	d.refused("claims", "", fault.ErrInvalid, "once more in confirm")
	d.refused("claims", "Claims", fault.ErrInvalid, "once more in confirm")
	d.refused("nowhere", "nowhere", fault.ErrNotFound, "there is no namespace nowhere")
	_, err := d.s.Clone(ctx, claims, []Target{{Name: "copy"}}, "Ana")
	d.must(err)
	d.refused("claims", "claims", fault.ErrConflict, "claims is still being cloned into copy")
	d.refused("copy", "copy", fault.ErrConflict, "still being filled with a clone")
	made, err := d.s.LoadSample(ctx, scope.DefaultTenant, "moon", 1, "Moon", "Ana")
	d.must(err)
	d.refused(made.Name, made.Name, fault.ErrConflict, "still being filled with a sample")
	d.run()
	d.run()
	d.erased()
	for name, want := range map[string]string{"claims": "ours", "copy": "ours", "default": "source"} {
		if n := entryOf(t, d.s, name); n.State != Ready || d.part.held[name] != want {
			t.Errorf("%s is %+v and holds %q", name, n, d.part.held[name])
		}
	}
}

// TestADeletedNamespace: one is closed at once and gone once the job ran, work in it stops, nothing that comes late
// opens it, and one that is made again by its name is a new one, which the late round leaves alone.
func TestADeletedNamespace(t *testing.T) {
	d, ctx := deletions(t), context.Background()
	id, err := d.s.Jobs.Enqueue(ctx, claims, jobs.Job{Kind: "other"})
	d.must(err)
	by := ""
	d.s.Closed = func(_ context.Context, _ scope.Scope, who string) error { by = who; return nil }
	d.s.Served = func(context.Context) ([]scope.Scope, error) { return []scope.Scope{claims}, nil }
	d.must(d.s.Delete(ctx, scope.DefaultTenant, "claims", "claims", "Ana"))
	d.must(d.s.Delete(ctx, scope.DefaultTenant, "claims", "claims", "Ben"))
	if n := entryOf(t, d.s, "claims"); n.State != Deleting || by != "Ana" {
		t.Errorf("it is %+v, deleted by %q", n, by)
	}
	d.closed()
	d.erased()
	if _, err := d.s.Jobs.Get(ctx, scope.DefaultTenant, id); !errors.Is(err, jobs.ErrNotFound) {
		t.Errorf("its work waits on: %v", err)
	}
	d.part.held["claims"] = "late"
	if n := entryOf(t, d.s, "claims"); n.Name != "" {
		t.Errorf("a late write brought it back: %+v", n)
	}
	if err := d.s.Standing(ctx, claims); !errors.Is(err, ErrGone) || !strings.Contains(err.Error(), "was deleted") {
		t.Errorf("it is open again: %v", err)
	}
	d.refused("claims", "claims", fault.ErrNotFound, "there is no namespace claims")
	late := d.late()
	_, err = d.s.Erase(ctx, late)
	d.must(err)
	if d.part.held["claims"] != "" {
		t.Error("the late round left what came late")
	}
	_, err = d.s.Create(ctx, scope.DefaultTenant, "claims", "Claims", "Ana")
	d.must(err)
	d.part.held["claims"] = "new"
	_, err = d.s.Erase(ctx, late)
	d.must(err)
	if n := entryOf(t, d.s, "claims"); n.State != Ready || d.part.held["claims"] != "new" ||
		d.s.Standing(ctx, claims) != nil {
		t.Errorf("made again it is %+v and holds %q", n, d.part.held["claims"])
	}
}

// closed checks that nobody gets into the namespace claims while it is erased, makes it again or clones it.
func (d deleting) closed() {
	d.t.Helper()
	ctx := context.Background()
	if err := d.s.Standing(ctx, claims); !errors.Is(err, ErrGone) || !strings.Contains(err.Error(), "being deleted") {
		d.t.Errorf("it is open: %v", err)
	}
	if _, err := d.s.Create(ctx, scope.DefaultTenant, "claims", "", "Ana"); !errors.Is(err, fault.ErrConflict) {
		d.t.Errorf("made again while it is erased: %v", err)
	}
	if _, err := d.s.Clone(ctx, claims, []Target{{Name: "copy"}}, "Ana"); !errors.Is(err, fault.ErrInvalid) {
		d.t.Errorf("cloned while it is erased: %v", err)
	}
}

// late is the job that looks through the deleted namespace claims once more.
func (d deleting) late() jobs.Job {
	d.t.Helper()
	st, err := d.s.home(context.Background(), scope.DefaultTenant)
	d.must(err)
	all, err := read(context.Background(), st)
	d.must(err)
	j, err := d.s.Jobs.Get(context.Background(), scope.DefaultTenant, all["claims"].Job)
	d.must(err)
	if all["claims"].State != Deleted || time.Until(j.RunAfter) < lateRound/2 {
		d.t.Errorf("the list keeps %+v, and the late round comes at %v", all["claims"], j.RunAfter)
	}
	return j
}

// TestErasingThatFails: one that is given up stays closed and says why, and can be asked for again. A clone that failed
// and a namespace that only came to be by writing into it can be deleted too, and a name takes a clone afterwards.
func TestErasingThatFails(t *testing.T) {
	d, ctx := deletions(t), context.Background()
	remove := func(name string) { d.must(d.s.Delete(ctx, scope.DefaultTenant, name, name, "Ana")); d.erased() }
	d.s.Leaving = func(context.Context, scope.Scope) error { return jobs.Fatal(errors.New("disk on fire")) }
	remove("claims")
	if n := entryOf(t, d.s, "claims"); n.State != Deleting || !strings.Contains(n.Error, "disk on fire") {
		t.Errorf("given up, it is %+v", n)
	}
	if err := d.s.Standing(ctx, claims); !errors.Is(err, ErrGone) {
		t.Errorf("half erased, it is open: %v", err)
	}
	d.s.Leaving = nil
	remove("claims")
	if d.part.held["claims"] != "" || entryOf(t, d.s, "claims").Name != "" {
		t.Error("asked for again, it was not erased")
	}
	d.part.fail = jobs.Fatal(errors.New("disk on fire"))
	_, err := d.s.Clone(ctx, scope.Default, []Target{{Name: "claims"}}, "Ana")
	d.must(err)
	d.run()
	if n := entryOf(t, d.s, "claims"); n.State != Failed {
		t.Errorf("the clone is %+v", n)
	}
	remove("claims")
	d.part.held["typo"] = "written"
	d.s.Served = func(context.Context) ([]scope.Scope, error) {
		return []scope.Scope{{Tenant: scope.DefaultTenant, Namespace: "typo"}}, nil
	}
	remove("typo")
	if d.part.held["claims"]+d.part.held["typo"] != "" || entryOf(t, d.s, "typo").Name != "" {
		t.Errorf("what is left: %v", d.part.held)
	}
}

// TestWorkThatRunsIsStopped: a job that runs in a namespace loses it, and the erasing comes back when it had time to
// stop.
func TestWorkThatRunsIsStopped(t *testing.T) {
	d, ctx := deletions(t), context.Background()
	_, err := d.s.Jobs.Enqueue(ctx, claims, jobs.Job{Kind: "long"})
	d.must(err)
	got, err := d.s.Jobs.Claim(ctx, jobs.Claim{Kinds: []string{"long"}, Worker: "w", N: 1, Cap: 1, Lease: time.Minute})
	if err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	d.must(d.s.Delete(ctx, scope.DefaultTenant, "claims", "claims", "Ana"))
	j, err := d.s.Jobs.Get(ctx, scope.DefaultTenant, entryOf(t, d.s, "claims").Job)
	d.must(err)
	if _, err := d.s.Erase(ctx, j); err == nil || d.part.held["claims"] == "" {
		t.Errorf("it was erased under a job that ran: %v", err)
	}
	if ok, err := d.s.Jobs.Extend(ctx, got[0].ID, "w", time.Minute); ok || err != nil {
		t.Errorf("the job goes on: %v, %v", ok, err)
	}
	d.erased()
	if d.part.held["claims"] != "" {
		t.Error("it was not erased after that")
	}
}

// Tests of the guidance of a namespace: saved, shown with its standard text, and taken back.

// guide saves what a namespace says about a part and returns the part as it is then.
func guide(t *testing.T, s *Settings, sc *commonv1.Scope, part string, g *settingsv1.Guide) *settingsv1.GuidancePart {
	t.Helper()
	r, err := s.SetGuidance(context.Background(), &settingsv1.SetGuidanceRequest{Scope: sc,
		Part: part, Guide: g})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(r.GetParts(), func(p *settingsv1.GuidancePart) bool { return p.GetPart() == part })
	if i < 0 {
		t.Fatalf("no part %s", part)
	}
	return r.GetParts()[i]
}

// TestGuidance saves what a namespace says about facts beside its other settings, and takes it back.
func TestGuidance(t *testing.T) {
	s, ctx := newService(t), context.Background()
	sc := &commonv1.Scope{Tenant: "acme", Namespace: "kb1"}
	put(t, s, "kb1", &settingsv1.Settings{Search: &settingsv1.Search{Recipe: new("bm25")}}, false)
	set := func(part string, g *settingsv1.Guide) *settingsv1.GuidancePart { return guide(t, s, sc, part, g) }
	for range 2 {
		p := set("facts", &settingsv1.Guide{Text: new(" Note prices. ")})
		if p.GetOwn().GetText() != "Note prices." || p.GetText() != "Note prices." || !p.GetStandardUsed() ||
			p.GetStandard() == "" || len(p.GetSteps()) == 0 {
			t.Fatalf("saved %v", p)
		}
	}
	if p := set("facts", &settingsv1.Guide{Replace: new(true)}); p.GetStandardUsed() || p.GetText() != "" {
		t.Fatalf("replaced by nothing %v", p)
	}
	if p := set("facts", nil); p.GetOwn() != nil || !p.GetStandardUsed() {
		t.Fatalf("taken back %v", p)
	}
	st, err := s.Get(ctx, &settingsv1.GetRequest{Scope: sc})
	if err != nil || st.GetSettings().GetSearch().GetRecipe() != "bm25" {
		t.Fatalf("the other settings: %v %v", st, err)
	}
	_, err = s.SetGuidance(ctx, &settingsv1.SetGuidanceRequest{Scope: sc, Part: "weather"})
	if rpc.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("an unknown part: %v", err)
	}
}

// Tests of the settings domain over Postgres: a Put is a new version, merge keeps unset fields, one namespace
// never sees another's settings, Effective names each field's layer and turns model steps off, and a Put is seen
// at once despite the resolver's cache.

// newService opens a fresh schema with the settings migrations and a long-lived cache.
func newService(t *testing.T) *Settings {
	t.Helper()
	d := dbtest.Schema(t, SettingsMigrations()...)
	return NewSettings(&SettingsStore{DB: d}, nil, time.Hour)
}

// put saves settings for a namespace of tenant acme.
func put(t *testing.T, s *Settings, ns string, st *settingsv1.Settings, merge bool) *settingsv1.GetResponse {
	t.Helper()
	resp, err := s.Put(context.Background(), &settingsv1.PutRequest{
		Scope: &commonv1.Scope{Tenant: "acme", Namespace: ns}, Settings: st, Merge: merge,
		Author: &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN, Id: "m1"}})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// TestPutMergeAndHistory saves twice, merging the second time, and lists both versions.
func TestPutMergeAndHistory(t *testing.T) {
	s := newService(t)
	put(t, s, "kb1", &settingsv1.Settings{Llm: &settingsv1.LLM{Off: new(true)}}, false)
	got := put(t, s, "kb1", &settingsv1.Settings{Search: &settingsv1.Search{Recipe: new("bm25")}}, true)
	if !got.GetSettings().GetLlm().GetOff() || got.GetSettings().GetSearch().GetRecipe() != "bm25" {
		t.Fatalf("merged settings %v", got.GetSettings())
	}
	if got.GetUpdatedBy().GetId() != "m1" || got.GetUpdatedAt() == "" {
		t.Fatalf("author or time missing: %v", got)
	}
	ctx := context.Background()
	h, err := s.History(ctx, &settingsv1.HistoryRequest{
		Scope: &commonv1.Scope{Tenant: "acme", Namespace: "kb1"}})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(h.GetVersions()); n != 2 {
		t.Fatalf("%d versions, want 2", n)
	}
	other, err := s.Get(ctx, &settingsv1.GetRequest{
		Scope: &commonv1.Scope{Tenant: "acme", Namespace: "kb2"}})
	if err != nil {
		t.Fatal(err)
	}
	if other.GetSettings().GetLlm() != nil {
		t.Fatalf("kb2 sees kb1's settings: %v", other.GetSettings())
	}
}

// TestEffectiveLayersAndCache shows the namespace layer, the request layer and the steps that are off, and that
// a Put is seen at once.
func TestEffectiveLayersAndCache(t *testing.T) {
	s := newService(t)
	sc := &commonv1.Scope{Tenant: "acme", Namespace: "kb1"}
	ctx := context.Background()
	eff := func(o *settingsv1.Settings) *settingsv1.EffectiveResponse {
		resp, err := s.Effective(ctx, &settingsv1.EffectiveRequest{Scope: sc, Overrides: o})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	if len(eff(nil).GetLlmStepsOff()) != 0 {
		t.Fatal("steps off before any settings")
	}
	put(t, s, "kb1", &settingsv1.Settings{Llm: &settingsv1.LLM{Off: new(true)}}, false)
	got := eff(&settingsv1.Settings{Search: &settingsv1.Search{Limit: proto.Int32(3)}})
	if got.GetSources()["llm.off"] != kset.LayerNamespace || got.GetSources()["search.limit"] != kset.LayerRequest {
		t.Fatalf("sources %v", got.GetSources())
	}
	if len(got.GetLlmStepsOff()) != len(kset.Steps()) {
		t.Fatalf("steps off %v", got.GetLlmStepsOff())
	}
	_, err := s.Effective(ctx, &settingsv1.EffectiveRequest{Scope: sc,
		Overrides: &settingsv1.Settings{Review: &settingsv1.Review{Mode: new("nope")}}})
	if rpc.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("bad overrides: %v", err)
	}
}

// TestScopeWall checks that another tenant never reads a namespace's settings.
func TestScopeWall(t *testing.T) {
	s := newService(t)
	put(t, s, "kb1", &settingsv1.Settings{Llm: &settingsv1.LLM{Off: new(true)}}, false)
	v, err := s.Store.Latest(context.Background(), scope.Scope{Tenant: "other", Namespace: "kb1"})
	if err != nil {
		t.Fatal(err)
	}
	if v != nil {
		t.Fatalf("another tenant read %v", v.Settings)
	}
}

// meeting is a database whose readers wait for each other for a moment, so that two changes that read before they lock
// both see the state before either.
type meeting struct {
	db.DB
	mu   sync.Mutex
	here int
	both chan struct{}
}

// meetingTx is a transaction of a meeting.
type meetingTx struct {
	db.Tx
	m *meeting
}

// InTx runs fn in a transaction whose reads meet.
func (m *meeting) InTx(ctx context.Context, s scope.Scope, fn func(context.Context, db.Tx) error) error {
	return m.DB.InTx(ctx, s, func(ctx context.Context, tx db.Tx) error { return fn(ctx, meetingTx{tx, m}) })
}

// Select reads, then waits for the other reader or a moment.
func (x meetingTx) Select(ctx context.Context, t *db.Table, q db.Query) ([]db.Row, error) {
	rows, err := x.Tx.Select(ctx, t, q)
	x.m.mu.Lock()
	x.m.here++
	if x.m.here == 2 {
		close(x.m.both)
	}
	x.m.mu.Unlock()
	select {
	case <-x.m.both:
	case <-time.After(150 * time.Millisecond):
	}
	return rows, err
}

// TestMergesAtOnce keeps the fields of both when two merges run at the same moment.
func TestMergesAtOnce(t *testing.T) {
	st := &SettingsStore{DB: &meeting{DB: dbtest.Schema(t, SettingsMigrations()...), both: make(chan struct{})}}
	sc, ctx := scope.Scope{Tenant: "acme", Namespace: "kb1"}, context.Background()
	var wg sync.WaitGroup
	for _, s := range []*settingsv1.Settings{{Llm: &settingsv1.LLM{Off: new(true)}},
		{Search: &settingsv1.Search{Limit: proto.Int32(3)}}} {
		wg.Go(func() {
			if _, err := st.Save(ctx, sc, s, true, nil); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	v, err := st.Latest(ctx, sc)
	if err != nil || !v.Settings.GetLlm().GetOff() || v.Settings.GetSearch().GetLimit() != 3 {
		t.Fatalf("a merge was lost: %v %v", v, err)
	}
}
