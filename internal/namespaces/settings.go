// Settings is the settings domain: each namespace's stored, versioned settings and the SettingsService
// that reads, saves and resolves them. This file is the persistence: each Put appends a version, the latest version
// is the namespace layer, and every read and write runs inside the scope wall of the caller's tenant and namespace
// and names them too.

package namespaces

import (
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1/settingsv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/guidance"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// SettingsSchema is the settings domain's Postgres schema.
const SettingsSchema = "settings"

//go:embed migrations/*.sql
var migrationFiles embed.FS

// SettingsMigrations returns what makes the tables of the schema, with scope_wall() before them.
func SettingsMigrations() []fs.FS {
	return []fs.FS{store.Wall(), store.Files(migrationFiles)}
}

// OpenSettings connects to the settings schema and applies its migrations.
func OpenSettings(ctx context.Context, url string) (db.DB, error) {
	d, err := db.Open(ctx, url, SettingsSchema)
	if err != nil {
		return nil, err
	}
	if err := d.Migrate(ctx, SettingsMigrations()...); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

// SettingsVersion is one saved version of a namespace's settings.
type SettingsVersion struct {
	Settings  *settingsv1.Settings
	UpdatedAt time.Time
	By        *commonv1.Author
}

// saved is the table: a row per saved version, numbered as they came.
var saved = &db.Table{Name: "namespace_settings", Key: "seq", Serial: true, Columns: []db.Column{
	{Name: "seq", Type: db.Integer}, {Name: "body", Type: db.JSON}, {Name: "author_kind"}, {Name: "author"},
	{Name: "created_at", Type: db.Time}}}

// SettingsStore keeps namespace settings.
type SettingsStore struct {
	DB db.DB
}

// Latest returns the namespace's current version, or nil when it has never been saved.
func (s *SettingsStore) Latest(ctx context.Context, sc scope.Scope) (*SettingsVersion, error) {
	vs, err := s.History(ctx, sc, 1)
	if err != nil || len(vs) == 0 {
		return nil, err
	}
	return vs[0], nil
}

// History returns up to limit versions, newest first. A limit of zero or less means 50.
func (s *SettingsStore) History(ctx context.Context, sc scope.Scope, limit int) ([]*SettingsVersion, error) {
	if limit <= 0 {
		limit = 50
	}
	var out []*SettingsVersion
	err := s.DB.InTx(ctx, sc, func(ctx context.Context, tx db.Tx) error {
		rows, err := tx.Select(ctx, saved, db.Query{Order: []expr.Order{expr.Desc("seq")}, Limit: limit})
		if err != nil {
			return err
		}
		for _, r := range rows {
			v, err := versionOf(r)
			if err != nil {
				return err
			}
			out = append(out, v)
		}
		return nil
	})
	return out, err
}

// versionOf reads one row of namespace_settings.
func versionOf(r db.Row) (*SettingsVersion, error) {
	body, err := json.Marshal(r["body"])
	if err != nil {
		return nil, err
	}
	v := &SettingsVersion{Settings: &settingsv1.Settings{}}
	if err := protojson.Unmarshal(body, v.Settings); err != nil {
		return nil, err
	}
	v.UpdatedAt, _ = r["created_at"].(time.Time)
	kind, _ := r["author_kind"].(string)
	who, _ := r["author"].(string)
	v.By = &commonv1.Author{Kind: commonv1.AuthorKind(commonv1.AuthorKind_value[kind]), Id: who}
	return v, nil
}

// alone keeps every other change of the scope's settings out until the transaction ends.
func alone(ctx context.Context, tx db.Tx, sc scope.Scope) error {
	return tx.Lock(ctx, "settings\x1f"+sc.Key(), false)
}

// Save appends a version. With merge, the set fields of st are layered on the current version first. Saves of one scope
// run one after another, so a merge never works from a version that is no longer the current one.
func (s *SettingsStore) Save(ctx context.Context, sc scope.Scope, st *settingsv1.Settings, merge bool,
	by *commonv1.Author) (*SettingsVersion, error) {
	if st == nil {
		return nil, fault.Invalid("settings are required")
	}
	return s.Change(ctx, sc, by, func(body *settingsv1.Settings) {
		if !merge {
			proto.Reset(body)
		}
		kset.Merge(body, st, "", nil)
	})
}

// Change appends a version that edit makes from the current one, which is empty when nothing was ever saved.
func (s *SettingsStore) Change(ctx context.Context, sc scope.Scope, by *commonv1.Author,
	edit func(body *settingsv1.Settings)) (*SettingsVersion, error) {
	body := &settingsv1.Settings{}
	var out *SettingsVersion
	err := s.DB.InTx(ctx, sc, func(ctx context.Context, tx db.Tx) error {
		if err := alone(ctx, tx, sc); err != nil {
			return err
		}
		cur, err := s.Latest(ctx, sc)
		if err != nil {
			return err
		}
		if cur != nil {
			kset.Merge(body, cur.Settings, "", nil)
		}
		edit(body)
		raw, err := protojson.Marshal(body)
		if err != nil {
			return err
		}
		v := &SettingsVersion{Settings: body, By: by, UpdatedAt: time.Now().UTC().Truncate(time.Microsecond)}
		_, err = tx.Insert(ctx, saved, []string{"body", "author_kind", "author", "created_at"}, []db.Row{{
			"body": json.RawMessage(raw), "author_kind": by.GetKind().String(), "author": by.GetId(),
			"created_at": v.UpdatedAt}})
		out = v
		return err
	})
	return out, err
}

// Source returns the namespace layer for the resolver.
func (s *SettingsStore) Source() kset.Source {
	return func(ctx context.Context, sc scope.Scope) (*settingsv1.Settings, error) {
		v, err := s.Latest(ctx, sc)
		if err != nil || v == nil {
			return nil, err
		}
		return v.Settings, nil
	}
}

// The access actions of SettingsService: reading settings is a workspace read, saving them is settings.manage.

// init registers the actions of the service's procedures.
func init() {
	access.Register(map[string]string{
		settingsv1connect.SettingsServiceGetProcedure:             access.WorkspaceRead,
		settingsv1connect.SettingsServiceEffectiveProcedure:       access.WorkspaceRead,
		settingsv1connect.SettingsServiceHistoryProcedure:         access.WorkspaceRead,
		settingsv1connect.SettingsServiceGetGuidanceProcedure:     access.WorkspaceRead,
		settingsv1connect.SettingsServicePreviewGuidanceProcedure: access.WorkspaceRead,
		settingsv1connect.SettingsServiceSetGuidanceProcedure:     access.SettingsManage,
		settingsv1connect.SettingsServicePutProcedure:             access.SettingsManage,
	})
}

// Copying a namespace's settings, with their history, into another namespace, and erasing those of one.

// Clone replaces the settings of a scope by the versions another scope had saved by asOf.
func (s *SettingsStore) Clone(ctx context.Context, from, to scope.Scope, asOf time.Time) (int, error) {
	cols := []string{"body", "author_kind", "author", "created_at"}
	var rows []db.Row
	err := s.DB.InTx(ctx, from, func(ctx context.Context, tx db.Tx) error {
		var err error
		rows, err = tx.Select(ctx, saved, db.Query{Where: expr.Le("created_at", asOf),
			Order: []expr.Order{expr.Asc("seq")}, Cols: cols})
		return err
	})
	if err != nil {
		return 0, err
	}
	return len(rows), s.DB.InTx(ctx, to, func(ctx context.Context, tx db.Tx) error {
		if err := alone(ctx, tx, to); err != nil {
			return err
		}
		if _, err := tx.Delete(ctx, saved, nil); err != nil {
			return err
		}
		_, err := tx.Insert(ctx, saved, cols, rows)
		return err
	})
}

// Erase deletes the settings of a scope with their history.
func (s *SettingsStore) Erase(ctx context.Context, sc scope.Scope) error {
	return s.DB.InTx(ctx, sc, func(ctx context.Context, tx db.Tx) error {
		if err := alone(ctx, tx, sc); err != nil {
			return err
		}
		_, err := tx.Delete(ctx, saved, nil)
		return err
	})
}

// First is when the settings of a scope were first saved, zero when never.
func (s *SettingsStore) First(ctx context.Context, sc scope.Scope) (time.Time, error) {
	return db.Earliest(ctx, s.DB, sc, saved, "created_at")
}

// Guidance as people see and change it: each part of the work with its standard text, what every layer says and the
// steps that read it. What a namespace says is one more version of its settings.

// GetGuidance shows every part that people can guide in the scope.
func (s *Settings) GetGuidance(ctx context.Context, req *connect.Request[settingsv1.GetGuidanceRequest]) (
	*connect.Response[settingsv1.GetGuidanceResponse], error) {
	sc, err := rpc.ScopeOf(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	return s.guidance(scope.With(ctx, sc))
}

// guidance shows every part in the context's scope.
func (s *Settings) guidance(ctx context.Context) (*connect.Response[settingsv1.GetGuidanceResponse], error) {
	layers, err := s.Resolver.Guidance(ctx)
	if err != nil {
		return nil, err
	}
	st, _, err := s.Resolver.Resolve(ctx, nil)
	if err != nil {
		return nil, err
	}
	out := &settingsv1.GetGuidanceResponse{}
	for _, p := range guidance.Parts() {
		all := p.Of(layers.All)
		out.Parts = append(out.Parts, &settingsv1.GuidancePart{Part: p.Name, Title: p.Title, Does: p.Does,
			Example: p.Example, Standard: p.Standard(), StandardUsed: !all.GetReplace(), Own: p.Of(layers.Own),
			Above: p.Of(layers.Above).GetText(), Text: all.GetText(), Steps: p.Steps,
			StepsOff: kset.StepsOff(ctx, st, p.Steps)})
	}
	return connect.NewResponse(out), nil
}

// partCalled finds a part by its name.
func partCalled(name string) (guidance.Part, error) {
	parts := guidance.Parts()
	names := make([]string, len(parts))
	for i, p := range parts {
		if p.Name == name {
			return p, nil
		}
		names[i] = p.Name
	}
	return guidance.Part{}, fault.Invalid("part must be one of %v", names)
}

// guideFor checks a guide for a part and returns it the way it is saved. One with no text that replaces nothing is
// none.
func guideFor(part guidance.Part, g *settingsv1.Guide) (*settingsv1.Guide, error) {
	text := strings.TrimSpace(g.GetText())
	if text == "" && !g.GetReplace() {
		return nil, nil
	}
	guide, said := &settingsv1.Guide{Text: &text, Replace: new(g.GetReplace())}, &settingsv1.Guidance{}
	part.Put(said, guide)
	if err := kset.Validate(&settingsv1.Settings{Guidance: said}); err != nil {
		return nil, fault.As(fault.ErrInvalid, err)
	}
	return guide, nil
}

// putting is the change to a namespace's settings that saves a guide for a part.
func putting(part guidance.Part, guide *settingsv1.Guide) func(*settingsv1.Settings) {
	return func(body *settingsv1.Settings) {
		if body.Guidance == nil {
			body.Guidance = &settingsv1.Guidance{}
		}
		part.Put(body.Guidance, guide)
	}
}

// SetGuidance saves what the namespace says about one part, and answers with all of them.
func (s *Settings) SetGuidance(ctx context.Context, req *connect.Request[settingsv1.SetGuidanceRequest]) (
	*connect.Response[settingsv1.GetGuidanceResponse], error) {
	sc, err := rpc.ScopeOf(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	part, err := partCalled(req.Msg.GetPart())
	if err != nil {
		return nil, err
	}
	guide, err := guideFor(part, req.Msg.GetGuide())
	if err != nil {
		return nil, err
	}
	if _, err := s.Store.Change(ctx, sc, rpc.By(ctx, req.Msg.GetAuthor()), putting(part, guide)); err != nil {
		return nil, err
	}
	s.Resolver.Forget(sc)
	return s.guidance(scope.With(ctx, sc))
}

// PreviewGuidance shows what a model is sent for the steps that read a part, with a guide that is not saved if the
// request holds one.
func (s *Settings) PreviewGuidance(ctx context.Context, req *connect.Request[settingsv1.PreviewGuidanceRequest]) (
	*connect.Response[settingsv1.PreviewGuidanceResponse], error) {
	sc, err := rpc.ScopeOf(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	part, err := partCalled(req.Msg.GetPart())
	if err != nil {
		return nil, err
	}
	ctx = scope.With(ctx, sc)
	if req.Msg.GetGuide() != nil {
		guide, err := guideFor(part, req.Msg.GetGuide())
		if err != nil {
			return nil, err
		}
		ctx = kset.WithDraft(ctx, putting(part, guide))
	}
	st, _, err := s.Resolver.Resolve(ctx, nil)
	if err != nil {
		return nil, err
	}
	off, out := kset.StepsOff(ctx, st, part.Steps), &settingsv1.PreviewGuidanceResponse{}
	for _, step := range part.Steps {
		p, err := s.Prompt(ctx, step)
		if err != nil {
			return nil, err
		}
		out.Prompts = append(out.Prompts, &settingsv1.GuidedPrompt{Step: step, System: p.System, Message: p.Message,
			Said: guidance.Said(ctx, guidance.Reading(step)...), Off: slices.Contains(off, step)})
	}
	return connect.NewResponse(out), nil
}

// The SettingsService handler: read and save a namespace's settings, show the effective settings with the layer
// each field came from, and list earlier versions.

// Settings implements SettingsService over a Store and the resolver it feeds.
type Settings struct {
	Store    *SettingsStore
	Resolver *kset.Resolver
	// Prompt is the prompt of a model step as the domain that does it sends it.
	Prompt func(ctx context.Context, step string) (guidance.Prompt, error)
	// Saved is told of a scope whose settings changed, nil for nobody.
	Saved func(ctx context.Context, sc scope.Scope)
}

var _ settingsv1connect.SettingsServiceHandler = (*Settings)(nil)

// NewSettings makes the handler and a resolver whose namespace layer is the store, cached for ttl, over
// the operator's settings.
func NewSettings(st *SettingsStore, deployment *settingsv1.Settings, ttl time.Duration) *Settings {
	return &Settings{Store: st, Resolver: &kset.Resolver{Deployment: deployment, Namespace: st.Source(), TTL: ttl}}
}

// Mount returns the service's route for rpc.Server.
func (s *Settings) Mount() rpc.Mount {
	return func(opts ...connect.HandlerOption) (string, http.Handler) {
		return settingsv1connect.NewSettingsServiceHandler(s, opts...)
	}
}

// response turns a version into a GetResponse. A namespace that was never saved answers empty settings.
func response(v *SettingsVersion) *settingsv1.GetResponse {
	if v == nil {
		return &settingsv1.GetResponse{Settings: &settingsv1.Settings{}}
	}
	return &settingsv1.GetResponse{Settings: v.Settings, UpdatedAt: v.UpdatedAt.UTC().Format(time.RFC3339Nano),
		UpdatedBy: v.By}
}

// Get returns the namespace's stored settings (only the fields it sets).
func (s *Settings) Get(ctx context.Context, req *connect.Request[settingsv1.GetRequest]) (
	*connect.Response[settingsv1.GetResponse], error) {
	sc, err := rpc.ScopeOf(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	v, err := s.Store.Latest(ctx, sc)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(response(v)), nil
}

// Put validates and saves the namespace's settings, then drops the resolver's cached copy.
func (s *Settings) Put(ctx context.Context, req *connect.Request[settingsv1.PutRequest]) (
	*connect.Response[settingsv1.GetResponse], error) {
	sc, err := rpc.ScopeOf(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	if err := kset.Validate(req.Msg.GetSettings()); err != nil {
		return nil, fault.As(fault.ErrInvalid, err)
	}
	v, err := s.Store.Save(ctx, sc, req.Msg.GetSettings(), req.Msg.GetMerge(), rpc.By(ctx, req.Msg.GetAuthor()))
	if err != nil {
		return nil, err
	}
	s.Resolver.Forget(sc)
	if s.Saved != nil {
		s.Saved(ctx, sc)
	}
	return connect.NewResponse(response(v)), nil
}

// Effective layers every source for the scope plus the request's overrides and reports each field's layer.
func (s *Settings) Effective(ctx context.Context, req *connect.Request[settingsv1.EffectiveRequest]) (
	*connect.Response[settingsv1.EffectiveResponse], error) {
	sc, err := rpc.ScopeOf(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	if err := kset.Validate(req.Msg.GetOverrides()); err != nil {
		return nil, fault.As(fault.ErrInvalid, err)
	}
	st, sources, err := s.Resolver.Resolve(scope.With(ctx, sc), req.Msg.GetOverrides())
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&settingsv1.EffectiveResponse{Settings: st, Sources: sources,
		LlmStepsOff: kset.StepsOff(ctx, st, kset.Steps())}), nil
}

// History lists earlier versions of the namespace's settings, newest first.
func (s *Settings) History(ctx context.Context, req *connect.Request[settingsv1.HistoryRequest]) (
	*connect.Response[settingsv1.HistoryResponse], error) {
	sc, err := rpc.ScopeOf(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	vs, err := s.Store.History(ctx, sc, int(req.Msg.GetLimit()))
	if err != nil {
		return nil, err
	}
	out := &settingsv1.HistoryResponse{}
	for _, v := range vs {
		out.Versions = append(out.Versions, response(v))
	}
	return connect.NewResponse(out), nil
}
