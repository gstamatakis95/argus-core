// The agent tools outside agents call over MCP: read tools only, each answering at the (valid_at, tx_at) point it is
// called with. The names, descriptions and input schemas are a contract with the agents that call them
// (contracts/agent-tools.json).

package ask

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/tool"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/search"
)

//go:embed tools.json
var toolsJSON []byte

// Tool is one agent tool as agents see it.
type Tool = tool.Tool

// ErrNoTool marks a call to a tool that does not exist.
var ErrNoTool = tool.ErrNoTool

// Tools lists the agent tools, sorted by name.
func Tools() []Tool {
	return tool.Parse(toolsJSON)
}

// args are the arguments of a tool call.
type args map[string]any

// str reads a string argument.
func (a args) str(k string) string {
	v, _ := a[k].(string)
	return v
}

// num reads an integer argument, def when absent.
func (a args) num(k string, def int) int {
	if v, ok := a[k].(float64); ok {
		return int(v)
	}
	return def
}

// flag reads a boolean argument.
func (a args) flag(k string) bool {
	v, _ := a[k].(bool)
	return v
}

// strs reads a list of strings.
func (a args) strs(k string) []string {
	xs, _ := a[k].([]any)
	var out []string
	for _, x := range xs {
		if v, ok := x.(string); ok {
			out = append(out, v)
		}
	}
	return out
}

// clamp keeps n in [lo, hi].
func clamp(n, lo, hi int) int {
	return max(lo, min(n, hi))
}

// Call runs one tool with its JSON arguments. A tool that cannot answer as asked returns {"error": ...}.
func (a *Asker) Call(ctx context.Context, name string, raw []byte, models *commonv1.Models) (any, error) {
	var in args
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return map[string]any{"error": "the arguments are not a JSON object: " + err.Error()}, nil
		}
	}
	fn, ok := a.tools()[name]
	if !ok {
		return nil, tool.Unknown(name)
	}
	out, err := fn(ctx, in, models)
	if errors.Is(err, ErrInvalid) || errors.Is(err, search.ErrInvalid) || errors.Is(err, knowledge.ErrNotFound) {
		return map[string]any{"error": strings.TrimPrefix(Message(err), search.ErrInvalid.Error()+": ")}, nil
	}
	return out, err
}

// toolFn runs one tool.
type toolFn func(ctx context.Context, in args, models *commonv1.Models) (any, error)

// tools are the tools by name.
func (a *Asker) tools() map[string]toolFn {
	return map[string]toolFn{"ask_graph": a.askGraph, "search": a.searchTool, "search_facts": a.searchFacts,
		"neighbours": a.neighbours, "facts_as_of": a.factsAsOf, "search_entities": a.searchEntities,
		"fact_history": a.factHistory, "entity_timeline": a.entityTimeline, "what_changed": a.whatChanged,
		"facts_in_range": a.factsInRange, "diff_points": a.diffPoints}
}

// askGraph answers a question with numbered citations.
func (a *Asker) askGraph(ctx context.Context, in args, models *commonv1.Models) (any, error) {
	q := Request{Question: in.str("question"), ValidAt: in.str("valid_at"), TxAt: in.str("tx_at"), Mode: "rules",
		Models: models, Options: Options{ReviewedOnly: in.flag("reviewed_only"), MaxFacts: in.num("max_facts", 0),
			MaxPassages: in.num("max_passages", 0)}}
	if err := cmp.Or(q.Choose(in.strs("include"), true), q.Choose(in.strs("exclude"), false)); err != nil {
		return nil, err
	}
	r, err := a.Ask(ctx, q)
	if err != nil {
		return nil, err
	}
	out := toolAnswer{Answer: r.Answer, Status: r.Status, Notes: r.Notes, Citations: []toolCitation{},
		Scope: toolScope{World: r.Interpretation.Valid, Knowledge: r.Interpretation.Known}}
	for _, c := range r.Citations {
		x := toolCitation{N: c.N, Fact: c.Text, ID: c.ID, Quotes: []toolQuote{}}
		for _, q := range c.Evidence {
			x.Quotes = append(x.Quotes, toolQuote{Quote: q.Quote, Source: string(q.DocTitle)})
		}
		if c.Kind == kindSummary || c.Kind == kindInferred {
			x.Kind = c.Kind
		}
		if f := c.CitedFact; f != nil {
			x.ValidFrom, x.ValidTo, x.Review, x.Confidence = f.ValidFrom, f.ValidTo, f.Review, f.Confidence
		}
		out.Citations = append(out.Citations, x)
	}
	if r.Compare != nil {
		out.Today = loose.Text(r.Compare.Text)
	}
	return out, nil
}

// toolAnswer is an answer as an agent reads it: only what it needs to repeat the answer and its sources.
type toolAnswer struct {
	Answer    string         `json:"answer"`
	Status    string         `json:"status"`
	Scope     toolScope      `json:"scope"`
	Today     loose.Text     `json:"today"`
	Notes     []string       `json:"notes"`
	Citations []toolCitation `json:"citations"`
}

// toolScope is the point an answer was read at.
type toolScope struct {
	World     TimeScope `json:"world"`
	Knowledge TimeScope `json:"knowledge"`
}

// toolCitation is one numbered source for an agent.
type toolCitation struct {
	N          int         `json:"n"`
	Kind       string      `json:"kind,omitempty"` // what it is when it is no fact of a source
	Fact       string      `json:"fact"`
	ID         string      `json:"id"`
	ValidFrom  loose.Text  `json:"valid_from"`
	ValidTo    loose.Text  `json:"valid_to"`
	Review     string      `json:"review,omitempty"`
	Confidence float64     `json:"confidence,omitempty"`
	Quotes     []toolQuote `json:"quotes"`
}

// toolQuote is the words of a source and its title.
type toolQuote struct {
	Quote  string `json:"quote"`
	Source string `json:"source"`
}

// searchTool is hybrid search over every kind.
func (a *Asker) searchTool(ctx context.Context, in args, models *commonv1.Models) (any, error) {
	return a.B.Search(ctx, search.Request{Q: in.str("query"), Kinds: in.strs("kinds"), Mode: orStr(in.str("mode"),
		"hybrid"), Limit: clamp(in.num("limit", 10), 1, 50), BudgetTokens: in.num("budget_tokens", 0),
		When: search.When{ValidAt: in.str("valid_at"), TxAt: in.str("tx_at")}, Trace: in.flag("trace"),
		Models: models})
}

// searchFacts is hybrid search over facts, narrowed by entity, property, class or review.
func (a *Asker) searchFacts(ctx context.Context, in args, models *commonv1.Models) (any, error) {
	f := map[string]map[string]any{"entities": {}, "facts": {}, "chunks": {}, "schema": {}, "documents": {}}
	if c := in.str("class_id"); c != "" {
		f["entities"]["class_path"], f["facts"]["classes"] = c, c
	}
	var rv []string
	for x := range strings.SplitSeq(strings.ToUpper(in.str("review")), ",") {
		if x != "" {
			rv = append(rv, x)
		}
	}
	if len(rv) > 0 {
		f["entities"]["review"], f["facts"]["review"], f["schema"]["review"] = rv, rv, rv
	}
	if p := in.str("property_id"); p != "" {
		f["facts"]["property_id"] = p
	}
	if e := in.str("entity_id"); e != "" {
		f["facts"]["ends"] = e
	}
	return a.B.Search(ctx, search.Request{Q: in.str("query"), Kinds: []string{"facts"}, Mode: "hybrid",
		Limit: clamp(in.num("limit", 15), 1, 50), Filters: f, When: search.When{ValidAt: in.str("valid_at")},
		BudgetTokens: in.num("budget_tokens", 0), Trace: in.flag("trace"), Models: models})
}

// at is the context of a read at the point the call names.
func at(ctx context.Context, in args) (context.Context, error) {
	p, err := bitemporal.PointOf(in.str("valid_at"), in.str("tx_at"))
	if err != nil {
		return nil, invalid("%s", err.Error())
	}
	return store.WithView(ctx, p), nil
}

// factsAsOf lists the facts believed at tx_at that held at valid_at.
func (a *Asker) factsAsOf(ctx context.Context, in args, _ *commonv1.Models) (any, error) {
	vctx, err := at(ctx, in)
	if err != nil {
		return nil, err
	}
	sid, limit := in.str("subject_id"), clamp(in.num("limit", 30), 1, 200)
	q := search.FactQuery{Q: in.str("query"), PropertyID: in.str("property_id"), EntityID: sid, Limit: limit}
	if sid != "" {
		q.Limit = 0
	}
	items, total, err := a.B.Explorer().Facts(vctx, q)
	if err != nil {
		return nil, err
	}
	out := []any{}
	for _, f := range items {
		if sid != "" && f.SubjectID() != sid {
			continue
		}
		out = append(out, map[string]any{"id": f.ID, "subject": loose.Text(f.SubjectName()),
			"property": f.Property.Label,
			"object":   f.Says(), "confidence": f.Confidence, "review": f.Review, "valid_from": f.ValidFrom,
			"valid_to": f.ValidTo})
	}
	if sid != "" {
		total = len(out)
		out = out[:min(limit, len(out))]
	}
	return map[string]any{"total": total, "valid_at": nullable(in.str("valid_at")), "tx_at": nullable(in.str("tx_at")),
		"items": out}, nil
}

// searchEntities finds active entities by a part of their name.
func (a *Asker) searchEntities(ctx context.Context, in args, _ *commonv1.Models) (any, error) {
	vctx, err := at(ctx, in)
	if err != nil {
		return nil, err
	}
	o, err := a.B.Explorer().Registry.Schema(vctx)
	if err != nil {
		return nil, err
	}
	rows, err := a.B.K.Store().Rows(vctx, knowledge.Entities, store.Query{Where: expr.Eq("status", "active"),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	q, limit := strings.ToLower(in.str("query")), in.num("limit", 20)
	out := []any{}
	for _, e := range rows {
		if !strings.Contains(strings.ToLower(store.Str(e, "name")), q) || len(out) >= limit {
			continue
		}
		var label any
		if c, ok := o.Class(store.Str(e, "class_id")); ok {
			label = c.Label
		}
		out = append(out, map[string]any{"id": e["id"], "name": e["name"], "class": label,
			"aliases": list(store.Strings(e, "aliases"))})
	}
	return out, nil
}

// labelsNow are the labels of current belief.
func (a *Asker) labelsNow(ctx context.Context) (context.Context, *labels, error) {
	ctx = store.Live(ctx)
	o, err := a.B.Explorer().Registry.Schema(ctx)
	if err != nil {
		return nil, nil, err
	}
	l, err := newLabels(ctx, a.B.K.Store(), o)
	return ctx, l, err
}

// version is a version for an agent: its intervals, who changed it and why, and a readable label.
func (l *labels) version(v store.Row) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"vid", "kind", "id", "valid_from", "valid_to", "tx_from", "tx_to", "author_kind",
		"author",
		"reason", "prev_vid"} {
		out[k] = v[k]
	}
	d := store.Map(v, "data")
	if store.Str(v, "kind") == "assertions" {
		f := l.fact(d)
		out["label"] = f.String()
		out["fact"] = f
	} else {
		out["label"] = describe(d)
	}
	if ch, ok := v["changed"]; ok {
		out["changed"] = ch
	}
	return out
}

// describe is a short label of a version's data that is not a fact.
func describe(d map[string]any) string {
	for _, k := range []string{"name", "title", "label", "quote", "tag", "text", "id"} {
		if v := search.Text(d[k]); v != "" && d[k] != nil {
			r := []rune(v)
			return string(r[:min(140, len(r))])
		}
	}
	return ""
}

// versions writes versions for an agent.
func (l *labels) versions(vs []store.Row, limit int) []any {
	out := []any{}
	for _, v := range vs[:min(limit, len(vs))] {
		out = append(out, l.version(v))
	}
	return out
}

// factHistory is every version of one fact, oldest belief first, with the fields that changed.
func (a *Asker) factHistory(ctx context.Context, in args, _ *commonv1.Models) (any, error) {
	ctx, lab, err := a.labelsNow(ctx)
	if err != nil {
		return nil, err
	}
	vs, err := a.B.K.Store().History(ctx, "assertions", in.str("fact_id"))
	if err != nil {
		return nil, err
	}
	if len(vs) == 0 {
		return map[string]any{"error": fmt.Sprintf("No fact has the id %q. ask_graph, search_facts and facts_as_of "+
			"give the ids of facts.", in.str("fact_id"))}, nil
	}
	return map[string]any{"id": in.str("fact_id"), "versions": lab.versions(vs, len(vs))}, nil
}

// entityTimeline is one entity along valid time, as believed at tx_at.
func (a *Asker) entityTimeline(ctx context.Context, in args, _ *commonv1.Models) (any, error) {
	ctx, lab, err := a.labelsNow(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := bitemporal.NormTime(in.str("tx_at"))
	if err != nil {
		return nil, invalid("%s", err.Error())
	}
	id := in.str("entity_id")
	r := &run{a: a, ctx: ctx, tx: tx}
	lanes, err := r.lanes(ctx, lab, id)
	if err != nil {
		return nil, err
	}
	if lanes == nil {
		if vs, err := a.B.K.Store().VersionsOf(ctx, "entities", id); err != nil || len(vs) == 0 {
			return map[string]any{"error": "no such entity"}, err
		}
	}
	out := []any{}
	for _, ln := range lanes {
		bars := []any{}
		for _, b := range ln.bars {
			bars = append(bars, b)
		}
		out = append(out, map[string]any{"property_id": ln.pid, "property": ln.label, "inverse": ln.inverse,
			"bars": bars})
	}
	return map[string]any{"entity": map[string]any{"id": id, "name": nullable(lab.ent(id))}, "tx_at": nullable(tx),
		"lanes": out}, nil
}

// whatChanged lists the versions that began in a window of transaction time.
func (a *Asker) whatChanged(ctx context.Context, in args, _ *commonv1.Models) (any, error) {
	ctx, lab, err := a.labelsNow(ctx)
	if err != nil {
		return nil, err
	}
	from, err1 := bitemporal.NormTime(in.str("tx_from"))
	to, err2 := bitemporal.NormTime(in.str("tx_to"))
	if err := errors.Join(err1, err2); err != nil {
		return nil, invalid("%s", err.Error())
	}
	kind := "assertions"
	if v, ok := in["kind"]; ok {
		kind, _ = v.(string)
	}
	vs, err := a.B.K.Store().Learned(ctx, kind, from, to, in.num("limit", 100))
	if err != nil {
		return nil, err
	}
	return lab.versions(vs, len(vs)), nil
}

// factsInRange lists fact versions whose intervals overlap the windows on both axes.
func (a *Asker) factsInRange(ctx context.Context, in args, _ *commonv1.Models) (any, error) {
	ctx, lab, err := a.labelsNow(ctx)
	if err != nil {
		return nil, err
	}
	w := store.Window{Kind: "assertions", Limit: in.num("limit", 100)}
	var errs []error
	for _, f := range []struct {
		k string
		p *string
	}{{"valid_from", &w.ValidFrom}, {"valid_to", &w.ValidTo}, {"tx_from", &w.TxFrom}, {"tx_to", &w.TxTo}} {
		v, err := bitemporal.NormTime(in.str(f.k))
		*f.p, errs = v, append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, invalid("%s", err.Error())
	}
	vs, err := a.B.K.Store().Range(ctx, w)
	if err != nil {
		return nil, err
	}
	return lab.versions(vs, len(vs)), nil
}

// diffPoints is what differs between two points of the plane.
func (a *Asker) diffPoints(ctx context.Context, in args, _ *commonv1.Models) (any, error) {
	ctx, lab, err := a.labelsNow(ctx)
	if err != nil {
		return nil, err
	}
	pa, err1 := bitemporal.PointOf(in.str("from_valid"), in.str("from_tx"))
	pb, err2 := bitemporal.PointOf(in.str("to_valid"), in.str("to_tx"))
	if err := errors.Join(err1, err2); err != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	kind := orStr(in.str("kind"), "assertions")
	d, err := a.B.K.Store().DiffPoints(ctx, kind, pa, pb, true)
	if err != nil {
		return nil, err
	}
	changed := []any{}
	for _, c := range d.Changed[:min(200, len(d.Changed))] {
		label := describe(store.Map(c, "data"))
		if kind == "assertions" {
			label = lab.fact(store.Map(c, "data")).String()
		}
		changed = append(changed, map[string]any{"id": c["id"], "label": label, "fields": c["fields"],
			"by":     c["author"],
			"reason": c["reason"]})
	}
	return map[string]any{"added": lab.versions(d.Added, 200), "removed": lab.versions(d.Removed, 200),
		"changed": changed}, nil
}

// neighbours are the entities linked to one and the facts that link them, folded into one edge per (subject,
// property, object).
func (a *Asker) neighbours(ctx context.Context, in args, _ *commonv1.Models) (any, error) {
	ctx, lab, err := a.labelsNow(ctx)
	if err != nil {
		return nil, err
	}
	depth := 1
	if in.num("depth", 1) >= 2 {
		depth = 2
	}
	nodes, edges, err := a.B.K.Neighbours(ctx, in.str("entity_id"), depth, clamp(in.num("limit", 40), 2, 200))
	if err != nil {
		return nil, err
	}
	shown := map[string]bool{}
	for _, n := range nodes {
		shown[store.Str(n, "id")] = true
	}
	count := map[[3]string]int{}
	var keys [][3]string
	for _, e := range edges {
		k := [3]string{e.From, e.PropertyID, e.To}
		if count[k] == 0 {
			keys = append(keys, k)
		}
		count[k]++
	}
	sort.Slice(keys, func(i, j int) bool { return strings.Join(keys[i][:], "|") < strings.Join(keys[j][:], "|") })
	outE := []any{}
	for _, k := range keys {
		outE = append(outE, map[string]any{"subject": nullable(lab.ent(k[0])), "property": lab.prop(k[1]),
			"object": nullable(lab.ent(k[2])),
			"facts":  count[k]})
	}
	outN := []any{}
	for _, n := range nodes {
		var label any
		if c, ok := lab.o.Class(store.Str(n, "class_id")); ok {
			label = c.Label
		}
		outN = append(outN, map[string]any{"id": n["id"], "name": n["name"], "class": label})
	}
	return map[string]any{"nodes": outN, "edges": outE}, nil
}
