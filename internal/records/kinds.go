// Kinds of records. Which kind a record is of goes by the names of its fields alone: a kind remembers how many of its
// records have each field, and a record belongs to the kind whose usual fields it shares most of. Fields that only some
// records of a kind have count little, so records may differ and still be of one kind.

package records

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/form"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

const (
	// alike is how much of the fields two records share to be of one kind, from 0 to 1.
	alike = 0.5
	// enough is how many records that are alike make a kind.
	enough = 3
	// mostSorted is how many records without a kind are compared with each other, the newest ones.
	mostSorted = 2000
	// mostCounted is how many records of a kind are counted in its profile.
	mostCounted = 5000
	// mostKinds is how many kinds argus makes on its own.
	mostKinds = 200
	// growth is how many times as many records a kind needs for its rules to be proposed anew.
	growth = 4
	// sampleSize is how many records of a kind the rules are proposed from.
	sampleSize = 500
	// mostPaths is how many paths of a kind its profile holds.
	mostPaths = 5000
)

// profile counts how many of some records have each path.
type profile struct {
	Of    int            `json:"of"`
	Paths map[string]int `json:"paths"`
}

// add counts one more record with some fields.
func (p *profile) add(fields map[string]any) {
	if p.Paths == nil {
		p.Paths = map[string]int{}
	}
	p.Of++
	for path := range fields {
		if _, ok := p.Paths[path]; ok || len(p.Paths) < mostPaths {
			p.Paths[path]++
		}
	}
}

// like is how much of the fields of a kind a record shares: what both have over what either has, where a field of the
// kind counts as much as the share of its records that have it. A full profile holds only some of the fields, so no
// more than that are asked of the record.
func (p *profile) like(fields map[string]any) float64 {
	if p.Of == 0 {
		return 0
	}
	both, either := 0.0, float64(len(fields))
	if len(p.Paths) >= mostPaths {
		either = min(either, mostPaths)
	}
	for path, n := range p.Paths {
		share := float64(n) / float64(p.Of)
		if _, ok := fields[path]; ok {
			both += share
		} else {
			either += share
		}
	}
	if either == 0 {
		return 0
	}
	return both / either
}

// kind is a kind of records.
type kind struct {
	id, name, class, nameField string
	rules                      []Rule
	base                       []Rule // as proposed from its own fields, without links to other kinds
	active                     bool
	version, learned           int64
	profile                    profile
	note                       string
	author                     *commonv1.Author
	form                       *form.Form // how texts are read as records of the kind, nil for JSON records
}

// kindIn reads a kind from its row.
func kindIn(r store.Row) *kind {
	k := &kind{id: store.Str(r, "id"), name: store.Str(r, "name"), class: store.Str(r, "class_id"),
		nameField: store.Str(r, "name_field"), active: store.Bool(r, "active"), version: store.Int(r, "version"),
		learned: store.Int(r, "learned"), note: store.Str(r, "note"), author: store.AuthorOf(r)}
	convert(r["rules"], &k.rules)
	convert(r["base"], &k.base)
	if r["base"] == nil {
		k.base = slices.Clone(k.rules)
	}
	convert(r["profile"], &k.profile)
	convert(r["form"], &k.form)
	return k
}

// convert reads a JSON value into a Go one. What does not fit stays empty.
func convert(from, to any) {
	if raw, err := json.Marshal(from); err == nil {
		_ = json.Unmarshal(raw, to)
	}
}

// row is what the table holds of a kind.
func (k *kind) row() store.Row {
	r := store.Row{"name": k.name, "class_id": loose.NilIfBlank(k.class), "name_field": loose.NilIfBlank(k.nameField),
		"rules": basic.OrEmpty(k.rules), "base": basic.OrEmpty(k.base), "active": k.active, "version": k.version,
		"profile": k.profile, "learned": k.learned, "note": loose.NilIfBlank(k.note),
		"author_kind": store.AuthorKind(k.author),
		"author":      k.author.GetId(), "form": nil}
	if k.form != nil {
		r["form"] = k.form
	}
	return r
}

// save writes a kind, a new one under an id of its own.
func (k *kind) save(ctx context.Context, st *store.Store) error {
	if k.id == "" {
		id, err := st.Insert(ctx, kinds, k.row())
		k.id = id
		return err
	}
	_, err := st.Update(ctx, kinds, expr.Eq("id", k.id), "", k.row())
	return err
}

// proposed tells whether nobody has changed the kind since argus proposed it.
func (k *kind) proposed() bool {
	return k.author.GetKind() == commonv1.AuthorKind_AUTHOR_KIND_AGENT && k.author.GetId() == argus.Id
}

// allKinds reads the kinds of a scope, the oldest first, without those that are being taken away.
func allKinds(ctx context.Context, st *store.Store) ([]*kind, error) {
	got, err := st.Rows(ctx, kinds, store.Query{Where: expr.Ne("learned", dropped),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	out := make([]*kind, len(got))
	for i, r := range got {
		out[i] = kindIn(r)
	}
	return out, nil
}

// closest is the kind that a record is most like, nil when it is like none. Texts of one wording are of the kind that
// was made for them, whatever their fields.
func closest(ks []*kind, fields map[string]any) *kind {
	var best *kind
	most := alike
	for _, k := range ks {
		if k.form != nil {
			continue
		}
		if l := k.profile.like(fields); l >= most && (best == nil || l > most) {
			best, most = k, l
		}
	}
	return best
}

// sort gives every record without a kind the kind it is like. Records that are like none of them but like each other
// become a new kind, once there are enough of them.
func (s *Service) sort(ctx context.Context, st *store.Store) (err error) {
	ctx, done := telemetry.Work(ctx, "records", "sort")
	defer func() { done(err) }()
	for {
		seen, found, err := s.sortSome(ctx, st)
		if err != nil || seen < mostSorted || found == 0 {
			return err
		}
	}
}

// sortSome sorts the newest records without a kind. It tells how many it looked at and how many got one.
func (s *Service) sortSome(ctx context.Context, st *store.Store) (seen, found int, err error) {
	loose, all, err := bounded(ctx, st, store.Query{Where: expr.IsNull("kind_id"),
		Order: []expr.Order{expr.Desc("created_at"), expr.Asc("id")}, Limit: mostSorted}, mostFieldsSorted)
	if err != nil || len(loose) == 0 {
		return 0, 0, err
	}
	ks, err := allKinds(ctx, st)
	if err != nil {
		return 0, 0, err
	}
	ks, in := group(ks, loose, !s.Graph.Waits(ctx))
	for _, k := range ks {
		if err := join(ctx, st, k, in[k]); err != nil {
			return 0, 0, err
		}
		found += len(in[k])
	}
	if !all {
		return mostSorted, found, nil
	}
	return len(loose), found, nil
}

// group finds the kind of each record among some kinds, and makes new ones of those that are like none of them. It
// returns the kinds that got records, and which. A new kind needs enough of them. Of the records that are like nothing
// yet only the last ones are remembered, so that many odd ones do not stand in the way of those that are alike.
func group(ks []*kind, loose []store.Row, active bool) ([]*kind, map[*kind][]store.Row) {
	in := map[*kind][]store.Row{}
	odd := func(k *kind) bool { return k.id == "" && len(in[k]) < enough }
	for _, r := range loose {
		fields := store.Map(r, "fields")
		k := closest(ks, fields)
		if k == nil && len(ks) >= mostKinds {
			at := slices.IndexFunc(ks, odd)
			if at < 0 {
				continue
			}
			delete(in, ks[at])
			ks = slices.Delete(ks, at, at+1)
		}
		if k == nil {
			k = &kind{active: active, author: argus}
			ks = append(ks, k)
		}
		in[k] = append(in[k], r)
		if k.profile.Of < mostCounted {
			k.profile.add(fields)
		}
	}
	return slices.DeleteFunc(ks, func(k *kind) bool {
		return len(in[k]) == 0 || odd(k)
	}), in
}

// Learned is a kind that argus found by itself: the places of its records in the list, and the rules it proposes. Of in
// a rule is the place of another kind in the answer.
type Learned struct {
	Records []int
	Rules   []Rule
}

// Learn finds the kinds of some records and proposes their rules, as the service does, without keeping anything. from
// has what the source of each record is called, such as upload:tickets.json#12, or is empty.
func Learn(all []map[string]any, from []string) []Learned {
	loose := make([]store.Row, len(all))
	for i, fields := range all {
		loose[i] = store.Row{"fields": fields, "at": i}
		if len(from) > 0 {
			loose[i]["source_ref"] = from[i]
		}
	}
	ks, in := group(nil, loose, true)
	out, views := make([]Learned, len(ks)), map[*kind]*view{}
	for i, k := range ks {
		views[k] = look(in[k])
		k.id, k.name = strconv.Itoa(i), freeName(views[k].kindNames(), ks[:i])
	}
	for i, k := range ks {
		links, _ := views[k].links(k, ks, views, func(to *kind, by string, values []string) (int, bool, error) {
			n, several := among(in[to], by, values)
			return n, several, nil
		})
		out[i].Rules = views[k].linked(views[k].rules(), links)
		for _, r := range in[k] {
			out[i].Records = append(out[i].Records, int(store.Int(r, "at")))
		}
	}
	return out
}

// join puts records into a kind. One that is new gets a name and its rules from them.
func join(ctx context.Context, st *store.Store, k *kind, some []store.Row) error {
	if k.id == "" {
		if err := k.start(ctx, st, some); err != nil {
			return err
		}
	}
	if err := k.save(ctx, st); err != nil {
		return err
	}
	for part := range slices.Chunk(some, pageSize) {
		ids := make([]string, len(part))
		for i, r := range part {
			ids[i] = store.Str(r, "id")
		}
		if _, err := st.Update(ctx, rows, expr.In("id", ids...), "", store.Row{"kind_id": k.id,
			"applied": ""}); err != nil {
			return err
		}
	}
	return nil
}

// start makes a kind of records that are alike: a name that no other kind has, and the rules that argus proposes.
func (k *kind) start(ctx context.Context, st *store.Store, some []store.Row) error {
	ks, err := allKinds(ctx, st)
	if err != nil {
		return err
	}
	view := look(some)
	k.name, k.nameField = freeName(view.kindNames(), ks), view.nameField()
	k.base, k.version, k.learned = view.rules(), 1, int64(len(some))
	k.rules = slices.Clone(k.base)
	return nil
}

// again proposes the rules of a kind anew once it has many more records than they were made from. What people changed
// is left alone. The rules follow in refer, with the links to other kinds. The caller saves the kind.
func (k *kind) again(ctx context.Context, st *store.Store, n int) error {
	if k.form != nil || !k.proposed() || int64(n) < k.learned*growth || k.learned >= sampleSize {
		return nil
	}
	view, err := k.sample(ctx, st, sampleSize)
	if err != nil {
		return err
	}
	was := k.nameField
	k.base, k.nameField, k.learned = view.rules(), view.nameField(), int64(n)
	if was != k.nameField {
		k.version++
	}
	return nil
}

// same tells whether two rules send a field to the same place, whatever it is called in the ontology.
func (r Rule) same(o Rule) bool {
	return r.Field == o.Field && r.Goes == o.Goes && r.About == o.About && r.Name == o.Name &&
		r.Of == o.Of && r.By == o.By
}
