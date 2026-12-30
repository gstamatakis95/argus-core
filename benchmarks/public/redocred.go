// Re-DocRED (Tan et al., EMNLP 2022): document-level relation extraction over Wikipedia abstracts, 96 relations,
// the revision of DocRED that adds the missing triples. Licence: MIT. Two settings, both strict triple F1 at
// entity level: end_to_end (text and schema only) and entities_given (the entity names are supplied). Published numbers
// are strict, so the strict score is the headline. A second one looks at what a prediction means under the inverse
// relations of the schema.

package public

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
)

// redocred locations and licence.
const (
	reDocDataURL      = "https://raw.githubusercontent.com/tonytan48/Re-DocRED/main/data/%s_revised.json"
	reDocRelationsURL = "https://huggingface.co/datasets/thunlp/docred/resolve/main/data/rel_info.json.gz"
	// ReDocREDLicense is the dataset's licence.
	ReDocREDLicense = "MIT"
)

// redocredLiteral are the relations whose tail is a date in the data.
var redocredLiteral = basic.SetOf([]string{"P569", "P570", "P571", "P576", "P577", "P580", "P582", "P585"})

// redocredInverse are the inverse pairs of the schema.
var redocredInverse = map[string]string{"P22": "P40", "P25": "P40", "P150": "P131", "P131": "P150", "P361": "P527",
	"P527": "P361", "P155": "P156", "P156": "P155", "P355": "P749", "P749": "P355", "P36": "P1376", "P1376": "P36",
	"P1365": "P1366", "P1366": "P1365", "P674": "P1441", "P1441": "P674", "P710": "P1344", "P1344": "P710"}

// redocredSymmetric are the symmetric relations.
var redocredSymmetric = basic.SetOf([]string{"P26", "P3373", "P190"})

// redocredNotes are Wikidata's own descriptions, for the labels that are not self-explanatory.
var redocredNotes = map[string]string{
	"P17":   "The sovereign state the subject (a place, organization, event or work) is in or belongs to.",
	"P131":  "The subject is located in this administrative unit (city in a state, state in a country).",
	"P150":  "The subject is an administrative unit that directly contains this smaller unit.",
	"P27":   "The country a person is a citizen of.",
	"P31":   "The subject is one example of this class of things.",
	"P279":  "Every instance of the subject is also an instance of this broader class.",
	"P361":  "The subject is a part of this larger whole.",
	"P527":  "The subject has this as one of its parts.",
	"P495":  "The country where a creative work or product was made.",
	"P276":  "The place where an event, object or organization is located.",
	"P1001": "The territory an institution, office or law has authority over.",
	"P176":  "The company that makes the product.",
	"P580":  "The date something began.",
	"P582":  "The date something ended.",
	"P585":  "The date on which an event took place.",
	"P571":  "The date an organization, place or work was founded or created.",
	"P577":  "The date a work was first published or released.",
	"P1344": "An event the subject took part in.",
	"P710":  "A person, group or country that took part in the event.",
	"P1441": "The work in which the character or item appears.",
	"P674":  "A character that appears in the work.",
	"P1376": "The country or region the subject is the capital of.",
	"P36":   "The capital city of the subject.",
	"P155":  "The item that comes immediately before the subject in a series.",
	"P156":  "The item that comes immediately after the subject in a series.",
	"P1365": "The person or item the subject took over from.",
	"P1366": "The person or item that took over from the subject.",
	"P749":  "The organization that owns or controls the subject organization.",
	"P355":  "An organization owned or controlled by the subject.",
	"P3373": "The two people are brothers or sisters.",
	"P40":   "The second person is a son or daughter of the first.",
	"P22":   "The second person is the father of the first.",
	"P25":   "The second person is the mother of the first.",
}

// redocredTypes are the entity types with their labels and definitions.
var redocredTypes = []Class{
	{ID: "PER", Label: "person", Definition: "A person."},
	{ID: "ORG", Label: "organization", Definition: "A company, institution, team, band or other organization."},
	{ID: "LOC", Label: "location", Definition: "A place: country, region, city, building, natural feature."},
	{ID: "TIME", Label: "date or time", Definition: "A date, year or period."},
	{ID: "NUM", Label: "number", Definition: "A number or quantity."},
	{ID: "MISC", Label: "miscellaneous",
		Definition: "Anything else with a name: a work, event, award, language, product, species."},
}

// ReDocREDSchema is the relation inventory, read from the dataset's relation file (in its file order).
func ReDocREDSchema(ctx context.Context) (*Schema, error) {
	b, err := Fetch(ctx, "redocred/rel_info.json", reDocRelationsURL, true)
	if err != nil {
		return nil, err
	}
	rel, err := orderedStrings(b)
	if err != nil {
		return nil, err
	}
	s := &Schema{Root: "thing", Classes: []Class{{ID: "thing", Label: "thing", Definition: "Any entity."}}}
	for _, c := range redocredTypes {
		c.Parent = "thing"
		s.Classes = append(s.Classes, c)
	}
	for _, kv := range rel {
		s.Relations = append(s.Relations, Relation{ID: kv[0], Label: kv[1], Definition: redocredNotes[kv[0]],
			Literal: redocredLiteral[kv[0]], InverseOf: redocredInverse[kv[0]], Symmetric: redocredSymmetric[kv[0]]})
	}
	return s, nil
}

// detok regexes undo the dataset's tokenisation.
var (
	detokBefore = regexp.MustCompile(` ([,.;:!?%)\]])`)
	detokAfter  = regexp.MustCompile(`([(\[$]) `)
)

// detok joins tokens back into text.
func detok(toks []string) string {
	s := strings.Join(toks, " ")
	s = detokBefore.ReplaceAllString(s, "$1")
	s = detokAfter.ReplaceAllString(s, "$1")
	return strings.NewReplacer(" 's", "'s", " n't", "n't", " - ", "-").Replace(s)
}

// redocredDoc is one document of the dataset.
type redocredDoc struct {
	Title     string `json:"title"`
	Sents     [][]string
	VertexSet [][]struct {
		Name string `json:"name"`
	} `json:"vertexSet"`
	Labels []struct {
		H int    `json:"h"`
		R string `json:"r"`
		T int    `json:"t"`
	} `json:"labels"`
}

// Triple is one gold triple: head entity, relation and tail entity.
type Triple struct {
	H int
	R string
	T int
}

// DocTriples are one document's entities (each a sorted list of its names) and gold triples.
type DocTriples struct {
	ID       string     `json:"id"`
	Entities [][]string `json:"entities"`
	Triples  []Triple   `json:"triples"`
}

// LoadReDocRED reads a sample of a split.
func LoadReDocRED(ctx context.Context, split string, n, seed int, focus bool) ([]*Doc, []DocTriples, error) {
	var data []redocredDoc
	if err := fetchJSON(ctx, "redocred/"+split+".json", fmt.Sprintf(reDocDataURL, split), &data); err != nil {
		return nil, nil, err
	}
	type item struct {
		i int
		d redocredDoc
	}
	items := make([]item, len(data))
	for i, d := range data {
		items[i] = item{i, d}
	}
	var docs []*Doc
	var gold []DocTriples
	for _, it := range StableSample(items, n, seed, func(x item) string { return x.d.Title }) {
		did := fmt.Sprintf("redocred-%s-%d", split, it.i)
		g := DocTriples{ID: did}
		var focusNames []string
		for _, v := range it.d.VertexSet {
			set := map[string]bool{}
			for _, m := range v {
				set[m.Name], set[detok(strings.Fields(m.Name))] = true, true
			}
			names := basic.SortedKeys(set)
			g.Entities = append(g.Entities, names)
			focusNames = append(focusNames, longest(names))
		}
		sents := make([]string, len(it.d.Sents))
		for i, s := range it.d.Sents {
			sents[i] = detok(s)
		}
		d := &Doc{ID: did, Kind: "page", Text: strings.Join(sents, " "), Title: "Encyclopedia abstract"}
		if focus {
			d.Focus = focusNames
		}
		g.Triples = uniqueTriples(it.d.Labels)
		docs, gold = append(docs, d), append(gold, g)
	}
	return docs, gold, nil
}

// longest is the first longest string.
func longest(xs []string) string {
	best := ""
	for i, x := range xs {
		if i == 0 || len([]rune(x)) > len([]rune(best)) {
			best = x
		}
	}
	return best
}

// uniqueTriples are the labels as a sorted set of triples.
func uniqueTriples(labels []struct {
	H int    `json:"h"`
	R string `json:"r"`
	T int    `json:"t"`
}) []Triple {
	set := map[Triple]bool{}
	for _, l := range labels {
		set[Triple{l.H, l.R, l.T}] = true
	}
	out := make([]Triple, 0, len(set))
	for t := range set {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.H != b.H {
			return a.H < b.H
		}
		if a.R != b.R {
			return a.R < b.R
		}
		return a.T < b.T
	})
	return out
}

// matching lists the entities a set of names matches.
func matching(names []string, ents [][]string) []int {
	var out []int
	for i, e := range ents {
		if NamesMatch(names, e) {
			out = append(out, i)
		}
	}
	return out
}

// missKey is a wrong prediction, counted once however many times it was read.
type missKey struct{ s, p, o string }

// goldTriple is the first gold triple a prediction states, if any.
func goldTriple(p Pred, want map[Triple]bool, ents [][]string) (Triple, bool) {
	ts := matching(p.O, ents)
	for _, h := range matching(p.S, ents) {
		for _, t := range ts {
			if k := (Triple{h, p.P, t}); want[k] {
				return k, true
			}
		}
	}
	return Triple{}, false
}

// scoreReDocDoc scores one document's predictions: hits, misses and the error sample. A prediction comes with what it
// entails. It hits every gold triple that any of them states, and is one miss when there is none.
func scoreReDocDoc(ps [][]Pred, g DocTriples, errs []any) (map[Triple]bool, map[missKey]bool, []any) {
	want := map[Triple]bool{}
	for _, t := range g.Triples {
		want[t] = true
	}
	hit, miss := map[Triple]bool{}, map[missKey]bool{}
	for _, readings := range ps {
		found := false
		for _, q := range readings {
			if k, ok := goldTriple(q, want, g.Entities); ok {
				hit[k], found = true, true
			}
		}
		if found {
			continue
		}
		p, o := readings[0], ""
		if len(p.O) > 0 {
			o = NK(p.O[0])
		}
		miss[missKey{NK(p.S[0]), p.P, o}] = true
		if len(errs) < 40 {
			errs = append(errs, M{"doc": g.ID, "kind": "fp", "s": p.S[0], "p": p.P, "o": p.O[:min(1, len(p.O))],
				"arguments_found": len(matching(p.S, g.Entities)) > 0 && len(matching(p.O, g.Entities)) > 0})
		}
	}
	return hit, miss, errs
}

// eachAlone takes every triple as a prediction of its own, also the inverse that another one entails, as the official
// scorer does with a submission.
func eachAlone(ps []Pred, s *Schema) [][]Pred {
	var out [][]Pred
	for _, p := range CloseInverses(ps, s) {
		out = append(out, []Pred{p})
	}
	return out
}

// underClosure takes a triple and the inverse it entails as one prediction. An inverse that the gold does not have is
// then the same mistake as its source, or no mistake at all when the source is right.
func underClosure(ps []Pred, s *Schema) [][]Pred {
	var out [][]Pred
	for _, p := range ps {
		out = append(out, CloseInverses([]Pred{p}, s))
	}
	return out
}

// ScoreReDocRED is strict triple F1 at entity level, as published numbers are: a triple counts when the gold has it.
// The inverses that the predictions entail are part of what is scored. Next to it, under_inverse_closure is the score
// with a prediction and its inverse counted as one.
func ScoreReDocRED(s *Schema, preds Preds, gold []DocTriples, minConf float64) M {
	out := scoreTriples(s, preds, gold, minConf, eachAlone)
	closed := scoreTriples(s, preds, gold, minConf, underClosure)
	delete(closed, "recall_per_relation")
	delete(closed, "errors_sample")
	out["under_inverse_closure"] = closed
	return out
}

// scoreTriples scores every document, with the predictions of each put together in one way.
func scoreTriples(s *Schema, preds Preds, gold []DocTriples, minConf float64,
	group func([]Pred, *Schema) [][]Pred) M {
	var counts []metrics.Counts
	var errs []any
	perRel := map[string]*[2]float64{}
	var relOrder []string
	for _, g := range gold {
		hit, miss, e := scoreReDocDoc(group(assertedAbove(preds[g.ID], minConf), s), g, errs)
		errs = e
		counts = append(counts, metrics.Counts{float64(len(hit)), float64(len(hit) + len(miss)),
			float64(len(g.Triples))})
		for _, t := range g.Triples {
			c := perRel[t.R]
			if c == nil {
				c = &[2]float64{}
				perRel[t.R] = c
				relOrder = append(relOrder, t.R)
			}
			c[1]++
			c[0] += metrics.Float(hit[t])
		}
	}
	out := PRFCounts(counts, 1000, 13)
	sort.Strings(relOrder)
	sort.SliceStable(relOrder, func(i, j int) bool { return perRel[relOrder[i]][1] > perRel[relOrder[j]][1] })
	rec := M{}
	for _, r := range relOrder[:min(30, len(relOrder))] {
		rec[r] = basic.Round(perRel[r][0]/perRel[r][1], 3)
	}
	out["recall_per_relation"] = rec
	out["errors_sample"] = errs
	return out
}
