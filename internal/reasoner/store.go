// Package reasoner is the reasoner domain: statements people and agents add beside the ontology, and the
// ReasonerService that answers what follows from them, from the registry's ontology and from the knowledge graph. The
// rules are in the engine package. This file is the persistence: a statement is written once and retracted once, inside
// the scope wall of the caller's tenant and namespace.
package reasoner

import (
	"context"
	"embed"
	"io/fs"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	reasonerv1 "github.com/gstamatakis95/argus-core/gen/go/argus/reasoner/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/db"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
)

// Schema is the reasoner's Postgres schema.
const Schema = "reasoner"

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrations returns the reasoner's own migrations, to apply after the store's base.
func Migrations() fs.FS {
	sub, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// Store keeps statements in Postgres.
type Store struct {
	DB *db.DB
}

// At returns the statements that hold at a point: valid at valid_at and known at known_at, both now when unset.
func (s *Store) At(ctx context.Context, sc scope.Scope, at *commonv1.TimePoint) ([]*reasonerv1.Statement, error) {
	var out []*reasonerv1.Statement
	err := s.DB.InTx(ctx, sc, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, body::text, valid_from, valid_to, recorded_at, retracted_at,
			coalesce(author_kind, ''), coalesce(author, '') FROM statements
			WHERE tenant = $1 AND namespace = $2
			AND (valid_from IS NULL OR valid_from <= coalesce($3, clock_timestamp()))
			AND (valid_to IS NULL OR valid_to > coalesce($3, clock_timestamp()))
			AND recorded_at <= coalesce($4, clock_timestamp()) AND (retracted_at IS NULL OR retracted_at > $4)
			ORDER BY seq`, sc.Tenant, sc.Namespace, instant(at.GetValidAt()), instant(at.GetKnownAt()))
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scanStatement)
		return err
	})
	return out, err
}

// instant is a timestamp as a query argument, nil when unset.
func instant(ts *timestamppb.Timestamp) *time.Time {
	if ts == nil {
		return nil
	}
	t := ts.AsTime()
	return &t
}

// stamp is a time read from the database as a message, nil when unset.
func stamp(t *time.Time) *timestamppb.Timestamp {
	if t == nil {
		return nil
	}
	return timestamppb.New(*t)
}

// scanStatement reads one row of statements.
func scanStatement(row pgx.CollectableRow) (*reasonerv1.Statement, error) {
	var id, body, kind, who string
	var from, to, retracted *time.Time
	var recorded time.Time
	if err := row.Scan(&id, &body, &from, &to, &recorded, &retracted, &kind, &who); err != nil {
		return nil, err
	}
	st := &reasonerv1.Statement{}
	if err := protojson.Unmarshal([]byte(body), st); err != nil {
		return nil, err
	}
	st.Id, st.RecordedAt, st.RetractedAt = id, timestamppb.New(recorded), stamp(retracted)
	if from != nil || to != nil {
		st.Validity = &commonv1.Validity{From: stamp(from), To: stamp(to)}
	}
	if st.Provenance == nil {
		st.Provenance = &commonv1.Provenance{}
	}
	st.Provenance.Author = &commonv1.Author{Kind: commonv1.AuthorKind(commonv1.AuthorKind_value[kind]), Id: who}
	return st, nil
}

// Change runs fn alone among the changes of a scope, in one transaction.
func (s *Store) Change(ctx context.Context, sc scope.Scope, fn func(ctx context.Context) error) error {
	return s.DB.InTx(ctx, sc, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('reasoner'), hashtext($1))",
			sc.Key()); err != nil {
			return err
		}
		return fn(ctx)
	})
}

// Add writes statements, which must have ids, and stamps them with the time they were recorded.
func (s *Store) Add(ctx context.Context, sc scope.Scope, sts []*reasonerv1.Statement, by *commonv1.Author) error {
	return s.DB.InTx(ctx, sc, func(ctx context.Context, tx pgx.Tx) error {
		for _, st := range sts {
			body, err := protojson.Marshal(&reasonerv1.Statement{Axiom: st.GetAxiom(), Provenance: st.GetProvenance()})
			if err != nil {
				return err
			}
			var at time.Time
			err = tx.QueryRow(ctx, `INSERT INTO statements
				(tenant, namespace, id, body, valid_from, valid_to, author_kind, author, recorded_at)
				VALUES ($1, $2, $3, $4::jsonb, $5, $6, $7, $8, clock_timestamp()) RETURNING recorded_at`,
				sc.Tenant, sc.Namespace, st.GetId(), string(body), instant(st.GetValidity().GetFrom()),
				instant(st.GetValidity().GetTo()), by.GetKind().String(), by.GetId()).Scan(&at)
			if err != nil {
				return err
			}
			st.RecordedAt = timestamppb.New(at)
		}
		return nil
	})
}

// Retract ends live statements now and returns the ids it ended.
func (s *Store) Retract(ctx context.Context, sc scope.Scope, ids []string, by *commonv1.Author) ([]string, error) {
	var out []string
	err := s.DB.InTx(ctx, sc, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `UPDATE statements SET retracted_at = clock_timestamp(), retracted_by = $4
			WHERE tenant = $1 AND namespace = $2 AND id = ANY($3) AND retracted_at IS NULL RETURNING id`,
			sc.Tenant, sc.Namespace, ids, by.GetId())
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	return out, err
}

// Live returns the statements with these ids that are not retracted, whatever their valid time.
func (s *Store) Live(ctx context.Context, sc scope.Scope, ids []string) ([]*reasonerv1.Statement, error) {
	var out []*reasonerv1.Statement
	err := s.DB.InTx(ctx, sc, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, body::text, valid_from, valid_to, recorded_at, retracted_at,
			coalesce(author_kind, ''), coalesce(author, '') FROM statements
			WHERE tenant = $1 AND namespace = $2 AND id = ANY($3) AND retracted_at IS NULL ORDER BY seq`,
			sc.Tenant, sc.Namespace, ids)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scanStatement)
		return err
	})
	return out, err
}
