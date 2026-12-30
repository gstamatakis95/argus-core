// Text2KGBench, DBpedia-WebNLG part (Mihindukulasooriya et al., ISWC 2023): ontology-driven triple extraction from
// sentences, 19 small ontologies with complete gold triples per sentence. Licence: benchmark CC BY 4.0, its WebNLG
// source CC BY-NC-SA 4.0. Scored as in the benchmark: triples compared as normalised strings, P, R and F1 per
// sentence averaged per ontology, then over ontologies, plus argument hallucination. The benchmark's ontology
// conformance is left out: only facts on its own relations are read back, so it would be 1 whatever the model said.

package public

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// text2kg locations and licence.
const (
	text2kgBase = "https://raw.githubusercontent.com/cenguix/Text2KGBench/main/data/dbpedia_webnlg"
	// Text2KGLicense is the benchmark's licence.
	Text2KGLicense = "CC BY 4.0 (benchmark), WebNLG source CC BY-NC-SA 4.0"
)

// Text2KGOntologies are the benchmark's 19 ontologies.
var Text2KGOntologies = func() []string {
	var out []string
	for i, n := range strings.Fields("university musicalwork airport building athlete politician company " +
		"celestialbody astronaut comicscharacter meanoftransportation monument food writtenwork sportsteam city " +
		"artist scientist film") {
		out = append(out, fmt.Sprintf("%d_%s", i+1, n))
	}
	return out
}()

// Text2KGSchema is one ontology of the benchmark. Domain and range are advisory there (a "city" may be given as a
// string), so any argument is allowed. Two relations with one normal label are one relation to the service.
func Text2KGSchema(ctx context.Context, ont string) (*Schema, error) {
	var o struct {
		Concepts []struct {
			QID   string `json:"qid"`
			Label string `json:"label"`
		} `json:"concepts"`
		Relations []struct {
			Label string `json:"label"`
		} `json:"relations"`
	}
	url := fmt.Sprintf("%s/ontologies/%s_ontology.json", text2kgBase, ont)
	if err := fetchJSON(ctx, "webnlg/"+ont+"_ontology.json", url, &o); err != nil {
		return nil, err
	}
	s := &Schema{Root: "thing", Classes: []Class{{ID: "thing", Label: "thing", Definition: "Any entity or value."}}}
	seen := map[string]bool{}
	for _, c := range o.Concepts {
		if !seen[c.QID] && strings.ToLower(c.Label) != "thing" {
			seen[c.QID] = true
			s.Classes = append(s.Classes, Class{ID: "c_" + c.QID, Label: c.Label, Parent: "thing"})
		}
	}
	labels := map[string]bool{}
	for _, r := range o.Relations {
		if labels[textutil.NormLabel(r.Label)] {
			continue
		}
		labels[textutil.NormLabel(r.Label)] = true
		s.Relations = append(s.Relations, Relation{ID: r.Label, Label: r.Label, Literal: true})
	}
	return s, nil
}

// SentTriples is one sentence's gold.
type SentTriples struct {
	ID      string      `json:"id"`
	Sent    string      `json:"sent"`
	Triples [][3]string `json:"triples"`
}

// text2kgRow is one line of a benchmark file.
type text2kgRow struct {
	ID      string `json:"id"`
	Sent    string `json:"sent"`
	Triples []struct {
		Sub string `json:"sub"`
		Rel string `json:"rel"`
		Obj string `json:"obj"`
	} `json:"triples"`
}

// Text2KGPart is one ontology's documents and gold.
type Text2KGPart struct {
	Ontology string
	Docs     []*Doc
	Gold     []SentTriples
}

// text2kgRows reads a file of one ontology: the train file, or the test sentences with their ground truth.
func text2kgRows(ctx context.Context, ont, split string) ([]text2kgRow, error) {
	name, url := "webnlg/ont_"+ont+"_train.jsonl", fmt.Sprintf("%s/train/ont_%s_train.jsonl", text2kgBase, ont)
	if split == "test" {
		name = "webnlg/ont_" + ont + "_ground_truth.jsonl"
		url = fmt.Sprintf("%s/ground_truth/ont_%s_ground_truth.jsonl", text2kgBase, ont)
	}
	b, err := Fetch(ctx, name, url, false)
	if err != nil {
		return nil, err
	}
	var rows []text2kgRow
	for l := range strings.SplitSeq(string(b), "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		var r text2kgRow
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			return nil, err
		}
		rows = append(rows, r)
	}
	return rows, nil
}

// LoadText2KG reads every ontology's sample: dev from the benchmark's train files, test from its test files and
// their ground truth.
func LoadText2KG(ctx context.Context, split string, nPer, seed int) ([]Text2KGPart, error) {
	var out []Text2KGPart
	for _, ont := range Text2KGOntologies {
		rows, err := text2kgRows(ctx, ont, split)
		if err != nil {
			return nil, err
		}
		part := Text2KGPart{Ontology: ont}
		for _, r := range StableSample(rows, nPer, seed, func(r text2kgRow) string { return r.ID }) {
			part.Docs = append(part.Docs, &Doc{ID: r.ID, Kind: "page", Text: r.Sent, Title: "Sentence"})
			g := SentTriples{ID: r.ID, Sent: r.Sent}
			for _, t := range r.Triples {
				g.Triples = append(g.Triples, [3]string{t.Sub, t.Rel, t.Obj})
			}
			part.Gold = append(part.Gold, g)
		}
		out = append(out, part)
	}
	return out, nil
}

// Text2KGExamples are the training sentences of an ontology with their triples, without the sentences that are scored.
// The data does not say what kind of thing a name is, so the examples do not either.
// Its names have an underscore for each space, which no text has.
func Text2KGExamples(ctx context.Context, part Text2KGPart) ([]extraction.Solved, error) {
	rows, err := text2kgRows(ctx, part.Ontology, "dev")
	if err != nil {
		return nil, err
	}
	scored := map[string]bool{}
	for _, g := range part.Gold {
		scored[g.ID], scored[NK(g.Sent)] = true, true
	}
	var out []extraction.Solved
	for _, r := range rows {
		if scored[r.ID] || scored[NK(r.Sent)] || len(r.Triples) == 0 {
			continue
		}
		ex := extraction.Solved{Doc: r.ID, Text: r.Sent}
		for _, t := range r.Triples {
			ex.Facts = append(ex.Facts, extraction.SolvedFact{Subject: strings.ReplaceAll(t.Sub, "_", " "),
				Predicate: t.Rel, Object: strings.ReplaceAll(t.Obj, "_", " "), Status: "asserted"})
		}
		out = append(out, ex)
	}
	return out, nil
}

// year regexes compare a date object by its year.
var (
	anyYear  = regexp.MustCompile(`(\d{4})`)
	dateLike = regexp.MustCompile(`^(?:\d{1,2} \w+ \d{4}|\d{4}(-\d\d){0,2})$`)
)

// tkey is a triple compared as normalised strings.
type tkey [3]string

// tripleKey is a triple's key, relaxed compares a date object by its year.
func tripleKey(s, r, o string, relaxed bool) tkey {
	if relaxed {
		if m := anyYear.FindStringSubmatch(o); m != nil && dateLike.MatchString(strings.TrimSpace(o)) {
			o = m[1]
		}
	}
	return tkey{NK(s), NK(textutil.NormLabel(r)), NK(o)}
}

// lessKey orders keys.
func lessKey(a, b tkey) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// predKey is the key a prediction counts as: one in the gold if any of its name pairs is, else the least.
func predKey(p Pred, want map[tkey]bool, relaxed bool) (tkey, bool) {
	var keys []tkey
	for _, s := range p.S {
		for _, o := range p.O {
			k := tripleKey(s, p.P, o, relaxed)
			if want[k] {
				return k, true
			}
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return tkey{}, false
	}
	sort.Slice(keys, func(i, j int) bool { return lessKey(keys[i], keys[j]) })
	return keys[0], true
}

// anyIn says whether any name key occurs in the sentence key.
func anyIn(names []string, sent string) bool {
	for _, n := range names {
		if strings.Contains(sent, NK(n)) {
			return true
		}
	}
	return false
}

// t2kTotals are the counts over predictions.
type t2kTotals struct{ pred, sHall, oHall float64 }

// sentenceScore scores one sentence: precision, recall and the predicted keys.
func sentenceScore(ps []Pred, g SentTriples, relaxed bool, tot *t2kTotals) (float64, float64, map[tkey]bool,
	map[tkey]bool) {
	want := map[tkey]bool{}
	for _, t := range g.Triples {
		want[tripleKey(t[0], t[1], t[2], relaxed)] = true
	}
	got := map[tkey]bool{}
	sent := NK(g.Sent)
	for _, p := range ps {
		if p.Status != "asserted" {
			continue
		}
		k, ok := predKey(p, want, relaxed)
		if !ok || got[k] {
			continue
		}
		got[k] = true
		tot.pred++
		tot.sHall += metrics.Float(!anyIn(p.S, sent))
		tot.oHall += metrics.Float(!anyIn(p.O, sent))
	}
	var tp float64
	for k := range got {
		tp += metrics.Float(want[k])
	}
	return metrics.Div(tp, float64(len(got))), metrics.Div(tp, float64(len(want))), got, want
}

// sortedKeysOf lists keys in order, as lists.
func sortedKeysOf(set map[tkey]bool) [][3]string {
	out := make([]tkey, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return lessKey(out[i], out[j]) })
	res := make([][3]string, len(out))
	for i, k := range out {
		res[i] = k
	}
	return res
}

// optRatio is a share, None without predictions.
func optRatio(a, n float64) any {
	if n == 0 {
		return nil
	}
	return basic.Round(a/n, 4)
}

// ScoreText2KG scores one ontology as the benchmark does.
func ScoreText2KG(preds Preds, gold []SentTriples, relaxed bool) M {
	var ps, rs, fs float64
	var tot t2kTotals
	var errs []any
	for _, g := range gold {
		pr, rc, got, want := sentenceScore(preds[g.ID], g, relaxed, &tot)
		ps, rs, fs = ps+pr, rs+rc, fs+metrics.HMean(pr, rc)
		if len(errs) < 4 && !sameKeys(got, want) {
			sent := []rune(g.Sent)
			errs = append(errs, M{"sent": string(sent[:min(200, len(sent))]), "gold": sortedKeysOf(want),
				"pred": sortedKeysOf(got)})
		}
	}
	n := float64(max(1, len(gold)))
	return M{"p": basic.Round(ps/n, 4), "r": basic.Round(rs/n, 4), "f1": basic.Round(fs/n, 4),
		"n_sentences":           len(gold),
		"subject_hallucination": optRatio(tot.sHall, tot.pred), "object_hallucination": optRatio(tot.oHall, tot.pred),
		"errors_sample": errs}
}

// sameKeys says whether two key sets are equal.
func sameKeys(a, b map[tkey]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}
