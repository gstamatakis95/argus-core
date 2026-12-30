// Package public holds the public benchmarks (DialogRE, Re-DocRED, Text2KGBench, SGD and LLMs4OL), their loaders, the
// closed-schema runner that pushes benchmark documents through the real population loop, and each benchmark's scoring.
// Data is downloaded into a cache on first use and never committed.
package public

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"html"
	"io"
	"maps"
	"math/big"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/seeded"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/search"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/taxonomies"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	gateway "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// M is a JSON object.
type M = map[string]any

// CacheDir is where downloaded benchmark files are kept.
var CacheDir = cacheDir()

// cacheDir is argus-bench in the user's cache folder.
func cacheDir() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "argus-bench")
}

// Download fetches a URL. A variable so that nothing in the tests can reach the network.
var Download = func(ctx context.Context, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "argus-bench")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: %s", url, resp.Status)
	}
	return io.ReadAll(resp.Body)
}

// Fetch reads one benchmark file from the cache, downloading it there once.
func Fetch(ctx context.Context, name, url string, gunzip bool) ([]byte, error) {
	path := filepath.Join(CacheDir, filepath.FromSlash(name))
	if b, err := os.ReadFile(filepath.Clean(path)); err == nil {
		return b, nil
	}
	data, err := Download(ctx, url)
	if err != nil {
		return nil, err
	}
	if gunzip {
		if data, err = gunzipBytes(data); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, err
	}
	return data, os.WriteFile(path, data, 0o600)
}

// gunzipBytes decompresses gzip data.
func gunzipBytes(data []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer func() { _ = zr.Close() }()
	return io.ReadAll(zr)
}

// fetchJSON reads one cached benchmark file as JSON.
func fetchJSON(ctx context.Context, name, url string, v any) error {
	b, err := Fetch(ctx, name, url, false)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// StableSample is a reproducible subsample that does not depend on file order: items sorted by a salted hash of
// their key, the first n kept (all when n is negative).
func StableSample[T any](items []T, n, seed int, key func(T) string) []T {
	type ranked struct {
		h string
		x T
	}
	rs := make([]ranked, len(items))
	for i, x := range items {
		h := sha256.Sum256([]byte(fmt.Sprintf("%d:%s", seed, key(x))))
		rs[i] = ranked{hex.EncodeToString(h[:]), x}
	}
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].h < rs[j].h })
	if n >= 0 && n < len(rs) {
		rs = rs[:n]
	}
	out := make([]T, len(rs))
	for i, r := range rs {
		out[i] = r.x
	}
	return out
}

// Schema is a benchmark's relation inventory, expressed as an ontology the service can be seeded with. Solved are texts
// with their facts from the training data, which a reader may show to its model.
type Schema struct {
	Classes   []Class
	Relations []Relation
	Root      string
	Solved    []extraction.Solved
}

// Class is one class of a benchmark schema.
type Class struct {
	ID, Label, Definition, Parent string
	Aliases                       []string
}

// Relation is one relation of a benchmark schema.
type Relation struct {
	ID, Label, Definition, Domain, Range, InverseOf string
	Aliases                                         []string
	Literal, Symmetric                              bool
}

// Doc is one benchmark document: a transcript or a page.
type Doc struct {
	ID         string              `json:"id"`
	Kind       string              `json:"kind"`
	Turns      []map[string]string `json:"turns"`
	Text       string              `json:"text"`
	Title      string              `json:"title"`
	Focus      []string            `json:"focus"`
	FocusPairs [][2]string         `json:"focus_pairs"`
}

// Pred is one fact the pipeline read, in the benchmark's terms.
type Pred struct {
	S          []string `json:"s"`
	P          string   `json:"p"`
	O          []string `json:"o"`
	Status     string   `json:"status"`
	Confidence float64  `json:"confidence"`
	State      string   `json:"state"`
	Quote      string   `json:"quote"`
	Context    string   `json:"context"`
}

// Preds are the facts read from each document.
type Preds = map[string][]Pred

// orderedStrings reads a JSON object of strings in its file order.
func orderedStrings(b []byte) ([][2]string, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	var out [][2]string
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var v string
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		ks, _ := k.(string)
		out = append(out, [2]string{ks, v})
	}
	return out, nil
}

// jsonText is a value as JSON text.
func jsonText(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

// A second opinion on benchmark results from the judge model, a stronger model than the extractor, on two fixed
// random samples of a run. False positives: the benchmark counted these predictions as wrong. Does the whole source
// support them? A high share means that the gold is incomplete or stricter than the text. Evidence: reading only what
// was cited for a prediction, is the fact entailed?

// auditWorkers is how many facts are judged at a time.
const auditWorkers = 4

// recorded is the part of a full results file an audit reads.
type recorded struct {
	Benchmark   string            `json:"benchmark"`
	Split       string            `json:"split"`
	Setting     string            `json:"setting"`
	Seed        int               `json:"seed"`
	Predictions map[string][]Pred `json:"predictions"`
}

// docPred is one prediction with its document.
type docPred struct {
	doc string
	p   Pred
}

// auditSet is the sample a results file was made from: its schema, its documents in order and what counts as a false
// positive.
type auditSet struct {
	schema *Schema
	docs   []*Doc
	wrong  func(doc string, p Pred) bool
}

// loadAudit reads the documents and gold a results file was scored against.
func loadAudit(ctx context.Context, r *recorded) (*auditSet, error) {
	switch r.Benchmark {
	case "dialogre":
		docs, gold, err := LoadDialogRE(ctx, r.Split, len(r.Predictions), r.Seed, r.Setting == "standard")
		if err != nil {
			return nil, err
		}
		by := map[string][]PairGold{}
		for _, g := range gold {
			by[g.ID] = g.Pairs
		}
		return &auditSet{schema: DialogRESchema(), docs: docs,
			wrong: func(doc string, p Pred) bool { return wrongPair(by[doc], p) }}, nil
	case "redocred":
		split := "test"
		if r.Split == "dev" {
			split = "dev"
		}
		docs, gold, err := LoadReDocRED(ctx, split, len(r.Predictions), r.Seed, r.Setting == "entities_given")
		if err != nil {
			return nil, err
		}
		sch, err := ReDocREDSchema(ctx)
		if err != nil {
			return nil, err
		}
		by := map[string]DocTriples{}
		for _, g := range gold {
			by[g.ID] = g
		}
		return &auditSet{schema: sch, docs: docs,
			wrong: func(doc string, p Pred) bool { return wrongTriple(sch, by[doc], p) }}, nil
	}
	return nil, fmt.Errorf("benchmark %q has no audit: dialogre or redocred", r.Benchmark)
}

// wrongPair tells whether a prediction names an annotated pair with a relation the pair does not have.
func wrongPair(pairs []PairGold, p Pred) bool {
	found := false
	for _, g := range pairs {
		if !NamesMatch(p.S, []string{g.X}) || !NamesMatch(p.O, []string{g.Y}) {
			continue
		}
		found = true
		if basic.SetOf(g.R)[p.P] {
			return false
		}
	}
	return found
}

// wrongTriple tells whether a prediction is between annotated entities and neither it nor its inverse is a gold triple.
func wrongTriple(s *Schema, g DocTriples, p Pred) bool {
	want := map[Triple]bool{}
	for _, t := range g.Triples {
		want[t] = true
	}
	for _, q := range CloseInverses([]Pred{p}, s) {
		if _, ok := goldTriple(q, want, g.Entities); ok {
			return false
		}
	}
	return len(matching(p.S, g.Entities)) > 0 && len(matching(p.O, g.Entities)) > 0
}

// sourceText is a document as the judge reads it.
func sourceText(d *Doc) string {
	if d.Kind != "transcript" {
		return d.Text
	}
	lines := make([]string, len(d.Turns))
	for i, t := range d.Turns {
		lines[i] = t["speaker"] + ": " + t["text"]
	}
	return strings.Join(lines, "\n")
}

// samples are the false positives and all asserted predictions, each shuffled.
func (a *auditSet) samples(r *recorded, seed int) (wrong, all []docPred, err error) {
	for _, d := range a.docs {
		ps, ok := r.Predictions[d.ID]
		if !ok {
			return nil, nil, fmt.Errorf("document %s of the sample is not in the results file", d.ID)
		}
		for _, p := range ps {
			if p.Status != "asserted" {
				continue
			}
			all = append(all, docPred{d.ID, p})
			if a.wrong(d.ID, p) {
				wrong = append(wrong, docPred{d.ID, p})
			}
		}
	}
	rng := seeded.New(uint64(seed))
	seeded.Shuffle(rng, wrong)
	seeded.Shuffle(rng, all)
	return wrong, all, nil
}

// firstOf is the first name of a list, or nothing.
func firstOf(xs []string) string {
	if len(xs) == 0 {
		return ""
	}
	return xs[0]
}

// judgeAll asks the judge about each prediction with its evidence, a few at a time, and counts the entailed ones.
func judgeAll(ctx context.Context, j extraction.Judge, sch *Schema, ps []docPred, verdict string,
	evidence func(docPred) string) ([]M, int, error) {
	label := map[string]string{}
	for _, r := range sch.Relations {
		label[r.ID] = r.Label
	}
	rows, errs := make([]M, len(ps)), make([]error, len(ps))
	slots := make(chan struct{}, auditWorkers)
	var wg sync.WaitGroup
	for i, x := range ps {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			s, o := firstOf(x.p.S), firstOf(x.p.O)
			f := &extraction.RawFact{Subject: s, Predicate: label[x.p.P], Object: o, HasObject: true,
				Status: "asserted"}
			ok, why, err := j.JudgeEntailment(ctx, f, evidence(x))
			errs[i] = err
			rows[i] = M{"doc": x.doc, "fact": []string{s, label[x.p.P], o}, verdict: ok, "reason": why}
		}()
	}
	wg.Wait()
	n := 0
	for i, r := range rows {
		if errs[i] != nil {
			return nil, 0, errs[i]
		}
		if r[verdict] == true {
			n++
		}
	}
	return rows, n, nil
}

// Audit judges n false positives and n cited pieces of evidence of a full results file, and writes the verdicts to
// outDir and, with the cited text, to fullDir.
func Audit(ctx context.Context, file string, j extraction.Judge, n, seed int, outDir, fullDir string) (M, string,
	error) {
	raw, err := os.ReadFile(filepath.Clean(file))
	if err != nil {
		return nil, "", err
	}
	var r recorded
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, "", err
	}
	if len(r.Predictions) == 0 {
		return nil, "", fmt.Errorf("%s holds no predictions: use the record under runs/bench-full", file)
	}
	set, err := loadAudit(ctx, &r)
	if err != nil {
		return nil, "", err
	}
	wrong, all, err := set.samples(&r, seed)
	if err != nil {
		return nil, "", err
	}
	text := map[string]string{}
	for _, d := range set.docs {
		text[d.ID] = sourceText(d)
	}
	fp, supported, err := judgeAll(ctx, j, set.schema, wrong[:min(n, len(wrong))], "supported_by_source",
		func(x docPred) string { return "(the whole source document)\n" + text[x.doc] })
	if err != nil {
		return nil, "", err
	}
	cited := func(x docPred) string { return extraction.EvidenceText(x.p.Quote, x.p.Context) }
	picked := all[:min(n, len(all))]
	ev, entailed, err := judgeAll(ctx, j, set.schema, picked, "entailed_by_cited_evidence", cited)
	if err != nil {
		return nil, "", err
	}
	res := M{"benchmark": r.Benchmark, "setting": r.Setting, "split": r.Split, "judge_model": j.JudgeModel(),
		"false_positives": M{"population": len(wrong), "judged": len(fp), "supported_by_source": supported, "rows": fp},
		"evidence": M{"population": len(all), "judged": len(ev), "entailed_by_cited_evidence": entailed,
			"rows": ev}}
	name := strings.TrimSuffix(filepath.Base(file), ".json") + "-audit.json"
	path := filepath.Join(outDir, name)
	if err := Dump(path, res); err != nil {
		return nil, "", err
	}
	for i, x := range picked {
		ev[i]["evidence"], ev[i]["confidence"] = cited(x), x.p.Confidence
	}
	return res, path, Dump(filepath.Join(fullDir, name), res)
}

// The closed-schema runner: every document goes through the service's own population loop in a namespace of its
// own, seeded with the benchmark schema, and its facts are read back in the benchmark's terms.

// orRoot is a domain or range, the schema's root when empty.
func orRoot(s, root string) string {
	if s == "" {
		return root
	}
	return s
}

// schemaOps are the seed operations of a benchmark schema, with property id -> benchmark relation id. A relation
// whose object may be a literal gets a data property as well as an object property, so the extractor may report
// it either way.
func schemaOps(s *Schema) ([]registry.Op, map[string]string) {
	var ops []registry.Op
	back := map[string]string{}
	for _, c := range s.Classes {
		var parent any
		if c.Parent != "" {
			parent = c.Parent
		}
		ops = append(ops, registry.Op{"op": "add_class", "id": c.ID, "label": c.Label, "definition": c.Definition,
			"aliases": basic.Anys(c.Aliases), "parent": parent})
	}
	for i, r := range s.Relations {
		pid := fmt.Sprintf("p%d", i)
		back[pid] = r.ID
		ops = append(ops, registry.Op{"op": "add_property", "id": pid, "kind": "object", "label": r.Label,
			"domain": orRoot(r.Domain, s.Root), "range": orRoot(r.Range, s.Root), "cardinality": "many",
			"definition": r.Definition, "aliases": basic.Anys(r.Aliases)})
		if r.Literal {
			back[pid+"d"] = r.ID
			ops = append(ops, registry.Op{"op": "add_property", "id": pid + "d", "kind": "data", "label": r.Label,
				"domain": orRoot(r.Domain, s.Root), "range": "string", "cardinality": "many",
				"definition": r.Definition, "aliases": basic.Anys(r.Aliases)})
		}
	}
	return ops, back
}

// seedSchema seeds the benchmark ontology into a world.
func seedSchema(w *pipeline.World, s *Schema) (map[string]string, error) {
	ops, back := schemaOps(s)
	cs, err := w.Reg.St.Insert(w.Ctx, registry.ChangeSets, store.Row{"status": "accepted", "kind": "seed",
		"author": "benchmark", "base_version": "0.0.0", "rationale": "benchmark schema"})
	if err != nil {
		return nil, err
	}
	_, failed, _, err := w.Reg.ApplyOps(w.Ctx, ops, "seed", "benchmark", cs)
	if err == nil && len(failed) > 0 {
		err = fmt.Errorf("benchmark schema did not apply: %v", failed[:min(3, len(failed))])
	}
	return back, err
}

// ingestDoc ingests one benchmark document: a transcript as transcript JSON, a page as Confluence storage.
func ingestDoc(w *pipeline.World, d *Doc) (string, error) {
	meta := M{}
	if len(d.Focus) > 0 {
		meta["focus_entities"] = basic.Anys(d.Focus)
	}
	if len(d.FocusPairs) > 0 {
		pairs := make([]any, len(d.FocusPairs))
		for i, p := range d.FocusPairs {
			pairs[i] = []any{p[0], p[1]}
		}
		meta["focus_pairs"] = pairs
	}
	title := d.Title
	if title == "" {
		title = d.ID
	}
	if d.Kind == "transcript" {
		obj := M{"id": d.ID, "title": title, "turns": d.Turns}
		maps.Copy(obj, meta)
		b, err := json.Marshal(obj)
		if err != nil {
			return "", err
		}
		return w.Ing.Content(w.Ctx, string(b), "transcript_json", d.ID, "", nil)
	}
	var paras strings.Builder
	for p := range strings.SplitSeq(d.Text, "\n") {
		if strings.TrimSpace(p) != "" {
			paras.WriteString("<p>" + html.EscapeString(p) + "</p>")
		}
	}
	return w.Ing.Content(w.Ctx, paras.String(), "confluence_storage", d.ID, title, meta)
}

// filled is a value that is neither None nor empty.
func filled(v any) bool {
	return v != nil && v != ""
}

// literalArgs is a literal object as the benchmark reads it: the raw value and its normal form.
func literalArgs(a store.Row) []string {
	raw := a["value"]
	if m, ok := raw.(map[string]any); ok {
		raw = m["raw"]
	}
	var out []string
	for _, x := range []any{raw, a["value_norm"]} {
		if filled(x) {
			out = append(out, basic.Show(x))
		}
	}
	return out
}

// names is an entity's name and aliases.
func names(e store.Row) []string {
	return append([]string{store.Str(e, "name")}, basic.Strings(e["aliases"])...)
}

// firstEvidence is the first piece of evidence of a fact.
func firstEvidence(w *pipeline.World, id string) (string, string, error) {
	ev, err := w.K.Store().Rows(w.Ctx, knowledge.Evidence, store.Query{Where: expr.And(
		expr.Eq("target_kind", "assertion"), expr.Eq("target_id", id)), Order: []expr.Order{expr.Asc("id")}})
	if err != nil || len(ev) == 0 {
		return "", "", err
	}
	return store.Str(ev[0], "quote"), store.Str(ev[0], "context"), nil
}

// entityMap is every entity by id.
func entityMap(w *pipeline.World) (map[string]store.Row, error) {
	rows, err := w.K.Store().Rows(w.Ctx, knowledge.Entities, store.Query{})
	if err != nil {
		return nil, err
	}
	out := map[string]store.Row{}
	for _, r := range rows {
		out[store.Str(r, "id")] = r
	}
	return out, nil
}

// readPreds reads a world's live facts on benchmark properties.
func readPreds(w *pipeline.World, back map[string]string) ([]Pred, error) {
	rows, err := w.Assertions()
	if err != nil {
		return nil, err
	}
	ents, err := entityMap(w)
	if err != nil {
		return nil, err
	}
	var out []Pred
	for _, a := range rows {
		st, rel := store.Str(a, "status"), back[store.Str(a, "property_id")]
		s, ok := ents[store.Str(a, "subject_id")]
		if st == "rejected" || st == "retracted" || rel == "" || !ok {
			continue
		}
		obj := literalArgs(a)
		if oid := store.Str(a, "object_id"); oid != "" {
			o, ok := ents[oid]
			if !ok {
				continue
			}
			obj = names(o)
		}
		q, c, err := firstEvidence(w, store.Str(a, "id"))
		if err != nil {
			return nil, err
		}
		out = append(out, Pred{S: names(s), P: rel, O: obj, Status: store.Str(a, "assertion_status"),
			Confidence: store.Float(a, "confidence"), State: st, Quote: q, Context: c})
	}
	return out, nil
}

// closedOne reads one document in a world of its own.
func closedOne(ctx context.Context, env *pipeline.Env, s *Schema, d *Doc, be extraction.Backend) ([]Pred, error) {
	w, err := env.NewServiceWorld(ctx)
	if err != nil {
		return nil, err
	}
	back, err := seedSchema(w, s)
	if err != nil {
		return nil, err
	}
	id, err := ingestDoc(w, d)
	if err != nil {
		return nil, err
	}
	w.Solved = s.Solved
	p := extraction.DefaultPopParams()
	p.AuditRate, p.AuditRateCold = 0, 0
	if _, err := w.Populate(be, p, []string{id}); err != nil {
		return nil, err
	}
	return readPreds(w, back)
}

// Workers is how many documents are read at once.
const Workers = 4

// RunClosed reads every document through the population loop with the benchmark schema, each with a backend of
// its own. Documents are
// independent in these benchmarks, so nothing is shared between them.
func RunClosed(ctx context.Context, env *pipeline.Env, s *Schema, docs []*Doc, be pipeline.BackendFactory,
	log func(string)) (Preds, error) {
	res := make([][]Pred, len(docs))
	errs := make([]error, len(docs))
	sem := make(chan struct{}, Workers)
	var wg sync.WaitGroup
	for i, d := range docs {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, d *Doc) {
			defer func() { <-sem; wg.Done() }()
			res[i], errs[i] = closedOne(ctx, env, s, d, be())
		}(i, d)
		if (i+1)%25 == 0 && log != nil {
			log(fmt.Sprintf("    %d/%d documents", i+1, len(docs)))
		}
	}
	wg.Wait()
	out := Preds{}
	for i, d := range docs {
		if errs[i] != nil {
			return nil, fmt.Errorf("%s: %w", d.ID, errs[i])
		}
		out[d.ID] = res[i]
	}
	return out, nil
}

// DialogRE (Yu et al., ACL 2020): relation extraction from multi-party dialogue, 36 relation types. Licence:
// "intended for non-commercial research purpose only". The data is downloaded for evaluation, never
// redistributed. The standard setting gives the argument pairs of each dialogue (targeted extraction). The
// end_to_end setting reads the dialogue with the schema only and projects its triples on the pairs. Both are
// scored with micro F1 over the 36 relations.

// dialogreURL is where the dataset's splits live.
const dialogreURL = "https://raw.githubusercontent.com/nlpdata/dialogre/master/data_v2/en/data/%s.json"

// DialogRELicense is the dataset's licence.
const DialogRELicense = "non-commercial research only"

// dialogreRels are the relations: label, definition, domain, range, literal object allowed, inverse, symmetric.
var dialogreRels = []Relation{
	{ID: "per:positive_impression", Label: "has positive impression of", Domain: "person", Range: "thing",
		Literal:    true,
		Definition: "The person likes, admires or praises the other person, place, organization or thing."},
	{ID: "per:negative_impression", Label: "has negative impression of", Domain: "person", Range: "thing",
		Literal:    true,
		Definition: "The person dislikes, criticises or is annoyed by the other person, place or thing."},
	{ID: "per:acquaintance", Label: "acquaintance of", Domain: "person", Range: "person", Symmetric: true,
		Definition: "The two people know each other without being friends or family."},
	{ID: "per:alumni", Label: "schoolmate of", Domain: "person", Range: "person", Symmetric: true,
		Definition: "The two people went to the same school or college."},
	{ID: "per:boss", Label: "boss is", Domain: "person", Range: "person", InverseOf: "per:subordinate",
		Definition: "The second person is the boss or manager of the first person."},
	{ID: "per:subordinate", Label: "subordinate is", Domain: "person", Range: "person", InverseOf: "per:boss",
		Definition: "The second person works under the first person."},
	{ID: "per:client", Label: "client is", Domain: "person", Range: "person",
		Definition: "The second person is a client or customer of the first person."},
	{ID: "per:dates", Label: "went on a date with", Domain: "person", Range: "person", Symmetric: true,
		Definition: "The two people went on a date (without being a couple)."},
	{ID: "per:friends", Label: "friend of", Domain: "person", Range: "person", Symmetric: true,
		Definition: "The two people are friends."},
	{ID: "per:girl/boyfriend", Label: "girlfriend or boyfriend of", Domain: "person", Range: "person",
		Symmetric: true, Definition: "The two people are or were a romantic couple, not married."},
	{ID: "per:neighbor", Label: "neighbor of", Domain: "person", Range: "person", Symmetric: true,
		Definition: "The two people live next to each other."},
	{ID: "per:roommate", Label: "roommate of", Domain: "person", Range: "person", Symmetric: true,
		Definition: "The two people share or shared a flat or room."},
	{ID: "per:children", Label: "child is", Domain: "person", Range: "person", InverseOf: "per:parents",
		Definition: "The second person is a son or daughter of the first person."},
	{ID: "per:other_family", Label: "other family member of", Domain: "person", Range: "person", Symmetric: true,
		Definition: "The two people are relatives other than parent, child, sibling or spouse " +
			"(cousin, aunt, grandparent, in-law)."},
	{ID: "per:parents", Label: "parent is", Domain: "person", Range: "person", InverseOf: "per:children",
		Definition: "The second person is the mother or father of the first person."},
	{ID: "per:siblings", Label: "sibling of", Domain: "person", Range: "person", Symmetric: true,
		Definition: "The two people are brothers or sisters."},
	{ID: "per:spouse", Label: "spouse of", Domain: "person", Range: "person", Symmetric: true,
		Definition: "The two people are or were married to each other."},
	{ID: "per:place_of_residence", Label: "lives in", Domain: "person", Range: "place",
		InverseOf: "gpe:residents_of_place", Definition: "The person lives or lived in the place."},
	{ID: "per:visited_place", Label: "visited", Domain: "person", Range: "place",
		InverseOf: "gpe:visitors_of_place", Definition: "The person has been to or is at the place."},
	{ID: "gpe:residents_of_place", Label: "has resident", Domain: "place", Range: "person",
		InverseOf: "per:place_of_residence", Definition: "The person lives or lived in the place (place first)."},
	{ID: "gpe:visitors_of_place", Label: "has visitor", Domain: "place", Range: "person",
		InverseOf: "per:visited_place", Definition: "The person has been to the place (place first)."},
	{ID: "per:origin", Label: "origin", Domain: "person", Range: "thing", Literal: true,
		Definition: "The nationality, ethnicity or place the person comes from."},
	{ID: "per:employee_or_member_of", Label: "employee or member of", Domain: "person", Range: "organization",
		InverseOf: "org:employees_or_members", Definition: "The person works for or belongs to the organization."},
	{ID: "org:employees_or_members", Label: "has employee or member", Domain: "organization", Range: "person",
		InverseOf:  "per:employee_or_member_of",
		Definition: "The person works for or belongs to the organization (organization first)."},
	{ID: "per:schools_attended", Label: "attended school", Domain: "person", Range: "organization",
		InverseOf: "org:students", Definition: "The person studies or studied at the school or university."},
	{ID: "org:students", Label: "has student", Domain: "organization", Range: "person",
		InverseOf: "per:schools_attended", Definition: "The person studies or studied at the school (school first)."},
	{ID: "per:works", Label: "created work", Domain: "person", Range: "thing", Literal: true,
		Definition: "A work the person made, wrote, performed in or produced (a song, book, film, play, show)."},
	{ID: "per:age", Label: "age", Domain: "person", Range: "thing", Literal: true,
		Definition: "The age of the person."},
	{ID: "per:date_of_birth", Label: "date of birth", Domain: "person", Range: "thing", Literal: true,
		Definition: "The birthday or birth date of the person."},
	{ID: "per:major", Label: "major", Domain: "person", Range: "thing", Literal: true,
		Definition: "The subject the person studies or studied at college."},
	{ID: "per:place_of_work", Label: "place of work", Domain: "person", Range: "thing", Literal: true,
		Definition: "The place or business where the person works (a cafe, a hospital, a museum)."},
	{ID: "per:title", Label: "title", Domain: "person", Range: "thing", Literal: true,
		Definition: "A job title, profession, role or form of address the person holds or is called by " +
			"(doctor, waitress, Mr., boss, actor)."},
	{ID: "per:alternate_names", Label: "also called", Domain: "person", Range: "thing", Literal: true,
		Symmetric: true, Definition: "Another name, nickname, pet name or the real name of the same person. " +
			"A speaker label such as 'Speaker 2' and the name that speaker goes by are alternate names of each other."},
	{ID: "per:pet", Label: "pet is", Domain: "person", Range: "thing", Literal: true,
		Definition: "The second argument is a pet animal of the person."},
	{ID: "gpe:births_in_place", Label: "birthplace of", Domain: "place", Range: "person",
		InverseOf: "per:place_of_birth", Definition: "The person was born in the place (place first)."},
	{ID: "per:place_of_birth", Label: "born in", Domain: "person", Range: "place",
		InverseOf: "gpe:births_in_place", Definition: "The person was born in the place."},
}

// DialogRESchema is the DialogRE relation inventory as an ontology.
func DialogRESchema() *Schema {
	return &Schema{Root: "thing", Relations: dialogreRels, Classes: []Class{
		{ID: "thing", Label: "thing",
			Definition: "Anything that can be an argument: a name, a title, a value, an object."},
		{ID: "person", Label: "person", Definition: "A person, including a speaker of the dialogue.", Parent: "thing"},
		{ID: "organization", Label: "organization", Definition: "A company, school, team or other organization.",
			Parent: "thing"},
		{ID: "place", Label: "place", Definition: "A city, country, region or other geopolitical place.",
			Parent: "thing"}}}
}

// DocPairs are one dialogue's argument pairs.
type DocPairs struct {
	ID    string     `json:"id"`
	Pairs []PairGold `json:"pairs"`
}

// PairGold is one argument pair of a dialogue with its gold relations.
type PairGold struct {
	X string   `json:"x"`
	Y string   `json:"y"`
	R []string `json:"r"`
}

// dialogreItem is one dialogue of the dataset: its turns and its argument pairs.
type dialogreItem struct {
	id    string
	turns []string
	inst  []struct {
		X string   `json:"x"`
		Y string   `json:"y"`
		R []string `json:"r"`
	}
}

// splitTurn reads "Speaker: text" when the colon comes early, the way the dataset writes turns.
func splitTurn(t string) map[string]string {
	head := []rune(t)
	if len(head) > 40 {
		head = head[:40]
	}
	if strings.Contains(string(head), ":") {
		sp, tx, _ := strings.Cut(t, ":")
		return map[string]string{"speaker": strings.TrimSpace(sp), "text": strings.TrimSpace(tx)}
	}
	return map[string]string{"speaker": "Unknown", "text": t}
}

// parseDialogRE reads the dataset file: a list of [turns, instances].
func parseDialogRE(raw [][2]json.RawMessage, split string) ([]dialogreItem, error) {
	items := make([]dialogreItem, len(raw))
	for i, d := range raw {
		items[i].id = fmt.Sprintf("dialogre-%s-%d", split, i)
		if err := json.Unmarshal(d[0], &items[i].turns); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(d[1], &items[i].inst); err != nil {
			return nil, err
		}
	}
	return items, nil
}

// LoadDialogRE reads a sample of a split: the documents and, per document, the gold argument pairs.
func LoadDialogRE(ctx context.Context, split string, n, seed int, focus bool) ([]*Doc, []DocPairs, error) {
	var raw [][2]json.RawMessage
	if err := fetchJSON(ctx, "dialogre/v2_"+split+".json", fmt.Sprintf(dialogreURL, split), &raw); err != nil {
		return nil, nil, err
	}
	items, err := parseDialogRE(raw, split)
	if err != nil {
		return nil, nil, err
	}
	var docs []*Doc
	var gold []DocPairs
	for _, it := range StableSample(items, n, seed, func(x dialogreItem) string { return x.id }) {
		d := &Doc{ID: it.id, Kind: "transcript"}
		for _, t := range it.turns {
			d.Turns = append(d.Turns, splitTurn(t))
		}
		args := map[string]bool{}
		dp := DocPairs{ID: it.id}
		for _, in := range it.inst {
			args[in.X], args[in.Y] = true, true
			if focus {
				d.FocusPairs = append(d.FocusPairs, [2]string{in.X, in.Y})
			}
			dp.Pairs = append(dp.Pairs, PairGold{X: in.X, Y: in.Y, R: without(in.R, "unanswerable")})
		}
		gold = append(gold, dp)
		if focus {
			d.Focus = basic.SortedKeys(args)
		}
		docs = append(docs, d)
	}
	return docs, gold, nil
}

// without is the sorted set of xs less one value.
func without(xs []string, drop string) []string {
	set := map[string]bool{}
	for _, x := range xs {
		if x != drop {
			set[x] = true
		}
	}
	return basic.SortedKeys(set)
}

// unionFind joins name keys.
type unionFind map[string]string

// find is a key's representative.
func (u unionFind) find(x string) string {
	for {
		r, ok := u[x]
		if !ok {
			u[x] = x
			return x
		}
		if r == x {
			return x
		}
		x = r
	}
}

// identityClosure applies "also called" facts: two names of one person share every other fact (what entity
// resolution does with an alias). Names are merged only through those facts.
func identityClosure(ps []Pred) []Pred {
	u := unionFind{}
	for _, p := range ps {
		if p.P != "per:alternate_names" {
			continue
		}
		for _, a := range p.S {
			for _, b := range p.O {
				if NK(a) != "" && NK(b) != "" {
					rb := u.find(NK(b))
					u[u.find(NK(a))] = rb
				}
			}
		}
	}
	group := map[string]map[string]bool{}
	for k := range u {
		r := u.find(k)
		if group[r] == nil {
			group[r] = map[string]bool{}
		}
		group[r][k] = true
	}
	widen := func(ns []string) []string {
		out := map[string]bool{}
		for _, n := range ns {
			out[n] = true
			if _, ok := u[NK(n)]; ok {
				for k := range group[u.find(NK(n))] {
					out[k] = true
				}
			}
		}
		return basic.SortedKeys(out)
	}
	out := make([]Pred, len(ps))
	for i, p := range ps {
		q := p
		q.S, q.O = widen(p.S), widen(p.O)
		out[i] = q
	}
	return out
}

// assertedAbove keeps the asserted facts at or above a confidence.
func assertedAbove(ps []Pred, minConf float64) []Pred {
	var out []Pred
	for _, p := range ps {
		if p.Status == "asserted" && p.Confidence >= minConf {
			out = append(out, p)
		}
	}
	return out
}

// relCount counts one relation's true positives, predictions and gold.
type relCount [3]float64

// pairRelations are the relations predicted for one argument pair.
func pairRelations(ps []Pred, g PairGold) map[string]bool {
	got := map[string]bool{}
	for _, p := range ps {
		if NamesMatch(p.S, []string{g.X}) && NamesMatch(p.O, []string{g.Y}) {
			got[p.P] = true
		}
	}
	return got
}

// tally adds one pair's relations to the per-relation counts and returns tp, predicted and gold.
func tally(perRel map[string]*relCount, got, want map[string]bool) (float64, float64, float64) {
	var tp float64
	for r := range got {
		if want[r] {
			tp++
		}
	}
	for r := range unionSet(got, want) {
		c := perRel[r]
		if c == nil {
			c = &relCount{}
			perRel[r] = c
		}
		c[0] += metrics.Float(got[r] && want[r])
		c[1] += metrics.Float(got[r])
		c[2] += metrics.Float(want[r])
	}
	return tp, float64(len(got)), float64(len(want))
}

// unionSet is the union of two sets.
func unionSet(a, b map[string]bool) map[string]bool {
	out := map[string]bool{}
	for k := range a {
		out[k] = true
	}
	for k := range b {
		out[k] = true
	}
	return out
}

// sameSet says whether two sets are equal.
func sameSet(a, b map[string]bool) bool {
	return len(a) == len(b) && len(unionSet(a, b)) == len(a)
}

// ScoreDialogRE is the standard DialogRE scoring over the given argument pairs.
func ScoreDialogRE(preds Preds, gold []DocPairs, minConf float64) M {
	sch := DialogRESchema()
	perRel := map[string]*relCount{}
	var counts []metrics.Counts
	var errs []any
	for _, dp := range gold {
		did := dp.ID
		ps := identityClosure(assertedAbove(CloseInverses(preds[did], sch), minConf))
		var c metrics.Counts
		for _, g := range dp.Pairs {
			got, want := pairRelations(ps, g), basic.SetOf(g.R)
			tp, np, ng := tally(perRel, got, want)
			c = metrics.Counts{c[0] + tp, c[1] + np, c[2] + ng}
			if !sameSet(got, want) && len(errs) < 60 {
				errs = append(errs, M{"doc": did, "x": g.X, "y": g.Y, "gold": basic.SortedKeys(want),
					"pred": basic.SortedKeys(got)})
			}
		}
		counts = append(counts, c)
	}
	out := PRFCounts(counts, 1000, 13)
	per := M{}
	for r, c := range perRel {
		per[r] = metrics.PRF(c[0], c[1], c[2])
	}
	out["per_relation"] = per
	out["errors_sample"] = errs
	return out
}

// LLMs4OL 2025 Task C, taxonomy discovery (ISWC 2025 challenge): given the types of an ontology, find the
// parent-child pairs. Licence of the challenge repository: MIT. The official test pairs are not public, so each
// ontology's training pairs are split by a hash of the pair into a dev half and a held-out half. The metric is the
// challenge's exact-match precision, recall and F1 over pairs.

// llms4ol locations and licence.
const (
	llms4olBase = "https://raw.githubusercontent.com/sciknoworg/LLMs4OL-Challenge/main/2025/TaskC-TaxonomyDiscovery"
	// LLMs4OLLicense is the challenge repository's licence.
	LLMs4OLLicense = "MIT (challenge repository)"
)

// LLMs4OLOntologies are the ontologies scored, with their folder names.
var LLMs4OLOntologies = [][2]string{{"schemaorg", "SchemaOrg"}, {"matonto", "MatOnto"}}

// Pair is a parent and a child type.
type Pair [2]string

// isDev says whether a pair falls in the dev half.
func isDev(p Pair) bool {
	h := sha256.Sum256([]byte(p[0] + ">" + p[1]))
	return new(big.Int).SetBytes(h[:]).Bit(0) == 0
}

// LoadLLMs4OL reads one ontology's split: its types, and every known pair between two of them.
func LoadLLMs4OL(ctx context.Context, ont, folder, split string) ([]string, map[Pair]bool, error) {
	var pairs []struct{ Parent, Child string }
	url := fmt.Sprintf("%s/%s/train/%s_train_pairs.json", llms4olBase, folder, ont)
	if err := fetchJSON(ctx, "llms4ol/"+ont+"_train_pairs.json", url, &pairs); err != nil {
		return nil, nil, err
	}
	types := map[string]bool{}
	all := map[Pair]bool{}
	for _, p := range pairs {
		pc := Pair{p.Parent, p.Child}
		all[pc] = true
		if isDev(pc) == (split == "dev") {
			types[pc[0]], types[pc[1]] = true, true
		}
	}
	gold := map[Pair]bool{}
	for pc := range all {
		if types[pc[0]] && types[pc[1]] {
			gold[pc] = true
		}
	}
	return basic.SortedKeys(types), gold, nil
}

// ParentProposer is a backend that can run the discovery loop's hierarchy step on a bare list of types.
type ParentProposer interface {
	ProposeParents(ctx context.Context, types []string, sample int) (map[string][]string, error)
}

// PredictParents asks for several independent proposals and keeps the pairs a majority voted for. A pair that one
// proposal names twice is one vote.
func PredictParents(ctx context.Context, be extraction.Backend, types []string, samples int) (map[Pair]bool, M,
	error) {
	pp, ok := be.(ParentProposer)
	if !ok {
		return nil, nil, fmt.Errorf("backend %s cannot propose parents (llms4ol needs a model backend)", be.Name())
	}
	votes := map[Pair]int{}
	single := make([]int, samples)
	for i := range samples {
		ans, err := pp.ProposeParents(ctx, types, i)
		if err != nil {
			return nil, nil, err
		}
		named := map[Pair]bool{}
		for child, parents := range ans {
			for _, par := range parents {
				if par != child {
					named[Pair{par, child}] = true
				}
			}
		}
		single[i] = len(named)
		for pc := range named {
			votes[pc]++
		}
	}
	out := map[Pair]bool{}
	all := 0
	for pc, n := range votes {
		if n >= samples/2+1 {
			out[pc] = true
		}
		if n == samples {
			all++
		}
	}
	agree := basic.Round(float64(all)/float64(max(1, len(votes))), 3)
	return out, M{"single_sample_pairs": single, "agreement": agree}, nil
}

// sortedPairs lists at most n pairs in order.
func sortedPairs(set map[Pair]bool, n int) [][2]string {
	out := make([][2]string, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i][0] != out[j][0] {
			return out[i][0] < out[j][0]
		}
		return out[i][1] < out[j][1]
	})
	return out[:min(n, len(out))]
}

// ScoreLLMs4OL is exact-match precision, recall and F1 over pairs.
func ScoreLLMs4OL(pred, gold map[Pair]bool) M {
	tp := 0
	fp, missed := map[Pair]bool{}, map[Pair]bool{}
	for p := range pred {
		if gold[p] {
			tp++
		} else {
			fp[p] = true
		}
	}
	for p := range gold {
		if !pred[p] {
			missed[p] = true
		}
	}
	out := metrics.PRF(float64(tp), float64(len(pred)), float64(len(gold)))
	out["errors_sample"] = M{"false_positive": sortedPairs(fp, 25), "missed": sortedPairs(missed, 25)}
	return out
}

// LoCoMo (Maharana et al., ACL 2024): ten long friendships in dated chat sessions, and questions about them. Each
// question names the turns that hold its answer. This suite asks no model anything: it reads the sessions in, searches
// for each question and counts how many of those turns are in what the search returns. Whatever answers the questions
// afterwards cannot do better than that. Licence CC BY-NC 4.0, so the data is downloaded and never committed.
//
// Questions of category 5 ask about something that nobody said, so there is nothing to find and this suite leaves them
// out. The suite locomo-answers asks them too, and counts how many were rightly refused.

// LoCoMo location and licence.
const (
	locomoURL = "https://raw.githubusercontent.com/snap-research/locomo/main/data/locomo10.json"
	// LoCoMoLicense is the licence of the data.
	LoCoMoLicense = "CC BY-NC 4.0: research use only"
)

// locomoDepths are how many of the first results count.
var locomoDepths = []int{5, 10, 20}

// locomoKinds are the names of the question categories.
var locomoKinds = map[int]string{1: "several_sessions", 2: "time", 3: "outside_knowledge", 4: "one_session"}

// Unsaid is the kind of the questions about something that nobody said. The right answer is that nothing is known.
const Unsaid = "not_said"

// unsaidCategory is the number that the data gives them.
const unsaidCategory = 5

// locomoTurnRE finds the turns that the evidence of a question names, also where the data is untidy, such as "D:11:26".
var locomoTurnRE = regexp.MustCompile(`D:?(\d+):(\d+)`)

// LoCoMoTurn is one message of a session.
type LoCoMoTurn struct {
	Speaker string `json:"speaker"`
	ID      string `json:"dia_id"`
	Text    string `json:"text"`
	Caption string `json:"blip_caption"`
	Query   string `json:"query"` // the words that the picture was found with
}

// LoCoMoSession is a dated chat.
type LoCoMoSession struct {
	N     int
	At    time.Time
	Turns []LoCoMoTurn
}

// LoCoMoQuestion is a question and the turns that hold its answer.
type LoCoMoQuestion struct {
	Question string   `json:"question"`
	Evidence []string `json:"evidence"`
	Category int      `json:"category"`
	Answer   any      `json:"answer"` // text or a number, nothing in category 5
}

// LoCoMoTalk is everything two people said, and what is asked about it.
type LoCoMoTalk struct {
	ID       string                     `json:"sample_id"`
	Raw      map[string]json.RawMessage `json:"conversation"`
	QA       []LoCoMoQuestion           `json:"qa"`
	Sessions []LoCoMoSession            `json:"-"`
}

// LoadLoCoMo reads the first n conversations, all of them when n is negative.
func LoadLoCoMo(ctx context.Context, n int) ([]*LoCoMoTalk, error) {
	var all []*LoCoMoTalk
	if err := fetchJSON(ctx, "locomo/locomo10.json", locomoURL, &all); err != nil {
		return nil, err
	}
	if n >= 0 && n < len(all) {
		all = all[:n]
	}
	for _, t := range all {
		if err := t.open(); err != nil {
			return nil, fmt.Errorf("%s: %w", t.ID, err)
		}
	}
	return all, nil
}

// open reads the sessions, which the file keeps under numbered names.
func (t *LoCoMoTalk) open() error {
	for n := 1; ; n++ {
		key := "session_" + strconv.Itoa(n)
		if t.Raw[key+"_date_time"] == nil {
			return nil
		}
		s := LoCoMoSession{N: n}
		var at string
		if err := json.Unmarshal(t.Raw[key+"_date_time"], &at); err != nil {
			return err
		}
		var err error
		if s.At, err = time.Parse("3:04 pm on 2 January, 2006", at); err != nil {
			return err
		}
		if t.Raw[key] == nil {
			continue
		}
		if err := json.Unmarshal(t.Raw[key], &s.Turns); err != nil {
			return err
		}
		t.Sessions = append(t.Sessions, s)
	}
}

// Words is what a message says, with the description of its picture and the words that the picture was found with.
// Every text is in it exactly as it was published. Only the labels in brackets are ours. The published evaluation gives
// a system the description and not the words, see benchmarks/README.md.
func (t LoCoMoTurn) Words() string {
	text := t.Text
	if t.Caption != "" {
		text += " [shares a picture: " + t.Caption + "]"
	}
	if t.Query != "" {
		text += " [picture found with: " + t.Query + "]"
	}
	return text
}

// document is a session as a transcript that says when it took place.
func (t *LoCoMoTalk) document(s LoCoMoSession) (string, error) {
	turns := make([]M, len(s.Turns))
	for i, x := range s.Turns {
		turns[i] = M{"speaker": x.Speaker, "text": x.Words()}
	}
	return jsonText(M{"title": "Chat of " + s.At.Format("2 January 2006"), "date": s.At.Format(time.DateOnly),
		"turns": turns})
}

// locomoIndex is a conversation that was read in: the search over it, and each turn's document and line.
type locomoIndex struct {
	ctx   context.Context
	find  *search.Bound
	turns map[string][2]string
}

// index reads the sessions of a conversation into a namespace of their own.
func (t *LoCoMoTalk) index(ctx context.Context, env *pipeline.Env) (*locomoIndex, error) {
	w, err := env.NewWorld(ctx)
	if err != nil {
		return nil, err
	}
	x := &locomoIndex{ctx: w.Ctx, turns: map[string][2]string{}}
	for _, s := range t.Sessions {
		text, err := t.document(s)
		if err != nil {
			return nil, err
		}
		id, err := w.Ing.Content(w.Ctx, text, "transcript_json", fmt.Sprintf("%s-%d", t.ID, s.N), "", nil)
		if err != nil {
			return nil, err
		}
		for _, u := range s.Turns {
			x.turns[u.ID] = [2]string{id, u.Speaker + ": " + u.Words()}
		}
	}
	gw := gateway.New(nil)
	gw.Register(llmgateway.NewHash(0))
	x.find, err = search.New(search.Options{Knowledge: w.K, Docs: w.Library, Embed: gw}).For(w.Ctx)
	return x, err
}

// Kind is the name of the question's category, empty for one that the data does not explain.
func (q LoCoMoQuestion) Kind() string {
	if q.Category == unsaidCategory {
		return Unsaid
	}
	return locomoKinds[q.Category]
}

// Turns are the ids of the turns that hold the answer, written one way however the data writes them.
func (q LoCoMoQuestion) Turns() []string {
	var out []string
	for _, m := range locomoTurnRE.FindAllStringSubmatch(strings.Join(q.Evidence, " "), -1) {
		n, _ := strconv.Atoi(m[2])
		out = append(out, "D"+m[1]+":"+strconv.Itoa(n))
	}
	return out
}

// evidence are the turns a question needs, as documents and lines. Turns that the conversation does not have, which
// the data names a few times, are left out.
func (x *locomoIndex) evidence(q LoCoMoQuestion) map[[2]string]bool {
	out := map[[2]string]bool{}
	for _, id := range q.Turns() {
		if at, ok := x.turns[id]; ok {
			out[at] = true
		}
	}
	return out
}

// locomoScore adds up the questions of one kind: the share of the turns found and whether all were, at each depth.
type locomoScore struct {
	asked              int
	recall, all, chars []float64
}

// add counts one question.
func (s *locomoScore) add(need map[[2]string]bool, rows []map[string]any) {
	if s.recall == nil {
		s.recall, s.all, s.chars = make([]float64, len(locomoDepths)), make([]float64, len(locomoDepths)),
			make([]float64, len(locomoDepths))
	}
	s.asked++
	for i, depth := range locomoDepths {
		found := map[[2]string]bool{}
		for _, r := range rows[:min(depth, len(rows))] {
			text, _ := r["text"].(string)
			s.chars[i] += float64(utf8.RuneCountInString(text))
			for at := range need {
				if r["doc_id"] == at[0] && strings.Contains(text, at[1]) {
					found[at] = true
				}
			}
		}
		s.recall[i] += float64(len(found)) / float64(len(need))
		if len(found) == len(need) {
			s.all[i]++
		}
	}
}

// json is the scores by name, averaged over the questions. A token is four characters.
func (s *locomoScore) json() M {
	out, n := M{"questions": s.asked}, float64(s.asked)
	for i, depth := range locomoDepths {
		out[fmt.Sprintf("first_%d", depth)] = M{"turns_found": basic.Round(metrics.Div(s.recall[i], n), 4),
			"all_found": basic.Round(metrics.Div(s.all[i], n), 4),
			"tokens":    basic.Round(metrics.Div(s.chars[i], 4*n), 0)}
	}
	return out
}

// runLoCoMo searches for every question and scores what came back.
func runLoCoMo(ctx context.Context, env *pipeline.Env, _ pipeline.BackendFactory, o Options) (M, error) {
	talks, err := LoadLoCoMo(ctx, o.N)
	if err != nil {
		return nil, err
	}
	total, per := &locomoScore{}, map[int]*locomoScore{}
	for _, t := range talks {
		if err := t.ask(ctx, env, total, per); err != nil {
			return nil, fmt.Errorf("%s: %w", t.ID, err)
		}
		o.Log(fmt.Sprintf("    %s: %d questions so far", t.ID, total.asked))
	}
	kinds := M{}
	for k, s := range per {
		kinds[locomoKinds[k]] = s.json()
	}
	return M{"scores": kinds, "headline": total.json()}, nil
}

// ask puts the questions of one conversation to the search.
func (t *LoCoMoTalk) ask(ctx context.Context, env *pipeline.Env, total *locomoScore, per map[int]*locomoScore) error {
	x, err := t.index(ctx, env)
	if err != nil {
		return err
	}
	for _, q := range t.QA {
		need := x.evidence(q)
		if locomoKinds[q.Category] == "" || len(need) == 0 {
			continue
		}
		got, err := x.find.Search(x.ctx, search.Request{Q: q.Question, Kinds: []string{"chunks"},
			Limit: locomoDepths[len(locomoDepths)-1]})
		if err != nil {
			return err
		}
		if per[q.Category] == nil {
			per[q.Category] = &locomoScore{}
		}
		rows, _ := got["results"].([]map[string]any)
		total.add(need, rows)
		per[q.Category].add(need, rows)
	}
	return nil
}

// What a prompt shows for a text, checked without a model. The shortlist is good when the relations of the right answer
// are among the ones that it describes in full, and solved examples are good when they use the relations that the text
// needs. Both are compared with choosing blindly. The texts are the sentences of Text2KGBench and the abstracts of
// Re-DocRED, and texts are compared by words, as argus does without an embedding model.

// shortlists are the lengths of the shortlist that are tried, and shownExamples how many examples are shown.
var shortlists = []int{5, 10, 20, 40}

const shownExamples = 6

// share is a running mean.
type share struct{ sum, n float64 }

// add counts one more value.
func (s *share) add(v float64) { s.sum, s.n = s.sum+v, s.n+1 }

// mean is the mean so far.
func (s *share) mean() float64 { return basic.Round(metrics.Div(s.sum, s.n), 4) }

// covered is the share of the wanted things that are there.
func covered(want, there map[string]bool) float64 {
	n := 0
	for w := range want {
		if there[w] {
			n++
		}
	}
	return metrics.Div(float64(n), float64(len(want)))
}

// listing measures the shortlist of one schema.
type listing struct {
	near  *extraction.Nearest
	ids   []string
	found []share
	blind []share
}

// newListing prepares the relations of a schema as the reader compares them.
func newListing(ctx context.Context, s *Schema) *listing {
	labels := map[string]string{}
	for _, c := range s.Classes {
		labels[c.ID] = c.Label
	}
	v, l := &extraction.SchemaView{}, &listing{found: make([]share, len(shortlists)),
		blind: make([]share, len(shortlists))}
	for _, r := range s.Relations {
		v.Properties = append(v.Properties, extraction.SchemaProperty{Label: r.Label, Definition: r.Definition,
			Aliases: r.Aliases, Domain: labels[orRoot(r.Domain, s.Root)], Range: labels[orRoot(r.Range, s.Root)]})
		l.ids = append(l.ids, r.ID)
	}
	l.near = extraction.NewNearest(ctx, nil, extraction.PropertyTexts(v))
	return l
}

// text measures one text with the relations of its right answer.
func (l *listing) text(ctx context.Context, text string, want map[string]bool) {
	if len(want) == 0 {
		return
	}
	order := l.near.Order(ctx, text)
	for i, n := range shortlists {
		top := map[string]bool{}
		for _, at := range order[:min(n, len(order))] {
			top[l.ids[at]] = true
		}
		l.found[i].add(covered(want, top))
		l.blind[i].add(min(1, metrics.Div(float64(n), float64(len(l.ids)))))
	}
}

// result is what was measured, by the length of the shortlist.
func (l *listing) result() M {
	out := M{"relations": len(l.ids), "texts": int(l.found[0].n)}
	for i, n := range shortlists {
		out[fmt.Sprintf("top_%d", n)] = M{"found": l.found[i].mean(), "blind": l.blind[i].mean()}
	}
	return out
}

// relationsIn are the relations of some examples.
func relationsIn(all []extraction.Solved) map[string]bool {
	out := map[string]bool{}
	for _, ex := range all {
		for _, f := range ex.Facts {
			out[textutil.NormLabel(f.Predicate)] = true
		}
	}
	return out
}

// runPicks measures the shortlist and the examples on both sets. It asks no backend.
func runPicks(ctx context.Context, _ *pipeline.Env, _ pipeline.BackendFactory, o Options) (M, error) {
	parts, err := LoadText2KG(ctx, o.Split, o.N, o.Seed)
	if err != nil {
		return nil, err
	}
	per, similar, blind, sentences := M{}, &share{}, &share{}, 0
	for _, part := range parts {
		s, b, err := pickedExamples(ctx, part, o.Seed)
		if err != nil {
			return nil, err
		}
		per[part.Ontology] = M{"similar": s, "blind": b}
		sentences += len(part.Gold)
		similar.add(s)
		blind.add(b)
	}
	sch, err := ReDocREDSchema(ctx)
	if err != nil {
		return nil, err
	}
	docs, gold, err := LoadReDocRED(ctx, o.Split, 4*o.N, o.Seed, false)
	if err != nil {
		return nil, err
	}
	l := newListing(ctx, sch)
	for i, d := range docs {
		want := map[string]bool{}
		for _, t := range gold[i].Triples {
			want[t.R] = true
		}
		l.text(ctx, d.Text, want)
	}
	list := l.result()
	head := M{"sentences": sentences, "examples_similar": similar.mean(), "examples_blind": blind.mean(),
		"shortlist": list}
	o.Log(fmt.Sprintf("    %d similar examples show %v of the relations, %d blind ones %v", shownExamples,
		head["examples_similar"], shownExamples, head["examples_blind"]))
	o.Log(fmt.Sprintf("    shortlist of %d relations: %v", len(l.ids), list))
	return M{"scores": M{"examples": per, "shortlist": list}, "headline": head}, nil
}

// pickedExamples is the share of a sentence's relations that its examples show, with similar ones and with blind ones.
func pickedExamples(ctx context.Context, part Text2KGPart, seed int) (float64, float64, error) {
	pool, err := Text2KGExamples(ctx, part)
	if err != nil {
		return 0, 0, err
	}
	texts := make([]string, len(pool))
	for i, ex := range pool {
		texts[i] = ex.Text
	}
	near := extraction.NewNearest(ctx, nil, texts)
	var similar, blind share
	for _, g := range part.Gold {
		want := map[string]bool{}
		for _, t := range g.Triples {
			want[textutil.NormLabel(t[1])] = true
		}
		if len(want) == 0 {
			continue
		}
		similar.add(covered(want, relationsIn(extraction.Similar(ctx, near, pool, g.ID, g.Sent, shownExamples))))
		blind.add(covered(want, relationsIn(StableSample(pool, shownExamples, seed, func(x extraction.Solved) string {
			return g.ID + x.Doc
		}))))
	}
	return similar.mean(), blind.mean(), nil
}

// Re-DocRED (Tan et al., EMNLP 2022): document-level relation extraction over Wikipedia abstracts, 96 relations,
// the revision of DocRED that adds the missing triples. Licence: MIT. Two settings, both strict triple F1 at
// entity level: end_to_end (text and schema only) and entities_given (the entity names are supplied). Published numbers
// are strict, so the strict score is the headline. A second one looks at what a prediction means under the inverse
// relations of the schema.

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

// The benchmarks, how each is run, and the runner that writes the scores. Splits: "dev" is a benchmark's tuning
// split and may be run as often as needed. "test" is the reported split, run once per frozen configuration.

// Options are one benchmark run's choices.
type Options struct {
	Split   string
	N       int
	Seed    int
	Setting string
	Log     func(string)
}

// runner runs one benchmark with a backend.
type runner func(ctx context.Context, env *pipeline.Env, be pipeline.BackendFactory, o Options) (M, error)

// Benchmark is one public benchmark.
type Benchmark struct {
	Name     string
	Task     string
	Settings []string
	DefaultN map[string]int
	License  string
	run      runner
}

// Benchmarks are the benchmarks in the order they are listed.
var Benchmarks = []*Benchmark{
	{Name: "dialogre", Task: "dialogue relation extraction", Settings: []string{"standard", "end_to_end"},
		DefaultN: map[string]int{"dev": 60, "test": -1}, License: DialogRELicense, run: runDialogRE},
	{Name: "redocred", Task: "document-level relation extraction", Settings: []string{"end_to_end", "entities_given"},
		DefaultN: map[string]int{"dev": 30, "test": 150}, License: ReDocREDLicense, run: runReDocRED},
	{Name: "text2kg", Task: "ontology-driven triple extraction",
		Settings: []string{"ontology_given", "ontology_and_examples"},
		DefaultN: map[string]int{"dev": 5, "test": 25}, License: Text2KGLicense, run: runText2KG},
	{Name: "sgd", Task: "slot schema induction", Settings: []string{"schema_induction"},
		DefaultN: map[string]int{"dev": 25, "test": 25}, License: SGDLicense, run: runSGD},
	{Name: "llms4ol", Task: "taxonomy discovery", Settings: []string{"types_given"},
		DefaultN: map[string]int{"dev": -1, "test": -1}, License: LLMs4OLLicense, run: runLLMs4OL},
	{Name: "scope", Task: "ontology from texts with typed relations",
		Settings: []string{"facts_given", "facts_mixed", "patterns"},
		DefaultN: map[string]int{"dev": 400, "test": 400}, License: SCOPELicense, run: runSCOPE},
	{Name: "picks", Task: "which relations and solved examples a prompt shows", Settings: []string{"by_words"},
		DefaultN: map[string]int{"dev": 25, "test": 25}, License: Text2KGLicense + ", Re-DocRED " + ReDocREDLicense,
		run: runPicks},
	{Name: "locomo", Task: "finding what was said in long conversations", Settings: []string{"passages"},
		DefaultN: map[string]int{"dev": 2, "test": -1}, License: LoCoMoLicense, run: runLoCoMo},
}

// Find is a benchmark by name.
func Find(name string) *Benchmark {
	for _, b := range Benchmarks {
		if b.Name == name {
			return b
		}
	}
	return nil
}

// headline is the P, R and F1 of a score with the document count.
func headline(s M, docs int) M {
	return M{"f1": s["f1"], "p": s["p"], "r": s["r"], "docs": docs}
}

// predsJSON is the predictions as JSON values.
func predsJSON(p Preds) M {
	out := M{}
	for k, v := range p {
		out[k] = v
	}
	return out
}

// runDialogRE runs DialogRE.
func runDialogRE(ctx context.Context, env *pipeline.Env, be pipeline.BackendFactory, o Options) (M, error) {
	docs, gold, err := LoadDialogRE(ctx, o.Split, o.N, o.Seed, o.Setting == "standard")
	if err != nil {
		return nil, err
	}
	preds, err := RunClosed(ctx, env, DialogRESchema(), docs, be, o.Log)
	if err != nil {
		return nil, err
	}
	s := ScoreDialogRE(preds, gold, 0)
	return M{"scores": s, "headline": headline(s, len(docs)), "predictions": predsJSON(preds)}, nil
}

// runReDocRED runs Re-DocRED.
func runReDocRED(ctx context.Context, env *pipeline.Env, be pipeline.BackendFactory, o Options) (M, error) {
	split := "test"
	if o.Split == "dev" {
		split = "dev"
	}
	docs, gold, err := LoadReDocRED(ctx, split, o.N, o.Seed, o.Setting == "entities_given")
	if err != nil {
		return nil, err
	}
	sch, err := ReDocREDSchema(ctx)
	if err != nil {
		return nil, err
	}
	preds, err := RunClosed(ctx, env, sch, docs, be, o.Log)
	if err != nil {
		return nil, err
	}
	s := ScoreReDocRED(sch, preds, gold, 0)
	head, closed := headline(s, len(docs)), s["under_inverse_closure"].(M)
	head["under_inverse_closure"] = M{"f1": closed["f1"], "p": closed["p"], "r": closed["r"]}
	return M{"scores": s, "headline": head, "predictions": predsJSON(preds)}, nil
}

// avgOf is the mean of one metric over the ontologies that have it.
func avgOf(per M, kind, m string) float64 {
	var sum float64
	n := 0
	for _, v := range per {
		if x, ok := v.(M)[kind].(M)[m].(float64); ok {
			sum += x
			n++
		}
	}
	return basic.Round(metrics.Div(sum, float64(n)), 4)
}

// runText2KG runs Text2KGBench over every ontology.
func runText2KG(ctx context.Context, env *pipeline.Env, be pipeline.BackendFactory, o Options) (M, error) {
	parts, err := LoadText2KG(ctx, o.Split, o.N, o.Seed)
	if err != nil {
		return nil, err
	}
	per, all := M{}, Preds{}
	sentences := 0
	for _, part := range parts {
		sch, err := Text2KGSchema(ctx, part.Ontology)
		if err != nil {
			return nil, err
		}
		if o.Setting == "ontology_and_examples" {
			if sch.Solved, err = Text2KGExamples(ctx, part); err != nil {
				return nil, err
			}
		}
		preds, err := RunClosed(ctx, env, sch, part.Docs, be, nil)
		if err != nil {
			return nil, err
		}
		strict, relaxed := ScoreText2KG(preds, part.Gold, false), ScoreText2KG(preds, part.Gold, true)
		per[part.Ontology] = M{"strict": strict, "date_by_year": relaxed}
		sentences += len(part.Gold)
		maps.Copy(all, preds)
		o.Log(fmt.Sprintf("    %s: F1 %v (dates by year %v)", part.Ontology, strict["f1"], relaxed["f1"]))
	}
	head := M{"sentences": sentences, "f1_dates_by_year": avgOf(per, "date_by_year", "f1")}
	for _, m := range []string{"p", "r", "f1", "subject_hallucination", "object_hallucination"} {
		head[m] = avgOf(per, "strict", m)
	}
	return M{"scores": per, "headline": head, "predictions": predsJSON(all)}, nil
}

// runSGD runs slot schema induction over each service.
func runSGD(ctx context.Context, env *pipeline.Env, be pipeline.BackendFactory, o Options) (M, error) {
	services, err := LoadSGD(ctx, o.Split, o.N, o.Seed)
	if err != nil {
		return nil, err
	}
	per, induced := M{}, M{}
	var names []any
	var sp, sr, sf, vf float64
	for _, sv := range services {
		in, err := Induce(ctx, env, be(), sv.Docs)
		if err != nil {
			return nil, err
		}
		s := ScoreSGD(in, sv.Gold, 2)
		s["dialogues"], s["ontology"] = len(sv.Docs), in.Ontology
		per[sv.Name], induced[sv.Name] = s, in.SlotMap()
		names = append(names, sv.Name)
		slot, value := s["slot"].(M), s["value"].(M)
		sp, sr, sf, vf = sp+slot["p"].(float64), sr+slot["r"].(float64), sf+slot["f1"].(float64),
			vf+value["f1"].(float64)
		o.Log(fmt.Sprintf("    %s: slot F1 %v (P %v R %v), value F1 %v", sv.Name, slot["f1"], slot["p"], slot["r"],
			value["f1"]))
	}
	n := float64(max(1, len(services)))
	head := M{"slot_f1": basic.Round(sf/n, 4), "slot_p": basic.Round(sp/n, 4), "slot_r": basic.Round(sr/n, 4),
		"value_f1": basic.Round(vf/n, 4), "services": names}
	return M{"scores": per, "headline": head, "induced": induced}, nil
}

// runLLMs4OL runs taxonomy discovery on each ontology.
func runLLMs4OL(ctx context.Context, _ *pipeline.Env, be pipeline.BackendFactory, o Options) (M, error) {
	split := "heldout"
	if o.Split == "dev" {
		split = "dev"
	}
	per, head := M{}, M{}
	for _, ont := range LLMs4OLOntologies {
		types, gold, err := LoadLLMs4OL(ctx, ont[0], ont[1], split)
		if err != nil {
			return nil, err
		}
		pred, info, err := PredictParents(ctx, be(), types, 3)
		if err != nil {
			return nil, err
		}
		s := ScoreLLMs4OL(pred, gold)
		s["types"] = len(types)
		maps.Copy(s, info)
		per[ont[0]], head[ont[0]] = s, M{"f1": s["f1"], "p": s["p"], "r": s["r"]}
		o.Log(fmt.Sprintf("    %s: %d types, F1 %v P %v R %v", ont[0], len(types), s["f1"], s["p"], s["r"]))
	}
	return M{"scores": per, "headline": head}, nil
}

// gitHead is the code version a run was made on.
func gitHead(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "rev-parse", "--short=12", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// Run runs one benchmark and writes its scores to outDir (slimmed, without benchmark text) and the full record,
// predictions included, to fullDir.
func Run(ctx context.Context, env *pipeline.Env, name string, be pipeline.BackendFactory, backend string, o Options,
	outDir, fullDir, tag string) (M, string, error) {
	spec := Find(name)
	if spec == nil {
		return nil, "", fmt.Errorf("unknown benchmark %q", name)
	}
	if o.Setting == "" {
		o.Setting = spec.Settings[0]
	}
	if o.Log == nil {
		o.Log = func(string) {}
	}
	t0 := time.Now()
	unusable := &pipeline.Unusable{}
	be = unusable.Factory(be)
	res, err := spec.run(ctx, env, be, o)
	if err != nil {
		return nil, "", err
	}
	b := be()
	res["benchmark"], res["split"], res["setting"], res["backend"] = name, o.Split, o.Setting, b.Name()
	res["seed"], res["code"], res["license"] = o.Seed, gitHead(ctx), spec.License
	res["seconds"], res["usage"], res["failures"] = basic.Round(time.Since(t0).Seconds(), 1), b.Usage(), []any{}
	unusable.Into(res)
	fname := fmt.Sprintf("%s-%s-%s%s-%s.json", name, o.Setting, o.Split, suffix(tag), backend)
	if err := Dump(filepath.Join(fullDir, fname), res); err != nil {
		return nil, "", err
	}
	plain, err := generic(res)
	if err != nil {
		return nil, "", err
	}
	path := filepath.Join(outDir, fname)
	return res, path, Dump(path, Slim(plain, 12))
}

// suffix is "-tag", or nothing.
func suffix(tag string) string {
	if tag == "" {
		return ""
	}
	return "-" + tag
}

// HeuristicFactory is the backend the command line runs: the heuristic one, never a model.
func HeuristicFactory() extraction.Backend { return extraction.NewHeuristic() }

// SCOPE (Wang et al., ICML 2026): texts with typed relations and the schema behind them, here its three English
// sources that name a type for both sides: CoNLL04, GIDS and InstructIE. The other English relation sources name none,
// and the event sources do not fit. Discovery runs over the texts and its typed relations are scored against those the
// labels state. Licence: the SCOPE repository is Apache 2.0, its sources state none, so research use only.
//
// Settings: facts_given hands discovery the labelled facts, so only the building of the ontology is scored. facts_mixed
// is the same with two everyday words for each type, one per entity, as people talk. patterns reads the text itself.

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

// Name matching, the schema's entailments, micro-averaged scores with a bootstrap interval, and the slimmed copy
// of a result that can be committed without the benchmark text.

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

// Schema-Guided Dialogue (Rastogi et al., AAAI 2020): task-oriented dialogues with a gold slot schema per service.
// Licence: CC BY-SA 4.0. Used for slot schema induction: discovery over one service's dialogues with every
// proposal applied unreviewed, then population, and the induced classes and properties aligned to gold slots by
// their values (a slot is correct when at least half its values belong to the gold slot it maps to).

// sgd locations and licence.
const (
	sgdBase = "https://raw.githubusercontent.com/google-research-datasets/dstc8-schema-guided-dialogue/master"
	// SGDLicense is the dataset's licence.
	SGDLicense = "CC BY-SA 4.0"
)

// sgdService is one single-service dialogue file of a split.
type sgdService struct{ name, split, file string }

// sgdServices are the services of each split.
var sgdServices = map[string][]sgdService{
	"dev":  {{"Restaurants_2", "dev", "001"}},
	"test": {{"Hotels_4", "test", "001"}, {"Buses_3", "test", "004"}, {"Homes_2", "test", "007"}},
}

// SlotGold is a service's gold: per slot (in the order first seen), the values per dialogue.
type SlotGold struct {
	Slots []string
	By    map[string]map[string][]string
}

// SGDService is one service's sampled dialogues and gold.
type SGDService struct {
	Name         string
	Docs         []M
	Gold         SlotGold
	Descriptions map[string]string
}

// sgdDialogue is one dialogue of the dataset.
type sgdDialogue struct {
	DialogueID string   `json:"dialogue_id"`
	Services   []string `json:"services"`
	Turns      []struct {
		Speaker   string `json:"speaker"`
		Utterance string `json:"utterance"`
		Frames    []struct {
			Actions []struct {
				Act             string   `json:"act"`
				Slot            string   `json:"slot"`
				Values          []string `json:"values"`
				CanonicalValues []string `json:"canonical_values"`
			} `json:"actions"`
			State struct {
				SlotValues map[string][]string `json:"slot_values"`
			} `json:"state"`
		} `json:"frames"`
	} `json:"turns"`
}

// slotAcc gathers slot values in the order the slots are first seen.
type slotAcc struct {
	order []string
	by    map[string]map[string]map[string]bool
}

// add records values of a slot in a dialogue.
func (a *slotAcc) add(slot, did string, vals []string) {
	if a.by[slot] == nil {
		a.by[slot] = map[string]map[string]bool{}
		a.order = append(a.order, slot)
	}
	if a.by[slot][did] == nil {
		a.by[slot][did] = map[string]bool{}
	}
	for _, v := range vals {
		if v != "" {
			a.by[slot][did][v] = true
		}
	}
}

// gold keeps the slots with a value.
func (a *slotAcc) gold() SlotGold {
	g := SlotGold{By: map[string]map[string][]string{}}
	for _, s := range a.order {
		by := map[string][]string{}
		for d, vs := range a.by[s] {
			if len(vs) > 0 {
				by[d] = basic.SortedKeys(vs)
			}
		}
		if len(by) > 0 {
			g.Slots = append(g.Slots, s)
			g.By[s] = by
		}
	}
	return g
}

// sgdDoc is one dialogue as a transcript, with its gold slot values recorded.
func sgdDoc(d sgdDialogue, acc *slotAcc) M {
	did := "sgd-" + d.DialogueID
	var turns []any
	for _, t := range d.Turns {
		sp := "Agent"
		if t.Speaker == "USER" {
			sp = "Customer"
		}
		turns = append(turns, M{"speaker": sp, "text": t.Utterance})
		for _, fr := range t.Frames {
			for _, a := range fr.Actions {
				if a.Slot != "" && a.Slot != "intent" && a.Slot != "count" && a.Act != "REQUEST" {
					acc.add(a.Slot, did, append(append([]string{}, a.Values...), a.CanonicalValues...))
				}
			}
			for _, slot := range basic.SortedKeys(fr.State.SlotValues) {
				acc.add(slot, did, fr.State.SlotValues[slot])
			}
		}
	}
	return M{"id": did, "title": "Call " + d.DialogueID, "turns": turns}
}

// LoadSGD reads each service's sample of a split.
func LoadSGD(ctx context.Context, split string, n, seed int) ([]SGDService, error) {
	var out []SGDService
	for _, sv := range sgdServices[split] {
		var data []sgdDialogue
		url := fmt.Sprintf("%s/%s/dialogues_%s.json", sgdBase, sv.split, sv.file)
		if err := fetchJSON(ctx, fmt.Sprintf("sgd/%s_dialogues_%s.json", sv.split, sv.file), url,
			&data); err != nil {
			return nil, err
		}
		var schema []struct {
			ServiceName string `json:"service_name"`
			Slots       []struct{ Name, Description string }
		}
		if err := fetchJSON(ctx, "sgd/"+sv.split+"_schema.json", sgdBase+"/"+sv.split+"/schema.json",
			&schema); err != nil {
			return nil, err
		}
		var single []sgdDialogue
		for _, d := range data {
			if len(d.Services) == 1 && d.Services[0] == sv.name {
				single = append(single, d)
			}
		}
		acc := &slotAcc{by: map[string]map[string]map[string]bool{}}
		s := SGDService{Name: sv.name, Descriptions: map[string]string{}}
		for _, d := range StableSample(single, n, seed, func(d sgdDialogue) string { return d.DialogueID }) {
			s.Docs = append(s.Docs, sgdDoc(d, acc))
		}
		s.Gold = acc.gold()
		for _, sc := range schema {
			if sc.ServiceName == sv.name {
				for _, sl := range sc.Slots {
					s.Descriptions[sl.Name] = sl.Description
				}
			}
		}
		out = append(out, s)
	}
	return out, nil
}

// Slot is one induced slot: a discovered property (its values per dialogue) or a discovered class (its
// instances).
type Slot struct {
	Name   string                `json:"-"`
	Kind   string                `json:"kind"`
	Values map[string][][]string `json:"values"`
}

// Induced is what the pipeline induced over one service.
type Induced struct {
	Slots    []*Slot
	Ontology M
	Runs     M
}

// SlotMap is the induced slots by name.
func (in *Induced) SlotMap() M {
	out := M{}
	for _, s := range in.Slots {
		out[s.Name] = s
	}
	return out
}

// sgdWorld is one service's world with the external dialogue id of every document.
type sgdWorld struct {
	w   *pipeline.World
	ids map[string]string
}

// docOf is the dialogue id of a document.
func (s *sgdWorld) docOf(id string) string {
	if d, ok := s.ids[id]; ok {
		return d
	}
	return id
}

// Induce runs discovery, accepts everything, then population over one service's dialogues, and returns the
// induced slots with their values.
func Induce(ctx context.Context, env *pipeline.Env, be extraction.Backend, docs []M) (*Induced, error) {
	w, err := env.NewServiceWorld(ctx)
	if err != nil {
		return nil, err
	}
	sw := &sgdWorld{w: w, ids: map[string]string{}}
	var ids []string
	for _, d := range docs {
		id, err := ingestTranscript(w, d)
		if err != nil {
			return nil, err
		}
		sw.ids[id] = d["id"].(string)
		ids = append(ids, id)
	}
	disc, err := w.Discover(be, extraction.DefaultParams(), ids)
	if err != nil {
		return nil, err
	}
	if err := w.AcceptAll(disc, "benchmark:auto-accept"); err != nil {
		return nil, err
	}
	pop, err := populateIfSchema(w, be, disc, ids)
	if err != nil {
		return nil, err
	}
	o, err := w.Ontology()
	if err != nil {
		return nil, err
	}
	slots, err := sw.slots(o)
	if err != nil {
		return nil, err
	}
	return &Induced{Slots: slots, Ontology: ontologyView(o),
		Runs: M{"discovery": M{"changeset_id": disc.ChangesetID, "stats": disc.Stats}, "population": pop}}, nil
}

// populateIfSchema runs population when discovery proposed a schema. With none there is nothing to fill.
func populateIfSchema(w *pipeline.World, be extraction.Backend, disc *extraction.Result, ids []string) (M, error) {
	if disc == nil || disc.ChangesetID == "" {
		return M{"skipped": "discovery proposed no schema"}, nil
	}
	p := extraction.DefaultPopParams()
	p.AuditRate, p.AuditRateCold = 0, 0
	return w.Populate(be, p, ids)
}

// ingestTranscript ingests one dialogue.
func ingestTranscript(w *pipeline.World, d M) (string, error) {
	b, err := jsonText(d)
	if err != nil {
		return "", err
	}
	return w.Ing.Content(w.Ctx, b, "transcript_json", d["id"].(string), "", nil)
}

// slots reads the induced properties (from live facts, per cited dialogue) and classes (from mentions).
func (s *sgdWorld) slots(o *registry.Ontology) ([]*Slot, error) {
	evDoc, err := s.evidenceDocs()
	if err != nil {
		return nil, err
	}
	ents, err := entityMap(s.w)
	if err != nil {
		return nil, err
	}
	facts, err := s.w.Assertions()
	if err != nil {
		return nil, err
	}
	byName := map[string]*Slot{}
	var out []*Slot
	for _, a := range facts {
		p, vals, ok := factValues(o, a, ents)
		if !ok {
			continue
		}
		name := "property: " + classLabel(o, p.Domain) + " / " + p.Label
		sl := byName[name]
		if sl == nil {
			sl = &Slot{Name: name, Kind: "property", Values: map[string][][]string{}}
			byName[name] = sl
			out = append(out, sl)
		}
		for _, d := range evDoc[store.Str(a, "id")] {
			sl.Values[d] = append(sl.Values[d], vals)
		}
	}
	classes, err := s.classSlots(o, ents)
	return append(out, classes...), err
}

// factValues is a live, not negated fact's property and its object's names or values.
func factValues(o *registry.Ontology, a store.Row, ents map[string]store.Row) (*registry.PropertyDef, []string,
	bool) {
	st := store.Str(a, "status")
	if st == "rejected" || st == "retracted" || store.Str(a, "assertion_status") == "negated" {
		return nil, nil, false
	}
	pid := store.Str(a, "property_id")
	if r := o.Resolve(pid); r != "" {
		pid = r
	}
	p := o.Properties[pid]
	if p == nil {
		return nil, nil, false
	}
	if oid := store.Str(a, "object_id"); oid != "" {
		if e, ok := ents[oid]; ok {
			return p, names(e), true
		}
		return p, nil, true
	}
	var vals []string
	for _, x := range []any{a["value"], a["value_norm"]} {
		if filled(x) {
			vals = append(vals, basic.Show(x))
		}
	}
	return p, vals, true
}

// classLabel is a class's label, or the id when it is not a class.
func classLabel(o *registry.Ontology, id string) string {
	if c, ok := o.Classes[id]; ok {
		return c.Label
	}
	return id
}

// evidenceDocs are the dialogues each fact cites, in the order cited.
func (s *sgdWorld) evidenceDocs() (map[string][]string, error) {
	ev, err := s.w.K.Store().Rows(s.w.Ctx, knowledge.Evidence, store.Query{Where: expr.Eq("target_kind", "assertion"),
		Order: []expr.Order{expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	seen := map[[2]string]bool{}
	for _, e := range ev {
		k := [2]string{store.Str(e, "target_id"), s.docOf(store.Str(e, "doc_id"))}
		if !seen[k] {
			seen[k] = true
			out[k[0]] = append(out[k[0]], k[1])
		}
	}
	return out, nil
}

// classSlots are the classes with the entities mentioned as their instances, per dialogue.
func (s *sgdWorld) classSlots(o *registry.Ontology, ents map[string]store.Row) ([]*Slot, error) {
	men, err := s.w.K.Store().Rows(s.w.Ctx, knowledge.Mentions, store.Query{Order: []expr.Order{expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	by := map[string]map[string]map[string]bool{}
	var order []string
	for _, m := range men {
		e, ok := ents[store.Str(m, "entity_id")]
		c, isClass := o.Classes[store.Str(e, "class_id")]
		if !ok || !isClass {
			continue
		}
		if by[c.Label] == nil {
			by[c.Label] = map[string]map[string]bool{}
			order = append(order, c.Label)
		}
		d := s.docOf(store.Str(m, "doc_id"))
		if by[c.Label][d] == nil {
			by[c.Label][d] = map[string]bool{}
		}
		by[c.Label][d][store.Str(e, "name")] = true
	}
	var out []*Slot
	for _, cls := range order {
		sl := &Slot{Name: "class: " + cls, Kind: "class", Values: map[string][][]string{}}
		for d, ns := range by[cls] {
			for _, n := range basic.SortedKeys(ns) {
				sl.Values[d] = append(sl.Values[d], []string{n})
			}
		}
		out = append(out, sl)
	}
	return out, nil
}

// ontologyView is the induced ontology's active classes and properties by label.
func ontologyView(o *registry.Ontology) M {
	var classes, props []any
	for _, c := range o.ActiveClasses() {
		var parent any
		if c.Parent != nil {
			parent = classLabel(o, *c.Parent)
		}
		classes = append(classes, M{"label": c.Label, "parent": parent})
	}
	for _, p := range o.ActiveProperties("") {
		props = append(props, M{"label": p.Label, "kind": p.Kind, "domain": classLabel(o, p.Domain),
			"range": classLabel(o, p.Range)})
	}
	return M{"classes": classes, "properties": props}
}

// valueHit says whether a name is one of the gold values: exactly, or (for a property value) containing it or
// contained in it when both are at least three characters.
func valueHit(ns, gold []string, exact bool) bool {
	for _, n := range ns {
		k := NK(n)
		if k == "" {
			continue
		}
		for _, g := range gold {
			v := NK(g)
			if k == v || (!exact && len(k) >= 3 && len(v) >= 3 && (strings.Contains(v, k) || strings.Contains(k, v))) {
				return true
			}
		}
	}
	return false
}

// slotMapping is where an induced slot maps.
type slotMapping struct {
	Gold          any `json:"gold"`
	BestCandidate any `json:"best_candidate"`
	Values        int `json:"values"`
	Matched       int `json:"matched"`
}

// mapSlot maps one induced slot to the gold slot most of its values belong to.
func mapSlot(s *Slot, gold SlotGold) (slotMapping, int) {
	total := 0
	for _, vs := range s.Values {
		total += len(vs)
	}
	hits := map[string]int{}
	var first []string
	for _, d := range basic.SortedKeys(s.Values) {
		for _, ns := range s.Values[d] {
			for _, g := range gold.Slots {
				if vals, ok := gold.By[g][d]; ok && valueHit(ns, vals, s.Kind == "class") {
					if hits[g] == 0 {
						first = append(first, g)
					}
					hits[g]++
				}
			}
		}
	}
	m := slotMapping{Values: total}
	for _, g := range first {
		if hits[g] > m.Matched {
			m.BestCandidate, m.Matched = g, hits[g]
		}
	}
	if total > 0 && float64(m.Matched)/float64(total) >= 0.5 {
		m.Gold = m.BestCandidate
	}
	return m, total
}

// valueScores are value precision and recall through the mapping.
func valueScores(in *Induced, gold SlotGold, correct map[string]string) (float64, float64) {
	var found, nGold, nPred, tpPred float64
	for _, g := range gold.Slots {
		for d, vals := range gold.By[g] {
			nGold++
			found += metrics.Float(anyMapped(in, correct, g, d, vals))
		}
	}
	for _, s := range in.Slots {
		g, ok := correct[s.Name]
		if !ok {
			continue
		}
		for d, vs := range s.Values {
			for _, ns := range vs {
				nPred++
				vals, ok := gold.By[g][d]
				tpPred += metrics.Float(ok && valueHit(ns, vals, false))
			}
		}
	}
	return metrics.Div(tpPred, nPred), metrics.Div(found, nGold)
}

// anyMapped says whether a slot mapped to gold slot g has a matching value in dialogue d.
func anyMapped(in *Induced, correct map[string]string, g, d string, vals []string) bool {
	for _, s := range in.Slots {
		if correct[s.Name] != g {
			continue
		}
		for _, ns := range s.Values[d] {
			if valueHit(ns, vals, false) {
				return true
			}
		}
	}
	return false
}

// ScoreSGD scores slot schema induction: slot P, R and F1, and value P, R and F1 through the mapping. A slot seen
// fewer than minValues times is not a schema element.
func ScoreSGD(in *Induced, gold SlotGold, minValues int) M {
	mapping := M{}
	correct := map[string]string{}
	covered := map[string]bool{}
	for _, s := range in.Slots {
		m, total := mapSlot(s, gold)
		if total < minValues {
			continue
		}
		mapping[s.Name] = m
		if g, ok := m.Gold.(string); ok {
			correct[s.Name], covered[g] = g, true
		}
	}
	slot := metrics.PRF(float64(len(correct)), float64(len(mapping)), float64(len(gold.Slots)))
	r := basic.Round(metrics.Div(float64(len(covered)), float64(len(gold.Slots))), 4)
	p, _ := slot["p"].(float64)
	vp, vr := valueScores(in, gold, correct)
	var missed []string
	for _, g := range gold.Slots {
		if !covered[g] {
			missed = append(missed, g)
		}
	}
	sort.Strings(missed)
	return M{"slot": M{"p": p, "r": r, "f1": basic.Round(metrics.HMean(p, r), 4), "induced": len(mapping),
		"correct": len(correct), "gold": len(gold.Slots), "gold_covered": len(covered)},
		"value": M{"p": basic.Round(vp, 4), "r": basic.Round(vr, 4),
			"f1": basic.Round(metrics.HMean(vp, vr), 4)},
		"mapping": mapping, "gold_missed": missed}
}

// Public texts that people sorted into subjects: a tree is drafted from some of them, and others are filed under it.
// The scores say how well the subjects agree with those of the people (B-cubed F1), at the top and at the lowest level.
//
//   - encyclopedia: DBpedia Classes, the first lines of Wikipedia articles, CC0. Two of its three levels are used.
//   - newsgroups: 20 Newsgroups, posts of 1993, no licence stated, so treat it as for research only. The subject line
//     is the title, and the other headers are left out.
//   - questions: Banking77 (Casanueva et al., 2020), one-line questions to a bank, CC BY 4.0. It has one level.

const (
	// SubjectsLicense names the licences of the texts.
	SubjectsLicense = "CC0, CC BY 4.0, and none stated for 20 Newsgroups"

	encyclopediaURL = "https://huggingface.co/datasets/DeveloperOats/DBPedia_Classes/resolve/main/DBPEDIA_test.csv"
	newsgroupsURL   = "http://qwone.com/~jason/20Newsgroups/20news-bydate.tar.gz"
	questionsURL    = "https://raw.githubusercontent.com/PolyAI-LDN/task-specific-datasets/master/banking_data/" +
		"train.csv"
)

// Sorted is a text with the subjects that people gave it. Broad is empty where the texts have one level only.
type Sorted struct {
	Title, Body, Broad, Narrow string
}

// subjectSet is one set of texts, with what a person would type to have a tree of them.
type subjectSet struct {
	name string
	plan taxonomies.Plan
	load func(ctx context.Context) ([]Sorted, error)
}

// subjectSets are the sets in the order of the report.
var subjectSets = []subjectSet{
	{"encyclopedia", taxonomies.Plan{Name: "Kinds of things",
		Purpose: "What kind of thing each entry of an encyclopedia " +
			"describes", Depth: 2}, loadEncyclopedia},
	{"newsgroups", taxonomies.Plan{Name: "Discussion topics",
		Purpose: "What each post is about, to route it to the right " +
			"discussion group", Depth: 2}, loadNewsgroups},
	{"questions", taxonomies.Plan{Name: "Customer questions", Purpose: "What a customer of a bank needs help with",
		Depth: 2}, loadQuestions},
}

// SubjectTexts reads the texts of a set, encyclopedia, newsgroups or questions, in an order that a seed fixes.
func SubjectTexts(ctx context.Context, set string, seed int) ([]Sorted, error) {
	i := slices.IndexFunc(subjectSets, func(s subjectSet) bool { return s.name == set })
	if i < 0 {
		return nil, fmt.Errorf("there is no set %q", set)
	}
	all, err := subjectSets[i].load(ctx)
	r := rand.New(rand.NewPCG(uint64(seed), 1)) //nolint:gosec // it must repeat
	r.Shuffle(len(all), func(a, b int) { all[a], all[b] = all[b], all[a] })
	return all, err
}

// RunSubjects runs one set, or all without a setting. A tree is drafted from N texts, 2,000 when it is not set, and
// half as many are filed under it.
func RunSubjects(ctx context.Context, env *pipeline.Env, tools taxonomies.Tools, o Options) (M, error) {
	n := o.N
	if n <= 0 {
		n = 2000
	}
	heads, trees := M{}, M{}
	for _, set := range subjectSets {
		if o.Setting != "" && o.Setting != set.name {
			continue
		}
		all, err := SubjectTexts(ctx, set.name, o.Seed)
		if err != nil {
			return nil, err
		}
		if len(all) < n+n/2 {
			return nil, fmt.Errorf("%s has %d texts, and %d are needed", set.name, len(all), n+n/2)
		}
		head, tree, err := scoreSubjects(ctx, env, tools, set.plan, all[:n], all[n:n+n/2])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", set.name, err)
		}
		o.Log(fmt.Sprintf("%s: %v", set.name, head))
		heads[set.name], trees[set.name] = head, tree
	}
	if len(heads) == 0 {
		return nil, fmt.Errorf("there is no set %q", o.Setting)
	}
	return M{"headline": heads, "trees": trees}, nil
}

// scoreSubjects drafts a tree, files the others, and returns the scores and the names in the tree.
func scoreSubjects(ctx context.Context, env *pipeline.Env, tools taxonomies.Tools, plan taxonomies.Plan, draft,
	later []Sorted) (
	M, []string, error) {
	ts := textsOf("d", draft)
	g, err := pipeline.GrowTree(ctx, env, tools, plan, ts)
	if err != nil {
		return nil, nil, err
	}
	filer, err := taxonomies.Filers.Build(tools, env.Algorithms[taxonomies.Filers.Name()], nil)
	if err != nil {
		return nil, nil, err
	}
	if err := g.Learn(ctx, filer, ts); err != nil {
		return nil, nil, err
	}
	places, err := filer.File(ctx, g.Tree, textsOf("l", later))
	if err != nil {
		return nil, nil, err
	}
	top, low := map[string]string{}, map[string]string{}
	broad, narrow := map[string]string{}, map[string]string{}
	var order []string
	filed := 0
	for i, x := range later {
		k := strconv.Itoa(i)
		order = append(order, k)
		broad[k], narrow[k] = x.Broad, x.Narrow
		up, at, ok := g.Placed(places[i])
		if !ok {
			up, at = -i-1, -i-1
		} else {
			filed++
		}
		top[k], low[k] = strconv.Itoa(up), strconv.Itoa(at)
	}
	out := M{"narrow": metrics.BCubed(low, narrow, order)["f1"], "filed": float64(filed) / float64(len(later))}
	if later[0].Broad != "" {
		out["broad"] = metrics.BCubed(top, broad, order)["f1"]
	}
	var names []string
	for _, s := range g.Tree.Subjects {
		names = append(names, strings.Join(g.Tree.Path(s.ID), " > "))
	}
	return out, names, nil
}

// textsOf are texts as the algorithms get them, without what people said about them.
func textsOf(prefix string, xs []Sorted) []taxonomies.Text {
	out := make([]taxonomies.Text, len(xs))
	for i, x := range xs {
		out[i] = taxonomies.Text{ID: prefix + strconv.Itoa(i), Title: x.Title, Body: x.Body}
	}
	return out
}

// rowsOf reads a CSV file and leaves out its first line.
func rowsOf(ctx context.Context, name, url string) ([][]string, error) {
	raw, err := Fetch(ctx, name, url, false)
	if err != nil {
		return nil, err
	}
	rows, err := csv.NewReader(bytes.NewReader(raw)).ReadAll()
	if err != nil || len(rows) == 0 {
		return nil, errors.Join(err, fmt.Errorf("%s cannot be read", name))
	}
	return rows[1:], nil
}

// loadEncyclopedia reads DBpedia Classes.
func loadEncyclopedia(ctx context.Context) ([]Sorted, error) {
	rows, err := rowsOf(ctx, "subjects/encyclopedia.csv", encyclopediaURL)
	out := make([]Sorted, len(rows))
	for i, r := range rows {
		out[i] = Sorted{Body: r[0], Broad: r[1], Narrow: r[2]}
	}
	return out, err
}

// loadQuestions reads Banking77.
func loadQuestions(ctx context.Context) ([]Sorted, error) {
	rows, err := rowsOf(ctx, "subjects/questions.csv", questionsURL)
	out := make([]Sorted, len(rows))
	for i, r := range rows {
		out[i] = Sorted{Body: r[0], Narrow: r[1]}
	}
	return out, err
}

// loadNewsgroups reads the posts. The name of a group is its narrow subject, and the first part of that the broad one.
func loadNewsgroups(ctx context.Context) ([]Sorted, error) {
	raw, err := Fetch(ctx, "subjects/newsgroups.tar", newsgroupsURL, true)
	if err != nil {
		return nil, err
	}
	var out []Sorted
	for files := tar.NewReader(bytes.NewReader(raw)); ; {
		h, err := files.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		parts := strings.Split(h.Name, "/")
		if h.Typeflag != tar.TypeReg || len(parts) != 3 {
			continue
		}
		post, err := io.ReadAll(files)
		if err != nil {
			return nil, err
		}
		if x := postOf(parts[1], latin(post)); strings.TrimSpace(x.Body) != "" {
			out = append(out, x)
		}
	}
}

// latin reads bytes as Latin-1, where each is a letter of its own.
func latin(b []byte) string {
	out := make([]rune, len(b))
	for i, c := range b {
		out[i] = rune(c)
	}
	return string(out)
}

// postOf takes a post apart. Lines that quote another post are left out.
func postOf(group, post string) Sorted {
	head, body, _ := strings.Cut(post, "\n\n")
	x := Sorted{Broad: strings.Split(group, ".")[0], Narrow: group}
	for l := range strings.Lines(head) {
		if s, ok := strings.CutPrefix(l, "Subject:"); ok {
			x.Title = strings.TrimSpace(strings.ReplaceAll(s, "Re:", ""))
		}
	}
	lines := slices.DeleteFunc(strings.Split(body, "\n"), func(l string) bool {
		return strings.HasPrefix(l, ">") || strings.HasPrefix(l, "|") || strings.HasSuffix(l, "writes:")
	})
	x.Body = strings.Join(lines, "\n")
	return x
}

// Text2KGBench, DBpedia-WebNLG part (Mihindukulasooriya et al., ISWC 2023): ontology-driven triple extraction from
// sentences, 19 small ontologies with complete gold triples per sentence. Licence: benchmark CC BY 4.0, its WebNLG
// source CC BY-NC-SA 4.0. Scored as in the benchmark: triples compared as normalised strings, P, R and F1 per
// sentence averaged per ontology, then over ontologies, plus argument hallucination. The benchmark's ontology
// conformance is left out: only facts on its own relations are read back, so it would be 1 whatever the model said.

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
