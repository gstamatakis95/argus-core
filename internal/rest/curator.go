// The curator (review.curator with the heuristic backend's curate): a plain-language edit request becomes a draft
// change set with a diff, applied later as a person's edits.

package rest

import (
	"context"
	"net/http"
	"regexp"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/review"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// lab matches a label, quoted or not.
const lab = `['"]?([\w][\w \-]*?)['"]?`

// curateParts splits a request into commands.
var curateParts = regexp.MustCompile(`(?:;|\.\s+|\band then\b|\bthen\b)`)

// curateRules are the commands the heuristic curator understands, in order, with the op each makes.
var curateRules = []struct {
	re *regexp.Regexp
	op func(m []string) registry.Op
}{
	{regexp.MustCompile(`(?i)^rename ` + lab + ` to ` + lab + `$`),
		func(m []string) registry.Op { return registry.Op{"op": "rename", "target": m[1], "label": m[2]} }},
	{regexp.MustCompile(`(?i)^merge ` + lab + ` (?:into|with) ` + lab + `$`),
		func(m []string) registry.Op { return registry.Op{"op": "merge", "source": m[1], "target": m[2]} }},
	{regexp.MustCompile(`(?i)^split ` + lab + ` into (.+)$`), splitOp},
	{regexp.MustCompile(`(?i)^(?:move|put) ` + lab + ` under ` + lab + `$`),
		func(m []string) registry.Op { return registry.Op{"op": "set_parent", "target": m[1], "parent": m[2]} }},
	{regexp.MustCompile(`(?i)^(?:delete|remove|deprecate|drop) (?:the )?(?:class |property |relation )?` + lab + `$`),
		func(m []string) registry.Op { return registry.Op{"op": "deprecate", "target": m[1]} }},
	{regexp.MustCompile(`(?i)^add (?:a )?(?:class|type) ` + lab + `(?: under ` + lab + `)?$`), addClassOp},
	{regexp.MustCompile(`(?i)^(?:pin|lock) ` + lab + `$`),
		func(m []string) registry.Op { return registry.Op{"op": "lock", "target": m[1]} }},
	{regexp.MustCompile(`(?i)^(?:define|describe) ` + lab + ` as (.+)$`),
		func(m []string) registry.Op {
			return registry.Op{"op": "set_definition", "target": m[1], "definition": m[2]}
		}},
}

// splitParts splits the parts of a split command.
var splitParts = regexp.MustCompile(`,| and `)

// splitOp makes a split op.
func splitOp(m []string) registry.Op {
	var into []any
	for _, x := range splitParts.Split(m[2], -1) {
		if x = strings.Trim(x, ` '"`); x != "" {
			into = append(into, map[string]any{"label": x})
		}
	}
	return registry.Op{"op": "split", "source": m[1], "into": into}
}

// addClassOp makes an add_class op.
func addClassOp(m []string) registry.Op {
	var parent any
	if m[2] != "" {
		parent = m[2]
	}
	return registry.Op{"op": "add_class", "label": m[1], "parent": parent}
}

// curate parses simple edit commands, labels are resolved to ids by the caller.
func curate(message string) []registry.Op {
	var ops []registry.Op
	for _, part := range curateParts.Split(message, -1) {
		p := strings.TrimRight(strings.TrimSpace(part), ".")
		if p == "" {
			continue
		}
		for _, r := range curateRules {
			if m := r.re.FindStringSubmatch(p); m != nil {
				ops = append(ops, r.op(m))
				break
			}
		}
	}
	return ops
}

// curatorRoute answers POST /curator.
func (g *API) curatorRoute(c *call) (any, error) {
	body := struct {
		Message  string `json:"message"`
		Reviewer string `json:"reviewer"`
	}{Reviewer: "reviewer"}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	reg, err := g.d.RegistryIn(c.ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(c.ctx, "")
	if err != nil {
		return nil, err
	}
	draft, problems := resolveDraft(o, curate(body.Message))
	if len(draft) == 0 {
		if len(problems) == 0 {
			problems = []any{"no edit recognised"}
		}
		return map[string]any{"changeset_id": nil, "ops": []any{}, "problems": problems}, nil
	}
	sim, valid := o.Copy(), []registry.Op{}
	for _, op := range draft {
		if _, err := sim.Apply(op, access.Hand(c.ctx)); err != nil {
			problems = append(problems, err.Error())
			continue
		}
		valid = append(valid, op)
	}
	cs, err := reg.St.Insert(c.ctx, registry.ChangeSets, store.Row{"status": "proposed", "kind": "curator",
		"author": body.Reviewer, "base_version": o.VersionString(), "rationale": body.Message,
		"created_at": store.Now()})
	if err != nil {
		return nil, err
	}
	rows := make([]store.Row, 0, len(valid))
	for i, op := range valid {
		rows = append(rows, store.Row{"changeset_id": cs, "idx": i, "op": op, "status": "proposed", "confidence": 1.0,
			"support": 0, "evidence": []any{}})
	}
	if err := reg.St.InsertMany(c.ctx, registry.ChangeOps, rows); err != nil {
		return nil, err
	}
	return map[string]any{"changeset_id": cs, "ops": valid, "diff": registry.Diff(o, sim).JSON(),
		"problems": orAny(problems)}, nil
}

// orAny keeps a nil list as an empty one.
func orAny(xs []any) []any {
	if xs == nil {
		return []any{}
	}
	return xs
}

// curatorFields are the op fields that name an element.
var curatorFields = []string{"target", "source", "parent", "a", "b", "domain"}

// resolveDraft turns labels into ids and gives new classes an id. An op naming an unknown element is dropped.
func resolveDraft(o *registry.Ontology, ops []registry.Op) ([]registry.Op, []any) {
	var draft []registry.Op
	var problems []any
	for _, op := range ops {
		ok := true
		for _, f := range curatorFields {
			v, isStr := op[f].(string)
			if !isStr || o.Get(v) != nil {
				continue
			}
			id := findElement(o, v)
			if id == "" {
				problems = append(problems, "unknown element "+basic.Literal(v))
				ok = false
				break
			}
			op[f] = id
		}
		if !ok {
			continue
		}
		if op["op"] == "add_class" {
			op["id"] = textutil.NewID("cls")
		}
		into, _ := op["into"].([]any)
		for _, p := range into {
			if m, ok := p.(map[string]any); ok && m["id"] == nil {
				m["id"] = textutil.NewID("cls")
			}
		}
		draft = append(draft, op)
	}
	return draft, problems
}

// findElement finds a class, else a property, by label.
func findElement(o *registry.Ontology, label string) string {
	if c := o.FindClass(label); c != nil {
		return c.ID
	}
	if p := o.FindProperty(label, ""); p != nil {
		return p.ID
	}
	return ""
}

// takeDraft marks a curator's draft as accepted, so that it is applied once whoever else asks, and returns its ops. An
// unknown one is a 404, and what is not a draft waiting to be applied a 409.
func takeDraft(ctx context.Context, reg *registry.Store, id string) ([]store.Row, error) {
	cs, err := reg.St.Get(ctx, registry.ChangeSets, id)
	if err != nil {
		return nil, err
	}
	if cs == nil {
		return nil, notFoundErr(id)
	}
	if store.Str(cs, "kind") != "curator" {
		return nil, status(http.StatusConflict, "this change set is not a draft of the curator")
	}
	if s := store.Str(cs, "status"); s != "proposed" {
		return nil, status(http.StatusConflict, "this draft is already %s", s)
	}
	rows, err := reg.St.Rows(ctx, registry.ChangeOps, store.Query{Where: expr.And(expr.Eq("changeset_id", id),
		expr.Eq("status", "proposed")), Order: []expr.Order{expr.Asc("idx")}})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, status(http.StatusConflict, "this draft has nothing to apply")
	}
	n, err := reg.St.Update(ctx, registry.ChangeSets, expr.And(expr.Eq("id", id), expr.Eq("status", "proposed")), "",
		store.Row{"status": "accepted", "decided_at": store.Now()})
	if err == nil && n == 0 {
		err = status(http.StatusConflict, "somebody else is applying this draft")
	}
	return rows, err
}

// curatorApply answers POST /curator/{id}/apply: the draft's ops apply as a person's edits, all of it or nothing.
func (g *API) curatorApply(c *call) (any, error) {
	var out map[string]any
	err := g.d.Together(c.ctx, func(ctx context.Context) error {
		var err error
		out, err = g.applyDraft(ctx, c.path("id"), c.reviewer())
		return err
	})
	return out, err
}

// applyDraft applies the ops of a draft and brings the knowledge graph in line with them.
func (g *API) applyDraft(ctx context.Context, id, who string) (map[string]any, error) {
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := takeDraft(ctx, reg, id)
	if err != nil {
		return nil, err
	}
	ops := make([]registry.Op, 0, len(rows))
	for _, r := range rows {
		if err := review.MovesLater(store.Map(r, "op")); err != nil {
			return nil, err
		}
		ops = append(ops, store.Map(r, "op"))
	}
	applied, failed, version, err := reg.ApplyOps(ctx, ops, "human", who, id)
	if err != nil {
		return nil, err
	}
	bad := map[int]bool{}
	for _, f := range failed {
		bad[f.Index] = true
	}
	for i, r := range rows {
		s := map[bool]string{true: "skipped", false: "accepted"}[bad[i]]
		where := expr.Eq("id", r["id"])
		if _, err := reg.St.Update(ctx, registry.ChangeOps, where, "", store.Row{"status": s}); err != nil {
			return nil, err
		}
	}
	vals := store.Row{"status": "rejected"}
	if len(applied) > 0 {
		vals = store.Row{"version_after": version}
	}
	if _, err := reg.St.Update(ctx, registry.ChangeSets, expr.Eq("id", id), "", vals); err != nil {
		return nil, err
	}
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	mig, err := r.Migrate(ctx, applied, who)
	if err != nil {
		return nil, err
	}
	return map[string]any{"applied": len(applied), "version": version, "failed": review.Refusals(failed),
		"migration": mig}, nil
}
