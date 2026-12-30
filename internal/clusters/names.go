// Keeping the names that a language model gives topics. They are found again by the centre of the topic, so a topic
// that takes in more documents keeps its name, and nothing is asked twice. The model is asked in a job, after somebody
// looked at topics that have no name yet, and until then the telling words stand in.

package clusters

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

const (
	// NameKind is the kind of the jobs that have a language model name topics.
	NameKind = "clusters.name"

	marked    = 512  // the largest values of a centre, which it is known by
	sameTopic = 0.9  // how alike the centres of a topic are that keeps its name
	mostNames = 1000 // kept of a namespace, the newest
	namesID   = "names"
)

// mark is a centre as a sparse vector of its largest values, of length one.
type mark struct {
	at  []int32
	val []float32
}

// markOf makes the mark of a centre.
func markOf(centre []float32) mark {
	at := make([]int32, 0, len(centre))
	for i, v := range centre {
		if v != 0 {
			at = append(at, int32(i)) //nolint:gosec // a centre has some thousand places
		}
	}
	slices.SortFunc(at, func(a, b int32) int {
		return cmp.Or(cmp.Compare(math.Abs(float64(centre[b])), math.Abs(float64(centre[a]))), cmp.Compare(a, b))
	})
	m := mark{at: at[:min(len(at), marked)]}
	sum := 0.0
	for _, i := range m.at {
		sum += float64(centre[i]) * float64(centre[i])
	}
	for _, i := range m.at {
		m.val = append(m.val, centre[i]/float32(math.Sqrt(sum)))
	}
	return m
}

// spread is a mark as a vector with all its places.
func (m mark) spread(dims int) []float32 {
	out := make([]float32, dims)
	for k, i := range m.at {
		out[i] = m.val[k]
	}
	return out
}

// alike is the cosine of a mark and a vector of length one.
func (m mark) alike(v []float32) float64 {
	sum := 0.0
	for k, i := range m.at {
		if int(i) < len(v) {
			sum += float64(m.val[k]) * float64(v[i])
		}
	}
	return sum
}

// text writes a mark as text.
func (m mark) text() string {
	var raw []byte
	for k, i := range m.at {
		raw = binary.LittleEndian.AppendUint32(raw, uint32(i)) //nolint:gosec // it is a place, never negative
		raw = binary.LittleEndian.AppendUint32(raw, math.Float32bits(m.val[k]))
	}
	return base64.StdEncoding.EncodeToString(raw)
}

// readMark reads it back. One that is not readable is like no centre.
func readMark(s string) mark {
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(raw)%8 != 0 {
		return mark{}
	}
	var m mark
	for ; len(raw) > 0; raw = raw[8:] {
		m.at = append(m.at, int32(binary.LittleEndian.Uint32(raw)&math.MaxInt32)) //nolint:gosec // it fits now
		m.val = append(m.val, math.Float32frombits(binary.LittleEndian.Uint32(raw[4:])))
	}
	return m
}

// given is what is kept about the topics of a view, a row for each topic, nil where there is none.
type given struct {
	rows  []store.Row
	marks []mark
}

// source is what the centres of a view can be compared with: those of the same kind of vectors.
func (x *sight) source() string {
	if x.g.from == pb.By_BY_MEANING {
		return "meaning " + x.model
	}
	return "words"
}

// given finds the kept names of the topics, the pairs that are the most alike first. A name goes to one topic only.
func (x *sight) given(ctx context.Context) (*given, error) {
	rows, err := x.st.Rows(ctx, names, store.Query{Where: expr.Eq("view", x.source()),
		Order: []expr.Order{expr.Desc("created_at"), expr.Asc("id")}, Limit: mostNames})
	if err != nil {
		return nil, err
	}
	k := &given{rows: make([]store.Row, len(x.g.topics)), marks: make([]mark, len(x.g.topics))}
	centres := make([][]float32, len(x.g.topics))
	type pair struct {
		topic, row int
		like       float64
	}
	var pairs []pair
	for t, d := range x.g.topics {
		k.marks[t] = markOf(d.Centre)
		centres[t] = k.marks[t].spread(len(d.Centre))
	}
	for i, r := range rows {
		m := readMark(store.Str(r, "centre"))
		for t := range centres {
			if like := m.alike(centres[t]); like >= sameTopic {
				pairs = append(pairs, pair{t, i, like})
			}
		}
	}
	slices.SortStableFunc(pairs, func(a, b pair) int { return cmp.Compare(b.like, a.like) })
	taken := map[int]bool{}
	for _, p := range pairs {
		if k.rows[p.topic] == nil && !taken[p.row] {
			k.rows[p.topic], taken[p.row] = rows[p.row], true
		}
	}
	return k, nil
}

// unnamed are the topics without a row, counted from 0.
func (k *given) unnamed() []int {
	var out []int
	for t, r := range k.rows {
		if r == nil {
			out = append(out, t)
		}
	}
	return out
}

// give writes the kept names into the topics of an answer. Two topics are about the same subject when the model said it
// of either.
func (k *given) give(to []*pb.Topic) {
	at := map[string]*pb.Topic{}
	for t, r := range k.rows {
		if r != nil {
			at[store.Str(r, "id")] = to[t]
		}
	}
	for t, r := range k.rows {
		to[t].Name, to[t].Summary = store.Str(r, "name"), store.Str(r, "summary")
		if other := at[store.Str(r, "same_as")]; other != nil && other != to[t] {
			to[t].SameAsId = other.Id
		}
	}
	for _, t := range to {
		for _, o := range to {
			if o.SameAsId == t.Id && t.SameAsId == "" {
				t.SameAsId = o.Id
			}
		}
	}
}

// names reads the names of the topics when a model gives them here, and has it name those that have none. It is nil
// when names are off. Topics that are about to change are not worth a call.
func (x *sight) names(ctx context.Context) (*given, *pb.Reading, error) {
	if x.g.piles != nil {
		return nil, nil, nil
	}
	n, err := x.s.namer(ctx)
	if err != nil {
		return nil, nil, err
	}
	if at, _ := n.Asks(); at == 0 || len(x.g.topics) == 0 {
		return nil, nil, nil
	}
	k, err := x.given(ctx)
	if err != nil {
		return nil, nil, err
	}
	left := len(k.unnamed())
	if left == 0 || x.current > 0 || !enough(x.reading) {
		return k, nil, nil
	}
	out := &pb.Reading{Done: basic.Int32(len(k.rows) - left), Total: basic.Int32(len(k.rows))}
	note, at, err := heard(ctx, x.st, namesID)
	if err != nil {
		return nil, nil, err
	}
	if note != "" && time.Since(at) < pause {
		out.Note = note
		return k, out, nil
	}
	return k, out, x.fileNaming(ctx)
}

// fileNaming files a job that names the topics of this view, at most one every ten seconds. Nothing is named for
// somebody who may not ask a model.
func (x *sight) fileNaming(ctx context.Context) error {
	if !mayAsk(ctx) {
		return nil
	}
	v, err := protojson.Marshal(x.g.message())
	if err != nil {
		return err
	}
	key := x.g.by.String() + x.g.inside.label + " " + strconv.Itoa(len(x.g.topics)) + " " +
		strconv.FormatInt(time.Now().Unix()/10, 10)
	return jobs.Once(ctx, x.s.Jobs, x.st.Scope(), jobs.Job{Kind: NameKind, DedupeKey: key, Payload: v})
}

// message is the view as it was used.
func (g *grouped) message() *pb.View {
	v := &pb.View{Topics: basic.Int32(len(g.topics)), By: g.by, Distance: g.distance, MinSize: basic.Int32(g.minSize),
		Of:    g.of,
		Level: basic.Int32(g.level)}
	if g.inside.on {
		v.Inside = &pb.Inside{By: g.inside.by, Of: g.inside.of, Label: g.inside.label}
	}
	return v
}

// Name is the handler of clusters.name jobs. It names the topics of one view that have no name yet.
func (s *Service) Name(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	ctx, st, err := s.Home.In(ctx, j.Scope)
	if err != nil {
		return nil, err
	}
	if err := kset.Known(ctx); err != nil {
		return nil, err
	}
	v := &pb.View{}
	if err := protojson.Unmarshal(j.Payload, v); err != nil {
		return nil, err
	}
	n, err := s.namer(ctx)
	if err != nil {
		return nil, err
	}
	if at, _ := n.Asks(); at == 0 {
		return nil, nil
	}
	if mine, err := claim(ctx, st, namesID); err != nil || !mine {
		return nil, err
	}
	w := &naming{s: s, st: st, n: n}
	err = s.see(ctx, j.Scope, v, w.collect)
	if err == nil {
		err = w.ask(ctx)
	}
	if err != nil {
		slog.WarnContext(ctx, "topics could not be named", "error", err)
		return nil, say(context.WithoutCancel(ctx), st, namesID, "The language model gave no names: "+
			grouping.Short(err.Error(), 200))
	}
	return nil, st.KVSet(ctx, readingKey+namesID, nil)
}

// naming is one run that names topics.
type naming struct {
	s      *Service
	st     *store.Store
	n      namer
	source string
	known  *given
	all    []told // the topics that have no name come first
	docs   [][]string
	order  []int // of the topics in all
	ids    []string
}

// collect gathers what the model is told: the words of all topics, and examples of those without a name.
func (w *naming) collect(ctx context.Context, x *sight) error {
	if x.g.piles != nil {
		return nil
	}
	k, err := x.given(ctx)
	if err != nil {
		return err
	}
	w.source, w.known, w.order = x.source(), k, k.unnamed()
	_, examples := w.n.Asks()
	var ask []string
	for _, t := range w.order {
		ds := x.examples(t, examples)
		w.docs, ask = append(w.docs, ds), append(ask, ds...)
	}
	for t, r := range k.rows {
		if r != nil {
			w.order = append(w.order, t)
		}
	}
	body, err := x.s.bodies(ctx, ask)
	if err != nil {
		return err
	}
	for i, t := range w.order {
		about := told{Words: x.g.words[t]}
		if i < len(w.docs) {
			for _, d := range w.docs[i] {
				about.Examples = append(about.Examples, body[d].Title+"\n"+body[d].Body)
			}
		}
		w.all = append(w.all, about)
		w.ids = append(w.ids, store.Str(k.rows[t], "id"))
	}
	return nil
}

// examples are documents that show what a topic is about: its central one, and those of its largest patterns.
func (x *sight) examples(t, n int) []string {
	out := []string{x.c.central(x.c.base[x.g.topics[t].Central])}
	for i, p := range x.g.patterns {
		if len(out) == n {
			break
		}
		if id := x.c.central(p); x.g.topicOf[i] == t && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// ask goes through the topics without a name and keeps every answer at once, so that nothing is paid for twice.
func (w *naming) ask(ctx context.Context) error {
	atOnce, _ := w.n.Asks()
	for from := 1; from <= len(w.docs); from += atOnce {
		to := min(from+atOnce-1, len(w.docs))
		got, err := w.n.Name(ctx, w.all, from, to)
		if err != nil {
			return err
		}
		if err := w.keep(ctx, got, from, to); err != nil {
			return err
		}
		if err := w.s.lost(ctx, slices.Concat(w.docs[from-1:to]...), func(gone []string) error {
			return unname(ctx, w.st, gone)
		}); err != nil {
			return err
		}
	}
	return w.forget(ctx)
}

// keep writes what the model said. A topic it said nothing about keeps its words, and is not asked about again.
func (w *naming) keep(ctx context.Context, got map[int]said, from, to int) error {
	return w.st.InTx(ctx, func(ctx context.Context) error {
		for i := from; i <= to; i++ {
			x := got[i]
			same := ""
			if x.SameAs > 0 {
				same = w.ids[x.SameAs-1]
			}
			id, err := w.st.Insert(ctx, names, store.Row{"view": w.source, "name": x.Name, "summary": x.Summary,
				"centre": w.known.marks[w.order[i-1]].text(), "same_as": same,
				"docs": strings.Join(w.docs[i-1], " ")})
			if err != nil {
				return err
			}
			w.ids[i-1] = id
		}
		return say(ctx, w.st, namesID, "")
	})
}

// forget drops the oldest names beyond the limit.
func (w *naming) forget(ctx context.Context) error {
	rows, err := w.st.Rows(ctx, names, store.Query{Order: []expr.Order{expr.Desc("created_at"), expr.Asc("id")},
		Cols: []string{"id"}})
	if err != nil || len(rows) <= mostNames {
		return err
	}
	var old []string
	for _, r := range rows[mostNames:] {
		old = append(old, store.Str(r, "id"))
	}
	_, err = w.st.Delete(ctx, names, expr.In("id", old...))
	return err
}

// lost hands on those of some documents that were deleted while a model read them. What came of them was written after
// the deletion was settled, so nobody else takes it back.
func (s *Service) lost(ctx context.Context, docs []string, undo func(gone []string) error) error {
	for some := range slices.Chunk(docs, pageSize) {
		have, err := s.Docs.Documents(ctx, some)
		if err != nil {
			return err
		}
		gone := slices.DeleteFunc(slices.Clone(some), func(id string) bool { _, ok := have[id]; return ok })
		if len(gone) == 0 {
			continue
		}
		if err := undo(gone); err != nil {
			return err
		}
	}
	return nil
}

// unname drops the names that were made from documents that are gone.
func unname(ctx context.Context, st *store.Store, docs []string) error {
	rows, err := st.Rows(ctx, names, store.Query{Cols: []string{"id", "docs"}})
	if err != nil || len(rows) == 0 {
		return err
	}
	gone := map[string]bool{}
	for _, d := range docs {
		gone[d] = true
	}
	var old []string
	for _, r := range rows {
		if slices.ContainsFunc(strings.Fields(store.Str(r, "docs")), func(d string) bool { return gone[d] }) {
			old = append(old, store.Str(r, "id"))
		}
	}
	_, err = st.Delete(ctx, names, expr.In("id", old...))
	return err
}
