// Extraction and consolidation by the model backend: the extraction prompt with the schema, optional valid time
// and targeted pairs or entities, gleaning passes that ask only for what the first answer missed, grounding of
// mentions and quotes in the chunk, and the global consolidation passes over the vocabulary.

package extraction

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

var (
	tString  = map[string]any{"type": "string"}
	tNumber  = map[string]any{"type": "number"}
	tBool    = map[string]any{"type": "boolean"}
	tInteger = map[string]any{"type": "integer"}
)

// tEnum is a string schema with fixed values.
func tEnum(vals ...string) map[string]any {
	return map[string]any{"type": "string", "enum": basic.Anys(vals)}
}

// tArray is an array schema.
func tArray(items map[string]any) map[string]any {
	return map[string]any{"type": "array", "items": items}
}

// objSchema is a closed object schema whose properties are all required, in sorted order.
func objSchema(props map[string]any) map[string]any {
	return map[string]any{"type": "object", "properties": props, "required": basic.Anys(basic.SortedKeys(props)),
		"additionalProperties": false}
}

// extractSchema is the answer schema of the extraction step, with the valid-time fields when asked.
func extractSchema(timed bool) map[string]any {
	fact := map[string]any{"subject": tString, "subject_type": tString, "predicate": tString, "object": tString,
		"object_type": tString, "value": tString,
		"datatype": tEnum("", "string", "integer", "number", "money", "date", "boolean"),
		"status":   tEnum(knowledge.Stances...), "quote": tString, "sentence": tString, "speaker": tString,
		"confidence": tNumber}
	if timed {
		fact["valid_from"], fact["valid_to"], fact["time_phrase"] = tString, tString, tString
	}
	return objSchema(map[string]any{
		"mentions": tArray(objSchema(map[string]any{"text": tString, "type": tString})),
		"facts":    tArray(objSchema(fact)),
		"hints": tArray(objSchema(map[string]any{"kind": tEnum("subclass", "synonym", "definition"), "a": tString,
			"b": tString, "quote": tString}))})
}

// Prepare reads the document's title, date, head and targets (with what the rules need, for a fallback).
func (b *Model) Prepare(ctx context.Context, chunks []Chunk) map[string]any {
	out := b.h.Prepare(ctx, chunks)
	out["title"], out["date"], out["head"] = "", "", ""
	if len(chunks) == 0 {
		return out
	}
	meta := chunks[0].DocMeta
	out["title"], out["date"] = gstr(meta, "title"), gstr(meta, "date")
	out["head"] = sl(chunks[0].Text, 0, 400)
	out["focus_entities"], out["focus_pairs"] = meta["focus_entities"], meta["focus_pairs"]
	return out
}

// renderSchema writes the slice of the ontology shown to the extractor. With brief the properties are only named.
func renderSchema(s *SchemaView, brief bool) []string {
	lines := []string{"", "Classes:"}
	for _, c := range s.Classes {
		var extra []string
		if len(c.Aliases) > 0 {
			extra = append(extra, "also: "+strings.Join(c.Aliases, ", "))
		}
		if c.Parent != "" {
			extra = append(extra, "kind of "+c.Parent)
		}
		if len(c.Examples) > 0 {
			extra = append(extra, "e.g. "+strings.Join(c.Examples[:min(3, len(c.Examples))], ", "))
		}
		line := "- " + c.Label + ": " + c.Definition
		if len(extra) > 0 {
			line += " (" + strings.Join(extra, "; ") + ")"
		}
		lines = append(lines, line)
	}
	lines = append(lines, "Properties:")
	line := propLine
	if brief {
		line = briefLine
	}
	for _, p := range s.Properties {
		lines = append(lines, line(p))
	}
	if len(s.Classes) == 0 && len(s.Properties) == 0 {
		lines = []string{"", "The ontology is empty so far."}
	}
	return lines
}

// propLine writes one property of the schema.
func propLine(p SchemaProperty) string {
	var al, inv []string
	for _, a := range p.Aliases {
		if strings.HasPrefix(a, "~") {
			inv = append(inv, a[1:])
		} else {
			al = append(al, a)
		}
	}
	enum := ""
	if len(p.EnumValues) > 0 {
		enum = "; one of " + loose.QuoteList(p.EnumValues)
	}
	line := "- " + p.Label + " (" + p.Domain + " -> " + p.Range + enum + "): " + p.Definition
	if len(al) > 0 {
		line += " Also worded: " + strings.Join(al, ", ") + "."
	}
	if len(inv) > 0 {
		line += " Inverse wordings (swap subject and object): " + strings.Join(inv, ", ") + "."
	}
	return line
}

// schemaText is the schema part of the extraction prompt.
func schemaText(s *SchemaView, brief bool) string {
	lines := renderSchema(s, brief)
	if len(s.TypeLexicon) > 0 {
		lex := s.TypeLexicon[:min(60, len(s.TypeLexicon))]
		lines = append(lines, "Type words seen so far: "+strings.Join(lex, ", "))
	}
	if len(s.Forbidden) > 0 {
		lines = append(lines, prompts.Fill("extraction/rejected_types", "names", strings.Join(s.Forbidden, ", ")))
	}
	if len(s.ForbiddenProperties) > 0 {
		lines = append(lines, prompts.Fill("extraction/rejected_predicates", "names",
			strings.Join(s.ForbiddenProperties, ", ")))
	}
	if len(s.Examples) > 0 {
		var es []string
		for _, e := range s.Examples[max(0, len(s.Examples)-12):] {
			es = append(es, "- "+promptJSON(e))
		}
		lines = append(lines, prompts.Fill("extraction/corrections", "corrections", strings.Join(es, "\n")))
	}
	return strings.Join(lines, "\n")
}

// extractPrompts are the system and user prompts of one chunk's extraction.
func (b *Model) extractPrompts(ctx context.Context, ch Chunk, s *SchemaView, docCtx map[string]any) (string, string) {
	date := gstr(docCtx, "date")
	if date == "" {
		date = "unknown"
	}
	focus := ""
	if pairs := anyPairs(docCtx["focus_pairs"]); len(pairs) > 0 {
		var ls []string
		for _, p := range pairs {
			ls = append(ls, "- "+promptJSON(p[0])+" -> "+promptJSON(p[1]))
		}
		focus = "\n" + prompts.Fill("extraction/pairs", "pairs", strings.Join(ls, "\n"))
	} else if es, _ := docCtx["focus_entities"].([]any); len(es) > 0 {
		focus = "\n" + prompts.Fill("extraction/entities", "entities", promptJSON(es))
	}
	if days := spokenDays(ch.Text, date); days != "" {
		focus = "\n" + prompts.Fill("extraction/days", "days", days) + focus
	}
	if ch.TableHeader != "" {
		focus = "\n" + prompts.Fill("extraction/table", "header", ch.TableHeader) + focus
	}
	focus += b.shortlistPart(ctx, ch, s)
	user := prompts.Fill("extraction/extract_message", "title", gstr(docCtx, "title"), "source", ch.SourceType,
		"date", date, "text", ch.Text, "focus", focus)
	return extractSystem(ctx, s, b.cfg.ValidTime, b.short(s)), b.solvedPart(ctx, ch, s) + user
}

// spokenDays are the times that a text counts from its date, each with its days, empty without any.
func spokenDays(text, date string) string {
	var out []string
	for _, x := range knowledge.SpokenDays(text, date) {
		out = append(out, fmt.Sprintf("%q is %s", x.Phrase, x.Days))
	}
	return strings.Join(out, ", ")
}

// anyPairs reads a list of name pairs.
func anyPairs(v any) [][2]any {
	var out [][2]any
	switch xs := v.(type) {
	case []any:
		for _, x := range xs {
			if p, ok := x.([]any); ok && len(p) >= 2 {
				out = append(out, [2]any{p[0], p[1]})
			}
		}
	case [][2]string:
		for _, p := range xs {
			out = append(out, [2]any{p[0], p[1]})
		}
	}
	return out
}

// tailOf is what a fact of an answer says about its subject: the object, else the value.
func tailOf(f map[string]any) string {
	if o := gstr(f, "object"); o != "" {
		return o
	}
	return gstr(f, "value")
}

// factKeyOf identifies a fact of an answer for gleaning.
func factKeyOf(f map[string]any) [3]string {
	return [3]string{strings.ToLower(gstr(f, "subject")), strings.ToLower(gstr(f, "predicate")),
		strings.ToLower(tailOf(f))}
}

// Extract reads one chunk. A gleaning pass shows the first answer and asks only for what it missed.
func (b *Model) Extract(ctx context.Context, ch Chunk, s *SchemaView, docCtx map[string]any) (*Extraction, error) {
	if !settings.LLMOn(ctx, "extract") {
		return b.h.Extract(ctx, ch, s, docCtx)
	}
	system, user := b.extractPrompts(ctx, ch, s, docCtx)
	asked, err := b.questionsPart(ctx, ch, docCtx)
	if err != nil {
		return nil, err
	}
	user += asked
	schema := extractSchema(b.cfg.ValidTime)
	data, err := b.call(ctx, "extract", system, user, 0, schema)
	if err != nil {
		return nil, err
	}
	for i := 0; data != nil && i < b.cfg.Gleanings; i++ {
		more, err := b.glean(ctx, system, user, schema, data)
		if err != nil {
			return nil, err
		}
		if more == nil {
			break
		}
		data = more
	}
	out := &Extraction{}
	if data == nil {
		out.Failed = true
		return out, nil
	}
	b.mentions(ch, data, out)
	b.facts(ch, data, out)
	for _, h := range glist(data, "hints") {
		q := strings.TrimSpace(gstr(h, "quote"))
		pos := 0
		if q != "" {
			pos = max(0, find(ch.Text, q, 0))
		}
		if gstr(h, "a") != "" && gstr(h, "b") != "" {
			out.Hints = append(out.Hints, TypeHint{Kind: gstr(h, "kind"), A: gstr(h, "a"), B: gstr(h, "b"), Quote: q,
				Start: pos, End: pos + utf8.RuneCountInString(q)})
		}
	}
	return out, nil
}

// glean asks for the facts the answer so far missed, nil when it found nothing new.
func (b *Model) glean(ctx context.Context, system, user string, schema, data map[string]any) (map[string]any,
	error) {
	var found []string
	have := map[[3]string]bool{}
	for _, f := range glist(data, "facts") {
		found = append(found, "- ("+gstr(f, "subject")+") -["+gstr(f, "predicate")+"]-> ("+tailOf(f)+")")
		have[factKeyOf(f)] = true
	}
	listing := strings.Join(found, "\n")
	if listing == "" {
		listing = "(none)"
	}
	more, err := b.call(ctx, "extract", system, user+"\n\n"+prompts.Fill("extraction/again", "found", listing), 0,
		schema)
	if err != nil {
		return nil, err
	}
	var fresh []any
	for _, f := range glist(more, "facts") {
		if !have[factKeyOf(f)] {
			fresh = append(fresh, f)
		}
	}
	if len(fresh) == 0 {
		return nil, nil
	}
	join := func(k string, extra []any) []any {
		a, _ := data[k].([]any)
		return append(append([]any(nil), a...), extra...)
	}
	mm, _ := more["mentions"].([]any)
	hh, _ := more["hints"].([]any)
	return map[string]any{"mentions": join("mentions", mm), "facts": join("facts", fresh),
		"hints": join("hints", hh)}, nil
}

// mentions grounds every mention of the answer at each place the chunk names it.
func (b *Model) mentions(ch Chunk, data map[string]any, out *Extraction) {
	seen := map[[2]int]bool{}
	for _, m := range glist(data, "mentions") {
		name := strings.TrimSpace(gstr(m, "text"))
		if name == "" {
			continue
		}
		n := utf8.RuneCountInString(name)
		for at := find(ch.Text, name, 0); at >= 0; at = find(ch.Text, name, at+n) {
			if !seen[[2]int{at, at + n}] {
				seen[[2]int{at, at + n}] = true
				out.Mentions = append(out.Mentions, Mention{Text: name, Start: at, End: at + n,
					TypeLabel: strings.ToLower(gstr(m, "type"))})
			}
		}
	}
}

// facts reads the facts of the answer whose quote is in the chunk, and counts the others.
func (b *Model) facts(ch Chunk, data map[string]any, out *Extraction) {
	for _, f := range glist(data, "facts") {
		start, end, ok := findQuote(ch.Text, gstr(f, "quote"))
		if !ok {
			out.Dropped++
			continue
		}
		if rf := b.rawFact(ch, f, start, end); rf != nil {
			out.Facts = append(out.Facts, rf)
		}
	}
}

// rawFact reads one fact of the answer whose quote is at [start, end) of the chunk, nil when it says nothing or its
// status is none that exists.
func (b *Model) rawFact(ch Chunk, f map[string]any, start, end int) *RawFact {
	if gstr(f, "subject") == "" || gstr(f, "predicate") == "" {
		return nil
	}
	obj, val := strings.TrimSpace(gstr(f, "object")), strings.TrimSpace(gstr(f, "value"))
	if obj == "" && val == "" {
		return nil
	}
	status := cmp.Or(strings.ToLower(strings.TrimSpace(gstr(f, "status"))), "asserted")
	if !slices.Contains(knowledge.Stances, status) {
		b.failed("extract", "unknown_status")
		return nil
	}
	rf := &RawFact{Subject: strings.TrimSpace(gstr(f, "subject")),
		SubjectType: strings.ToLower(gstr(f, "subject_type")),
		Predicate:   strings.ToLower(strings.TrimSpace(gstr(f, "predicate"))),
		ObjectType:  strings.ToLower(gstr(f, "object_type")),
		Status:      status, Quote: sl(ch.Text, start, end), Start: start, End: end, Speaker: gstr(f, "speaker"),
		Sentence:   strings.TrimSpace(gstr(f, "sentence")),
		Confidence: max(0, min(1, loose.Number(f, "confidence", 0.8)))}
	if obj != "" {
		rf.Object, rf.HasObject = obj, true
	} else {
		rf.Value, rf.HasValue, rf.Datatype = val, true, gstr(f, "datatype")
	}
	if b.cfg.ValidTime {
		b.validTime(rf, f, ch.Text, val)
	}
	return rf
}

// validTime keeps the valid interval the model read only when it is well formed and grounded: both days parse,
// from is before to, the phrase it cites is in the text and is not the fact's own value. Anything else is
// dropped (and counted), and the rule-based reader gets its turn downstream.
func (b *Model) validTime(rf *RawFact, f map[string]any, text, value string) {
	vf, vt, phrase := strings.TrimSpace(gstr(f, "valid_from")), strings.TrimSpace(gstr(f, "valid_to")),
		strings.TrimSpace(gstr(f, "time_phrase"))
	if vf == "" && vt == "" {
		rf.TimeRead = "none"
		return
	}
	why := ""
	switch {
	case !isDay(vf) || !isDay(vt):
		why = "bad_date"
	case vf != "" && vt != "" && vf >= vt:
		why = "empty_interval"
	case phrase == "" || !strings.Contains(textutil.NormText(text), textutil.NormText(phrase)):
		why = "no_phrase"
	case value != "" && strings.Contains(textutil.NormText(value), textutil.NormText(phrase)):
		why = "phrase_is_value"
	}
	b.st.mu.Lock()
	defer b.st.mu.Unlock()
	if why != "" {
		b.st.timeStats[why]++
		rf.TimeRead = "dropped"
		return
	}
	b.st.timeStats["kept"]++
	rf.ValidFrom, rf.ValidTo, rf.TimePhrase, rf.TimeRead = vf, vt, phrase, "read"
}

// isDay tells whether a model gave a day of the calendar, or none.
func isDay(s string) bool {
	_, err := time.Parse(time.DateOnly, s)
	return s == "" || err == nil
}

// CanonTypes is one global pass over every type word: label to canonical label, kind and parent.
func (b *Model) CanonTypes(ctx context.Context, types []TypeWord, sample int) (map[string]TypeCanon, error) {
	if !settings.LLMOn(ctx, "canon_types") {
		return nil, nil
	}
	lines := make([]string, len(types))
	for i, t := range types {
		lines[i] = fmt.Sprintf("T%d | %s | %d entities | e.g. %s", i, t.Label, t.N,
			strings.Join(t.Examples[:min(4, len(t.Examples))], ", "))
	}
	data, err := b.call(ctx, "canon_types", stepPrompt(ctx, "canon_types").System,
		prompts.Fill("extraction/canon_types_message", "words", strings.Join(lines, "\n")), sample,
		objSchema(map[string]any{"types": tArray(objSchema(map[string]any{"id": tInteger,
			"kind": tEnum("class", "value", "drop"), "canonical": tString, "parent": tString}))}))
	if err != nil {
		return nil, err
	}
	out := map[string]TypeCanon{}
	for _, t := range glist(data, "types") {
		id := int(loose.Number(t, "id", -1))
		if id < 0 || id >= len(types) {
			continue
		}
		lab := types[id].Label
		c := strings.ToLower(strings.TrimSpace(cmp.Or(gstr(t, "canonical"), lab)))
		out[lab] = TypeCanon{Canonical: c, Kind: gstr(t, "kind"),
			Parent: strings.ToLower(strings.TrimSpace(gstr(t, "parent")))}
	}
	return out, nil
}

// CanonPredicates is one global pass over every predicate wording per type signature: key to canonical wording,
// whether it reads backwards and whether it is single valued.
func (b *Model) CanonPredicates(ctx context.Context, preds []PredWording, sample int) (map[string]PredCanon, error) {
	if !settings.LLMOn(ctx, "canon_preds") {
		return nil, nil
	}
	lines := make([]string, len(preds))
	for i, p := range preds {
		st, ot := p.SubjectType, p.ObjectType
		if st == "" {
			st = "?"
		}
		if ot == "" {
			ot = "?"
		}
		lines[i] = fmt.Sprintf("P%d | %s | %s -> %s | %d facts | e.g. %s", i, p.Label, st, ot, p.N,
			sl(p.Example, 0, 160))
	}
	data, err := b.call(ctx, "canon_preds", stepPrompt(ctx, "canon_preds").System,
		prompts.Fill("extraction/canon_preds_message", "predicates", strings.Join(lines, "\n")), sample,
		objSchema(map[string]any{"predicates": tArray(objSchema(map[string]any{"id": tInteger, "canonical": tString,
			"inverse": tBool, "single_valued": tBool}))}))
	if err != nil {
		return nil, err
	}
	out := map[string]PredCanon{}
	for _, q := range glist(data, "predicates") {
		id := int(loose.Number(q, "id", -1))
		c := strings.ToLower(strings.TrimSpace(gstr(q, "canonical")))
		if id < 0 || id >= len(preds) || c == "" {
			continue
		}
		inv, _ := q["inverse"].(bool)
		one, _ := q["single_valued"].(bool)
		out[preds[id].Key] = PredCanon{Canonical: c, Inverse: inv, SingleValued: one}
	}
	return out, nil
}

// ProposeParents is the taxonomy step on a bare list of type names: each type's direct parents among the others. A list
// that is longer than a block is arranged block by block.
func (b *Model) ProposeParents(ctx context.Context, types []string, sample int) (map[string][]string, error) {
	if !settings.LLMOn(ctx, "taxonomy") {
		return map[string][]string{}, nil
	}
	if b.cfg.TreeBlock > 0 && len(types) > b.cfg.TreeBlock {
		return b.inBlocks(ctx, types, sample)
	}
	return b.arrange(ctx, types, sample)
}

// arrange has the model arrange a list of types that it sees at once.
func (b *Model) arrange(ctx context.Context, types []string, sample int) (map[string][]string, error) {
	lines := make([]string, len(types))
	for i, t := range types {
		lines[i] = fmt.Sprintf("T%d | %s", i, t)
	}
	data, err := b.call(ctx, "taxonomy", stepPrompt(ctx, "taxonomy").System,
		prompts.Fill("extraction/taxonomy_message", "types", strings.Join(lines, "\n")), sample,
		parentsSchema())
	if err != nil {
		return nil, err
	}
	return parentsIn(data, types), nil
}

// parentsSchema is the answer schema of the taxonomy step.
func parentsSchema() map[string]any {
	return objSchema(map[string]any{"types": tArray(objSchema(map[string]any{"id": tInteger,
		"parents": tArray(tInteger)}))})
}

// parentsIn reads the parents of an answer, whose ids are places in a list of types.
func parentsIn(data map[string]any, types []string) map[string][]string {
	out := map[string][]string{}
	for _, t := range glist(data, "types") {
		id := int(loose.Number(t, "id", -1))
		if id < 0 || id >= len(types) {
			continue
		}
		var ps []string
		xs, _ := t["parents"].([]any)
		for _, x := range xs {
			if p := int(loose.Number(map[string]any{"p": x}, "p", -1)); p >= 0 && p < len(types) && p != id {
				ps = append(ps, types[p])
			}
		}
		if len(ps) > 0 {
			out[types[id]] = ps
		}
	}
	return out
}

// Curate turns an ontology edit request into operations that refer to elements by label.
func (b *Model) Curate(ctx context.Context, message string, classes, props []map[string]any) ([]map[string]any,
	error) {
	if !settings.LLMOn(ctx, "curate") {
		return nil, nil
	}
	cl, pr := curateLists(classes, props)
	data, err := b.call(ctx, "curate", stepPrompt(ctx, "curate").System,
		prompts.Fill("extraction/curate_message", "classes", loose.QuoteList(cl), "properties", loose.QuoteList(pr),
			"request", message), 0, curateSchema())
	if err != nil {
		return nil, err
	}
	var ops []map[string]any
	for _, o := range glist(data, "ops") {
		ops = append(ops, curateOp(o))
	}
	return ops, nil
}

// curateLists describes the live classes (with their parents) and properties for the curate prompt.
func curateLists(classes, props []map[string]any) ([]string, []string) {
	ids := map[string]string{}
	for _, c := range classes {
		ids[gstr(c, "id")] = gstr(c, "label")
	}
	var cl, pr []string
	for _, c := range classes {
		if gstr(c, "status") != "deprecated" {
			par, ok := ids[gstr(c, "parent")]
			if !ok {
				par = "none"
			}
			cl = append(cl, gstr(c, "label")+" (parent: "+par+")")
		}
	}
	for _, p := range props {
		if gstr(p, "status") != "deprecated" {
			pr = append(pr, gstr(p, "label"))
		}
	}
	return cl, pr
}

// curateOp drops an answered op's empty fields and turns a split's labels into new classes.
func curateOp(o map[string]any) map[string]any {
	op := map[string]any{}
	for k, v := range o {
		if s, ok := v.(string); ok && s == "" {
			continue
		}
		if xs, ok := v.([]any); ok && len(xs) == 0 {
			continue
		}
		if v != nil {
			op[k] = v
		}
	}
	if op["op"] == "split" {
		var into []any
		xs, _ := o["into"].([]any)
		for _, x := range xs {
			into = append(into, map[string]any{"label": x})
		}
		op["into"] = into
	}
	return op
}

// curateSchema is the answer schema of the curate step.
func curateSchema() map[string]any {
	return objSchema(map[string]any{"ops": tArray(objSchema(map[string]any{
		"op": tEnum("rename", "merge", "split", "set_parent", "deprecate", "add_class", "lock", "set_definition",
			"add_alias"),
		"target": tString, "source": tString, "label": tString, "parent": tString, "definition": tString,
		"alias": tString, "into": tArray(tString)}))})
}
