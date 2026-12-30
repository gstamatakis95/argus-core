// Reading taxonomies: the list, a tree with its counts and measures, the documents of a subject, and the subjects of a
// document. Counts and measures are worked out by the job after it filed documents, and only read here.

package taxonomies

import (
	"cmp"
	"context"
	"slices"
	"strings"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies/shape"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// stats are the counts and measures of a tree.
type stats struct {
	Documents int              `json:"documents"`
	Filed     int              `json:"filed"`
	Here      map[string]int   `json:"here"`  // right under each subject
	Below     map[string]int   `json:"below"` // there or further down
	Measures  shape.Measures   `json:"measures"`
	Every     string           `json:"every"`   // how long a period is
	Periods   []string         `json:"periods"` // the first day of each
	Growth    map[string][]int `json:"growth"`  // Below by period
	Shared    []shared         `json:"shared"`
}

// stats counts the documents of a tree and measures it.
func (w *worker) stats(ctx context.Context) (stats, error) {
	docs, err := w.counted(ctx)
	if err != nil {
		return stats{}, err
	}
	all, one := docs.byDay(docs.everywhere(true)), map[string]int{}
	out := stats{Here: map[string]int{}, Below: map[string]int{}, Growth: map[string][]int{}}
	c := calendarOf(all)
	out.Every, out.Periods = c.every, c.starts()
	for _, x := range w.t.Subjects {
		one[x.ID] = total(docs.one[x.ID])
		if n := docs.here(x.ID); n > 0 {
			out.Here[x.ID] = n
		}
		if in := docs.byDay(w.t.Below(x.ID)); len(in) > 0 {
			out.Below[x.ID] = total(in)
			out.Growth[x.ID] = c.count(in)
		}
	}
	out.Documents, out.Filed = total(all), total(docs.byDay(docs.everywhere(false)))
	out.Measures = shape.Measure(w.t, docs.docs, one, out.Documents)
	out.Shared = sharedIn(w.t, docs.docs)
	return out, nil
}

// head is a taxonomy without its subjects.
func (s *Service) head(ctx context.Context, st *store.Store, tax store.Row) (*pb.Taxonomy, store.Row, error) {
	id := store.Str(tax, "id")
	p, err := st.Get(ctx, progress, id)
	if err != nil {
		return nil, nil, err
	}
	waiting, err := st.Count(ctx, suggestions, of(id, expr.Eq("status", open)))
	if err != nil {
		return nil, nil, err
	}
	n, err := st.Count(ctx, subjects, of(id))
	if err != nil {
		return nil, nil, err
	}
	counted := store.Map(p, "stats")
	m := store.Map(counted, "measures")
	out := &pb.Taxonomy{Id: id, Name: store.Str(tax, "name"), Purpose: store.Str(tax, "purpose"),
		Depth: basic.Int32(int(store.Int(tax, "depth"))), InGraph: store.Bool(tax, "in_graph"),
		State: states[store.Str(p, "state")], Note: store.Str(p, "note"), Author: store.AuthorOf(tax),
		CreatedAt: bitemporal.Stamp(store.Str(tax, "created_at")), Suggestions: basic.Int32(waiting),
		SubjectCount: basic.Int32(n),
		Documents:    basic.Int32(int(store.Int(counted, "documents"))),
		Filed:        basic.Int32(int(store.Int(counted, "filed"))),
		Measures: &pb.Measures{Filed: store.Float(m, "filed"), InMany: store.Float(m, "in_many"),
			Repeats: store.Float(m, "repeats"), SingleChild: store.Float(m, "single"),
			Largest: store.Float(m, "largest"), Levels: basic.Int32(int(store.Int(m, "levels")))},
		Periods: store.Strings(counted, "periods"), Every: lengths[store.Str(counted, "every")]}
	for k, v := range upkeeps {
		if v == store.Str(tax, "upkeep") {
			out.Upkeep = k
		}
	}
	return out, p, nil
}

//nolint:gosec // it is cut to fit

// All lists the taxonomies of a scope.
func (s *Service) All(ctx context.Context, sc scope.Scope) (*pb.ListTaxonomiesResponse, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	rows, err := st.Rows(ctx, trees, store.Query{Order: byAge})
	if err != nil {
		return nil, err
	}
	why := s.whyNot(ctx, Step)
	out := &pb.ListTaxonomiesResponse{Model: why == "", WhyNoModel: why}
	for _, r := range rows {
		t, _, err := s.head(ctx, st, r)
		if err != nil {
			return nil, err
		}
		out.Taxonomies = append(out.Taxonomies, t)
	}
	return out, nil
}

// One reads a taxonomy with its subjects.
func (s *Service) One(ctx context.Context, sc scope.Scope, id string) (*pb.Taxonomy, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	tax, err := tree(ctx, st, id)
	if err != nil {
		return nil, err
	}
	rows, err := st.Rows(ctx, subjects, store.Query{Where: of(id), Order: byAge})
	if err != nil {
		return nil, err
	}
	return s.shown(ctx, st, tax, rows)
}

// shown is a taxonomy with some subjects, every parent before those under it and beside each other by name.
func (s *Service) shown(ctx context.Context, st *store.Store, tax store.Row, rows []store.Row) (*pb.Taxonomy, error) {
	out, p, err := s.head(ctx, st, tax)
	if err != nil {
		return nil, err
	}
	top, err := topWords(ctx, st, out.Id)
	if err != nil {
		return nil, err
	}
	shows, err := st.Rows(ctx, entities, store.Query{Where: of(out.Id), Cols: []string{"id", "entity_id"}})
	if err != nil {
		return nil, err
	}
	entity := map[string]string{}
	for _, r := range shows {
		entity[store.Str(r, "id")] = store.Str(r, "entity_id")
	}
	here, below := store.Map(store.Map(p, "stats"), "here"), store.Map(store.Map(p, "stats"), "below")
	growth, there := store.Map(store.Map(p, "stats"), "growth"), map[string]bool{}
	for _, r := range rows {
		there[store.Str(r, "id")] = true
	}
	kids := map[string][]*pb.Subject{}
	for _, r := range rows {
		id := store.Str(r, "id")
		if len(top[wordsID(r)]) == 0 {
			top[wordsID(r)] = top[id]
		}
		x := &pb.Subject{Id: id, ParentId: store.Str(r, "parent_id"), Label: store.Str(r, "label"),
			OtherNames: store.Strings(r, "other_names"), Definition: store.Str(r, "definition"),
			Words:        spoken(top[wordsID(r)], store.Strings(r, "without")),
			WithoutWords: store.Strings(r, "without"), PerPeriod: counts(growth[id]),
			Documents: basic.Int32(int(store.Int(here, id))), DocumentsBelow: basic.Int32(int(store.Int(below, id))),
			ByPerson: store.Bool(r, "by_person"), Author: store.AuthorOf(r), EntityId: entity[id]}
		if !there[x.ParentId] {
			x.ParentId = ""
		}
		kids[x.ParentId] = append(kids[x.ParentId], x)
	}
	out.SubjectCount = basic.Int32(len(rows))
	out.Subjects = inOrder(kids, "")
	out.Overlaps = overlaps(store.Map(p, "stats"), there)
	return out, nil
}

// inOrder lists subjects from one down.
func inOrder(kids map[string][]*pb.Subject, from string) []*pb.Subject {
	ks := kids[from]
	slices.SortStableFunc(ks, func(a, b *pb.Subject) int {
		return cmp.Or(cmp.Compare(b.DocumentsBelow, a.DocumentsBelow),
			strings.Compare(strings.ToLower(a.Label), strings.ToLower(b.Label)))
	})
	var out []*pb.Subject
	for _, k := range ks {
		out = append(append(out, k), inOrder(kids, k.Id)...)
	}
	return out
}

// shownWords is how many words of a subject are shown.
const shownWords = 8

// topWords are the words of each subject with how much they say.
func topWords(ctx context.Context, st *store.Store, tax string) (map[string]shape.Profile, error) {
	rows, err := st.Rows(ctx, profiles, store.Query{Where: of(tax)})
	if err != nil {
		return nil, err
	}
	out := map[string]shape.Profile{}
	for _, r := range rows {
		p := shape.Profile{}
		for w := range store.Map(r, "words") {
			p[w] = store.Float(store.Map(r, "words"), w)
		}
		out[store.Str(r, "id")] = p
	}
	return out, nil
}

// Subject reads a subject with a page of its documents, those that fit it best first. An empty id is for what fits
// none.
func (s *Service) Subject(ctx context.Context, sc scope.Scope, m *pb.GetSubjectRequest) (*pb.GetSubjectResponse,
	error) {
	t, err := s.One(ctx, sc, m.GetTaxonomyId())
	if err != nil {
		return nil, err
	}
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	out := &pb.GetSubjectResponse{}
	in := []string{m.GetSubjectId()}
	if m.GetSubjectId() != "" {
		i := slices.IndexFunc(t.Subjects, func(x *pb.Subject) bool { return x.Id == m.GetSubjectId() })
		if i < 0 {
			return nil, fault.NotFound("There is no subject %s in this taxonomy", m.GetSubjectId())
		}
		out.Subject = t.Subjects[i]
		for _, x := range t.Subjects[i+1:] {
			if m.GetBelow() && slices.Contains(in, x.ParentId) {
				in = append(in, x.Id)
			}
		}
	}
	where := of(t.Id, expr.In("subject_id", in...))
	total, err := different(ctx, st, where)
	if err != nil {
		return nil, err
	}
	out.Total = basic.Int32(total)
	from := min(int(max(m.GetOffset(), 0)), total)
	limit := min(cmp.Or(int(max(m.GetLimit(), 0)), 50), 200)
	rows, err := best(ctx, st, where, min(from+limit, total))
	if err != nil {
		return nil, err
	}
	out.Documents, err = s.listed(ctx, st, rows[min(from, len(rows)):])
	return out, err
}

// different is how many documents some filings are about.
func different(ctx context.Context, st *store.Store, where expr.Expr) (int, error) {
	n, err := st.Count(ctx, filings, expr.And(where, expr.Eq("several", false)))
	if err != nil {
		return 0, err
	}
	more, err := st.Distinct(ctx, filings, expr.And(where, expr.Eq("several", true)), "doc_id")
	return n + len(more), err
}

// best are the first n documents of some filings, those that fit best first. One that is there more than once counts
// once, so more rows are read when some of them repeat a document.
func best(ctx context.Context, st *store.Store, where expr.Expr, n int) ([]store.Row, error) {
	for limit := n + 1; ; limit *= 2 {
		rows, err := st.Rows(ctx, filings, store.Query{Where: where, Cols: []string{"id", "doc_id", "score"},
			Order: []expr.Order{expr.Desc("score"), expr.Asc("doc_id")}, Limit: limit})
		if err != nil {
			return nil, err
		}
		end := len(rows) < limit
		seen := map[string]bool{}
		rows = slices.DeleteFunc(rows, func(r store.Row) bool {
			id := store.Str(r, "doc_id")
			again := seen[id]
			seen[id] = true
			return again
		})
		if end || len(rows) >= n {
			return rows[:min(n, len(rows))], nil
		}
	}
}

// listed reads the documents of some filings, in their order.
func (s *Service) listed(ctx context.Context, st *store.Store, rows []store.Row) ([]*pb.Document, error) {
	ids, docIDs := make([]string, len(rows)), make([]string, len(rows))
	for i, r := range rows {
		ids[i], docIDs[i] = store.Str(r, "id"), store.Str(r, "doc_id")
	}
	full, err := st.Rows(ctx, filings, store.Query{Where: expr.In("id", ids...)})
	if err != nil {
		return nil, err
	}
	by := map[string]store.Row{}
	for _, r := range full {
		by[store.Str(r, "id")] = r
	}
	ds, err := s.Docs.List(ctx, documents.Query{IDs: docIDs})
	if err != nil {
		return nil, err
	}
	doc := map[string]documents.Document{}
	for _, d := range ds {
		doc[d.ID] = d
	}
	who := map[string]pb.By{byArgus: pb.By_BY_ARGUS, byModel: pb.By_BY_MODEL, byPerson: pb.By_BY_PERSON}
	out := []*pb.Document{}
	for i, id := range ids {
		d, r := doc[docIDs[i]], by[id]
		if d.ID == "" || r == nil {
			continue
		}
		out = append(out, &pb.Document{Id: d.ID, Title: d.Name(), Date: d.Date, Quote: store.Str(r, "quote"),
			Start: basic.Int32(int(store.Int(r, "from_at"))), End: basic.Int32(int(store.Int(r, "to_at"))),
			Score: store.Float(r, "score"), By: who[store.Str(r, "found_by")]})
	}
	return out, nil
}

// OfDocument lists the subjects of a document in every taxonomy.
func (s *Service) OfDocument(ctx context.Context, sc scope.Scope, doc string) (*pb.GetDocumentSubjectsResponse, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	rows, err := st.Rows(ctx, filings, store.Query{Where: expr.And(expr.Eq("doc_id", doc), expr.Ne("subject_id", "")),
		Order: []expr.Order{expr.Asc("taxonomy_id"), expr.Desc("score")}})
	if err != nil {
		return nil, err
	}
	out := &pb.GetDocumentSubjectsResponse{}
	held := map[string]*shape.Tree{}
	who := map[string]pb.By{byArgus: pb.By_BY_ARGUS, byModel: pb.By_BY_MODEL, byPerson: pb.By_BY_PERSON}
	for _, r := range rows {
		id := store.Str(r, "taxonomy_id")
		if held[id] == nil {
			tax, err := tree(ctx, st, id)
			if err != nil {
				return nil, err
			}
			if held[id], err = s.load(ctx, st, tax); err != nil {
				return nil, err
			}
		}
		if path := held[id].Path(store.Str(r, "subject_id")); len(path) > 0 {
			out.Filed = append(out.Filed, &pb.GetDocumentSubjectsResponse_Filed{TaxonomyId: id,
				Taxonomy: held[id].Plan.Name, SubjectId: store.Str(r, "subject_id"), Path: path,
				By: who[store.Str(r, "found_by")]})
		}
	}
	return out, nil
}

// Create starts a taxonomy.
func (s *Service) Create(ctx context.Context, sc scope.Scope, m *pb.CreateTaxonomyRequest, by *commonv1.Author) (
	*pb.Taxonomy, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	name, err := s.freeName(ctx, st, m.GetName(), "")
	if err != nil {
		return nil, err
	}
	depth, err := depthOf(int(cmp.Or(m.GetDepth(), 3)))
	if err != nil {
		return nil, err
	}
	var steps []*pb.Step
	if m.GetContent() != "" {
		if steps, err = read(m.GetContent(), m.GetFormat()); err != nil {
			return nil, err
		}
	}
	state := drafting
	if m.GetEmpty() || len(steps) > 0 {
		state = filing
	}
	id := ""
	err = st.InTx(st.Acting(ctx, kindOf(by), by.GetId(), "new taxonomy", true), func(ctx context.Context) error {
		if id, err = st.Insert(ctx, trees, store.Row{"name": name, "purpose": strings.TrimSpace(m.GetPurpose()),
			"depth": depth, "upkeep": cmp.Or(upkeeps[m.GetUpkeep()], "auto"), "in_graph": false,
			"author_kind": kindOf(by), "author": by.GetId()}); err != nil {
			return err
		}
		_, err = st.Insert(ctx, progress, store.Row{"id": id, "state": state, "note": "", "floor": 0.0,
			"common": map[string]any{}, "scope": "", "feed": "", "version": "", "tree": map[string]any{},
			"looked": 0, "counted": 0, "filer": "", "step": 0,
			"seen": map[string]any{}, "stats": map[string]any{}, "asked": 0, "relearn": false})
		return err
	})
	if err != nil {
		return nil, err
	}
	if len(steps) > 0 {
		if _, _, err := s.change(ctx, st, id, steps, "", by); err != nil {
			_ = s.erase(ctx, st, id)
			return nil, err
		}
	}
	if err := s.soon(ctx, sc); err != nil {
		return nil, err
	}
	return s.One(ctx, sc, id)
}

// depthOf checks the number of levels.
func depthOf(n int) (int, error) {
	if n < 1 || n > 6 {
		return 0, fault.Invalid("A taxonomy has 1 to 6 levels")
	}
	return n, nil
}

// freeName checks the name of a taxonomy.
func (*Service) freeName(ctx context.Context, st *store.Store, name, self string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || len([]rune(name)) > labelLong {
		return "", fault.Invalid("A taxonomy needs a name of at most %d characters", labelLong)
	}
	rows, err := st.Rows(ctx, trees, store.Query{})
	if err != nil {
		return "", err
	}
	for _, r := range rows {
		if store.Str(r, "id") != self && strings.EqualFold(store.Str(r, "name"), name) {
			return "", fault.Invalid("There is a taxonomy %s already", name)
		}
	}
	return name, nil
}

// updated checks the fields that an update sets.
func (s *Service) updated(ctx context.Context, st *store.Store, m *pb.UpdateTaxonomyRequest) (vals store.Row,
	err error) {
	vals = store.Row{}
	if m.Name != nil {
		if vals["name"], err = s.freeName(ctx, st, m.GetName(), m.GetId()); err != nil {
			return nil, err
		}
	}
	if m.Purpose != nil {
		vals["purpose"] = strings.TrimSpace(m.GetPurpose())
	}
	if m.Depth != nil {
		if vals["depth"], err = depthOf(int(m.GetDepth())); err != nil {
			return nil, err
		}
	}
	if u := upkeeps[m.GetUpkeep()]; u != "" {
		vals["upkeep"] = u
	}
	if m.InGraph != nil {
		vals["in_graph"] = m.GetInGraph()
	}
	return vals, nil
}

// Update changes what a taxonomy is called and how it is kept.
func (s *Service) Update(ctx context.Context, sc scope.Scope, m *pb.UpdateTaxonomyRequest, by *commonv1.Author) (
	*pb.Taxonomy, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	if _, err := tree(ctx, st, m.GetId()); err != nil {
		return nil, err
	}
	vals, err := s.updated(ctx, st, m)
	if err != nil {
		return nil, err
	}
	if len(vals) > 0 {
		if _, err := st.Update(st.Acting(ctx, kindOf(by), by.GetId(), "", false), trees, expr.Eq("id", m.GetId()), "",
			vals); err != nil {
			return nil, err
		}
	}
	if m.InGraph != nil && !m.GetInGraph() {
		if err := s.hideAll(ctx, st, m.GetId()); err != nil {
			return nil, err
		}
	}
	if err := s.soon(ctx, sc); err != nil {
		return nil, err
	}
	return s.One(ctx, sc, m.GetId())
}

// Delete removes a taxonomy.
func (s *Service) Delete(ctx context.Context, sc scope.Scope, id string, by *commonv1.Author) error {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return err
	}
	if _, err := tree(ctx, st, id); err != nil {
		return err
	}
	if err := s.hideAll(ctx, st, id); err != nil {
		return err
	}
	return s.erase(st.Acting(ctx, kindOf(by), by.GetId(), "taxonomy deleted", true), st, id)
}

// erase deletes the rows of a taxonomy.
func (*Service) erase(ctx context.Context, st *store.Store, id string) error {
	return st.InTx(ctx, func(ctx context.Context) error {
		for _, t := range ofTaxonomy {
			if _, err := st.Delete(ctx, t, of(id)); err != nil {
				return err
			}
		}
		if _, err := st.Delete(ctx, progress, expr.Eq("id", id)); err != nil {
			return err
		}
		_, err := st.Delete(ctx, trees, expr.Eq("id", id))
		return err
	})
}

// Gone drops the documents that were deleted, at once and in every taxonomy. After a purge none of their words stay:
// their names go from the history, and the next job has the subjects learn again without them.
func (s *Service) Gone(ctx context.Context, sc scope.Scope, ids []string, purged bool) error {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return err
	}
	if _, err = st.Delete(ctx, filings, expr.In("doc_id", ids...)); err != nil || !purged {
		return err
	}
	all, err := st.Rows(ctx, trees, store.Query{Cols: []string{"id"}})
	if err != nil || len(all) == 0 {
		return err
	}
	if err := unnamed(ctx, st, ids); err != nil {
		return err
	}
	for _, r := range all {
		if err := ask(ctx, st, store.Str(r, "id"), store.Row{"relearn": true}); err != nil {
			return err
		}
	}
	return s.soon(ctx, sc)
}

// unnamed takes the names of purged documents out of what was decided about them, in every version of it.
func unnamed(ctx context.Context, st *store.Store, ids []string) error {
	if _, err := st.Delete(ctx, choices, expr.In("doc_id", ids...)); err != nil {
		return err
	}
	if _, err := st.Update(ctx, changes, expr.In("doc_id", ids...), "", store.Row{
		"title": "Decide about a document that was purged", "reason": ""}); err != nil {
		return err
	}
	_, err := st.Redact(ctx, expr.And(expr.Eq("kind", choices.Name), expr.InField("data", "doc_id", ids...)),
		func(_ string, data map[string]any) (map[string]any, []string) {
			data["source_ref"] = "[purged]"
			return data, nil
		})
	return err
}
