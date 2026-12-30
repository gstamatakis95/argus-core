// Datasets and their questions: writing, listing and checking them.

package answertests

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// The limits of a dataset. The text limit is the one of Ask.
const (
	maxQuestions  = 1000
	maxName       = 200
	maxText       = 600
	maxExpected   = 4000
	maxStatements = 20
	maxFacts      = 20
	maxTags       = 10
	maxQuery      = 4000
	maxRows       = 20000 // characters in all
)

// stamp reads a stored time as a message field, nil when there is none.
func stamp(v any) *timestamppb.Timestamp {
	s, _ := v.(string)
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return nil
	}
	return timestamppb.New(t)
}

// datasetOf reads a dataset row.
func datasetOf(r store.Row) *pb.Dataset {
	kind := commonv1.AuthorKind_AUTHOR_KIND_HUMAN
	if store.Str(r, "author_kind") == "agent" {
		kind = commonv1.AuthorKind_AUTHOR_KIND_AGENT
	}
	return &pb.Dataset{Id: store.Str(r, "id"), Name: store.Str(r, "name"), Description: store.Str(r, "description"),
		CreatedAt: stamp(r["created_at"]), By: &commonv1.Author{Kind: kind, Id: store.Str(r, "author")},
		OnlyIn: store.Str(r, "only_in")}
}

// dataset reads a dataset's row, or errNotFound.
func dataset(ctx context.Context, st *store.Store, id string) (store.Row, error) {
	r, err := st.Get(ctx, datasets, id)
	if err == nil && r == nil {
		err = refuse(errNotFound, "there is no dataset %s", id)
	}
	return r, err
}

// PutDataset creates a dataset, or renames and describes the one with the id.
func (s *Service) PutDataset(ctx context.Context, tenant string, d *pb.Dataset) (*pb.Dataset, error) {
	name, about := strings.TrimSpace(d.GetName()), strings.TrimSpace(d.GetDescription())
	if name == "" || utf8.RuneCountInString(name) > maxName || utf8.RuneCountInString(about) > maxExpected {
		return nil, refuse(ErrInvalid, "a dataset needs a name of at most %d characters", maxName)
	}
	ctx, st, err := s.home(ctx, tenant)
	if err != nil {
		return nil, err
	}
	ctx, id := acting(ctx, st, d.GetBy()), d.GetId()
	vals := store.Row{"name": name, "description": about}
	if id != "" {
		n, err := st.Update(ctx, datasets, expr.Eq("id", id), "", vals)
		if err == nil && n == 0 {
			err = refuse(errNotFound, "there is no dataset %s", id)
		}
		if err != nil {
			return nil, err
		}
	} else {
		kind := "human"
		if d.GetBy().GetKind() == commonv1.AuthorKind_AUTHOR_KIND_AGENT {
			kind = "agent"
		}
		vals["author_kind"], vals["author"] = kind, d.GetBy().GetId()
		if d.GetOnlyIn() != "" {
			vals["only_in"] = d.GetOnlyIn()
		}
		if id, err = st.Insert(ctx, datasets, vals); err != nil {
			return nil, err
		}
	}
	r, err := dataset(ctx, st, id)
	if err != nil {
		return nil, err
	}
	out := datasetOf(r)
	n, err := st.Count(ctx, questions, expr.Eq("dataset_id", id))
	out.Questions = int32(n)
	return out, err
}

// Datasets lists the datasets of a namespace by name: those that all namespaces of the tenant share, and its own. Each
// has its newest run that the caller may see.
func (s *Service) Datasets(ctx context.Context, sc scope.Scope) ([]*pb.Dataset, error) {
	ctx, st, err := s.home(ctx, sc.Tenant)
	if err != nil {
		return nil, err
	}
	rows, err := st.Rows(ctx, datasets, store.Query{Where: expr.Or(expr.IsNull("only_in"),
		expr.Eq("only_in", sc.Namespace)), Order: []expr.Order{expr.Asc("name"), expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	counts, err := st.GroupBy(ctx, questions, nil, "dataset_id")
	if err != nil {
		return nil, err
	}
	n := map[any]int64{}
	for _, c := range counts {
		n[c.Keys[0]] = c.N
	}
	last, err := s.lastRuns(ctx, st, sc.Tenant)
	if err != nil {
		return nil, err
	}
	out := make([]*pb.Dataset, len(rows))
	for i, r := range rows {
		out[i] = datasetOf(r)
		out[i].Questions, out[i].LastRun = int32(n[out[i].Id]), last[out[i].Id]
	}
	return out, nil
}

// DeleteDataset removes a dataset with everything under it, and says how many questions and runs that was.
func (s *Service) DeleteDataset(ctx context.Context, tenant, id string, by *commonv1.Author) (qs, rs int, err error) {
	ctx, st, err := s.home(ctx, tenant)
	if err != nil {
		return 0, 0, err
	}
	if _, err := dataset(ctx, st, id); err != nil {
		return 0, 0, err
	}
	if err := wholly(ctx, st, sees(tenant), id); err != nil {
		return 0, 0, err
	}
	return drop(acting(ctx, st, by), st, id)
}

// Leave deletes the datasets that belong to a namespace, which is about to be erased.
func (s *Service) Leave(ctx context.Context, sc scope.Scope) error {
	ctx, st, err := s.home(ctx, sc.Tenant)
	if err != nil {
		return err
	}
	rows, err := st.Rows(ctx, datasets, store.Query{Where: expr.Eq("only_in", sc.Namespace), Cols: []string{"id"}})
	if err != nil {
		return err
	}
	for _, r := range rows {
		if _, _, err := drop(ctx, st, store.Str(r, "id")); err != nil {
			return err
		}
	}
	return nil
}

// drop deletes a dataset with its questions and runs, and counts those.
func drop(ctx context.Context, st *store.Store, id string) (qs, rs int, err error) {
	err = st.InTx(ctx, func(ctx context.Context) error {
		mine, err := st.Rows(ctx, runs, store.Query{Where: expr.Eq("dataset_id", id), Cols: []string{"id"}})
		if err != nil {
			return err
		}
		for _, r := range mine {
			if err := dropRun(ctx, st, store.Str(r, "id")); err != nil {
				return err
			}
		}
		rs = len(mine)
		if qs, err = st.Delete(ctx, questions, expr.Eq("dataset_id", id)); err != nil {
			return err
		}
		_, err = st.Delete(ctx, datasets, expr.Eq("id", id))
		return err
	})
	return qs, rs, err
}

// wholly refuses when a dataset has questions or runs that the caller may not see, so nobody deletes what they do not
// know of.
func wholly(ctx context.Context, st *store.Store, v *sight, id string) error {
	mine, err := st.Rows(ctx, runs, store.Query{Where: expr.Eq("dataset_id", id), Cols: []string{"id"}})
	if err != nil {
		return err
	}
	ids := make([]string, len(mine))
	for i, r := range mine {
		ids[i] = store.Str(r, "id")
	}
	for _, x := range []struct {
		t     *store.Table
		col   string
		where expr.Expr
	}{{questions, "about", expr.Eq("dataset_id", id)}, {runs, "target", expr.Eq("dataset_id", id)},
		{results, "about", expr.In("run_id", ids...)}} {
		rows, err := st.Rows(ctx, x.t, store.Query{Where: x.where, Cols: []string{x.col}})
		if err != nil {
			return err
		}
		for _, r := range rows {
			if ok, err := v.may(ctx, store.Str(r, x.col)); err != nil || !ok {
				return errors.Join(err, refuse(errForbidden, "the dataset has %s about a namespace you may not ask "+
					"in, so you cannot delete it", x.t.Name))
			}
		}
	}
	return nil
}

// questionOf reads a question row.
func questionOf(r store.Row) (*pb.Question, error) {
	q := &pb.Question{}
	if err := fromJSON(r["body"], q); err != nil {
		return nil, err
	}
	q.Id, q.DatasetId, q.About = store.Str(r, "id"), store.Str(r, "dataset_id"), store.Str(r, "about")
	q.CreatedAt = stamp(r["created_at"])
	return q, nil
}

// Questions lists the questions of a dataset that the caller may see, in order, and counts the others.
func (s *Service) Questions(ctx context.Context, tenant, id string) (out []*pb.Question, hidden int, err error) {
	ctx, st, err := s.home(ctx, tenant)
	if err != nil {
		return nil, 0, err
	}
	if _, err := dataset(ctx, st, id); err != nil {
		return nil, 0, err
	}
	rows, err := st.Rows(ctx, questions, store.Query{Where: expr.Eq("dataset_id", id),
		Order: []expr.Order{expr.Asc("position"), expr.Asc("id")}})
	if err != nil {
		return nil, 0, err
	}
	v := sees(tenant)
	for _, r := range rows {
		ok, err := v.may(ctx, store.Str(r, "about"))
		if err != nil {
			return nil, 0, err
		}
		if !ok {
			hidden++
			continue
		}
		q, err := questionOf(r)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, q)
	}
	return out, hidden, nil
}

// PutQuestions adds questions to a dataset and replaces those that carry an id, all or none.
func (s *Service) PutQuestions(ctx context.Context, tenant, id string, qs []*pb.Question, by *commonv1.Author) (
	[]*pb.Question, error) {
	if len(qs) == 0 {
		return nil, refuse(ErrInvalid, "there is no question to save")
	}
	v := sees(tenant)
	for i, q := range qs {
		if err := tidy(q); err != nil {
			return nil, refuse(ErrInvalid, "question %d: %s", i+1, err.Error())
		}
		if ok, err := v.may(ctx, q.About); err != nil || !ok {
			return nil, errors.Join(err, refuse(errForbidden, "question %d: you may not ask in %s", i+1, q.About))
		}
	}
	ctx, st, err := s.home(ctx, tenant)
	if err != nil {
		return nil, err
	}
	ctx = acting(ctx, st, by)
	err = st.Exclusive(ctx, "dataset "+id, func(ctx context.Context) error {
		if _, err := dataset(ctx, st, id); err != nil {
			return err
		}
		had, err := st.Rows(ctx, questions, store.Query{Where: expr.Eq("dataset_id", id),
			Order: []expr.Order{expr.Asc("position")}})
		if err != nil {
			return err
		}
		return save(ctx, st, v, id, had, qs)
	})
	return qs, err
}

// save writes checked questions into a dataset that holds had.
func save(ctx context.Context, st *store.Store, v *sight, id string, had []store.Row, qs []*pb.Question) error {
	old, next, fresh := map[string]store.Row{}, int64(0), []store.Row{}
	for _, r := range had {
		old[store.Str(r, "id")], next = r, store.Int(r, "position")+1
	}
	var made []*pb.Question
	for _, q := range qs {
		q.DatasetId = id
		body, err := toJSON(q)
		if err != nil {
			return err
		}
		vals := store.Row{"about": q.About, "body": body}
		if q.Id == "" {
			vals["dataset_id"], vals["position"] = id, next
			next++
			fresh, made = append(fresh, vals), append(made, q)
			continue
		}
		was := old[q.Id]
		if ok, err := v.may(ctx, store.Str(was, "about")); err != nil || !ok || was == nil {
			return errors.Join(err, refuse(errNotFound, "there is no question %s in this dataset", q.Id))
		}
		q.CreatedAt = stamp(was["created_at"])
		if _, err := st.Update(ctx, questions, expr.Eq("id", q.Id), "", vals); err != nil {
			return err
		}
	}
	if len(had)+len(fresh) > maxQuestions {
		return refuse(ErrInvalid, "a dataset holds at most %d questions", maxQuestions)
	}
	if err := st.InsertMany(ctx, questions, fresh); err != nil {
		return err
	}
	for i, r := range fresh {
		made[i].Id, made[i].CreatedAt = store.Str(r, "id"), stamp(r["created_at"])
	}
	return nil
}

// DeleteQuestions removes questions the caller may see. Earlier runs keep their own copy of them.
func (s *Service) DeleteQuestions(ctx context.Context, tenant, id string, ids []string, by *commonv1.Author) (
	int, error) {
	seen, _, err := s.Questions(ctx, tenant, id)
	if err != nil {
		return 0, err
	}
	for _, x := range ids {
		if !slices.ContainsFunc(seen, func(q *pb.Question) bool { return q.Id == x }) {
			return 0, refuse(errNotFound, "there is no question %s in this dataset", x)
		}
	}
	if len(ids) == 0 {
		return 0, nil
	}
	ctx, st, err := s.home(ctx, tenant)
	if err != nil {
		return 0, err
	}
	return st.Delete(acting(ctx, st, by), questions, expr.In("id", ids...))
}

// tidy says what is wrong with a question. Its text stays as it was written.
func tidy(q *pb.Question) error {
	q.AsOf = strings.TrimSpace(q.AsOf)
	q.Tags = trimmed(q.Tags)
	if strings.TrimSpace(q.Text) == "" || utf8.RuneCountInString(q.Text) > maxText {
		return refuse(ErrInvalid, "the text has 1 to %d characters", maxText)
	}
	if _, err := time.Parse(time.DateOnly, q.AsOf); q.AsOf != "" && err != nil {
		return refuse(ErrInvalid, "as_of is a day such as 2026-03-01, not %q", q.AsOf)
	}
	if _, err := scope.New("default", q.About); q.About != "" && err != nil {
		return err
	}
	if len(q.Tags) > maxTags || slices.ContainsFunc(q.Tags, long) {
		return refuse(ErrInvalid, "at most %d tags of %d characters", maxTags, maxText)
	}
	if q.Checks == nil {
		q.Checks = &pb.Checks{}
	}
	return errors.Join(tidyChecks(q.Checks), tidyQuery(q.Checks.Sparql))
}

// long says whether a short text, such as a name or a tag, is too long.
func long(s string) bool { return utf8.RuneCountInString(s) > maxText }

// tidyFacts trims expected facts and says what is wrong with them.
func tidyFacts(fs []*pb.Fact) error {
	for _, f := range fs {
		f.Subject, f.Property = strings.TrimSpace(f.Subject), strings.TrimSpace(f.Property)
		if f.Value = strings.TrimSpace(f.Value); f.Value == "" {
			return refuse(ErrInvalid, "an expected fact needs a value")
		}
		if long(f.Subject) || long(f.Property) || long(f.Value) {
			return refuse(ErrInvalid, "each part of a fact has at most %d characters", maxText)
		}
	}
	return nil
}

// tidyQuery says whether a query or its rows are too long.
func tidyQuery(q *pb.Sparql) error {
	if utf8.RuneCountInString(q.GetQuery()) > maxQuery ||
		utf8.RuneCountInString(strings.Join(q.GetRows(), "")) > maxRows {
		return refuse(ErrInvalid, "a query has at most %d characters and its rows %d", maxQuery, maxRows)
	}
	return nil
}

// tidyChecks tidies the checks of a question and says what is wrong with them. The expected answer stays as it was
// written.
func tidyChecks(c *pb.Checks) error {
	c.Statements = trimmed(c.Statements)
	if c.Sparql != nil {
		c.Sparql.Query, c.Sparql.Rows = strings.TrimSpace(c.Sparql.Query), trimmed(c.Sparql.Rows)
		if c.Sparql.Query == "" {
			c.Sparql = nil
		}
	}
	if err := tidyFacts(c.Facts); err != nil {
		return err
	}
	if strings.TrimSpace(c.Answer) == "" {
		c.Answer = ""
	}
	return checkExpected(c)
}

// checkExpected says what is wrong with what the tidied checks of a question expect.
func checkExpected(c *pb.Checks) error {
	expects := c.Answer != "" || len(c.Statements) > 0 || len(c.Facts) > 0
	if c.Unknown && expects {
		return refuse(ErrInvalid, "a question argus should not be able to answer cannot expect an answer too")
	}
	if !expects && !c.Unknown && c.Sparql == nil {
		return refuse(ErrInvalid, "it needs a check: an expected answer, a statement, a fact, a query, or that "+
			"argus should not know")
	}
	if len(c.Statements) > maxStatements || len(c.Facts) > maxFacts {
		return refuse(ErrInvalid, "at most %d statements and %d facts", maxStatements, maxFacts)
	}
	if utf8.RuneCountInString(c.Answer+strings.Join(c.Statements, "")) > maxExpected {
		return refuse(ErrInvalid, "what is expected has at most %d characters", maxExpected)
	}
	return nil
}

// trimmed is a list without blanks around or between its items.
func trimmed(xs []string) []string {
	var out []string
	for _, x := range xs {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}
