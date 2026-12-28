// Package settings is the settings domain: each namespace's stored, versioned settings and the SettingsService
// that reads, saves and resolves them. This file is the persistence: each Put appends a version, the latest version
// is the namespace layer, and every read and write runs inside the scope wall of the caller's tenant and namespace
// and names them too.
package settings

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// Schema is the settings domain's Postgres schema.
const Schema = "settings"

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrations returns the store base migrations (for scope_wall) and the settings table.
func Migrations() []fs.FS {
	sub, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		panic(err)
	}
	return []fs.FS{store.Migrations(), sub}
}

// Open connects to the settings schema and applies its migrations.
func Open(ctx context.Context, url string) (db.DB, error) {
	d, err := db.Open(ctx, url, Schema)
	if err != nil {
		return nil, err
	}
	if err := d.Migrate(ctx, Migrations()...); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

// Version is one saved version of a namespace's settings.
type Version struct {
	Settings  *settingsv1.Settings
	UpdatedAt time.Time
	By        *commonv1.Author
}

// saved is the table: a row per saved version, numbered as they came.
var saved = &db.Table{Name: "namespace_settings", Key: "seq", Serial: true, Columns: []db.Column{
	{Name: "seq", Type: db.Integer}, {Name: "body", Type: db.JSON}, {Name: "author_kind"}, {Name: "author"},
	{Name: "created_at", Type: db.Time}}}

// Store keeps namespace settings.
type Store struct {
	DB db.DB
}

// Latest returns the namespace's current version, or nil when it has never been saved.
func (s *Store) Latest(ctx context.Context, sc scope.Scope) (*Version, error) {
	vs, err := s.History(ctx, sc, 1)
	if err != nil || len(vs) == 0 {
		return nil, err
	}
	return vs[0], nil
}

// History returns up to limit versions, newest first. A limit of zero or less means 50.
func (s *Store) History(ctx context.Context, sc scope.Scope, limit int) ([]*Version, error) {
	if limit <= 0 {
		limit = 50
	}
	var out []*Version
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
func versionOf(r db.Row) (*Version, error) {
	body, err := json.Marshal(r["body"])
	if err != nil {
		return nil, err
	}
	v := &Version{Settings: &settingsv1.Settings{}}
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
func (s *Store) Save(ctx context.Context, sc scope.Scope, st *settingsv1.Settings, merge bool,
	by *commonv1.Author) (*Version, error) {
	if st == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("settings are required"))
	}
	return s.Change(ctx, sc, by, func(body *settingsv1.Settings) {
		if !merge {
			proto.Reset(body)
		}
		kset.Merge(body, st, "", nil)
	})
}

// Change appends a version that edit makes from the current one, which is empty when nothing was ever saved.
func (s *Store) Change(ctx context.Context, sc scope.Scope, by *commonv1.Author,
	edit func(body *settingsv1.Settings)) (*Version, error) {
	body := &settingsv1.Settings{}
	var out *Version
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
		v := &Version{Settings: body, By: by, UpdatedAt: time.Now().UTC().Truncate(time.Microsecond)}
		_, err = tx.Insert(ctx, saved, []string{"body", "author_kind", "author", "created_at"}, []db.Row{{
			"body": json.RawMessage(raw), "author_kind": by.GetKind().String(), "author": by.GetId(),
			"created_at": v.UpdatedAt}})
		out = v
		return err
	})
	return out, err
}

// Source returns the namespace layer for the resolver.
func (s *Store) Source() kset.Source {
	return func(ctx context.Context, sc scope.Scope) (*settingsv1.Settings, error) {
		v, err := s.Latest(ctx, sc)
		if err != nil || v == nil {
			return nil, err
		}
		return v.Settings, nil
	}
}
