// The ontology routes: the ontology with its review tags, versions, diff, every export format, direct human edits
// and pins, validation, and the change sets with their ops and reverts.

package rest

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"

	"github.com/gstamatakis95/argus-core/ports/access"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// registryRoutes registers the ontology and change set routes.
func (g *API) registryRoutes() {
	g.handle("GET /ontology", access.OntologyRead, g.getOntology)
	g.handle("GET /ontology/versions", access.OntologyRead, g.versions)
	g.handle("GET /ontology/diff", access.OntologyRead, g.diff)
	g.handle("GET /ontology/export", access.ExportRun, g.export)
	g.handle("POST /ontology/ops", access.OntologyEdit, g.undoable(g.ops))
	g.handle("POST /ontology/pin/{target}", access.OntologyEdit, g.pin)
	g.handle("GET /validate", access.OntologyRead, g.validate)
	g.handle("GET /changesets", access.OntologyRead, g.changesets)
	g.handle("GET /changesets/{id}", access.OntologyRead, g.changeset)
	g.handle("POST /changesets/{id}/revert", access.OntologyEdit, g.revert)
	g.handle("POST /changesets/{id}/decisions", access.OntologyEdit, g.decide)
}

// OntologyView is the ontology with a review tag on every class and property (ontology_view).
func (g *API) OntologyView(ctx context.Context, version string) (map[string]any, error) {
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(ctx, version)
	if err != nil {
		return nil, err
	}
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	tags, err := r.Tags(ctx)
	if err != nil {
		return nil, err
	}
	d := toMap(o.ToDict())
	for _, k := range []string{"classes", "properties"} {
		for _, el := range d[k].([]any) {
			m := el.(map[string]any)
			m["review"] = reviewOf(m, tags)
		}
	}
	return d, nil
}

// reviewOf is an element's tag, else REVIEWED for what people or the seed made.
func reviewOf(m map[string]any, tags map[string]string) string {
	if t := tags[loose.String(m["id"])]; t != "" {
		return t
	}
	if o := loose.String(m["origin"]); o == "human" || o == "seed" {
		return "REVIEWED"
	}
	return "UNREVIEWED"
}

// getOntology answers GET /ontology.
func (g *API) getOntology(c *call) (any, error) {
	return g.OntologyView(c.ctx, c.q("version", ""))
}

// versions answers GET /ontology/versions.
func (g *API) versions(c *call) (any, error) {
	reg, err := g.d.RegistryIn(c.ctx)
	if err != nil {
		return nil, err
	}
	vs, err := reg.Versions(c.ctx)
	if vs == nil {
		vs = []registry.VersionInfo{}
	}
	return vs, err
}

// diff answers GET /ontology/diff.
func (g *API) diff(c *call) (any, error) {
	reg, err := g.d.RegistryIn(c.ctx)
	if err != nil {
		return nil, err
	}
	from, ok := c.r.URL.Query()["from"]
	if !ok {
		return nil, status(http.StatusUnprocessableEntity, "from is required")
	}
	a, err := reg.Ontology(c.ctx, from[0])
	if err != nil {
		return nil, err
	}
	b, err := reg.Ontology(c.ctx, c.q("to", ""))
	if err != nil {
		return nil, err
	}
	return registry.Diff(a, b).JSON(), nil
}

// export answers GET /ontology/export.
func (g *API) export(c *call) (any, error) {
	format, version := c.q("format", "owl"), c.q("version", "")
	out, err := g.exported(c, format, version)
	if err == nil {
		attach(c, registry.Formats[format].Filename, version)
	}
	return out, err
}

// attach makes the answer a file to download. One of an older version has the version in its name.
func attach(c *call, name, version string) {
	if base, rest, ok := strings.Cut(name, "."); ok && version != "" {
		name = base + "-" + version + "." + rest
	}
	c.w.Header().Set("content-disposition", `attachment; filename="`+name+`"`)
}

// exported writes an ontology version (the latest when empty) in a format.
func (g *API) exported(c *call, format, version string) (*Raw, error) {
	reg, err := g.d.RegistryIn(c.ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(c.ctx, version)
	if err != nil {
		return nil, err
	}
	text, err := registry.Export(c.ctx, o, format, registry.ExportOptions{
		Mappings: c.q("mappings", "accepted"), Review: c.qbool("review", true), Point: store.ViewOf(c.ctx),
		Store: true, Extras: g.d.Registry.Extras})
	if refused := (registry.ErrFormat{}); errors.As(err, &refused) {
		return nil, status(http.StatusBadRequest, "%s", refused.Error())
	}
	if err != nil {
		return nil, err
	}
	return &Raw{Media: registry.Formats[format].MediaType, Body: text}, nil
}

// opsIn is the body of direct human edits.
type opsIn struct {
	Ops       []registry.Op `json:"ops"`
	Reviewer  string        `json:"reviewer"`
	Rationale string        `json:"rationale"`
}

// ops answers POST /ontology/ops.
func (g *API) ops(c *call) (any, error) {
	in := opsIn{Reviewer: "reviewer"}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	if in.Ops == nil {
		return nil, status(http.StatusUnprocessableEntity, "ops is required")
	}
	return g.HumanOps(c.ctx, in.Ops, in.Reviewer, in.Rationale)
}

// HumanOps applies direct human edits at once and migrates the knowledge graph after them (human_ops).
func (g *API) HumanOps(ctx context.Context, ops []registry.Op, reviewer, rationale string) (map[string]any,
	error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	res, err := r.HumanOps(ctx, ops, reviewer, rationale)
	if err != nil {
		return nil, err
	}
	failed, _ := res["failed"].([]any)
	var applied []registry.Op
	for _, op := range ops {
		if !failedOp(failed, op) {
			applied = append(applied, op)
		}
	}
	mig, err := g.migrate(ctx, applied, reviewer)
	if err != nil {
		return nil, err
	}
	res["migration"] = mig
	return res, nil
}

// failedOp tells whether an op is among the failed ones.
func failedOp(failed []any, op registry.Op) bool {
	for _, f := range failed {
		if m, ok := f.(map[string]any); ok && reflect.DeepEqual(m["op"], op) {
			return true
		}
	}
	return false
}

// pin answers POST /ontology/pin/{target}.
func (g *API) pin(c *call) (any, error) {
	return g.HumanOps(c.ctx, []registry.Op{{"op": "lock", "target": c.path("target")}}, c.reviewer(), "pin")
}

// validate answers GET /validate.
func (g *API) validate(c *call) (any, error) {
	reg, err := g.d.RegistryIn(c.ctx)
	if err != nil {
		return nil, err
	}
	v, err := reg.Validate(c.ctx, g.d.Registry.ABox, c.qbool("shacl", true))
	if err != nil {
		return nil, err
	}
	if v.Violations == nil {
		v.Violations = []registry.Violation{}
	}
	if v.Counts == nil {
		v.Counts = map[string]int{}
	}
	return v, nil
}

// withScope adds the tenant and namespace columns of a row.
func withScope(ctx context.Context, r store.Row) store.Row {
	s := scope.Of(ctx)
	r["tenant"], r["namespace"] = s.Tenant, s.Namespace
	return r
}

// changesets answers GET /changesets.
func (g *API) changesets(c *call) (any, error) {
	reg, err := g.d.RegistryIn(c.ctx)
	if err != nil {
		return nil, err
	}
	var where expr.Expr
	if s := c.q("status", ""); s != "" {
		where = expr.Eq("status", s)
	}
	rows, err := reg.St.Rows(c.ctx, registry.ChangeSets, store.Query{Where: where,
		Order: []expr.Order{expr.Desc("created_at")}, Limit: 200})
	if err != nil {
		return nil, err
	}
	out := make([]store.Row, 0, len(rows))
	for _, r := range rows {
		out = append(out, withScope(c.ctx, r))
	}
	return out, nil
}

// changeset answers GET /changesets/{id}.
func (g *API) changeset(c *call) (any, error) {
	reg, err := g.d.RegistryIn(c.ctx)
	if err != nil {
		return nil, err
	}
	cs, err := reg.St.Get(c.ctx, registry.ChangeSets, c.path("id"))
	if err != nil {
		return nil, err
	}
	if cs == nil {
		return nil, status(http.StatusNotFound, "no such change set")
	}
	ops, err := reg.St.Rows(c.ctx, registry.ChangeOps, store.Query{Where: expr.Eq("changeset_id", c.path("id")),
		Order: []expr.Order{expr.Asc("idx")}})
	if err != nil {
		return nil, err
	}
	list := make([]store.Row, 0, len(ops))
	for _, op := range ops {
		list = append(list, withScope(c.ctx, op))
	}
	cs = withScope(c.ctx, cs)
	cs["ops"] = list
	return cs, nil
}

// revert answers POST /changesets/{id}/revert. What a merge had moved goes back with it. All of it is refused when a
// fact or an entity still needs a class or property that would go, unless force is set.
func (g *API) revert(c *call) (any, error) {
	reg, err := g.d.RegistryIn(c.ctx)
	if err != nil {
		return nil, err
	}
	was, err := reg.Ontology(c.ctx, "")
	if err != nil {
		return nil, err
	}
	force := c.qbool("force", false)
	var res *registry.Result
	var back *migration
	outer := c.ctx
	defer func() { c.ctx = outer }()
	err = g.d.Together(outer, func(ctx context.Context) error {
		c.ctx = ctx
		var err error
		if res, err = reg.Revert(ctx, c.path("id"), c.reviewer(), force); err != nil || res.ChangesetID == "" {
			return err
		}
		if back, err = g.putBack(c, was, c.reviewer()); err != nil {
			return err
		}
		return g.d.Unused(ctx, res.Removed(), force)
	})
	if later, ok := errors.AsType[*store.MovedOn](err); ok {
		return nil, status(http.StatusConflict, "%s. Move or remove that first. With force it is left behind",
			later.Error())
	}
	if err != nil {
		return nil, err
	}
	if res.ChangesetID == "" {
		conflicts := make([]map[string]any, 0, len(res.Conflicts))
		for _, r := range res.Conflicts {
			conflicts = append(conflicts, map[string]any{"seq": r["seq"], "op": r["op"]})
		}
		return map[string]any{"reverted": false, "conflicts": conflicts}, nil
	}
	return map[string]any{"reverted": true, "changeset_id": res.ChangesetID, "version": res.Version,
		"failed": len(res.Failed), "migration": back}, nil
}
