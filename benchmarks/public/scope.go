// SCOPE (Wang et al., ICML 2026): texts with typed relations and the schema behind them, here its three English
// sources that name a type for both sides: CoNLL04, GIDS and InstructIE. The other English relation sources name none,
// and the event sources do not fit. Discovery runs over the texts and its typed relations are scored against those the
// labels state. Licence: the SCOPE repository is Apache 2.0, its sources state none, so research use only.
//
// Settings: facts_given hands discovery the labelled facts, so only the building of the ontology is scored. facts_mixed
// is the same with two everyday words for each type, one per entity, as people talk. patterns reads the text itself.

package public

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// SCOPE locations and licence.
const (
	scopeBase = "https://raw.githubusercontent.com/wandugu/paper_scion/8df0cf3a599ea1f07d921ad8601a249e76792618" +
		"/data/scope/subsets/SCOPE_re_en_"
	// SCOPELicense is the licence of the benchmark and what is known of its sources.
	SCOPELicense = "Apache 2.0 (benchmark), its sources state none: research use only"
)

// scopeSources are the sources with a type on both sides of each relation.
var scopeSources = []string{"conll04", "GIDS", "instructIE_en"}

// scopeWords are two everyday words for each type of the sources. No word stands for two types of one source.
var scopeWords = map[string][2]string{
	"loc": {"location", "place"}, "org": {"organization", "institution"}, "peop": {"person", "individual"},
	"person": {"person", "individual"}, "place": {"place", "location"},
	"education institution": {"university", "college"}, "education degree": {"degree", "diploma"},
	"architectural structure": {"building", "structure"}, "astronomical object type": {"star", "celestial body"},
	"event": {"event", "occasion"}, "geographic region": {"region", "area"}, "human": {"human", "person"},
	"measure": {"measure", "quantity"}, "medicine": {"medicine", "drug"}, "organism": {"organism", "species"},
	"organization": {"organization", "institution"}, "product": {"product", "item"},
	"profession": {"profession", "occupation"}, "text": {"text", "writing"}, "time": {"time", "date"},
	"transport": {"transport", "vehicle"},
}

// scopeSide is one argument of a labelled relation.
type scopeSide struct {
	Text string `json:"text"`
	Type string `json:"type"`
}

// scopeDoc is one text with its labelled relations.
type scopeDoc struct {
	ID        string `json:"doc_id"`
	Text      string `json:"text"`
	Relations []struct {
		Head      scopeSide `json:"head"`
		Predicate string    `json:"predicate"`
		Tail      scopeSide `json:"tail"`
	} `json:"relations"`
}

// scopeEdge is a typed relation: the head's type, the predicate key and the tail's type.
type scopeEdge [3]string

// loadSCOPE samples the texts of one source: dev from its training file, test from its dev and test files.
func loadSCOPE(ctx context.Context, source, split string, n, seed int) ([]scopeDoc, error) {
	files := []string{"train"}
	if split == "test" {
		files = []string{"dev", "test"}
	}
	var all []scopeDoc
	for _, f := range files {
		name := source + "/docs." + f + ".jsonl"
		b, err := Fetch(ctx, "scope/"+name, scopeBase+name, false)
		if err != nil {
			return nil, err
		}
		for l := range bytes.Lines(b) {
			var d scopeDoc
			if err := json.Unmarshal(l, &d); err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			all = append(all, d)
		}
	}
	return StableSample(all, n, seed, func(d scopeDoc) string { return d.ID }), nil
}

// settle gives every argument one type. A label such as "organization/geographic region" leaves the choice open: it
// becomes the one of its parts that another relation of the text gives the same name, else its first part.
func (d *scopeDoc) settle() {
	known := map[string]string{}
	for _, r := range d.Relations {
		for _, s := range []scopeSide{r.Head, r.Tail} {
			if !strings.Contains(s.Type, "/") {
				known[s.Text] = s.Type
			}
		}
	}
	for i := range d.Relations {
		for _, s := range []*scopeSide{&d.Relations[i].Head, &d.Relations[i].Tail} {
			parts := strings.Split(s.Type, "/")
			s.Type = parts[0]
			if slices.Contains(parts, known[s.Text]) {
				s.Type = known[s.Text]
			}
		}
	}
}

// scopeWord is the word a type goes by for an entity: the label itself, or with mixed one of its two everyday words.
func scopeWord(typ, name string, mixed bool) string {
	ws, ok := scopeWords[strings.ToLower(typ)]
	if !mixed || !ok {
		return typ
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(textutil.EntityKey(name)))
	return ws[h.Sum32()%2]
}

// labels is a reader that reports the labelled facts of each text and leaves every judgement to the rules.
type labels struct {
	*extraction.Heuristic
	by    map[string]scopeDoc
	mixed bool
}

// Name names the reader.
func (l *labels) Name() string { return "labels" }

// NeedsLexiconPasses is false: the labels do not change from one reading to the next.
func (l *labels) NeedsLexiconPasses() bool { return false }

// Extract reports the labelled facts whose two names are in the chunk.
func (l *labels) Extract(_ context.Context, ch extraction.Chunk, _ *extraction.SchemaView, _ map[string]any) (
	*extraction.Extraction, error) {
	out := &extraction.Extraction{}
	for _, r := range l.by[ch.DocID].Relations {
		a, b := strings.Index(ch.Text, r.Head.Text), strings.Index(ch.Text, r.Tail.Text)
		if a < 0 || b < 0 || r.Head.Text == "" || r.Tail.Text == "" {
			continue
		}
		from, to := min(a, b), max(a+len(r.Head.Text), b+len(r.Tail.Text))
		start := utf8.RuneCountInString(ch.Text[:from])
		quote := ch.Text[from:to]
		f := &extraction.RawFact{Subject: r.Head.Text, SubjectType: scopeWord(r.Head.Type, r.Head.Text, l.mixed),
			Predicate: strings.ReplaceAll(r.Predicate, "_", " "), Object: r.Tail.Text, HasObject: true,
			ObjectType: scopeWord(r.Tail.Type, r.Tail.Text, l.mixed), Status: "asserted", Quote: quote, Start: start,
			End: start + utf8.RuneCountInString(quote), Confidence: 1}
		for _, s := range []struct {
			at        int
			text, typ string
		}{{a, f.Subject, f.SubjectType}, {b, f.Object, f.ObjectType}} {
			at := utf8.RuneCountInString(ch.Text[:s.at])
			out.Mentions = append(out.Mentions, extraction.Mention{Text: s.text, Start: at,
				End: at + utf8.RuneCountInString(s.text), TypeLabel: s.typ})
		}
		out.Facts = append(out.Facts, f)
	}
	return out, nil
}

// scopeGold are the typed relations that at least three pairs in two texts state, as few as discovery itself asks for.
func scopeGold(docs []scopeDoc) map[scopeEdge]bool {
	pairs, texts := map[scopeEdge]map[[2]string]bool{}, map[scopeEdge]map[string]bool{}
	for _, d := range docs {
		for _, r := range d.Relations {
			e := scopeEdge{textutil.NormLabel(r.Head.Type), scopePred(r.Predicate), textutil.NormLabel(r.Tail.Type)}
			if pairs[e] == nil {
				pairs[e], texts[e] = map[[2]string]bool{}, map[string]bool{}
			}
			pairs[e][[2]string{textutil.EntityKey(r.Head.Text), textutil.EntityKey(r.Tail.Text)}] = true
			texts[e][d.ID] = true
		}
	}
	out := map[scopeEdge]bool{}
	for e, ps := range pairs {
		if len(ps) >= 3 && len(texts[e]) >= 2 {
			out[e] = true
		}
	}
	return out
}

// scopePred is the key a predicate is compared by.
func scopePred(label string) string {
	return knowledge.PredKey(strings.ReplaceAll(label, "_", " "))
}

// scopeTypes maps every word a type may go by to the type.
func scopeTypes(docs []scopeDoc, mixed bool) map[string]string {
	out := map[string]string{}
	for _, d := range docs {
		for _, r := range d.Relations {
			for _, s := range []scopeSide{r.Head, r.Tail} {
				t := textutil.NormLabel(s.Type)
				out[textutil.NormLabel(scopeWord(s.Type, s.Text, mixed))] = t
			}
		}
	}
	return out
}

// ScoreSCOPE scores an ontology. A relation is right when its label and the types of both its sides are those of a gold
// relation that no other one covers yet, so a relation split over two words for one type counts against precision. Two
// words are grouped rightly when they are in one class exactly when they stand for one type.
func ScoreSCOPE(o *registry.Ontology, gold map[scopeEdge]bool, types map[string]string) M {
	class := map[string]string{}
	typeOf := map[string]string{}
	for _, c := range o.ActiveClasses() {
		typeOf[c.ID] = types[textutil.NormLabel(c.Label)]
		for _, w := range append([]string{c.Label}, c.Aliases...) {
			class[textutil.NormLabel(w)] = c.ID
		}
	}
	hit := map[scopeEdge]bool{}
	n := 0
	var wrong []any
	for _, p := range o.ActiveProperties("") {
		if p.Kind != "object" {
			continue
		}
		n++
		e := scopeEdge{typeOf[p.Domain], scopePred(p.Label), typeOf[p.Range]}
		if gold[e] && !hit[e] {
			hit[e] = true
			continue
		}
		wrong = append(wrong, classLabel(o, p.Domain)+" | "+p.Label+" | "+classLabel(o, p.Range))
	}
	var missed []any
	for e := range gold {
		if !hit[e] {
			missed = append(missed, strings.Join(e[:], " | "))
		}
	}
	slices.SortFunc(missed, func(a, b any) int { return strings.Compare(a.(string), b.(string)) })
	return M{"relations": metrics.PRF(float64(len(hit)), float64(n), float64(len(gold))),
		"words": groupScore(class, types), "gold": len(gold), "wrong": wrong, "missed": missed}
}

// groupScore is the precision, recall and F1 of the word pairs put in one class.
func groupScore(class, types map[string]string) map[string]any {
	words := basic.SortedKeys(types)
	var both, got, want float64
	for i, a := range words {
		for _, b := range words[i+1:] {
			g, w := class[a] != "" && class[a] == class[b], types[a] == types[b]
			got, want, both = got+metrics.Float(g), want+metrics.Float(w), both+metrics.Float(g && w)
		}
	}
	return metrics.PRF(both, got, want)
}

// factsFit is the share of the labelled facts that the ontology has a place for: a relation of that name, or with it as
// an alias, whose two classes hold the words the fact gives its sides, themselves or through a parent.
func factsFit(o *registry.Ontology, docs []scopeDoc, mixed bool) float64 {
	class := map[string]string{}
	for _, c := range o.ActiveClasses() {
		for _, w := range append([]string{c.Label}, c.Aliases...) {
			class[textutil.NormLabel(w)] = c.ID
		}
	}
	under := func(s scopeSide, want string) bool {
		id := class[textutil.NormLabel(scopeWord(s.Type, s.Text, mixed))]
		return id != "" && (id == want || slices.Contains(o.Ancestors(id), want))
	}
	byKey := map[string][]*registry.PropertyDef{}
	for _, p := range o.ActiveProperties("") {
		for _, l := range append([]string{p.Label}, p.Aliases...) {
			byKey[scopePred(l)] = append(byKey[scopePred(l)], p)
		}
	}
	var fit, all float64
	for _, d := range docs {
		for _, r := range d.Relations {
			all++
			fit += metrics.Float(slices.ContainsFunc(byKey[scopePred(r.Predicate)], func(p *registry.PropertyDef) bool {
				return p.Kind == "object" && under(r.Head, p.Domain) && under(r.Tail, p.Range)
			}))
		}
	}
	return basic.Round(metrics.Div(fit, all), 4)
}

// runSCOPE runs discovery over a sample of each source.
func runSCOPE(ctx context.Context, env *pipeline.Env, be pipeline.BackendFactory, o Options) (M, error) {
	per := M{}
	head := M{}
	var sum, fit float64
	for _, source := range scopeSources {
		docs, err := loadSCOPE(ctx, source, o.Split, o.N, o.Seed)
		if err != nil {
			return nil, err
		}
		s, err := scopeSource(ctx, env, be, docs, o.Setting)
		if err != nil {
			return nil, err
		}
		per[source] = s
		f1, _ := s["relations"].(M)["f1"].(float64)
		sum, fit = sum+f1, fit+s["facts_fit"].(float64)
		head[source+"_f1"], head[source+"_facts_fit"] = f1, s["facts_fit"]
		o.Log(fmt.Sprintf("    %s: relations %v, words %v", source, s["relations"], s["words"]))
	}
	head["relation_f1"] = basic.Round(sum/float64(len(scopeSources)), 4)
	head["facts_fit"] = basic.Round(fit/float64(len(scopeSources)), 4)
	return M{"scores": per, "headline": head}, nil
}

// scopeSource builds one source's ontology and scores it.
func scopeSource(ctx context.Context, env *pipeline.Env, be pipeline.BackendFactory, docs []scopeDoc, setting string) (
	M, error) {
	w, err := env.NewWorld(ctx)
	if err != nil {
		return nil, err
	}
	mixed := setting == "facts_mixed"
	given := &labels{Heuristic: extraction.NewHeuristic(), by: map[string]scopeDoc{}, mixed: mixed}
	var ids []string
	for i := range docs {
		docs[i].settle()
		id, err := ingestDoc(w, &Doc{ID: docs[i].ID, Kind: "page", Text: docs[i].Text, Title: "Text"})
		if err != nil {
			return nil, err
		}
		given.by[id] = docs[i]
		ids = append(ids, id)
	}
	reader := extraction.Backend(given)
	if setting == "patterns" {
		reader = be()
	}
	if _, err := w.Discover(reader, extraction.DefaultParams(), ids); err != nil {
		return nil, err
	}
	o, err := w.Ontology()
	if err != nil {
		return nil, err
	}
	s := ScoreSCOPE(o, scopeGold(docs), scopeTypes(docs, mixed))
	s["texts"], s["facts_fit"] = len(docs), factsFit(o, docs, mixed)
	return s, nil
}
