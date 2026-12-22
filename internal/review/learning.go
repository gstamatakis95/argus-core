// What the Learning screen shows (active.overview): how many verdicts there are, what they changed, whether the
// service's confidence is getting better at predicting the next verdict, and the patterns it learned, and the
// calibrator refit from decided review items (population.fit_calibrator_from_reviews).

package review

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
)

// learnEvent is one recorded verdict.
type learnEvent struct {
	label      bool
	p, p0      float64
	verdict    string
	nBefore    int64
	decidedAt  string
	id, factID string
}

// skill scores the predictions of some events against their verdicts, the learned and the out-of-the-box ones.
func skill(evs []learnEvent) map[string]any {
	y, pm, pb := make([]bool, len(evs)), make([]float64, len(evs)), make([]float64, len(evs))
	wrong, fm, fb := 0, 0, 0
	for i, e := range evs {
		y[i], pm[i], pb[i] = e.label, e.p, e.p0
		if !e.label {
			wrong++
		}
		if (e.p >= 0.5) == e.label {
			fm++
		}
		if (e.p0 >= 0.5) == e.label {
			fb++
		}
	}
	return map[string]any{"n": len(evs), "brier": Brier(pm, y), "brier_box": Brier(pb, y), "ece": ECE(pm, y, 5),
		"ece_box": ECE(pb, y, 5), "foreseen": fm, "foreseen_box": fb, "wrong": wrong}
}

// reliability bins predictions and says what share was kept in each bin.
func reliability(ps []float64, y []bool) []any {
	edges := []float64{0.0, 0.5, 0.7, 0.8, 0.9, 1.0001}
	out := []any{}
	for k := range len(edges) - 1 {
		lo, hi := edges[k], edges[k+1]
		n, said, kept := 0, 0.0, 0
		for i, q := range ps {
			if lo <= q && q < hi {
				n++
				said += q
				if y[i] {
					kept++
				}
			}
		}
		row := map[string]any{"lo": lo, "hi": math.Min(1, hi), "n": n, "said": nil, "kept": nil}
		if n > 0 {
			row["said"], row["kept"] = pyRound(said/float64(n), 3), pyRound(float64(kept)/float64(n), 3)
		}
		out = append(out, row)
	}
	return out
}

// events reads the recorded verdicts in the order they were taken in.
func (r *Review) events(ctx context.Context) ([]learnEvent, error) {
	rows, err := r.st.Rows(ctx, LearnEvents, store.Query{})
	if err != nil {
		return nil, err
	}
	out := make([]learnEvent, 0, len(rows))
	for _, e := range rows {
		out = append(out, learnEvent{label: store.Bool(e, "label"), p: store.Float(e, "p"), p0: store.Float(e, "p0"),
			verdict: store.Str(e, "verdict"), nBefore: store.Int(e, "n_before"),
			decidedAt: store.Str(e, "decided_at"), id: store.Str(e, "id"), factID: store.Str(e, "fact_id")})
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.nBefore != b.nBefore {
			return a.nBefore < b.nBefore
		}
		if a.decidedAt != b.decidedAt {
			return a.decidedAt < b.decidedAt
		}
		return a.id < b.id
	})
	return out, nil
}

// Overview is everything the Learning screen shows.
func (r *Review) Overview(ctx context.Context) (map[string]any, error) {
	ctx = r.bound(ctx)
	a := r.active()
	if _, err := a.Sync(ctx, r, false); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	ev, err := r.events(ctx)
	if err != nil {
		return nil, err
	}
	v, err := r.look(ctx)
	if err != nil {
		return nil, err
	}
	pool := append([]FactRow(nil), a.pool...)
	pNow, _, _ := a.model.Predict(pool)
	pBox := make([]float64, len(pool))
	for i, row := range pool {
		pBox[i] = PriorOf(row.Features)
	}
	out := a.overviewHead(ev, pNow, pBox)
	out["patterns"] = a.patterns(v, pool, pNow, pBox)
	if out["last"], err = a.lastBrief(ctx, r, v); err != nil {
		return nil, err
	}
	if out["snapshots"], err = a.get(ctx, r, "snapshots"); err != nil {
		return nil, err
	}
	if out["snapshots"] == nil {
		out["snapshots"] = []any{}
	}
	if out["taught"], err = r.taught(ctx); err != nil {
		return nil, err
	}
	order, err := ChosenOrder(ctx)
	if err != nil {
		return nil, err
	}
	w, _ := order.(Weights)
	out["weights"] = map[string]any{"fix": w.Fix, "learn": w.Learn, "risk": w.Risk,
		"impact_floor": w.ImpactFloor, "learn_scale": w.LearnScale, "spot_every": w.SpotEvery}
	return out, nil
}

// overviewHead is the counts, skill, trend and reliability of the overview.
func (a *Active) overviewHead(ev []learnEvent, pNow, pBox []float64) map[string]any {
	kept, edited := 0, 0
	for _, l := range a.labels {
		if l.Kept {
			kept++
		}
	}
	y, pm, pb := make([]bool, len(ev)), make([]float64, len(ev)), make([]float64, len(ev))
	for i, e := range ev {
		y[i], pm[i], pb[i] = e.label, e.p, e.p0
		if e.verdict == "edited" {
			edited++
		}
	}
	const window = 20
	trend := []any{}
	for k := 1; k <= len(ev); k++ {
		lo := max(0, k-window)
		hit := 0
		for _, t := range y[lo:k] {
			if !t {
				hit++
			}
		}
		trend = append(trend, map[string]any{"n": k, "learned": Brier(pm[lo:k], y[lo:k]),
			"box": Brier(pb[lo:k], y[lo:k]), "hit": pyRound(float64(hit)/float64(k-lo), 3)})
	}
	spotN, spotKept := 0, 0
	for _, l := range a.labels {
		if a.spot[l.Row.ID] {
			spotN++
			if l.Kept {
				spotKept++
			}
		}
	}
	wl, wb := 0.0, 0.0
	for i := range pNow {
		wl += 1 - pNow[i]
		wb += 1 - pBox[i]
	}
	return map[string]any{"labels": len(a.labels), "kept": kept, "wrong": len(a.labels) - kept, "edited": edited,
		"unchecked": len(a.pool), "wrong_left": pyRound(wl, 1), "wrong_left_box": pyRound(wb, 1),
		"spot":  map[string]any{"n": spotN, "kept": spotKept},
		"skill": map[string]any{"all": skill(ev), "recent": skill(ev[max(0, len(ev)-30):])},
		"trend": trend, "window": window,
		"reliability": map[string]any{"learned": reliability(pm, y), "box": reliability(pb, y)}}
}

// patterns is what was learned group by group: the properties and wordings whose verdicts moved the rest.
func (a *Active) patterns(v *view, pool []FactRow, pNow, pBox []float64) []any {
	members := map[string][]int{}
	for k, row := range pool {
		for _, g := range GroupsOf(row) {
			members[g] = append(members[g], k)
		}
	}
	var out []map[string]any
	for g, c := range a.groups {
		if p := a.pattern(v, pool, members, g, c[0], c[1], pNow, pBox); p != nil {
			out = append(out, p)
		}
	}
	gain := func(p map[string]any) float64 {
		b, _ := p["before"].(float64)
		af, _ := p["after"].(float64)
		return math.Abs(af-b) * float64(p["unchecked"].(int))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if gi, gj := gain(out[i]), gain(out[j]); gi != gj {
			return gi > gj
		}
		if ei, ej := math.Abs(out[i]["effect"].(float64)), math.Abs(out[j]["effect"].(float64)); ei != ej {
			return ei > ej
		}
		return out[i]["key"].(string) < out[j]["key"].(string)
	})
	res := []any{}
	for _, p := range out[:min(12, len(out))] {
		res = append(res, p)
	}
	return res
}

// means are the mean prior and current belief over some facts, and the two rounded for display (nil when none).
func means(idx []int, pBox, pNow []float64) (bf, af float64, before, after any) {
	if len(idx) == 0 {
		return 0, 0, nil, nil
	}
	for _, k := range idx {
		bf += pBox[k]
		af += pNow[k]
	}
	bf, af = bf/float64(len(idx)), af/float64(len(idx))
	return bf, af, pyRound(bf, 3), pyRound(af, 3)
}

// pattern describes one group, nil when it says nothing worth showing.
func (a *Active) pattern(v *view, pool []FactRow, members map[string][]int, g string, kept, wrong int, pNow,
	pBox []float64) map[string]any {
	kind, key, _ := strings.Cut(g, ":")
	idx := members[g]
	if kind == "cls" || kept+wrong < 2 {
		return nil
	}
	pid, wording, _ := strings.Cut(key, "|")
	prop, ok := v.o.Properties[pid]
	if !ok {
		return nil
	}
	if kind == "pred" {
		pk, pw := a.group("prop:" + prop.ID)
		if pk == kept && pw == wrong && len(members["prop:"+prop.ID]) == len(idx) {
			return nil
		}
	}
	bf, af, before, after := means(idx, pBox, pNow)
	w, sd := a.model.Weight(g)
	if math.Abs(w) < 0.35 && (len(idx) == 0 || math.Abs(af-bf) < 0.05) {
		return nil
	}
	var dom, word any
	if c, ok := v.o.Classes[prop.Domain]; ok {
		dom = c.Label
	}
	pk := "property"
	if kind == "pred" {
		pk, word = "wording", wording
	}
	ids := []any{}
	for _, k := range idx[:min(200, len(idx))] {
		ids = append(ids, pool[k].ID)
	}
	return map[string]any{"key": g, "kind": pk, "property_id": prop.ID, "property": prop.Label, "domain": dom,
		"wording": word, "kept": kept, "wrong": wrong, "unchecked": len(idx), "before": before, "after": after,
		"effect": pyRound(w, 2), "doubt": pyRound(sd, 2), "ids": ids}
}

// lastBrief is what the last verdict changed, with each moved fact described.
func (a *Active) lastBrief(ctx context.Context, r *Review, v *view) (any, error) {
	raw, err := a.get(ctx, r, "last")
	last, _ := raw.(map[string]any)
	if err != nil || last == nil {
		return raw, err
	}
	out := map[string]any{}
	for k, x := range last {
		out[k] = x
	}
	top := []any{}
	for _, m := range store.List(last, "top") {
		mm, _ := m.(map[string]any)
		b, err := r.brief(ctx, v, store.Str(mm, "id"))
		if err != nil {
			return nil, err
		}
		if b != nil {
			c := map[string]any{"fact": b}
			for k, x := range mm {
				c[k] = x
			}
			top = append(top, c)
		}
	}
	out["top"] = top
	if id := store.Str(last, "because"); id != "" {
		b, err := r.brief(ctx, v, id)
		if err != nil {
			return nil, err
		}
		out["because"] = nil
		if b != nil {
			out["because"] = b
		}
	}
	return out, nil
}

// brief describes one fact by its subject, property, object and review tag, nil when it is gone.
func (r *Review) brief(ctx context.Context, v *view, id string) (map[string]any, error) {
	f, err := r.graph.Fact(ctx, id)
	if err != nil || f == nil {
		return nil, err
	}
	d := v.fact(f, nil)
	var subj, obj any
	if s, ok := d["subject"].(map[string]any); ok && s != nil {
		subj = s["name"]
	}
	if o, ok := d["object"].(map[string]any); ok && o != nil {
		obj = o["name"]
	} else {
		obj = d["value"]
	}
	return map[string]any{"id": id, "subject": subj, "property": d["property"].(map[string]any)["label"],
		"object": obj, "review": d["review"]}, nil
}

// taught counts the rules reviews taught: blocked facts, examples, wordings and names.
func (r *Review) taught(ctx context.Context) (map[string]any, error) {
	rows, err := r.activeRuleRows(ctx, "")
	if err != nil {
		return nil, err
	}
	n := map[string]int{}
	for _, ru := range rows {
		if store.Str(ru, "source") == "review" {
			n[store.Str(ru, "kind")]++
		}
	}
	return map[string]any{"blocked_facts": n["block_fact"], "examples": n["fact_example"] + n["type_example"],
		"wordings": n["predicate_status"], "names": n["forbid_entity"] + n["cannot_link"] + n["must_link"]}, nil
}

// Lessons are the overview's patterns in words, and the share of checked facts rejected per property.
func Lessons(ov map[string]any) ([]string, map[string]float64) {
	var lessons []string
	rates := map[string]float64{}
	pats, _ := ov["patterns"].([]any)
	for _, p := range pats {
		m, _ := p.(map[string]any)
		kept, wrong := m["kept"].(int), m["wrong"].(int)
		what := fmt.Sprintf("facts of %v", m["property"])
		if m["kind"] == "wording" {
			what = fmt.Sprintf("facts of %v worded “%v”", m["property"], m["wording"])
		}
		lessons = append(lessons, fmt.Sprintf("people rejected %d of %d checked %s", wrong, kept+wrong, what))
		if m["kind"] == "property" && kept+wrong > 0 {
			rates[fmt.Sprint(m["property_id"])] = float64(wrong) / float64(kept+wrong)
		}
	}
	return lessons, rates
}

// calVector is population.Calibrator.vector.
func calVector(f map[string]any) []float64 {
	p0 := PriorOf(f)
	b := func(x bool) float64 {
		if x {
			return 1
		}
		return 0
	}
	sig, _ := f["mapped_by"].(string)
	return []float64{1, math.Log(p0 / (1 - p0)), b(flag(f, "verified", true)), math.Log(math.Max(1, num(f, "support",
		1))), b(sig == "signature"), b(truthy(f["pronoun"])), b(truthy(f["type_inferred"])), b(truthy(f["table"]))}
}

// dot is the dot product of two vectors.
func dot(a, b []float64) float64 {
	s := 0.0
	for i := range a {
		s += a[i] * b[i]
	}
	return s
}

// FitCalibrator is population.Calibrator.fit: nil weights under 15 verdicts, else a penalised logistic fit by
// gradient descent with two pseudo-observations at the mean.
func FitCalibrator(feats []map[string]any, kept []bool) []float64 {
	if len(feats) < 15 {
		return nil
	}
	x := make([][]float64, 0, len(feats)+2)
	y := make([]float64, 0, len(feats)+2)
	mean := make([]float64, 8)
	for i, f := range feats {
		v := calVector(f)
		x = append(x, v)
		y = append(y, b2f(kept[i]))
		for j := range v {
			mean[j] += v[j] / float64(len(feats))
		}
	}
	x, y = append(x, mean, mean), append(y, 1, 0)
	w := make([]float64, 8)
	w[1] = 1
	n := float64(len(y))
	for range 800 {
		g := make([]float64, 8)
		for i, row := range x {
			d := sigmoid(dot(row, w)) - y[i]
			for j := range g {
				g[j] += row[j] * d
			}
		}
		for j := range w {
			pen := 0.0
			if j > 0 {
				pen = w[j]
			}
			w[j] -= 0.5 * (g[j]/n + pen/n)
		}
	}
	return w
}

// Calibrate refits the calibrator on every decided fact review item (accepted is kept, rejected or edited is
// not), stores it for extraction, and scores the out-of-the-box and the fitted confidence.
func (r *Review) Calibrate(ctx context.Context) (map[string]any, error) {
	if err := r.needGraph(); err != nil {
		return nil, err
	}
	ctx = r.bound(ctx)
	its, err := r.rows(ctx, Items, expr.And(expr.In("kind", "assertion", "audit", "conflict"),
		expr.In("status", "accepted", "rejected", "edited")))
	if err != nil {
		return nil, err
	}
	var feats []map[string]any
	var kept []bool
	for _, it := range its {
		a, err := r.graph.Fact(ctx, store.Str(it, "target_id"))
		if err != nil {
			return nil, err
		}
		if f := store.Map(a, "features"); a != nil && len(f) > 0 {
			feats, kept = append(feats, f), append(kept, store.Str(it, "status") == "accepted")
		}
	}
	w := FitCalibrator(feats, kept)
	pb, pa := make([]float64, len(feats)), make([]float64, len(feats))
	for i, f := range feats {
		pb[i], pa[i] = calibratorPrior(f), calibratorPrior(f)
		if w != nil {
			pa[i] = sigmoid(dot(calVector(f), w))
		}
	}
	out := map[string]any{"fitted": w != nil, "weights": nil, "verdicts": len(feats), "ece_before": ECE(pb, kept, 10),
		"ece_after": ECE(pa, kept, 10)}
	if w != nil {
		out["weights"] = w
		if err := r.graph.SetCalibrator(ctx, anyFloats(w)); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// anyFloats turns numbers into a JSON list.
func anyFloats(xs []float64) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}
