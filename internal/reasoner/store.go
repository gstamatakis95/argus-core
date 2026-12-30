// Package reasoner is the reasoner domain: statements people and agents add beside the ontology, and the
// ReasonerService that answers what follows from them, from the registry's ontology and from the knowledge graph. The
// rules are in the engine package. This file is the persistence: a statement is written once and retracted once, inside
// the scope wall of the caller's tenant and namespace.
package reasoner

import (
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// Schema is the reasoner's Postgres schema.
const Schema = "reasoner"

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrations returns what makes the tables of the schema, with scope_wall() before them.
func Migrations() []fs.FS {
	return []fs.FS{store.Wall(), store.Files(migrationFiles)}
}

// statements is the table: seq numbers the rows in the order they were written.
var statements = &db.Table{Name: "statements", Key: "id", Index: []string{"seq"}, Columns: []db.Column{
	{Name: "id"}, {Name: "seq", Type: db.Integer}, {Name: "body", Type: db.JSON}, {Name: "valid_from", Type: db.Time},
	{Name: "valid_to", Type: db.Time}, {Name: "recorded_at", Type: db.Time}, {Name: "retracted_at", Type: db.Time},
	{Name: "author_kind"}, {Name: "author"}, {Name: "retracted_by"}}}

// Store keeps statements.
type Store struct {
	DB db.DB
}

// read returns the statements a filter keeps, in the order they were written.
func (s *Store) read(ctx context.Context, sc scope.Scope, where expr.Expr) ([]*reasonerv1.Statement, error) {
	var out []*reasonerv1.Statement
	err := s.DB.InTx(ctx, sc, func(ctx context.Context, tx db.Tx) error {
		rows, err := tx.Select(ctx, statements, db.Query{Where: where, Order: []expr.Order{expr.Asc("seq")}})
		if err != nil {
			return err
		}
		for _, r := range rows {
			st, err := fromRow(r)
			if err != nil {
				return err
			}
			out = append(out, st)
		}
		return nil
	})
	return out, err
}

// At returns the statements that hold at a point: valid at valid_at (now when unset) and known at known_at (what is
// known by now when unset).
func (s *Store) At(ctx context.Context, sc scope.Scope, at *commonv1.TimePoint) ([]*reasonerv1.Statement, error) {
	valid := time.Now()
	if v := at.GetValidAt(); v != nil {
		valid = v.AsTime()
	}
	known := expr.IsNull("retracted_at")
	if k := at.GetKnownAt(); k != nil {
		known = expr.And(expr.Le("recorded_at", k.AsTime()),
			expr.Or(expr.IsNull("retracted_at"), expr.Gt("retracted_at", k.AsTime())))
	}
	return s.read(ctx, sc, expr.And(validAt(valid), known))
}

// AtAny returns the statements that are not retracted and are valid at one of some times.
func (s *Store) AtAny(ctx context.Context, sc scope.Scope, times []time.Time) ([]*reasonerv1.Statement, error) {
	any := make([]expr.Expr, len(times))
	for i, t := range times {
		any[i] = validAt(t)
	}
	return s.read(ctx, sc, expr.And(expr.Or(any...), expr.IsNull("retracted_at")))
}

// validAt keeps the statements that are valid at a time.
func validAt(t time.Time) expr.Expr {
	return expr.And(expr.Or(expr.IsNull("valid_from"), expr.Le("valid_from", t)),
		expr.Or(expr.IsNull("valid_to"), expr.Gt("valid_to", t)))
}

// Live returns the statements with these ids that are not retracted, whatever their valid time.
func (s *Store) Live(ctx context.Context, sc scope.Scope, ids []string) ([]*reasonerv1.Statement, error) {
	return s.read(ctx, sc, expr.And(expr.In("id", ids...), expr.IsNull("retracted_at")))
}

// instant is a timestamp as a value of a time column, nil when unset.
func instant(ts *timestamppb.Timestamp) any {
	if ts == nil {
		return nil
	}
	return ts.AsTime()
}

// stamp is a time column's value as a message, nil when unset.
func stamp(v any) *timestamppb.Timestamp {
	t, ok := v.(time.Time)
	if !ok {
		return nil
	}
	return timestamppb.New(t)
}

// text is a text column's value, empty when unset.
func text(v any) string {
	s, _ := v.(string)
	return s
}

// fromRow reads one row of statements.
func fromRow(r db.Row) (*reasonerv1.Statement, error) {
	body, err := json.Marshal(r["body"])
	if err != nil {
		return nil, err
	}
	st := &reasonerv1.Statement{}
	if err := protojson.Unmarshal(body, st); err != nil {
		return nil, err
	}
	st.Id, st.RecordedAt, st.RetractedAt = text(r["id"]), stamp(r["recorded_at"]), stamp(r["retracted_at"])
	if r["valid_from"] != nil || r["valid_to"] != nil {
		st.Validity = &commonv1.Validity{From: stamp(r["valid_from"]), To: stamp(r["valid_to"])}
	}
	if st.Provenance == nil {
		st.Provenance = &commonv1.Provenance{}
	}
	st.Provenance.Author = &commonv1.Author{Kind: commonv1.AuthorKind(
		commonv1.AuthorKind_value[text(r["author_kind"])]), Id: text(r["author"])}
	return st, nil
}

// Change runs fn alone among the changes of a scope, in one transaction.
func (s *Store) Change(ctx context.Context, sc scope.Scope, fn func(ctx context.Context) error) error {
	return s.DB.InTx(ctx, sc, func(ctx context.Context, tx db.Tx) error {
		if err := tx.Lock(ctx, "reasoner\x1f"+sc.Key(), false); err != nil {
			return err
		}
		return fn(ctx)
	})
}

// Add writes statements, which must have ids, and stamps them with the time they were recorded.
func (s *Store) Add(ctx context.Context, sc scope.Scope, sts []*reasonerv1.Statement, by *commonv1.Author) error {
	return s.Change(ctx, sc, func(ctx context.Context) error {
		return s.DB.InTx(ctx, sc, func(ctx context.Context, tx db.Tx) error {
			last, err := tx.Aggregate(ctx, statements, nil, nil, db.Agg{Fn: "max", Col: "seq"})
			if err != nil {
				return err
			}
			seq, _ := last[0].Aggs[0].(int64)
			rows := make([]db.Row, len(sts))
			for i, st := range sts {
				if rows[i], err = rowOf(st, by); err != nil {
					return err
				}
				rows[i]["seq"] = seq + int64(i) + 1
			}
			_, err = tx.Insert(ctx, statements, statements.Names(), rows)
			return err
		})
	})
}

// rowOf makes the row of a new statement and stamps the statement.
func rowOf(st *reasonerv1.Statement, by *commonv1.Author) (db.Row, error) {
	raw, err := protojson.Marshal(&reasonerv1.Statement{Axiom: st.GetAxiom(), Provenance: st.GetProvenance()})
	if err != nil {
		return nil, err
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	st.RecordedAt = timestamppb.New(at)
	return db.Row{"id": st.GetId(), "body": json.RawMessage(raw), "valid_from": instant(st.GetValidity().GetFrom()),
		"valid_to": instant(st.GetValidity().GetTo()), "recorded_at": at, "author_kind": by.GetKind().String(),
		"author": by.GetId()}, nil
}

// Retract ends live statements now and returns the ids it ended.
func (s *Store) Retract(ctx context.Context, sc scope.Scope, ids []string, by *commonv1.Author) ([]string, error) {
	var out []string
	err := s.DB.InTx(ctx, sc, func(ctx context.Context, tx db.Tx) error {
		rows, err := tx.Update(ctx, statements, expr.And(expr.In("id", ids...), expr.IsNull("retracted_at")),
			db.Row{"retracted_at": time.Now().UTC().Truncate(time.Microsecond), "retracted_by": by.GetId()})
		for _, r := range rows {
			out = append(out, text(r["id"]))
		}
		return err
	})
	return out, err
}
