// The learner of active.py: a Bayesian logistic model of "would a reviewer keep this fact", fitted by Newton steps
// with a Gaussian prior and the Laplace covariance, and the scores that check its predictions (Brier, ECE, AUROC).
// Before any verdict it repeats the out-of-the-box confidence; one effect per property, per wording of a property
// and per class, shrunk towards zero, lets three rejections of one wording lower every other fact with it.

package review

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"sort"
	"strconv"
	"strings"
)

// Dense are the names of the pipeline signals every fact has, in column order.
var Dense = []string{"bias", "stated", "verified", "support", "signature", "pronoun", "type_inferred", "table",
	"hedged", "violation", "clash", "picked"}

// precision is the prior precision of each kind of weight. The stated confidence starts at weight one and the rest
// at zero, so before anyone has reviewed anything the model repeats the out-of-the-box confidence exactly.
var precision = map[string]float64{"bias": 8.0, "stated": 8.0, "dense": 4.0, "prop": 0.3, "pred": 0.3, "cls": 6.0,
	"picked": 0.5}

// pickedCol is the column of the "picked" offset.
const pickedCol = 11

// FactRow is what the learner reads of a fact, plus the impact and risk the queue gives it.
type FactRow struct {
	ID              string
	Features        map[string]any
	PropertyID      string
	AssertionStatus string
	ClassID         string
	Clash           bool
	Impact          float64
	Risk            float64
}

// truthy is Python's truth value of a JSON value.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

// num reads a number from features, def when missing or not a number.
func num(f map[string]any, k string, def float64) float64 {
	switch x := f[k].(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case bool:
		if x {
			return 1
		}
		return 0
	}
	return def
}

// flag reads a truth value from features, def when missing.
func flag(f map[string]any, k string, def bool) bool {
	v, ok := f[k]
	if !ok {
		return def
	}
	return truthy(v)
}

// calibratorPrior is population.Calibrator.prior: the pipeline's confidence before anyone reviewed anything.
func calibratorPrior(f map[string]any) float64 {
	p := num(f, "backend_conf", 0.8)
	if s, _ := f["mapped_by"].(string); s == "signature" {
		p *= 0.7
	}
	if !flag(f, "verified", true) {
		p *= 0.5
	} else if num(f, "verify_conf", 0.0) >= 0.85 {
		p = 1 - (1-p)*0.4
	}
	if truthy(f["type_inferred"]) {
		p *= 0.9
	}
	return math.Min(0.99, 1-(1-p)*math.Pow(0.6, math.Max(1, num(f, "support", 1))-1))
}

// PriorOf is the out-of-the-box confidence of a fact's features, kept inside 0.01..0.99.
func PriorOf(f map[string]any) float64 {
	return math.Min(0.99, math.Max(0.01, calibratorPrior(f)))
}

// pyStrOf shows a value as Python's str does for the values a predicate can hold.
func pyStrOf(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1e16 {
			return strconv.FormatFloat(x, 'f', 1, 64)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	}
	return ""
}

// GroupsOf are the group effects a fact takes part in: its property, its wording of the property, its class.
func GroupsOf(r FactRow) []string {
	prop := r.PropertyID
	if prop == "" {
		prop = "?"
	}
	pred := ""
	if truthy(r.Features["predicate"]) {
		pred = pyStrOf(r.Features["predicate"])
	}
	out := []string{"prop:" + prop, "pred:" + prop + "|" + pred}
	if r.ClassID != "" {
		out = append(out, "cls:"+r.ClassID)
	}
	return out
}

// denseOf is the dense part of a fact's row of the design matrix.
func denseOf(r FactRow) []float64 {
	f := r.Features
	if f == nil {
		f = map[string]any{}
	}
	p0 := PriorOf(f)
	b := func(x bool) float64 {
		if x {
			return 1
		}
		return 0
	}
	sig, _ := f["mapped_by"].(string)
	hedged := r.AssertionStatus != "" && r.AssertionStatus != "asserted"
	return []float64{1, math.Log(p0 / (1 - p0)), b(flag(f, "verified", true)), math.Log(math.Max(1, num(f, "support",
		1))), b(sig == "signature"), b(truthy(f["pronoun"])), b(truthy(f["type_inferred"])), b(truthy(f["table"])),
		b(hedged), b(truthy(f["violations"])), b(r.Clash), 0}
}

// Lottery puts ids in one fixed random order, by a hash of each. Spot checks work through it from the front.
func Lottery(ids []string) []string {
	out := append([]string(nil), ids...)
	h := make(map[string]string, len(out))
	for _, id := range out {
		s := sha256.Sum256([]byte(id))
		h[id] = hex.EncodeToString(s[:])
	}
	sort.SliceStable(out, func(i, j int) bool { return h[out[i]] < h[out[j]] })
	return out
}

// SpotSample is the set of reviewed facts that form a fair random sample of everything: the front of the lottery
// order as far as every fact in it has a verdict.
func SpotSample(ids []string, labelled map[string]bool) map[string]bool {
	out := map[string]bool{}
	for _, id := range Lottery(ids) {
		if !labelled[id] {
			break
		}
		out[id] = true
	}
	return out
}

// Labelled is a fact with the reviewer's verdict: kept or not.
type Labelled struct {
	Row  FactRow
	Kept bool
}

// Learner is the fitted model: the group vocabulary, the weights and their Laplace covariance.
type Learner struct {
	Vocab map[string]int
	W     []float64
	Cov   [][]float64
	N     int
}

// vocabulary numbers the groups of some facts after the dense columns, in sorted order.
func vocabulary(rows []FactRow) map[string]int {
	set := map[string]bool{}
	for _, r := range rows {
		for _, g := range GroupsOf(r) {
			set[g] = true
		}
	}
	names := make([]string, 0, len(set))
	for g := range set {
		names = append(names, g)
	}
	sort.Strings(names)
	out := make(map[string]int, len(names))
	for i, g := range names {
		out[g] = len(Dense) + i
	}
	return out
}

// dim is the number of weights.
func (l *Learner) dim() int {
	return len(Dense) + len(l.Vocab)
}

// design is the design matrix of some facts, one sparse row each.
func (l *Learner) design(rows []FactRow) []sparse {
	out := make([]sparse, len(rows))
	for i, r := range rows {
		var s sparse
		for j, v := range denseOf(r) {
			if v != 0 {
				s.idx, s.val = append(s.idx, j), append(s.val, v)
			}
		}
		for _, g := range GroupsOf(r) {
			if j, ok := l.Vocab[g]; ok && !s.has(j) {
				s.idx, s.val = append(s.idx, j), append(s.val, 1)
			}
		}
		out[i] = s
	}
	return out
}

// prior returns the prior mean and precision of every weight.
func (l *Learner) prior() ([]float64, []float64) {
	d := l.dim()
	m, lam := make([]float64, d), make([]float64, d)
	for i := range lam {
		lam[i] = precision["dense"]
	}
	m[1] = 1
	lam[0], lam[1], lam[pickedCol] = precision["bias"], precision["stated"], precision["picked"]
	for g, j := range l.Vocab {
		lam[j] = precision[strings.SplitN(g, ":", 2)[0]]
	}
	return m, lam
}

// Fit fits the learner. labelled are the facts with a verdict; pool are facts whose groups the model should know
// about though nobody judged one yet. spot are the labelled facts that form a fair random sample; the others
// were looked at because something made them suspicious and carry the "picked" offset.
func Fit(labelled []Labelled, pool []FactRow, spot map[string]bool) *Learner {
	all := make([]FactRow, 0, len(labelled)+len(pool))
	for _, lb := range labelled {
		all = append(all, lb.Row)
	}
	all = append(all, pool...)
	l := &Learner{Vocab: vocabulary(all), N: len(labelled)}
	m, lam := l.prior()
	w := append([]float64(nil), m...)
	h := diag(lam)
	if len(labelled) > 0 {
		rows := make([]FactRow, len(labelled))
		y := make([]float64, len(labelled))
		for i, lb := range labelled {
			rows[i] = lb.Row
			if lb.Kept {
				y[i] = 1
			}
		}
		x := l.design(rows)
		for i, lb := range labelled {
			x[i].set(pickedCol, 1)
			if spot[lb.Row.ID] {
				x[i].set(pickedCol, 0)
			}
		}
		w, h = newton(x, y, m, lam, w)
	}
	l.W, l.Cov = w, inverse(h)
	return l
}

// newton runs the Newton steps of the penalised fit and returns the weights and the Hessian at them.
func newton(x []sparse, y, m, lam, w []float64) ([]float64, [][]float64) {
	for range 40 {
		p := sigmoids(x, w)
		h := hessian(x, p, lam)
		g := make([]float64, len(w))
		for i, row := range x {
			row.axpy(p[i]-y[i], g)
		}
		for j := range g {
			g[j] += lam[j] * (w[j] - m[j])
		}
		step := solve(h, g)
		big := 0.0
		for j := range w {
			w[j] -= step[j]
			big = math.Max(big, math.Abs(step[j]))
		}
		if big < 1e-7 {
			break
		}
	}
	return w, hessian(x, sigmoids(x, w), lam)
}

// sigmoid is the logistic function, its argument clipped to ±30.
func sigmoid(z float64) float64 {
	return 1 / (1 + math.Exp(-math.Max(-30, math.Min(30, z))))
}

// sigmoids is the predicted probability of every row.
func sigmoids(x []sparse, w []float64) []float64 {
	p := make([]float64, len(x))
	for i, row := range x {
		p[i] = sigmoid(row.dot(w))
	}
	return p
}

// hessian is Xᵀ diag(p(1-p)) X + diag(lam).
func hessian(x []sparse, p, lam []float64) [][]float64 {
	h := diag(lam)
	for i, row := range x {
		c := p[i] * (1 - p[i])
		for a, ja := range row.idx {
			for b, jb := range row.idx {
				h[ja][jb] += c * row.val[a] * row.val[b]
			}
		}
	}
	return h
}

// Predict returns, for each fact, the chance a reviewer keeps it, the mean logit and the variance of the logit.
func (l *Learner) Predict(rows []FactRow) ([]float64, []float64, []float64) {
	return l.predictX(l.design(rows))
}

// predictX is Predict over a design matrix.
func (l *Learner) predictX(x []sparse) ([]float64, []float64, []float64) {
	p, mu, v := make([]float64, len(x)), make([]float64, len(x)), make([]float64, len(x))
	for i, row := range x {
		mu[i] = row.dot(l.W)
		v[i] = row.quad(l.Cov, row)
		p[i] = sigmoid(mu[i])
	}
	return p, mu, v
}

// Weight returns the mean and standard deviation of one group effect (0 and the prior's when it is unknown).
func (l *Learner) Weight(name string) (float64, float64) {
	j, ok := l.Vocab[name]
	if !ok {
		return 0, 1 / math.Sqrt(precision[strings.SplitN(name, ":", 2)[0]])
	}
	return l.W[j], math.Sqrt(math.Max(0, l.Cov[j][j]))
}

// pyRound rounds as Python's round(x, n) does: correctly, on the exact binary value.
func pyRound(x float64, n int) float64 {
	v, _ := strconv.ParseFloat(strconv.FormatFloat(x, 'f', n, 64), 64)
	return v
}

// Brier is the mean squared error of predictions against verdicts; nil without any.
func Brier(p []float64, y []bool) *float64 {
	n := min(len(p), len(y))
	if n == 0 {
		return nil
	}
	s := 0.0
	for i, yi := range y[:n] {
		d := p[i] - b2f(yi)
		s += d * d
	}
	v := pyRound(s/float64(n), 4)
	return &v
}

// b2f is one for true and zero for false.
func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// ECE is the expected calibration error over equal-width bins; nil without any verdict.
func ECE(p []float64, y []bool, bins int) *float64 {
	n := min(len(p), len(y))
	if n == 0 {
		return nil
	}
	acc := map[int]*[3]float64{}
	var order []int
	for i := range n {
		k := min(bins-1, int(p[i]*float64(bins)))
		if acc[k] == nil {
			acc[k] = &[3]float64{}
			order = append(order, k)
		}
		acc[k][0]++
		acc[k][1] += p[i]
		acc[k][2] += b2f(y[i])
	}
	s := 0.0
	for _, k := range order {
		a := acc[k]
		s += math.Abs(a[1]/a[0]-a[2]/a[0]) * a[0]
	}
	v := pyRound(s/float64(n), 4)
	return &v
}

// AUROC is the chance that a kept fact is scored above a rejected one (ties count half); nil without both.
func AUROC(p []float64, y []bool) *float64 {
	type pair struct {
		p float64
		y bool
	}
	n := min(len(p), len(y))
	ps := make([]pair, n)
	pos := 0
	for i, yi := range y[:n] {
		ps[i] = pair{p[i], yi}
		if yi {
			pos++
		}
	}
	neg := n - pos
	if pos == 0 || neg == 0 {
		return nil
	}
	sort.SliceStable(ps, func(i, j int) bool {
		if ps[i].p != ps[j].p {
			return ps[i].p < ps[j].p
		}
		return !ps[i].y && ps[j].y
	})
	rank := 0.0
	for i := 0; i < n; {
		j := i
		for j < n && ps[j].p == ps[i].p {
			j++
		}
		k := 0
		for t := i; t < j; t++ {
			if ps[t].y {
				k++
			}
		}
		rank += float64(k) * float64(i+j+1) / 2
		i = j
	}
	v := pyRound((rank-float64(pos*(pos+1))/2)/float64(pos*neg), 4)
	return &v
}

// PickExamples chooses which corrections go into an extraction prompt: round-robin over properties, the
// most-corrected property first and the newest first within one, so a prompt of fixed size covers as many kinds
// of mistake as it can.
func PickExamples(payloads []map[string]any, n int) []map[string]any {
	by := map[string][]map[string]any{}
	for _, p := range payloads {
		k := pyStrOf(p["property"])
		if !truthy(p["property"]) {
			k = pyStrOf(p["label"])
		}
		by[k] = append(by[k], p)
	}
	keys := make([]string, 0, len(by))
	for k := range by {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(by[keys[i]]) != len(by[keys[j]]) {
			return len(by[keys[i]]) > len(by[keys[j]])
		}
		return keys[i] < keys[j]
	})
	lanes := make([][]map[string]any, len(keys))
	for i, k := range keys {
		v := by[k]
		for j := len(v) - 1; j >= 0; j-- {
			lanes[i] = append(lanes[i], v[j])
		}
	}
	var out []map[string]any
	for len(out) < n && anyLeft(lanes) {
		for i := range lanes {
			if len(lanes[i]) > 0 && len(out) < n {
				out = append(out, lanes[i][0])
				lanes[i] = lanes[i][1:]
			}
		}
	}
	return out
}

// anyLeft tells whether any lane still holds something.
func anyLeft(lanes [][]map[string]any) bool {
	for _, l := range lanes {
		if len(l) > 0 {
			return true
		}
	}
	return false
}
