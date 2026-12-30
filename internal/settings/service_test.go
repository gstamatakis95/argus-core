// Tests of the settings domain over Postgres: a Put is a new version, merge keeps unset fields, one namespace
// never sees another's settings, Effective names each field's layer and turns model steps off, and a Put is seen
// at once despite the resolver's cache.

package settings

import (
	"context"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
)

// newService opens a fresh schema with the settings migrations and a long-lived cache.
func newService(t *testing.T) *Service {
	t.Helper()
	d := dbtest.Schema(t, Migrations()...)
	return NewService(&Store{DB: d}, nil, time.Hour)
}

// put saves settings for a namespace of tenant acme.
func put(t *testing.T, s *Service, ns string, st *settingsv1.Settings, merge bool) *settingsv1.GetResponse {
	t.Helper()
	resp, err := s.Put(context.Background(), connect.NewRequest(&settingsv1.PutRequest{
		Scope: &commonv1.Scope{Tenant: "acme", Namespace: ns}, Settings: st, Merge: merge,
		Author: &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN, Id: "m1"}}))
	if err != nil {
		t.Fatal(err)
	}
	return resp.Msg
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
	h, err := s.History(ctx, connect.NewRequest(&settingsv1.HistoryRequest{
		Scope: &commonv1.Scope{Tenant: "acme", Namespace: "kb1"}}))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(h.Msg.GetVersions()); n != 2 {
		t.Fatalf("%d versions, want 2", n)
	}
	other, err := s.Get(ctx, connect.NewRequest(&settingsv1.GetRequest{
		Scope: &commonv1.Scope{Tenant: "acme", Namespace: "kb2"}}))
	if err != nil {
		t.Fatal(err)
	}
	if other.Msg.GetSettings().GetLlm() != nil {
		t.Fatalf("kb2 sees kb1's settings: %v", other.Msg.GetSettings())
	}
}

// TestEffectiveLayersAndCache shows the namespace layer, the request layer and the steps that are off, and that
// a Put is seen at once.
func TestEffectiveLayersAndCache(t *testing.T) {
	s := newService(t)
	sc := &commonv1.Scope{Tenant: "acme", Namespace: "kb1"}
	ctx := context.Background()
	eff := func(o *settingsv1.Settings) *settingsv1.EffectiveResponse {
		resp, err := s.Effective(ctx, connect.NewRequest(&settingsv1.EffectiveRequest{Scope: sc, Overrides: o}))
		if err != nil {
			t.Fatal(err)
		}
		return resp.Msg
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
	_, err := s.Effective(ctx, connect.NewRequest(&settingsv1.EffectiveRequest{Scope: sc,
		Overrides: &settingsv1.Settings{Review: &settingsv1.Review{Mode: new("nope")}}}))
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
	st := &Store{DB: &meeting{DB: dbtest.Schema(t, Migrations()...), both: make(chan struct{})}}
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
