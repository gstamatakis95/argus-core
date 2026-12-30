// The job that labels. It reads the texts a few at a time, and several calls run at once. The first call goes alone and
// each one that is answered makes room for one more, so that the frequent labels are there before many calls ask for
// them, and a model that is slow is not flooded. Every answer is kept at once, so a run that ends early has lost
// nothing. A labelling makes no more calls than somebody allowed.

package clusters

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// callsAtOnce are the calls of one job. The next job goes on.
const callsAtOnce = 200

// takeFor is how long a job takes in new documents before the next one goes on with that.
const takeFor = 30 * time.Second

var (
	errMostCalls = errors.New("it made as many calls as were allowed")
	errHalted    = errors.New("somebody stopped it")
	errForgotten = errors.New("somebody deleted it")
)

// pooled is a label with its vector, by which labels that are like a text or like each other are found.
type pooled struct {
	id string
	tag
	vec []float32
}

// labelRun is one job at work.
type labelRun struct {
	s   *Service
	st  *store.Store
	id  string
	job int64
	how labeller
	z   labelSizes
	e   index.Embedder
	w   wanted

	mu    sync.Mutex // over what follows
	pool  []pooled
	calls int64
	most  int64
	texts int64
	seq   int64
	left  int64
	grown bool
}

// Label is the handler of clusters.label jobs.
func (s *Service) Label(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	var in labelJob
	if err := json.Unmarshal(j.Payload, &in); err != nil {
		return nil, err
	}
	ctx, st, err := s.in(ctx, j.Scope)
	if err != nil {
		return nil, err
	}
	if err := kset.Known(ctx); err != nil {
		return nil, err
	}
	r, err := takeLabelling(ctx, st, in.ID)
	if err != nil || r == nil {
		return nil, err
	}
	x := &labelRun{s: s, st: st, id: in.ID, job: j.ID, calls: store.Int(r, "calls"), most: store.Int(r, "max_calls"),
		texts: store.Int(r, "texts"), seq: store.Int(r, "seq"), grown: store.Bool(r, "grown"),
		w: wanted{store.Str(r, "criterion"), int(store.Int(r, "many"))}}
	quiet := x.beat(ctx)
	more, err := x.run(ctx, r)
	quiet()
	return nil, x.finish(context.WithoutCancel(ctx), more, err)
}

// takeLabelling claims a labelling for a job, nil when it does not run or another job is at it.
func takeLabelling(ctx context.Context, st *store.Store, id string) (store.Row, error) {
	var out store.Row
	err := st.Exclusive(ctx, "clusters.label "+id, func(ctx context.Context) error {
		r, err := st.Get(ctx, labellings, id)
		if err != nil || r == nil || store.Str(r, "state") != running ||
			time.Since(when(store.Str(r, "at"))) < silent {
			return err
		}
		out = r
		_, err = st.Update(ctx, labellings, expr.Eq("id", id), "", store.Row{"at": store.Now()})
		return err
	})
	return out, err
}

// beat says every now and then that the labelling is worked on, also while a model takes its time, so that no other job
// takes it for lost. The result ends it.
func (x *labelRun) beat(ctx context.Context) func() {
	ctx, stop := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() {
		t := time.NewTicker(silent / 4)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				_, err := x.st.Update(ctx, labellings, expr.Eq("id", x.id), "", store.Row{"at": store.Now()})
				if err != nil && ctx.Err() == nil {
					slog.WarnContext(ctx, "a labelling could not say that it goes on", "labelling", x.id, "error", err)
				}
			}
		}
	})
	return func() {
		stop()
		wg.Wait()
	}
}

// finish writes how far the labelling is, and files the next job when there is more to do.
func (x *labelRun) finish(ctx context.Context, more bool, err error) error {
	set := store.Row{"at": nil, "calls": x.calls, "grown": x.grown}
	switch {
	case errors.Is(err, errHalted), errors.Is(err, errForgotten):
	case errors.Is(err, errMostCalls):
		set["state"] = stopped
		set["note"] = "It reached the limit of " + strconv.FormatInt(x.calls, 10) + " calls."
	case err != nil:
		slog.WarnContext(ctx, "documents could not be labelled", "labelling", x.id, "error", err)
		set["state"], set["note"] = stopped, grouping.Short(err.Error(), mostSummary)
	case !more:
		set["state"] = done
	}
	if _, err := x.st.Update(ctx, labellings, expr.Eq("id", x.id), "", set); err != nil {
		return err
	}
	if more && err == nil {
		return x.s.fileLabels(ctx, x.st.Scope(), x.id, "after "+strconv.FormatInt(x.job, 10))
	}
	return nil
}

// ready picks the algorithm and what labels are compared with, and reads the labels there are.
func (x *labelRun) ready(ctx context.Context) error {
	var err error
	if x.how, _, err = choose(ctx, x.s, labellers, LabelStep, true); err != nil {
		return err
	}
	x.z = x.how.Sizes()
	if x.e, _, err = x.s.model(ctx); err != nil {
		return err
	}
	if x.e == nil {
		x.e = index.NewHashEmbedder(0)
	}
	return x.fill(ctx)
}

// run reads the next texts, and tells whether there are more.
func (x *labelRun) run(ctx context.Context, r store.Row) (bool, error) {
	if err := x.ready(ctx); err != nil {
		return false, err
	}
	if behind, err := x.s.take(ctx, x.st, time.Now().Add(takeFor)); err != nil || behind {
		return behind, err
	}
	known, err := stateOf(ctx, x.st)
	if err != nil || known == nil {
		return false, err
	}
	each := store.Bool(r, "each")
	texts, err := unlabelled(ctx, x.st, x.id, each)
	if err != nil {
		return false, err
	}
	x.left = int64(len(texts))
	if err := x.count(ctx, store.Row{"step": known.step, "left_over": x.left}); err != nil {
		return false, err
	}
	if !store.Bool(r, "drafted") && len(texts) > 0 {
		if err := x.draft(ctx, spaced(texts, x.z.Sample), each); err != nil {
			return false, err
		}
	}
	now := texts[:min(len(texts), callsAtOnce*x.z.AtOnce)]
	if err := x.sortAll(ctx, now, each); err != nil || len(now) < len(texts) {
		return true, err
	}
	return false, x.tidy(ctx)
}

// spaced takes some of a list, from all over it.
func spaced(all []string, n int) []string {
	if len(all) <= n {
		return all
	}
	out := make([]string, n)
	for i := range out {
		out[i] = all[i*len(all)/n]
	}
	return out
}

// fill reads the labels there are.
func (x *labelRun) fill(ctx context.Context) error {
	rows, err := x.st.Rows(ctx, tags, store.Query{Where: expr.And(expr.Eq("labelling", x.id), expr.Eq("made", false)),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil || len(rows) == 0 {
		return err
	}
	all := make([]tag, len(rows))
	for i, r := range rows {
		all[i] = tag{store.Str(r, "name"), store.Str(r, "about")}
	}
	vs, err := x.vectors(ctx, all)
	if err != nil {
		return err
	}
	for i, r := range rows {
		x.pool = append(x.pool, pooled{store.Str(r, "id"), all[i], vs[i]})
	}
	return nil
}

// vectors are what labels are compared by.
func (x *labelRun) vectors(ctx context.Context, all []tag) ([][]float32, error) {
	names := make([]string, len(all))
	for i, t := range all {
		names[i] = t.Name
	}
	return x.embed(ctx, names)
}

// embed gives texts vectors of length one, a few at a time.
func (x *labelRun) embed(ctx context.Context, texts []string) ([][]float32, error) {
	var out [][]float32
	for some := range slices.Chunk(texts, batch) {
		vs, err := x.e.Embed(ctx, some)
		if err != nil {
			return nil, err
		}
		if len(vs) != len(some) {
			return nil, errors.New("the embedding model did not answer for every text")
		}
		out = append(out, vs...)
	}
	return out, nil
}

// spend counts a call before it is made.
func (x *labelRun) spend() error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.calls >= x.most {
		return errMostCalls
	}
	x.calls++
	return nil
}

// count writes the calls with some other values, and hears whether somebody stopped the labelling or allowed more.
func (x *labelRun) count(ctx context.Context, set store.Row) error {
	set["calls"], set["at"] = x.calls, store.Now()
	if _, err := x.st.Update(ctx, labellings, expr.Eq("id", x.id), "", set); err != nil {
		return err
	}
	r, err := x.st.Get(ctx, labellings, x.id)
	if err != nil {
		return err
	}
	if r == nil {
		return errForgotten
	}
	if store.Str(r, "state") != running {
		return errHalted
	}
	x.most = store.Int(r, "max_calls")
	return nil
}

// read is what the model reads of some texts: the first document of each.
func (x *labelRun) read(ctx context.Context, texts []string, each bool) ([]string, error) {
	doc := make([]string, len(texts))
	if each {
		copy(doc, texts)
	} else {
		rows, err := x.st.Rows(ctx, places, store.Query{Where: expr.In("wording", texts...),
			Cols: []string{"id", "wording"}, Order: []expr.Order{expr.Desc("id")}})
		if err != nil {
			return nil, err
		}
		first := make(map[string]string, len(texts))
		for _, r := range rows {
			first[store.Str(r, "wording")] = store.Str(r, "id")
		}
		for i, t := range texts {
			doc[i] = first[t]
		}
	}
	body, err := x.s.bodies(ctx, doc)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(texts))
	for i, id := range doc {
		out[i] = wordsFor(body[id])
	}
	return out, nil
}

// draft has the first labels proposed.
func (x *labelRun) draft(ctx context.Context, sample []string, each bool) error {
	if len(sample) > 0 {
		texts, err := x.read(ctx, sample, each)
		if err != nil {
			return err
		}
		if err := x.spend(); err != nil {
			return err
		}
		all, err := x.how.Draft(ctx, x.w, texts)
		if err != nil {
			return err
		}
		if _, err := x.add(ctx, all[:min(len(all), mostStart)]); err != nil {
			return err
		}
	}
	return x.count(ctx, store.Row{"drafted": true, "grown": x.grown})
}

// add puts labels into the pool, but for those that are there in other words, and gives the id of each.
func (x *labelRun) add(ctx context.Context, all []tag) ([]string, error) {
	out := make([]string, len(all))
	if len(all) == 0 {
		return out, nil
	}
	for i := range all {
		all[i] = all[i].cut()
	}
	vs, err := x.vectors(ctx, all)
	if err != nil {
		return nil, err
	}
	for i, t := range all {
		if t.key() == "" {
			continue
		}
		if out[i] = x.same(t, vs[i]); out[i] != "" {
			continue
		}
		row := tagRows(x.id, []tag{t})[0]
		if out[i], err = x.st.Insert(ctx, tags, row); err != nil {
			return nil, err
		}
		x.pool, x.grown = append(x.pool, pooled{out[i], t, vs[i]}), true
	}
	return out, nil
}

// same is the label of the pool that says the same, empty when there is none.
func (x *labelRun) same(t tag, v []float32) string {
	best, most := "", x.z.Same
	for _, p := range x.pool {
		if p.key() == t.key() {
			return p.id
		}
		if like := cosine(p.vec, v); like > most {
			best, most = p.id, like
		}
	}
	return best
}

// cosine is how alike two vectors of length one are.
func cosine(a, b []float32) float64 {
	sum := 0.0
	for i := range min(len(a), len(b)) {
		sum += float64(a[i]) * float64(b[i])
	}
	return sum
}

// sortAll labels texts, with one more call at a time for each that was answered. The first error ends it once the
// calls that are out have been answered.
func (x *labelRun) sortAll(ctx context.Context, texts []string, each bool) error {
	answers := make(chan error)
	out, room := 0, 1
	var failed error
	for some := range slices.Chunk(texts, x.z.AtOnce) {
		for out >= room {
			failed = cmp.Or(failed, <-answers)
			out, room = out-1, min(room+1, x.z.Workers)
		}
		if failed != nil {
			break
		}
		out++
		go func() { answers <- x.sortSome(ctx, some, each) }()
	}
	for ; out > 0; out-- {
		failed = cmp.Or(failed, <-answers)
	}
	return failed
}

// sortSome labels a few texts. The model is asked once more about those that it left out, or about all when nothing can
// be read from its answer. What it leaves out again has no label.
func (x *labelRun) sortSome(ctx context.Context, keys []string, each bool) error {
	texts, err := x.read(ctx, keys, each)
	if err != nil {
		return err
	}
	for range 2 {
		known, err := x.near(ctx, texts)
		if err != nil {
			return err
		}
		if err := x.spend(); err != nil {
			return err
		}
		labels := make([]tag, len(known))
		for i, k := range known {
			labels[i] = k.tag
		}
		said, err := x.how.Sort(ctx, x.w, labels, texts)
		if err != nil && !errors.Is(err, errUnusable) {
			return err
		}
		if err := x.keep(ctx, keys, known, said); err != nil {
			return err
		}
		keys, texts = without(keys, said), without(texts, said)
		if len(keys) == 0 {
			return nil
		}
	}
	none := map[int]choice{}
	for i := range keys {
		none[i] = choice{}
	}
	return x.keep(ctx, keys, nil, none)
}

// without leaves out what the model said something about.
func without(all []string, said map[int]choice) []string {
	var out []string
	for i, s := range all {
		if _, ok := said[i]; !ok {
			out = append(out, s)
		}
	}
	return out
}

// near are the labels to show for some texts: all while there are few, else the most alike ones of each text.
func (x *labelRun) near(ctx context.Context, texts []string) ([]pooled, error) {
	x.mu.Lock()
	pool := slices.Clone(x.pool)
	x.mu.Unlock()
	if len(pool) <= x.z.Shown {
		return pool, nil
	}
	vs, err := x.embed(ctx, texts)
	if err != nil {
		return nil, err
	}
	want := map[int]bool{}
	for _, v := range vs {
		order := make([]int, len(pool))
		like := make([]float64, len(pool))
		for i, p := range pool {
			order[i], like[i] = i, cosine(p.vec, v)
		}
		slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(like[b], like[a]) })
		for _, i := range order[:min(len(order), x.z.Candidates)] {
			want[i] = true
		}
	}
	var out []pooled
	for i, p := range pool {
		if want[i] {
			out = append(out, p)
		}
	}
	return out, nil
}

// keep writes what the model said about some texts, one answer after the other. An answer that came after somebody
// stopped the labelling is kept too, because it was paid for.
func (x *labelRun) keep(ctx context.Context, keys []string, known []pooled, said map[int]choice) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	was, grown, halted := len(x.pool), x.grown, false
	err := x.st.InTx(ctx, func(ctx context.Context) error {
		at := slices.DeleteFunc(sortedInts(said), func(i int) bool { return i >= len(keys) })
		fresh := make([]tag, len(at))
		for k, i := range at {
			fresh[k] = said[i].New
		}
		made, err := x.add(ctx, fresh)
		if err != nil {
			return err
		}
		rows, ids := make([]store.Row, len(at)), make([]string, len(at))
		for k, i := range at {
			label := made[k]
			if n := said[i].Label; n > 0 {
				label = known[n-1].id
			}
			ids[k] = taggedID(x.id, keys[i])
			rows[k] = store.Row{"id": ids[k], "labelling": x.id, "text": keys[i], "label": label, "seq": x.seq + 1}
		}
		if len(rows) > 0 {
			if _, err := x.st.Delete(ctx, tagged, expr.In("id", ids...)); err != nil {
				return err
			}
			if err := x.st.InsertMany(ctx, tagged, rows); err != nil {
				return err
			}
		}
		n := int64(len(rows))
		err = x.count(ctx, store.Row{"seq": x.seq + 1, "texts": x.texts + n, "left_over": max(0, x.left-n),
			"grown": x.grown})
		if halted = errors.Is(err, errHalted); err != nil && !halted {
			return err
		}
		x.seq, x.texts, x.left = x.seq+1, x.texts+n, max(0, x.left-n)
		counted(stepLabel, len(rows))
		return nil
	})
	if err != nil {
		x.pool, x.grown = x.pool[:was], grown
		return err
	}
	if halted {
		return errHalted
	}
	return nil
}
