// Tests of the settings domain over Postgres: a Put is a new version, merge keeps unset fields, one namespace
// never sees another's settings, Effective names each field's layer and turns model steps off, and a Put is seen
// at once despite the resolver's cache.

package settings

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	settingsv1 "github.com/gstamatakis95/argus-core/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
)

// newService opens a fresh schema with the settings migrations and a long-lived cache.
func newService(t *testing.T) *Service {
	t.Helper()
	d := dbtest.Schema(t, Migrations()...)
	return NewService(&Store{DB: d}, time.Hour)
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
	put(t, s, "kb1", &settingsv1.Settings{Llm: &settingsv1.LLM{Off: proto.Bool(true)}}, false)
	got := put(t, s, "kb1", &settingsv1.Settings{Search: &settingsv1.Search{Recipe: proto.String("bm25")}}, true)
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
	put(t, s, "kb1", &settingsv1.Settings{Llm: &settingsv1.LLM{Off: proto.Bool(true)}}, false)
	got := eff(&settingsv1.Settings{Search: &settingsv1.Search{Limit: proto.Int32(3)}})
	if got.GetSources()["llm.off"] != kset.LayerNamespace || got.GetSources()["search.limit"] != kset.LayerRequest {
		t.Fatalf("sources %v", got.GetSources())
	}
	if len(got.GetLlmStepsOff()) != len(kset.Steps()) {
		t.Fatalf("steps off %v", got.GetLlmStepsOff())
	}
	_, err := s.Effective(ctx, connect.NewRequest(&settingsv1.EffectiveRequest{Scope: sc,
		Overrides: &settingsv1.Settings{Review: &settingsv1.Review{Mode: proto.String("nope")}}}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("bad overrides: %v", err)
	}
}

// TestScopeWall checks that another tenant never reads a namespace's settings.
func TestScopeWall(t *testing.T) {
	s := newService(t)
	put(t, s, "kb1", &settingsv1.Settings{Llm: &settingsv1.LLM{Off: proto.Bool(true)}}, false)
	v, err := s.Store.Latest(context.Background(), scope.Scope{Tenant: "other", Namespace: "kb1"})
	if err != nil {
		t.Fatal(err)
	}
	if v != nil {
		t.Fatalf("another tenant read %v", v.Settings)
	}
}
