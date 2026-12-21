// Package settings is the settings domain: each namespace's stored, versioned settings and the SettingsService
// that reads, saves and resolves them. This file is the persistence: each Put appends a version, the latest version
// is the namespace layer, and every read and write runs inside the scope wall of the caller's tenant and namespace
// and names them too.
package settings

import (
	"context"
	"embed"
	"errors"
	"io/fs"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/encoding/protojson"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	settingsv1 "github.com/gstamatakis95/argus-core/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/db"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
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
func Open(ctx context.Context, url string) (*db.DB, error) {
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

// Store keeps namespace settings in Postgres.
type Store struct {
	DB *db.DB
}

// Latest returns the namespace's current version, or nil when it has never been saved.
func (s *Store) Latest(ctx context.Context, sc scope.Scope) (*Version, error) {
	vs, err := s.History(ctx, sc, 1)
	if err != nil || len(vs) == 0 {
		return nil, err
	}
	return vs[0], nil
}

// History returns up to limit versions, newest first; a limit of zero or less means 50.
func (s *Store) History(ctx context.Context, sc scope.Scope, limit int) ([]*Version, error) {
	if limit <= 0 {
		limit = 50
	}
	var out []*Version
	err := s.DB.InTx(ctx, sc, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT body::text, coalesce(author_kind, ''), coalesce(author, ''), created_at
			FROM namespace_settings WHERE tenant = $1 AND namespace = $2 ORDER BY seq DESC LIMIT $3`,
			sc.Tenant, sc.Namespace, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			v, err := scanVersion(rows)
			if err != nil {
				return err
			}
			out = append(out, v)
		}
		return rows.Err()
	})
	return out, err
}

// scanVersion reads one row of namespace_settings.
func scanVersion(rows pgx.Rows) (*Version, error) {
	var body, kind, who string
	v := &Version{Settings: &settingsv1.Settings{}}
	if err := rows.Scan(&body, &kind, &who, &v.UpdatedAt); err != nil {
		return nil, err
	}
	if err := protojson.Unmarshal([]byte(body), v.Settings); err != nil {
		return nil, err
	}
	v.By = &commonv1.Author{Kind: commonv1.AuthorKind(commonv1.AuthorKind_value[kind]), Id: who}
	return v, nil
}

// Save appends a version; with merge, the set fields of st are layered on the current version first.
func (s *Store) Save(ctx context.Context, sc scope.Scope, st *settingsv1.Settings, merge bool,
	by *commonv1.Author) (*Version, error) {
	if st == nil {
		return nil, errors.New("settings are required")
	}
	body := &settingsv1.Settings{}
	var out *Version
	err := s.DB.InTx(ctx, sc, func(ctx context.Context, tx pgx.Tx) error {
		if merge {
			cur, err := s.Latest(ctx, sc)
			if err != nil {
				return err
			}
			if cur != nil {
				kset.Merge(body, cur.Settings, "", nil)
			}
		}
		kset.Merge(body, st, "", nil)
		raw, err := protojson.Marshal(body)
		if err != nil {
			return err
		}
		v := &Version{Settings: body, By: by}
		err = tx.QueryRow(ctx, `INSERT INTO namespace_settings (tenant, namespace, body, author_kind, author)
			VALUES ($1, $2, $3::jsonb, $4, $5) RETURNING created_at`, sc.Tenant, sc.Namespace, string(raw),
			by.GetKind().String(), by.GetId()).Scan(&v.UpdatedAt)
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
