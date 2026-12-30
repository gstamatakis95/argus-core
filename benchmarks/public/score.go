// Name matching, the schema's entailments, micro-averaged scores with a bootstrap interval, and the slimmed copy
// of a result that can be committed without the benchmark text.

package public

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/seeded"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// nonAlnum is what a name key drops.
var nonAlnum = regexp.MustCompile(`[^a-z0-9]+`)

// NK is the name key for matching arguments: case, punctuation and spacing are ignored.
func NK(s string) string {
	return nonAlnum.ReplaceAllString(strings.ToLower(textutil.NormName(s)), "")
}

// NamesMatch says whether any predicted name is one of the gold names.
func NamesMatch(pred, gold []string) bool {
	g := map[string]bool{}
	for _, x := range gold {
		if k := NK(x); k != "" {
			g[k] = true
		}
	}
	for _, x := range pred {
		if g[NK(x)] {
			return true
		}
	}
	return false
}

// CloseInverses adds the entailments of the schema's inverse and symmetric axioms (what an OWL reasoner adds to
// the export).
func CloseInverses(preds []Pred, s *Schema) []Pred {
	inv, sym := map[string]string{}, map[string]bool{}
	for _, r := range s.Relations {
		if r.InverseOf != "" {
			inv[r.ID] = r.InverseOf
		}
		sym[r.ID] = r.Symmetric
	}
	out := append([]Pred{}, preds...)
	for _, p := range preds {
		if sym[p.P] {
			q := p
			q.S, q.O = p.O, p.S
			out = append(out, q)
		}
		if i, ok := inv[p.P]; ok {
			q := p
			q.S, q.P, q.O = p.O, i, p.S
			out = append(out, q)
		}
	}
	return out
}

// PRFCounts is micro P, R and F1 from per-document (true positives, predicted, gold) with a document-level
// bootstrap interval.
func PRFCounts(counts []metrics.Counts, bootstrap int, seed uint64) M {
	var tp, np, ng float64
	for _, c := range counts {
		tp, np, ng = tp+c[0], np+c[1], ng+c[2]
	}
	out := metrics.PRF(tp, np, ng)
	out["n_docs"] = len(counts)
	out["f1_ci95"] = nil
	if len(counts) == 0 {
		return out
	}
	rng := seeded.New(seed)
	f1s := make([]float64, bootstrap)
	for b := range f1s {
		draw := make([]metrics.Counts, len(counts))
		for i := range draw {
			draw[i] = counts[rng.Below(len(counts))]
		}
		f1s[b] = metrics.MicroF1(draw)
	}
	sort.Float64s(f1s)
	lo, hi := int(0.025*float64(len(f1s))), int(0.975*float64(len(f1s)))-1
	out["f1_ci95"] = []float64{basic.Round(f1s[lo], 4), basic.Round(f1s[hi], 4)}
	return out
}

// Dump writes a result file.
func Dump(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

// textKeys are the fields that quote the benchmark.
var textKeys = map[string]bool{"sent": true, "evidence": true, "quote": true, "text": true}

// Slim is a copy without benchmark text: source sentences and quotes are dropped and error samples cut short, so
// a result file can be committed without redistributing the dataset. Names of entities and relations stay.
func Slim(v any, maxErrors int) any {
	switch x := v.(type) {
	case M:
		out := M{}
		for k, val := range x {
			if drop(k, val) {
				continue
			}
			s := Slim(val, maxErrors)
			if l, ok := s.([]any); ok && k == "errors_sample" && len(l) > maxErrors {
				s = l[:maxErrors]
			}
			out[k] = s
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = Slim(val, maxErrors)
		}
		return out
	}
	return v
}

// drop says whether Slim leaves a field out.
func drop(k string, v any) bool {
	switch v.(type) {
	case M, []any:
		return k == "predictions" || k == "induced"
	case string:
		return textKeys[k]
	}
	return false
}

// generic turns a result into plain JSON values, so Slim sees maps and lists only.
func generic(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	return out, json.Unmarshal(b, &out)
}
