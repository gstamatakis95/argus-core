// Settings is the settings domain: each namespace's stored, versioned settings and the SettingsService
// that reads, saves and resolves them. This file is the persistence: each Put appends a version, the latest version
// is the namespace layer, and every read and write runs inside the scope wall of the caller's tenant and namespace
// and names them too.

package namespaces

import (
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1/settingsv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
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
func (s *Settings) GetGuidance(ctx context.Context, m *settingsv1.GetGuidanceRequest) (
	*settingsv1.GetGuidanceResponse, error) {
	sc, err := rpc.ScopeOf(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	return s.guidance(scope.With(ctx, sc))
}

// guidance shows every part in the context's scope.
func (s *Settings) guidance(ctx context.Context) (*settingsv1.GetGuidanceResponse, error) {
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
	return out, nil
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
func (s *Settings) SetGuidance(ctx context.Context, m *settingsv1.SetGuidanceRequest) (
	*settingsv1.GetGuidanceResponse, error) {
	sc, err := rpc.ScopeOf(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	part, err := partCalled(m.GetPart())
	if err != nil {
		return nil, err
	}
	guide, err := guideFor(part, m.GetGuide())
	if err != nil {
		return nil, err
	}
	if _, err := s.Store.Change(ctx, sc, rpc.By(ctx, m.GetAuthor()), putting(part, guide)); err != nil {
		return nil, err
	}
	s.Resolver.Forget(sc)
	return s.guidance(scope.With(ctx, sc))
}

// PreviewGuidance shows what a model is sent for the steps that read a part, with a guide that is not saved if the
// request holds one.
func (s *Settings) PreviewGuidance(ctx context.Context, m *settingsv1.PreviewGuidanceRequest) (
	*settingsv1.PreviewGuidanceResponse, error) {
	sc, err := rpc.ScopeOf(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	part, err := partCalled(m.GetPart())
	if err != nil {
		return nil, err
	}
	ctx = scope.With(ctx, sc)
	if m.GetGuide() != nil {
		guide, err := guideFor(part, m.GetGuide())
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
	return out, nil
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

// NewSettings makes the handler and a resolver whose namespace layer is the store, cached for ttl, over
// the operator's settings.
func NewSettings(st *SettingsStore, deployment *settingsv1.Settings, ttl time.Duration) *Settings {
	return &Settings{Store: st, Resolver: &kset.Resolver{Deployment: deployment, Namespace: st.Source(), TTL: ttl}}
}

// The access actions of SettingsService: reading settings is a workspace read, saving them is settings.manage.

// Calls are the procedures that the domain serves, each with the right it takes.
func (s *Settings) Calls() []rpc.Mount {
	manage, see := access.SettingsManage, access.WorkspaceRead
	return []rpc.Mount{
		rpc.Call(settingsv1connect.SettingsServiceGetProcedure, see, s.Get),
		rpc.Call(settingsv1connect.SettingsServiceEffectiveProcedure, see, s.Effective),
		rpc.Call(settingsv1connect.SettingsServiceHistoryProcedure, see, s.History),
		rpc.Call(settingsv1connect.SettingsServiceGetGuidanceProcedure, see, s.GetGuidance),
		rpc.Call(settingsv1connect.SettingsServicePreviewGuidanceProcedure, see, s.PreviewGuidance),
		rpc.Call(settingsv1connect.SettingsServiceSetGuidanceProcedure, manage, s.SetGuidance),
		rpc.Call(settingsv1connect.SettingsServicePutProcedure, manage, s.Put),
		rpc.Call(settingsv1connect.SettingsServiceListAlgorithmsProcedure, see, s.Algorithms),
		rpc.Call(settingsv1connect.SettingsServiceListPresetsProcedure, see, s.ListPresets),
		rpc.Call(settingsv1connect.SettingsServicePutPresetProcedure, manage, s.PutPreset),
		rpc.Call(settingsv1connect.SettingsServiceDeletePresetProcedure, manage, s.DeletePreset),
		rpc.Call(settingsv1connect.SettingsServiceLoadPresetProcedure, manage, s.LoadPreset),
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
func (s *Settings) Get(ctx context.Context, m *settingsv1.GetRequest) (*settingsv1.GetResponse, error) {
	sc, err := rpc.ScopeOf(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	v, err := s.Store.Latest(ctx, sc)
	if err != nil {
		return nil, err
	}
	return response(v), nil
}

// Put validates and saves the namespace's settings, then drops the resolver's cached copy.
func (s *Settings) Put(ctx context.Context, m *settingsv1.PutRequest) (*settingsv1.GetResponse, error) {
	sc, err := rpc.ScopeOf(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	if err := kset.Validate(m.GetSettings()); err != nil {
		return nil, fault.As(fault.ErrInvalid, err)
	}
	v, err := s.Store.Save(ctx, sc, m.GetSettings(), m.GetMerge(), rpc.By(ctx, m.GetAuthor()))
	if err != nil {
		return nil, err
	}
	s.changed(ctx, sc)
	return response(v), nil
}

// Effective layers every source for the scope plus the request's overrides and reports each field's layer.
func (s *Settings) Effective(ctx context.Context, m *settingsv1.EffectiveRequest) (
	*settingsv1.EffectiveResponse, error) {
	sc, err := rpc.ScopeOf(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	if err := kset.Validate(m.GetOverrides()); err != nil {
		return nil, fault.As(fault.ErrInvalid, err)
	}
	st, sources, err := s.Resolver.Resolve(scope.With(ctx, sc), m.GetOverrides())
	if err != nil {
		return nil, err
	}
	layers, err := s.Resolver.Layers(scope.With(ctx, sc))
	if err != nil {
		return nil, err
	}
	return &settingsv1.EffectiveResponse{Settings: st, Sources: sources, Layers: layers,
		LlmStepsOff: kset.StepsOff(ctx, st, kset.Steps())}, nil
}

// History lists earlier versions of the namespace's settings, newest first.
func (s *Settings) History(ctx context.Context, m *settingsv1.HistoryRequest) (*settingsv1.HistoryResponse, error) {
	sc, err := rpc.ScopeOf(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	vs, err := s.Store.History(ctx, sc, int(m.GetLimit()))
	if err != nil {
		return nil, err
	}
	out := &settingsv1.HistoryResponse{}
	for _, v := range vs {
		out.Versions = append(out.Versions, response(v))
	}
	return out, nil
}

// Algorithms lists what every stage of the work can run.
func (s *Settings) Algorithms(context.Context, *settingsv1.ListAlgorithmsRequest) (
	*settingsv1.ListAlgorithmsResponse, error) {
	out := &settingsv1.ListAlgorithmsResponse{}
	for _, a := range algo.List() {
		params, err := structpb.NewStruct(a.Params)
		if err != nil {
			return nil, err
		}
		out.Algorithms = append(out.Algorithms, &settingsv1.AlgorithmInfo{Stage: a.Stage, Name: a.Name,
			Title: cmp.Or(a.Title, a.Name), Does: a.Doc, Standard: a.Default, Experimental: a.Experimental,
			Params: params})
	}
	return out, nil
}

// Presets: settings of some parts of the work under a name. They belong to the workspace, so that what works in one
// namespace can be loaded in another. Loading one is one more version of the settings of a namespace, so what it had
// before stays in its history.

// The parts of the work that a preset can be about.
const (
	PartAsking   = "asking"
	PartReading  = "reading"
	PartGrouping = "grouping"
)

// presetParts are the parts in the order of the work.
var presetParts = []string{PartReading, PartGrouping, PartAsking}

// Limits of a preset.
const (
	longestPreset  = 60  // characters of its name
	longestGoodFor = 200 // characters of what it is good for
	mostPresets    = 200 // presets of a workspace
)

// presets is the table of them, in the default namespace of a workspace.
var presets = &db.Table{Name: "preset", Key: "name", Columns: []db.Column{{Name: "name"}, {Name: "good_for"},
	{Name: "parts", Type: db.JSON}, {Name: "body", Type: db.JSON}, {Name: "author_kind"}, {Name: "author"},
	{Name: "updated_at", Type: db.Time}}}

// builtIn are the presets that come with Argus. Each changes one thing, and leaves the rest as it is.
func builtIn() []*settingsv1.Preset {
	one := func(name, goodFor string, search *settingsv1.Search) *settingsv1.Preset {
		return &settingsv1.Preset{Name: name, GoodFor: goodFor, Parts: []string{PartAsking}, BuiltIn: true,
			Settings: &settingsv1.Settings{Search: search}}
	}
	return []*settingsv1.Preset{
		one("Exact words", "Names, numbers, codes", &settingsv1.Search{VectorWeight: new(0.0)}),
		one("Wide", "When little is found", &settingsv1.Search{Candidates: new(int32(100))}),
		one("Near first", "Who is linked to whom", &settingsv1.Search{Reranker: new("near")}),
		one("No repeats", "Many copies of one text", &settingsv1.Search{Reranker: new("diverse")}),
	}
}

// partOf is the part of the work that a field of the settings belongs to, empty for one that no preset holds.
func partOf(path string) string {
	group, rest, _ := strings.Cut(path, ".")
	stage, _, _ := strings.Cut(rest, ".")
	switch {
	case path == "search.embedder":
		return ""
	case group == "search", group == "ask", group == "algorithms" && stage == "reranker":
		return PartAsking
	case group == "extraction", group == "evidence", group == "knowledge", group == "review":
		return PartReading
	case group != "algorithms":
		return ""
	case strings.HasPrefix(stage, "cluster_"), strings.HasPrefix(stage, "taxonomy_"),
		slices.Contains([]string{"topics", "patterns", "pattern_fields", "themes"}, stage):
		return PartGrouping
	}
	return PartReading
}

// sift clears the fields of settings that keep does not want. An algorithm stays or goes with its parameters.
func sift(st *settingsv1.Settings, keep func(path string) bool) {
	st.ProtoReflect().Range(func(group protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		name := string(group.Name())
		if group.IsMap() {
			for stage := range st.Algorithms {
				if !keep(name + "." + stage) {
					delete(st.Algorithms, stage)
				}
			}
			return true
		}
		m := v.Message()
		m.Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
			if !keep(name + "." + string(fd.Name())) {
				m.Clear(fd)
			}
			return true
		})
		if proto.Size(m.Interface()) == 0 {
			st.ProtoReflect().Clear(group)
		}
		return true
	})
}

// load puts a preset into the settings of a namespace.
func load(p *settingsv1.Preset) func(body *settingsv1.Settings) {
	return func(body *settingsv1.Settings) {
		if p.Whole {
			sift(body, func(path string) bool { return !slices.Contains(p.Parts, partOf(path)) })
		}
		kset.Merge(body, p.Settings, "", nil)
	}
}

// checkPreset puts the texts of a request in order and refuses what cannot be a preset.
func checkPreset(m *settingsv1.PutPresetRequest) error {
	m.Name, m.GoodFor = strings.TrimSpace(m.GetName()), strings.TrimSpace(m.GetGoodFor())
	if m.Name == "" || utf8.RuneCountInString(m.Name) > longestPreset {
		return fault.Invalid("a preset needs a name of at most %d characters", longestPreset)
	}
	if utf8.RuneCountInString(m.GoodFor) > longestGoodFor {
		return fault.Invalid("good_for may have at most %d characters", longestGoodFor)
	}
	for _, p := range builtIn() {
		if strings.EqualFold(p.Name, m.Name) {
			return fault.Conflict("%q comes with Argus. Choose another name", p.Name)
		}
	}
	for _, part := range m.Parts {
		if !slices.Contains(presetParts, part) {
			return fault.Invalid("parts must be some of %v", presetParts)
		}
	}
	if len(m.Parts) == 0 {
		m.Parts = presetParts
	}
	return nil
}

// held are the settings that go into a preset: those of a file, which may hold nothing else, or what all layers of
// the namespace say above the defaults, with changes that nobody saved yet.
func (s *Settings) held(ctx context.Context, m *settingsv1.PutPresetRequest) (*settingsv1.Settings, error) {
	in := func(path string) bool { return slices.Contains(m.Parts, partOf(path)) }
	if m.Settings != nil {
		out := proto.CloneOf(m.Settings)
		sift(out, in)
		if !proto.Equal(out, m.Settings) {
			return nil, fault.Invalid("a preset holds only settings of its parts, and no models, limits or guidance")
		}
		if err := kset.Validate(out); err != nil {
			return nil, fault.As(fault.ErrInvalid, err)
		}
		return out, nil
	}
	layers, err := s.Resolver.Layers(ctx)
	if err != nil {
		return nil, err
	}
	out := &settingsv1.Settings{}
	for _, name := range []string{kset.LayerDeployment, kset.LayerTenant, kset.LayerNamespace} {
		kset.Merge(out, layers[name], name, nil)
	}
	kset.Merge(out, m.Changes, kset.LayerNamespace, nil)
	sift(out, in)
	if err := kset.Validate(out); err != nil {
		return nil, fault.As(fault.ErrInvalid, err)
	}
	return out, nil
}

// workspace is where the presets of a tenant are.
func workspace(tenant string) (scope.Scope, error) { return scope.New(tenant, scope.DefaultNamespace) }

// PutPreset saves a preset.
func (s *Settings) PutPreset(ctx context.Context, m *settingsv1.PutPresetRequest) (*settingsv1.Preset, error) {
	sc, err := rpc.ScopeOf(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	if err := checkPreset(m); err != nil {
		return nil, err
	}
	st, err := s.held(scope.With(ctx, sc), m)
	if err != nil {
		return nil, err
	}
	p := &settingsv1.Preset{Name: m.Name, GoodFor: m.GoodFor, Parts: m.Parts, Settings: st, Whole: true,
		UpdatedAt: time.Now().UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano),
		UpdatedBy: rpc.By(ctx, m.GetAuthor())}
	return p, s.Store.putPreset(ctx, sc.Tenant, p)
}

// putPreset writes a preset in the place of the one with its name.
func (s *SettingsStore) putPreset(ctx context.Context, tenant string, p *settingsv1.Preset) error {
	sc, err := workspace(tenant)
	if err != nil {
		return err
	}
	body, err := protojson.Marshal(p.Settings)
	if err != nil {
		return err
	}
	return s.DB.InTx(ctx, sc, func(ctx context.Context, tx db.Tx) error {
		if err := tx.Lock(ctx, "presets\x1f"+tenant, false); err != nil {
			return err
		}
		if _, err := tx.Delete(ctx, presets, expr.Eq("name", p.Name)); err != nil {
			return err
		}
		n, err := tx.Aggregate(ctx, presets, nil, nil, db.Agg{Fn: "count"})
		if err != nil {
			return err
		}
		if n[0].Aggs[0].(int64) >= mostPresets {
			return fault.Conflict("the workspace has %d presets, the most there can be. Delete one first", mostPresets)
		}
		at, err := time.Parse(time.RFC3339Nano, p.UpdatedAt)
		if err != nil {
			return err
		}
		_, err = tx.Insert(ctx, presets, presets.Names(), []db.Row{{"name": p.Name, "good_for": p.GoodFor,
			"parts": p.Parts, "body": json.RawMessage(body), "author_kind": p.UpdatedBy.GetKind().String(),
			"author": p.UpdatedBy.GetId(), "updated_at": at}})
		return err
	})
}

// presets reads those of a workspace by name, after the ones that come with Argus.
func (s *SettingsStore) presets(ctx context.Context, tenant string) ([]*settingsv1.Preset, error) {
	sc, err := workspace(tenant)
	if err != nil {
		return nil, err
	}
	out := builtIn()
	err = s.DB.InTx(ctx, sc, func(ctx context.Context, tx db.Tx) error {
		rows, err := tx.Select(ctx, presets, db.Query{Order: []expr.Order{expr.Asc("name")}})
		if err != nil {
			return err
		}
		for _, r := range rows {
			v, err := versionOf(db.Row{"body": r["body"], "created_at": r["updated_at"],
				"author_kind": r["author_kind"], "author": r["author"]})
			if err != nil {
				return err
			}
			p := &settingsv1.Preset{Settings: v.Settings, Whole: true, UpdatedBy: v.By,
				UpdatedAt: v.UpdatedAt.UTC().Format(time.RFC3339Nano)}
			p.Name, _ = r["name"].(string)
			p.GoodFor, _ = r["good_for"].(string)
			parts, _ := r["parts"].([]any)
			for _, x := range parts {
				p.Parts = append(p.Parts, fmt.Sprint(x))
			}
			out = append(out, p)
		}
		return nil
	})
	return out, err
}

// erasePresets deletes those of a workspace.
func (s *SettingsStore) erasePresets(ctx context.Context, tenant string, where expr.Expr) (int, error) {
	sc, err := workspace(tenant)
	if err != nil {
		return 0, err
	}
	gone := 0
	err = s.DB.InTx(ctx, sc, func(ctx context.Context, tx db.Tx) error {
		keys, err := tx.Delete(ctx, presets, where)
		gone = len(keys)
		return err
	})
	return gone, err
}

// EraseTenant deletes what a workspace keeps beside the settings of its namespaces.
func (s *SettingsStore) EraseTenant(ctx context.Context, tenant string) error {
	_, err := s.erasePresets(ctx, tenant, nil)
	return err
}

// preset finds one by its name.
func (s *SettingsStore) preset(ctx context.Context, tenant, name string) (*settingsv1.Preset, error) {
	all, err := s.presets(ctx, tenant)
	if err != nil {
		return nil, err
	}
	for _, p := range all {
		if p.Name == name {
			return p, nil
		}
	}
	return nil, fault.NotFound("there is no preset %q", name)
}

// ListPresets lists the presets with what each would change in the namespace.
func (s *Settings) ListPresets(ctx context.Context, m *settingsv1.ListPresetsRequest) (
	*settingsv1.ListPresetsResponse, error) {
	sc, err := rpc.ScopeOf(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	all, err := s.Store.presets(ctx, sc.Tenant)
	if err != nil {
		return nil, err
	}
	ctx = scope.With(ctx, sc)
	now, _, err := s.Resolver.Resolve(ctx, nil)
	if err != nil {
		return nil, err
	}
	for _, p := range all {
		if p.Result, _, err = s.Resolver.Resolve(kset.WithDraft(ctx, load(p)), nil); err != nil {
			return nil, err
		}
		if p.Changes, err = changes(now, p.Result); err != nil {
			return nil, err
		}
	}
	return &settingsv1.ListPresetsResponse{Presets: all}, nil
}

// changes names the fields in which two settings differ.
func changes(a, b *settingsv1.Settings) ([]string, error) {
	was, err := fields(a)
	if err != nil {
		return nil, err
	}
	is, err := fields(b)
	if err != nil {
		return nil, err
	}
	var out []string
	for path, v := range is {
		if was[path] != v {
			out = append(out, path)
		}
	}
	for path := range was {
		if _, ok := is[path]; !ok {
			out = append(out, path)
		}
	}
	slices.Sort(out)
	return out, nil
}

// fields are the values of settings as text, by their paths.
func fields(st *settingsv1.Settings) (map[string]string, error) {
	raw, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(st)
	if err != nil {
		return nil, err
	}
	var tree map[string]any
	if err := json.Unmarshal(raw, &tree); err != nil {
		return nil, err
	}
	out := map[string]string{}
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		m, ok := v.(map[string]any)
		if !ok {
			out[prefix] = fmt.Sprint(v)
			return
		}
		for k, x := range m {
			walk(strings.TrimPrefix(prefix+"."+k, "."), x)
		}
	}
	walk("", tree)
	return out, nil
}

// DeletePreset deletes a preset. Namespaces that loaded it keep their settings.
func (s *Settings) DeletePreset(ctx context.Context, m *settingsv1.DeletePresetRequest) (
	*settingsv1.DeletePresetResponse, error) {
	sc, err := rpc.ScopeOf(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	p, err := s.Store.preset(ctx, sc.Tenant, m.GetName())
	if err != nil {
		return nil, err
	}
	if p.BuiltIn {
		return nil, fault.Conflict("%q comes with Argus and stays", p.Name)
	}
	_, err = s.Store.erasePresets(ctx, sc.Tenant, expr.Eq("name", p.Name))
	return &settingsv1.DeletePresetResponse{}, err
}

// LoadPreset saves the settings of a preset for the namespace.
func (s *Settings) LoadPreset(ctx context.Context, m *settingsv1.LoadPresetRequest) (*settingsv1.GetResponse, error) {
	sc, err := rpc.ScopeOf(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	p, err := s.Store.preset(ctx, sc.Tenant, m.GetName())
	if err != nil {
		return nil, err
	}
	v, err := s.Store.Change(ctx, sc, rpc.By(ctx, m.GetAuthor()), load(p))
	if err != nil {
		return nil, err
	}
	s.changed(ctx, sc)
	return response(v), nil
}

// WithPreset returns a context in which the namespace has the settings of a preset, without saving anything. An empty
// name leaves everything as it is.
func (s *Settings) WithPreset(ctx context.Context, name string) (context.Context, error) {
	if name == "" {
		return ctx, nil
	}
	p, err := s.Store.preset(ctx, scope.Of(ctx).Tenant, name)
	if err != nil {
		return ctx, err
	}
	return kset.WithDraft(ctx, load(p)), nil
}

// changed tells everybody who keeps the settings of a scope that there are new ones.
func (s *Settings) changed(ctx context.Context, sc scope.Scope) {
	s.Resolver.Forget(sc)
	if s.Saved != nil {
		s.Saved(ctx, sc)
	}
}
