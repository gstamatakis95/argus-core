// Finding records by what is in their fields. Every field can be asked for, also one that a single record has. Whether
// a field is there, and whether it has a value, the database answers from its index.

package records

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/records/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/form"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

const (
	pageUsual   = 50
	pageMost    = 500
	mostFilters = 20
	mostWanted  = 100 // values of one filter
	mostColumns = 50
	fewFields   = 8    // of a record when no columns are asked for
	lookedAt    = 1000 // records that the list of fields is made from
	mostListed  = 300  // fields in the list
	mostOften   = 8    // values of each

	// none stands for no kind where a kind is asked for.
	none = "none"
)

// tests are the tests of the filters, and whether they are turned around.
var tests = map[pb.Test]struct {
	test expr.Test
	not  bool
}{
	pb.Test_TEST_UNSPECIFIED: {expr.Is, false}, pb.Test_TEST_IS: {expr.Is, false}, pb.Test_TEST_IS_NOT: {expr.Is, true},
	pb.Test_TEST_CONTAINS: {expr.Contains, false}, pb.Test_TEST_FROM: {expr.From, false},
	pb.Test_TEST_UP_TO: {expr.UpTo, false}, pb.Test_TEST_HAS: {expr.Has, false}, pb.Test_TEST_HAS_NOT: {expr.Has, true},
}

// condition is a filter as the store takes it.
func condition(f *pb.Filter) (expr.Expr, error) {
	t, ok := tests[f.Test]
	if !ok {
		return nil, fault.Invalid("there is no test %d", f.Test)
	}
	x := expr.Listed{Col: "fields", Name: record.Key(strings.TrimSpace(f.Field)), Test: t.test, Vals: f.Values}
	switch {
	case t.test == expr.Has && x.Name == "":
		return nil, fault.Invalid("name the field that should or should not be there")
	case t.test != expr.Has && len(f.Values) == 0:
		return nil, fault.Invalid("the filter on %s has no value", cmp.Or(x.Name, "any field"))
	case len(f.Values) > mostWanted:
		return nil, fault.Invalid("a filter has at most %d values", mostWanted)
	}
	if t.test == expr.From || t.test == expr.UpTo {
		for _, v := range f.Values {
			if !expr.IsNumber(v) && !expr.IsDate(v) {
				return nil, fault.Invalid("%q is neither a number nor a date like 2026-12-31", shortened(v))
			}
		}
	}
	if t.not {
		return expr.Not(x), nil
	}
	return x, nil
}

// ofKind selects the records of a kind, all for an empty id.
func ofKind(id string) expr.Expr {
	switch id {
	case "":
		return nil
	case none:
		return expr.IsNull("kind_id")
	}
	return expr.Eq("kind_id", id)
}

// Find filters the records of a scope. A page that is gone since somebody opened it is empty, so the way back stays.
func (s *Service) Find(ctx context.Context, sc scope.Scope, m *pb.FindRecordsRequest) (*pb.FindRecordsResponse,
	error) {
	if len(m.Filters) > mostFilters || len(m.Columns) > mostColumns {
		return nil, fault.Invalid("at most %d filters and %d columns", mostFilters, mostColumns)
	}
	parts := []expr.Expr{ofKind(m.KindId)}
	for _, f := range m.Filters {
		x, err := condition(f)
		if err != nil {
			return nil, err
		}
		parts = append(parts, x)
	}
	from, size, err := pageOf(m.Page)
	if err != nil {
		return nil, err
	}
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	where := expr.And(parts...)
	total, err := st.Count(ctx, rows, where)
	if err != nil {
		return nil, err
	}
	if from >= total {
		return &pb.FindRecordsResponse{Total: basic.Int32(total), Page: &commonv1.PageResponse{}}, nil
	}
	got, err := st.Rows(ctx, rows, store.Query{Where: where, Limit: from + size,
		Order: []expr.Order{expr.Desc("date"), expr.Asc("id")}, Cols: []string{"id", "size"}})
	if err != nil {
		return nil, err
	}
	out := &pb.FindRecordsResponse{Total: basic.Int32(total), Page: &commonv1.PageResponse{}}
	if out.Records, err = s.shown(ctx, st, got[min(from, len(got)):], m.Columns); err != nil {
		return nil, err
	}
	if from+size < total {
		out.Page.Next = strconv.Itoa(from + size)
	}
	return out, nil
}

// pageOf reads which records are asked for.
func pageOf(p *commonv1.PageRequest) (from, size int, err error) {
	size = min(cmp.Or(int(p.GetSize()), pageUsual), pageMost)
	if c := p.GetCursor(); c != "" {
		if from, err = strconv.Atoi(c); err != nil || from < 0 {
			return 0, 0, fault.Invalid("%q is no cursor of an answer", c)
		}
	}
	if size < 0 {
		return 0, 0, fault.Invalid("a page cannot have %d records", size)
	}
	return from, size, nil
}

// shown reads the records of a page with the columns that are asked for, some at a time when they have many fields.
func (*Service) shown(ctx context.Context, st *store.Store, page []store.Row, columns []string) ([]*pb.Record,
	error) {
	out := make([]*pb.Record, 0, len(page))
	for len(page) > 0 {
		n := within(page, mostFieldsRead)
		got, err := whole(ctx, st, page[:n])
		if err != nil {
			return nil, err
		}
		for _, r := range got {
			out = append(out, messageOf(r, columns))
		}
		page = page[n:]
	}
	return out, nil
}

const (
	// mostFieldsRead is how many fields the records that are looked at together have. It keeps records with thousands
	// of fields from filling the memory.
	mostFieldsRead = 200_000
	// mostFieldsSorted is mostFieldsRead for the sorting of records without a kind, which one worker does at a time.
	mostFieldsSorted = 1_000_000
)

// within is how many of some records, at least one, have a number of fields together.
func within(some []store.Row, most int) int {
	fields := 0
	for i, r := range some {
		if fields += int(store.Int(r, "size")); fields > most && i > 0 {
			return i
		}
	}
	return len(some)
}

// bounded reads the first records of a query that have a number of fields together. all tells that these are all.
func bounded(ctx context.Context, st *store.Store, q store.Query, most int) (some []store.Row, all bool, err error) {
	q.Cols = []string{"id", "size"}
	light, err := st.Rows(ctx, rows, q)
	if err != nil {
		return nil, false, err
	}
	n := within(light, most)
	some, err = whole(ctx, st, light[:n])
	return some, n == len(light), err
}

// whole reads some records with everything that is known of them, in the same order.
func whole(ctx context.Context, st *store.Store, some []store.Row) ([]store.Row, error) {
	if len(some) == 0 {
		return nil, nil
	}
	ids := make([]string, len(some))
	for i, r := range some {
		ids[i] = store.Str(r, "id")
	}
	got, err := st.Rows(ctx, rows, store.Query{Where: expr.In("id", ids...)})
	if err != nil {
		return nil, err
	}
	by := map[string]store.Row{}
	for _, r := range got {
		by[store.Str(r, "id")] = r
	}
	out := make([]store.Row, 0, len(ids))
	for _, id := range ids {
		if r := by[id]; r != nil {
			out = append(out, r)
		}
	}
	return out, nil
}

// messageOf writes a row as a message, with some of its fields.
func messageOf(r store.Row, columns []string) *pb.Record {
	fields := store.Map(r, "fields")
	if len(columns) == 0 {
		columns = make([]string, 0, len(fields))
		for path := range fields {
			columns = append(columns, path)
		}
		slices.SortFunc(columns, func(a, b string) int {
			return cmp.Or(cmp.Compare(depth(a), depth(b)), cmp.Compare(a, b))
		})
		columns = columns[:min(fewFields, len(columns))]
	}
	out := &pb.Record{Id: store.Str(r, "id"), Title: store.Str(r, "title"), Date: store.Str(r, "date"),
		KindId: store.Str(r, "kind_id"), EntityId: store.Str(r, "entity_id"),
		Fields: basic.Int32(int(store.Int(r, "size")))}
	for _, c := range columns {
		c = record.Key(c)
		for _, v := range loose.Strings(fields[c]) {
			out.Values = append(out.Values, &pb.Value{Path: c, Value: shortened(v)})
		}
	}
	return out
}

// Get reads one record with all of its fields, in the order they have in it.
func (s *Service) Get(ctx context.Context, sc scope.Scope, id string) (*pb.Record, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	r, err := st.Get(ctx, rows, id)
	if err != nil {
		return nil, err
	}
	ds, err := s.Docs.List(ctx, documents.Query{IDs: []string{id}, Body: true})
	if err != nil {
		return nil, err
	}
	if r == nil || len(ds) == 0 {
		return nil, fault.NotFound("there is no record %s", id)
	}
	out := messageOf(r, nil)
	out.Values = nil
	k, err := st.Get(ctx, kinds, store.Str(r, "kind_id"))
	if err != nil {
		return nil, err
	}
	var by *form.Form
	if k != nil {
		by = kindIn(k).form
	}
	all, _ := readAs(ds[0], by)
	for _, f := range all {
		out.Values = append(out.Values, &pb.Value{Path: f.Path, Value: f.Value})
	}
	return out, nil
}

// Fields lists the fields that the newest records have. One that is asked for by name is found in them however few
// have it.
func (s *Service) Fields(ctx context.Context, sc scope.Scope, m *pb.GetFieldsRequest) (*pb.GetFieldsResponse,
	error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	some, _, err := bounded(ctx, st, store.Query{Where: ofKind(m.KindId), Limit: lookedAt,
		Order: []expr.Order{expr.Desc("date"), expr.Asc("id")}}, mostFieldsRead)
	if err != nil {
		return nil, err
	}
	out := &pb.GetFieldsResponse{LookedAt: basic.Int32(len(some))}
	for _, f := range look(some).sorted() {
		if !strings.Contains(strings.ToLower(f.path), strings.ToLower(strings.TrimSpace(m.Search))) {
			continue
		}
		if len(out.Fields) == mostListed {
			out.LeftOut++
			continue
		}
		out.Fields = append(out.Fields, &pb.Field{Path: f.path, Shape: f.shape(), Records: basic.Int32(f.in),
			Values: basic.Int32(len(f.values)), Often: f.often(mostOften)})
	}
	return out, nil
}
