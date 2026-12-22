// The activity log, the learned rules and the version list of the workbench. Python keeps one op log for both
// layers. Here the TBox log lives in the registry and the ABox log in knowledge, so the history merges the two by
// time, newest first.

package rest

import (
	"encoding/base64"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/internal/review"
)

// histQuery filters the history.
type histQuery struct {
	layer      string
	humansOnly bool
	before     *logPlace
	limit      int
}

// logPlace is a place in the two logs read as one. Each log numbers its own rows, so a number alone names no place.
type logPlace struct {
	at, layer string
	seq       int64
}

// placeOf is the place of a log row.
func placeOf(r store.Row) logPlace {
	return logPlace{at: store.Str(r, "created_at"), layer: store.Str(r, "layer"), seq: store.Int(r, "seq")}
}

// row is a row at the place, for logBefore.
func (p logPlace) row() store.Row {
	return store.Row{"created_at": p.at, "layer": p.layer, "seq": p.seq}
}

// String writes the place as next_before gives it.
func (p logPlace) String() string {
	return base64.RawURLEncoding.EncodeToString([]byte(p.at + "|" + p.layer + "|" + strconv.FormatInt(p.seq, 10)))
}

// readPlace reads a next_before, nil when there is none.
func readPlace(v string) (*logPlace, error) {
	if v == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(v)
	parts := strings.Split(string(raw), "|")
	if err == nil && len(parts) == 3 {
		var seq int64
		if seq, err = strconv.ParseInt(parts[2], 10, 64); err == nil {
			_, err = bitemporal.Canon(parts[0])
		}
		if err == nil {
			return &logPlace{at: parts[0], layer: parts[1], seq: seq}, nil
		}
	}
	return nil, status(http.StatusUnprocessableEntity, "before must be the next_before of an earlier page")
}

// histGroup is one folded run of log entries.
type histGroup struct {
	key     string
	out     map[string]any
	kinds   *counter
	entries []map[string]any
}

// historyRoute answers GET /ui/history.
func (g *API) historyRoute(c *call) (any, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	before, err := readPlace(c.q("before", ""))
	if err != nil {
		return nil, err
	}
	limit, err := c.qint("limit", 60)
	if err != nil {
		return nil, err
	}
	return w.history(histQuery{layer: c.q("layer", ""), humansOnly: c.qbool("humans_only", false), before: before,
		limit: min(limit, 200)})
}

// logRows reads both op logs from a place on, newest first. It is logBefore the other way round, so every row has one
// place.
func (w *wb) logRows(q histQuery) ([]store.Row, error) {
	var where []expr.Expr
	if q.humansOnly {
		where = append(where, expr.Eq("author_kind", "human"))
	}
	if q.before != nil {
		where = append(where, expr.Le("created_at", q.before.at))
	}
	var out []store.Row
	if q.layer != "abox" {
		t, err := w.regRows(registry.OpLog, expr.And(append(where, expr.Eq("layer", "tbox"))...))
		if err != nil {
			return nil, err
		}
		out = append(out, t...)
	}
	if q.layer != "tbox" {
		a, err := w.rows(knowledge.Oplog, expr.And(where...))
		if err != nil {
			return nil, err
		}
		out = append(out, a...)
	}
	sort.Slice(out, func(i, j int) bool { return logBefore(out[j], out[i]) })
	if q.before != nil {
		from := q.before.row()
		out = out[sort.Search(len(out), func(i int) bool { return logBefore(out[i], from) }):]
	}
	return out, nil
}

// history is the op log with consecutive entries of one change set or one agent run folded together.
func (w *wb) history(q histQuery) (map[string]any, error) {
	rows, err := w.logRows(q)
	if err != nil {
		return nil, err
	}
	sets, err := w.regRows(registry.ChangeSets, nil)
	if err != nil {
		return nil, err
	}
	byID := map[string]store.Row{}
	for _, cs := range sets {
		byID[store.Str(cs, "id")] = cs
	}
	groups, shown := w.fold(page(rows, 0, maxLogRows), byID, q.limit)
	if err := w.factTexts(groups); err != nil {
		return nil, err
	}
	items := make([]map[string]any, 0, len(groups))
	for _, g := range groups {
		g.out["count"], g.out["kinds"], g.out["entries"] = len(g.entries), g.kinds.dict(), g.entries
		n := 0
		for _, v := range g.kinds.n {
			n += v
		}
		g.out["count"] = n
		items = append(items, g.out)
	}
	var next any
	if shown > 0 && shown < len(rows) {
		next = placeOf(rows[shown-1]).String()
	}
	return map[string]any{"items": items, "next_before": next}, nil
}

// maxLogRows is how many log rows one page folds at most.
const maxLogRows = 2000

// fold groups log rows into at most limit groups and tells how many of the rows are in them.
func (w *wb) fold(rows []store.Row, sets map[string]store.Row, limit int) ([]*histGroup, int) {
	var groups []*histGroup
	for i, r := range rows {
		key := groupKey(r)
		var g *histGroup
		if len(groups) > 0 && groups[len(groups)-1].key == key {
			g = groups[len(groups)-1]
		} else {
			if len(groups) >= limit {
				return groups, i
			}
			g = newGroup(r, key, sets)
			groups = append(groups, g)
		}
		op := store.Map(r, "op")
		g.kinds.add(str(op["op"]))
		if len(g.entries) < 60 {
			g.entries = append(g.entries, map[string]any{"seq": r["seq"], "text": describeOp(op, w.label),
				"op": op["op"], "target": firstOf(op, "target", "id", "source"), "author_kind": r["author_kind"]})
		}
	}
	return groups, len(rows)
}

// groupKey is what folds consecutive entries together.
func groupKey(r store.Row) string {
	k := store.Str(r, "changeset_id")
	switch {
	case k != "":
	case store.Str(r, "author_kind") != "human":
		k = "agents|" + string(page([]rune(store.Str(r, "created_at")), 0, 16))
	default:
		k = "seq" + pyStr(r["seq"])
	}
	return store.Str(r, "layer") + "|" + k
}

// newGroup starts a group at a row.
func newGroup(r store.Row, key string, sets map[string]store.Row) *histGroup {
	var cs any
	if c, ok := sets[store.Str(r, "changeset_id")]; ok {
		m := map[string]any{}
		for _, k := range []string{"status", "kind", "rationale", "base_version", "version_after"} {
			m[k] = c[k]
		}
		cs = m
	}
	var version any
	if v := store.Str(r, "version"); v != "" {
		version = v
	}
	return &histGroup{key: key, kinds: &counter{}, out: map[string]any{"seq": r["seq"], "layer": r["layer"],
		"author": r["author"], "author_kind": r["author_kind"], "at": r["created_at"], "version": version,
		"changeset_id": r["changeset_id"], "changeset": cs}}
}

// factOps are the op kinds whose entries name the fact they are about.
var factOps = map[string]bool{"assert": true, "approve": true, "retract": true, "supersede": true}

// factTexts adds the fact to the entries of people's and small groups about facts.
func (w *wb) factTexts(groups []*histGroup) error {
	entries, ids := factEntries(groups)
	if len(entries) == 0 {
		return nil
	}
	return w.addFactTexts(entries, ids)
}

// factEntries are the entries about facts of people's and small groups, and the facts they name.
func factEntries(groups []*histGroup) ([]map[string]any, map[string]bool) {
	var entries []map[string]any
	ids := map[string]bool{}
	for _, g := range groups {
		total := 0
		for _, n := range g.kinds.n {
			total += n
		}
		if g.out["author_kind"] != "human" && total > 4 {
			continue
		}
		for _, e := range g.entries {
			if t := str(e["target"]); factOps[str(e["op"])] && t != "" {
				entries = append(entries, e)
				ids[t] = true
			}
		}
	}
	return entries, ids
}

// addFactTexts appends the subject, property and object of its fact to each entry.
func (w *wb) addFactTexts(entries []map[string]any, ids map[string]bool) error {
	keys := make([]string, 0, len(ids))
	for k := range ids {
		keys = append(keys, k)
	}
	rows, err := w.rows(knowledge.Assertions, expr.In("id", keys...))
	if err != nil {
		return err
	}
	facts := map[string]map[string]any{}
	for _, a := range rows {
		facts[store.Str(a, "id")] = w.fact(a, nil)
	}
	for _, e := range entries {
		f := facts[str(e["target"])]
		if f == nil || f["subject"] == nil {
			continue
		}
		s := f["subject"].(map[string]any)
		obj := f["value"]
		if o, ok := f["object"].(map[string]any); ok {
			obj = o["name"]
		}
		e["text"] = str(e["text"]) + ": " + pyStr(s["name"]) + ", " + pyStr(f["property"].(map[string]any)["label"]) +
			", " + pyStr(obj)
		e["entity"] = s["id"]
	}
	return nil
}

// ruleTexts word each rule kind.
var ruleTexts = map[string]string{
	"forbid_type":      "Never propose a class called “{label}”",
	"forbid_property":  "Never propose a property called “{label}”",
	"forbid_entity":    "Do not create an entity called “{name}”",
	"force_parent":     "“{child}” is always a kind of “{parent}”",
	"must_link":        "The name “{name}” always means “{@entity_id}”",
	"cannot_link":      "“{a}” is never the same thing as “{@b}”",
	"block_fact":       "Do not record again: {@subject}, {@property}, {@object}",
	"type_example":     "“{name}” is a {@class}",
	"predicate_status": "Under “{@property}”, the wording “{predicate}” means {status}",
	"fact_example":     "Example for “{@property}” ({verdict}): “{quote}”",
}

// rules answers GET /ui/rules: what the service learned from people, newest first.
func (g *API) rules(c *call) (any, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	rows, err := w.reviewRows(review.Rules, expr.Eq("active", true), expr.Asc("created_at"), expr.Asc("id"))
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		out = append(out, map[string]any{"id": r["id"], "kind": r["kind"], "text": w.ruleText(r), "by": r["created_by"],
			"at": r["created_at"]})
	}
	return out, nil
}

// ruleText is one rule as a sentence.
func (w *wb) ruleText(r store.Row) string {
	p, k := store.Map(r, "payload"), store.Str(r, "kind")
	if tpl, ok := ruleTexts[k]; ok {
		return fillRule(tpl, p, w.label)
	}
	if k == "rejected_op" {
		return "Do not propose again: " + strings.ReplaceAll(pyStr(firstOr(p["signature"], "")), "|", ", ")
	}
	return strings.ReplaceAll(k, "_", " ") + ": " + pyDict(p)
}

// firstOr is v, else def when v is nil.
func firstOr(v, def any) any {
	if v == nil {
		return def
	}
	return v
}

// fillRule writes a rule template: {x} is a field, {@x} the label of a field.
func fillRule(tpl string, p map[string]any, lab labeler) string {
	return placeholder.ReplaceAllStringFunc(tpl, func(m string) string {
		s := placeholder.FindStringSubmatch(m)
		if s[1] == "@" {
			return lab(p[s[2]])
		}
		return pyStr(p[s[2]])
	})
}

// pyDict writes a payload roughly as Python's repr of a dict.
func pyDict(p map[string]any) string {
	keys := make([]string, 0, len(p))
	for k := range p {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, "'"+k+"': "+pyRepr(p[k]))
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

// uiVersions answers GET /ui/versions: every version with its change set, newest first.
func (g *API) uiVersions(c *call) (any, error) {
	reg, err := g.D.Reg(c.ctx)
	if err != nil {
		return nil, err
	}
	vs, err := reg.Versions(c.ctx)
	if err != nil {
		return nil, err
	}
	sets, err := reg.St.Rows(c.ctx, registry.ChangeSets, store.Query{})
	if err != nil {
		return nil, err
	}
	byID := map[string]store.Row{}
	for _, cs := range sets {
		byID[store.Str(cs, "id")] = cs
	}
	out := make([]map[string]any, 0, len(vs))
	prev := "0.0.0"
	for _, v := range vs {
		m := map[string]any{"version": v.Version, "changeset_id": nilIfEmpty(v.ChangesetID), "created_at": v.CreatedAt,
			"ops": v.Ops, "previous": prev, "author": nil, "kind": nil, "status": nil, "rationale": nil}
		if cs, ok := byID[v.ChangesetID]; ok {
			for _, k := range []string{"author", "kind", "status", "rationale"} {
				m[k] = cs[k]
			}
		}
		prev = v.Version
		out = append([]map[string]any{m}, out...)
	}
	return out, nil
}

// nilIfEmpty is nil for an empty string.
func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
