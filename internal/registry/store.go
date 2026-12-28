// Persistence of the ontology: the op log folds into every version, each applied op also writes a version of every
// class or property it changed, and change sets record who changed what and why.

package registry

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// Schema is the registry's Postgres schema.
const Schema = "registry"

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrations returns the registry's own migrations (apply after store.Migrations).
func Migrations() fs.FS {
	sub, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// Tables of the registry.
var (
	OpLog = &store.Table{Name: "oplog", Key: "seq", Serial: true, Unversioned: true, Columns: store.Cols(
		"seq", store.Integer, "layer", store.Text, "changeset_id", store.Text, "op", store.JSON, "inverse", store.JSON,
		"author_kind", store.Text, "author", store.Text, "version", store.Text, "created_at", store.Stamp)}
	ChangeSets = &store.Table{Name: "change_sets", Columns: store.Cols(
		"id", store.Text, "status", store.Text, "kind", store.Text, "author", store.Text, "base_version", store.Text,
		"version_after", store.Text, "rationale", store.Text, "run_id", store.Text, "stats", store.JSON,
		"created_at", store.Stamp, "decided_at", store.Stamp)}
	ChangeOps = &store.Table{Name: "change_ops", Columns: store.Cols(
		"id", store.Text, "changeset_id", store.Text, "idx", store.Integer, "op", store.JSON, "status", store.Text,
		"confidence", store.Real, "support", store.Integer, "evidence", store.JSON, "reason", store.Text,
		"note", store.Text)}
)

// Store is the registry over the bitemporal store of one scope.
type Store struct {
	St     *store.Store
	states *stateCache
}

// keptElements is how many classes and properties a process keeps in memory over all namespaces.
const keptElements = 100_000

// NewStore wraps a kit store that was opened with the registry's tables. Registries over the same Open share the
// ontologies they have read.
func NewStore(st *store.Store) *Store {
	kept := st.Shared("registry.states", func() any {
		return newStateCache(keptElements)
	})
	return &Store{St: st, states: kept.(*stateCache)}
}

// Tables lists the tables to open a kit store with. Snapshots is not among them: it is derived from the log.
func Tables() []*store.Table {
	return []*store.Table{OpLog, ChangeSets, ChangeOps}
}

// tboxLog reads the TBox op log in order.
func (s *Store) tboxLog(ctx context.Context, where expr.Expr) ([]store.Row, error) {
	return s.St.Rows(ctx, OpLog, store.Query{Where: expr.And(expr.Eq("layer", "tbox"), where),
		Order: []expr.Order{expr.Asc("seq")}})
}

// Ontology returns a version of the ontology, the latest when version is empty. Under a view it is what the log
// said at the viewed transaction time, and an element that was not valid at the viewed valid time counts as
// retired. The result is shared with other readers: Copy it before changing it.
func (s *Store) Ontology(ctx context.Context, version string) (*Ontology, error) {
	if version == "0.0.0" {
		return New(), nil
	}
	var p bitemporal.Point
	if v := store.ViewOf(ctx); v != nil {
		p = *v
	}
	vnow := p.ValidAt
	if vnow == "" {
		vnow = bitemporal.Today()
	}
	vnow = instant(vnow)
	st, err := s.stateOf(store.Live(ctx), version, p.TxAt, vnow)
	if err != nil {
		return nil, err
	}
	if p.ValidAt == "" {
		return st.o, nil
	}
	o := st.o.Copy()
	retireAt(o, p.ValidAt)
	return o, nil
}

// foldLog is the definition of a version, which every faster way to read one must agree with (snapshots_test.go):
// it replays log rows up to the last op of a version (all when empty), skipping changes in the world that
// had not happened yet at vnow. Beside an op that names its day, what clashes with it or waits for it does not count.
func foldLog(log []store.Row, version, vnow string) (*Ontology, bool, error) {
	o := New()
	vnow = instant(vnow)
	found := version == "" || version == "0.0.0"
	planned := false
	for i, r := range log {
		op := store.Map(r, "op")
		eff := str(op, "effective")
		planned = planned || eff != ""
		if eff <= vnow {
			if _, err := o.Apply(op, store.Str(r, "author_kind")); err != nil && !planned {
				return nil, false, err
			}
		}
		v, err := parseVersion(store.Str(r, "version"))
		if err != nil {
			return nil, false, err
		}
		o.Version, o.Seq = v, store.Int(r, "seq")
		if version != "" && store.Str(r, "version") == version &&
			(i+1 == len(log) || store.Str(log[i+1], "version") != version) {
			return o, true, nil
		}
	}
	return o, found, nil
}

// instant writes a time as a full instant, a date as its midnight, so that it compares right with dates and instants
// alike. What is not a time stays as it is.
func instant(v string) string {
	if c, err := bitemporal.Canon(v); err == nil {
		return c
	}
	return v
}

// retireAt marks retired every element that did not apply at a valid time, and brings back one retired later.
func retireAt(o *Ontology, at string) {
	at = instant(at)
	var els []Element
	for _, c := range o.ClassList() {
		els = append(els, c)
	}
	for _, p := range o.PropertyList() {
		els = append(els, p)
	}
	for _, el := range els {
		f := el.common()
		switch {
		case !bitemporal.Contains(basic.Deref(*f.ValidFrom), basic.Deref(*f.ValidTo), at):
			*f.Status = "deprecated"
		case *f.Status == "deprecated" && basic.Deref(*f.ValidTo) != "" && basic.Deref(*f.MergedInto) == "":
			*f.Status = "accepted"
		}
	}
}

// MaxSeq is the newest sequence number of the TBox log.
func (s *Store) MaxSeq(ctx context.Context) (int64, error) {
	got, err := s.St.Aggregate(ctx, OpLog, expr.Eq("layer", "tbox"), store.Agg{Fn: "max", Col: "seq"})
	if err != nil || len(got) == 0 {
		return 0, err
	}
	return store.Int(store.Row{"v": got[0]}, "v"), nil
}

// VersionInfo is one version of the ontology: its change set, when it was made and how many ops it has.
type VersionInfo struct {
	Version     string `json:"version"`
	ChangesetID string `json:"changeset_id"`
	CreatedAt   string `json:"created_at"`
	Ops         int    `json:"ops"`
}

// Versions lists every version in order.
func (s *Store) Versions(ctx context.Context) ([]VersionInfo, error) {
	log, err := s.St.Rows(ctx, OpLog, store.Query{Where: expr.Eq("layer", "tbox"), Order: []expr.Order{expr.Asc("seq")},
		Cols: []string{"seq", "version", "changeset_id", "created_at"}})
	if err != nil {
		return nil, err
	}
	var out []VersionInfo
	idx := map[string]int{}
	for _, r := range log {
		v := store.Str(r, "version")
		i, ok := idx[v]
		if !ok {
			i = len(out)
			idx[v] = i
			out = append(out, VersionInfo{Version: v, ChangesetID: store.Str(r, "changeset_id"),
				CreatedAt: store.Str(r, "created_at")})
		}
		out[i].Ops++
	}
	return out, nil
}

// Failed is an op that was refused and why.
type Failed struct {
	Index int
	Op    Op
	Err   string
	Code  string
}

// step is one stretch of schema change to version: the state before, after, and its effective day.
type step struct {
	before, after *Ontology
	effective     string
}

// applyRun is the state of one ApplyOps call.
type applyRun struct {
	o, before *Ontology
	applied   []Op
	failed    []Failed
	rows      []store.Row
	steps     []step
	agenda    *agenda
}

// dated returns an op with its effective date normalised, on a copy when it has one.
func dated(op Op) (Op, error) {
	if !truthy(op, "effective") {
		return op, nil
	}
	eff, err := bitemporal.NormTime(str(op, "effective"))
	if err != nil {
		return nil, err
	}
	op = cloneMap(op)
	op["effective"] = eff
	return op, nil
}

// checkNew refuses to add an element whose id cannot be part of an IRI as it is, a part of a split with the id of a
// property, and a merge of two properties that cannot be one. Only new ops are checked: what is in the log already
// stays readable, and the exports escape its ids.
func checkNew(o *Ontology, op Op) error {
	var ids []string
	switch Kind(op) {
	case "merge":
		src, dst := o.Properties[str(op, "source")], o.Properties[str(op, "target")]
		if src != nil && dst != nil && src != dst && MergeProblem(src, dst) != "" {
			return opErr("invalid", "%s and %s cannot be merged. %s", src.Label, dst.Label, MergeProblem(src, dst))
		}
	case "add_class", "add_property":
		ids = append(ids, str(op, "id"))
	case "split":
		parts, _ := op["into"].([]any)
		for _, p := range parts {
			if m, ok := p.(map[string]any); ok {
				ids = append(ids, str(m, "id"))
			}
		}
	}
	for _, id := range ids {
		if _, ok := o.Properties[id]; ok {
			return opErr("duplicate", "id %s exists", id)
		}
		if strings.ContainsFunc(id, rdf.NotInID) {
			return opErr("invalid", "id %s has a percent sign or a character that an IRI cannot have", loose.Quote(id))
		}
	}
	return nil
}

// apply applies one op unless it is refused today or clashes with what is planned.
func (r *applyRun) apply(op Op, kind string) (Op, error) {
	if err := checkNew(r.o, op); err != nil {
		return nil, err
	}
	inv, err := r.o.Apply(op, kind)
	if err != nil {
		return nil, err
	}
	if err := r.agenda.admit(op, r.applied, kind); err != nil {
		return nil, errors.Join(err, r.o.restore(inv))
	}
	r.applied = append(r.applied, op)
	return inv, nil
}

// ApplyOps applies ops to the latest ontology in order. It returns the applied ops (with effective dates
// normalised), the refused ones and the new version. Nothing is written when no op applies.
func (s *Store) ApplyOps(ctx context.Context, ops []Op, authorKind, author, changesetID string) (
	applied []Op, failed []Failed, version string, err error) {
	authorKind = handOf(ctx, authorKind)
	if err := noLocks(ctx, ops); err != nil {
		return nil, nil, "", err
	}
	err = s.exclusive(ctx, func(ctx context.Context) error {
		applied, failed, version, err = s.applyOps(ctx, ops, authorKind, author, changesetID)
		return err
	})
	return applied, failed, version, err
}

// applyOps is ApplyOps for the one writer of the scope.
func (s *Store) applyOps(ctx context.Context, ops []Op, authorKind, author, changesetID string) (
	[]Op, []Failed, string, error) {
	o, err := s.Ontology(ctx, "")
	if err != nil {
		return nil, nil, "", err
	}
	plan, err := s.agenda(ctx)
	if err != nil {
		return nil, nil, "", err
	}
	run := &applyRun{o: o.Copy(), before: o, agenda: plan}
	for i, op := range ops {
		if err := run.one(i, op, authorKind, changesetID, author); err != nil {
			return nil, nil, "", err
		}
	}
	if len(run.applied) == 0 {
		return nil, run.failed, o.VersionString(), nil
	}
	version := versionString(bump(o.Version, bumpLevel(run.applied)))
	return run.applied, run.failed, version, s.writeRun(ctx, run, version, authorKind, author)
}

// one applies one op of a run.
func (r *applyRun) one(i int, op Op, kind, changesetID, author string) error {
	op, err := dated(op)
	if err != nil {
		return err
	}
	if str(op, "effective") != "" {
		r.steps = append(r.steps, step{before: r.before, after: r.o.Copy()})
		r.before = r.o.Copy()
	}
	inv, err := r.apply(op, kind)
	if oe, ok := errors.AsType[*OpError](err); ok {
		r.failed = append(r.failed, Failed{Index: i, Op: op, Err: err.Error(), Code: oe.Code})
		return nil
	}
	if err != nil {
		return err
	}
	if eff := str(op, "effective"); eff != "" {
		r.steps = append(r.steps, step{before: r.before, after: r.o.Copy(), effective: eff})
		r.before = r.o.Copy()
	}
	r.rows = append(r.rows, store.Row{"layer": "tbox", "changeset_id": nullable(changesetID), "op": op,
		"inverse": inv, "author_kind": kind, "author": author})
	return nil
}

// writeRun appends the run's ops to the log and versions every class and property they changed, in one
// transaction at one transaction time.
func (s *Store) writeRun(ctx context.Context, run *applyRun, version, authorKind, author string) error {
	var kinds []string
	for _, a := range run.applied {
		if !slices.Contains(kinds, Kind(a)) {
			kinds = append(kinds, Kind(a))
		}
	}
	ctx = s.St.Acting(ctx, authorKind, author, strings.Join(kinds, ", "), true)
	ts := store.TxOf(ctx)
	for _, r := range run.rows {
		r["version"], r["created_at"] = version, ts
	}
	return s.St.Atomic(ctx, func(ctx context.Context) error {
		if err := s.St.InsertMany(ctx, OpLog, run.rows); err != nil {
			return err
		}
		for _, st := range append(run.steps, step{before: run.before, after: run.o}) {
			if err := s.emitSchema(ctx, st, ts); err != nil {
				return err
			}
		}
		return s.writeSnapshot(ctx, len(run.rows))
	})
}

// emitSchema writes a version of every class and property that differs between two states.
func (s *Store) emitSchema(ctx context.Context, st step, ts string) error {
	var classes, props []store.Item
	for _, c := range st.after.ClassList() {
		if b, ok := st.before.Classes[c.ID]; !ok || !reflect.DeepEqual(b, c) {
			classes = append(classes, item(c.ID, c, c.ValidFrom, c.ValidTo))
		}
	}
	for _, c := range st.before.ClassList() {
		if _, ok := st.after.Classes[c.ID]; !ok {
			classes = append(classes, store.Item{ID: c.ID})
		}
	}
	for _, p := range st.after.PropertyList() {
		if b, ok := st.before.Properties[p.ID]; !ok || !reflect.DeepEqual(b, p) {
			props = append(props, item(p.ID, p, p.ValidFrom, p.ValidTo))
		}
	}
	for _, p := range st.before.PropertyList() {
		if _, ok := st.after.Properties[p.ID]; !ok {
			props = append(props, store.Item{ID: p.ID})
		}
	}
	if err := s.St.Emit(ctx, "class", classes, ts, st.effective); err != nil {
		return err
	}
	return s.St.Emit(ctx, "property", props, ts, st.effective)
}

// item makes the version item of an element.
func item(id string, el any, from, to *string) store.Item {
	return store.Item{ID: id, Data: asMap(el), ValidFrom: basic.Deref(from), ValidTo: basic.Deref(to)}
}

// nullable maps the empty string to nil.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// cloneMap copies an op deeply through JSON.
func cloneMap(op Op) Op {
	return store.Normalize(op).(map[string]any)
}

// Result is what applying a change set returns.
type Result struct {
	ChangesetID string
	Applied     []Op
	Failed      []Failed
	Version     string
	Conflicts   []store.Row
}

// fillIDs gives new classes, properties and split parts an id.
func fillIDs(ctx context.Context, ops []Op) {
	for _, op := range ops {
		k := Kind(op)
		if _, ok := op["id"]; !ok && (k == "add_class" || k == "add_property") {
			prefix := "cls"
			if k == "add_property" {
				prefix = "prp"
			}
			op["id"] = textutil.NewIDIn(ctx, prefix)
		}
		parts, _ := op["into"].([]any)
		for _, part := range parts {
			if pm, ok := part.(map[string]any); ok {
				if _, has := pm["id"]; !has {
					pm["id"] = textutil.NewIDIn(ctx, "cls")
				}
			}
		}
	}
}

// noLocks refuses locking and unlocking by an agent.
func noLocks(ctx context.Context, ops []Op) error {
	if !access.ByAgent(ctx) {
		return nil
	}
	for _, op := range ops {
		if k := Kind(op); k == "lock" || k == "unlock" {
			return opErr("locked", "%s", access.OnlyPerson)
		}
	}
	return nil
}

// handOf is the kind of author of a change that says it is of a kind. A person's edit is an agent's when an agent makes
// the call: it locks nothing and is refused where a person locked something.
func handOf(ctx context.Context, kind string) string {
	if kind == "human" {
		return access.Hand(ctx)
	}
	return kind
}

// Change applies ops at once as one change set, the same way for a person, an agent or a seed. The change set is
// accepted when any op applied, rejected otherwise. Each op is recorded with its status.
func (s *Store) Change(ctx context.Context, ops []Op, authorKind, author, rationale string) (res *Result, err error) {
	authorKind = handOf(ctx, authorKind)
	if err := noLocks(ctx, ops); err != nil {
		return nil, err
	}
	err = s.exclusive(ctx, func(ctx context.Context) error {
		res, err = s.change(ctx, ops, authorKind, author, rationale)
		return err
	})
	return res, err
}

// change is Change for the one writer of the scope.
func (s *Store) change(ctx context.Context, ops []Op, authorKind, author, rationale string) (*Result, error) {
	base, err := s.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	fillIDs(ctx, ops)
	kind := authorKind
	cs, err := s.St.Insert(ctx, ChangeSets, store.Row{"status": "accepted", "kind": kind, "author": author,
		"base_version": base.VersionString(), "rationale": rationale, "decided_at": store.Now()})
	if err != nil {
		return nil, err
	}
	applied, failed, version, err := s.ApplyOps(ctx, ops, authorKind, author, cs)
	if err != nil {
		return nil, err
	}
	if err := s.St.InsertMany(ctx, ChangeOps, changeOpRows(cs, applied, failed)); err != nil {
		return nil, err
	}
	vals := store.Row{"version_after": nil, "status": "rejected"}
	if len(applied) > 0 {
		vals = store.Row{"version_after": version, "status": "accepted"}
	}
	if _, err := s.St.Update(ctx, ChangeSets, expr.Eq("id", cs), "", vals); err != nil {
		return nil, err
	}
	return &Result{ChangesetID: cs, Applied: applied, Failed: failed, Version: version}, nil
}

// changeOpRows records each op of a change set as it was tried, its effective date normalised: skipped with its error
// when it was refused, accepted otherwise. Every op is either in failed or, in order, in applied.
func changeOpRows(cs string, applied []Op, failed []Failed) []store.Row {
	rows := make([]store.Row, len(applied)+len(failed))
	refused := map[int]Failed{}
	for _, f := range failed {
		refused[f.Index] = f
	}
	next := 0
	for i := range rows {
		op, status, note := Op(nil), "accepted", any(nil)
		if f, ok := refused[i]; ok {
			op, status, note = f.Op, "skipped", f.Err
		} else {
			op = applied[next]
			next++
		}
		rows[i] = store.Row{"changeset_id": cs, "idx": i, "op": op, "confidence": 1.0, "support": 0,
			"evidence": []any{}, "status": status, "note": note}
	}
	return rows
}

// DryRun applies ops to a copy of the latest ontology and reports what would fail and the version it would make.
func (s *Store) DryRun(ctx context.Context, ops []Op, authorKind string) (*Result, *Ontology, error) {
	o, err := s.Ontology(ctx, "")
	if err != nil {
		return nil, nil, err
	}
	fillIDs(ctx, ops)
	authorKind = handOf(ctx, authorKind)
	plan, err := s.agenda(ctx)
	if err != nil {
		return nil, nil, err
	}
	run := &applyRun{o: o.Copy(), agenda: plan}
	res := &Result{Version: o.VersionString()}
	for i, op := range ops {
		op, err := dated(op)
		if err != nil {
			return nil, nil, err
		}
		_, err = run.apply(op, authorKind)
		var oe *OpError
		switch {
		case errors.As(err, &oe):
			res.Failed = append(res.Failed, Failed{Index: i, Op: op, Err: err.Error(), Code: oe.Code})
		case err != nil:
			return nil, nil, err
		}
	}
	if res.Applied = run.applied; len(res.Applied) > 0 {
		res.Version = versionString(bump(o.Version, bumpLevel(res.Applied)))
	}
	return res, run.o, nil
}

// RevertBy undoes a change set by applying the inverses of its ops, newest first, as a new change set. Without
// force it refuses when a later op touched the same elements, and returns those ops as conflicts. Even with force it
// refuses a change set that is already reverted, because undoing it again would only undo what came after, and an undo
// that would break the ontology in a way no edit can.
func (s *Store) RevertBy(ctx context.Context, csID, reviewer string, force bool) (res *Result, err error) {
	err = s.exclusive(ctx, func(ctx context.Context) error {
		res, err = s.revert(ctx, csID, reviewer, force)
		return err
	})
	return res, err
}

// Revert is RevertBy for a caller of its own accord. An agent does not take back what a person changed.
func (s *Store) Revert(ctx context.Context, csID, reviewer string, force bool) (*Result, error) {
	if access.ByAgent(ctx) {
		cs, err := s.St.Get(ctx, ChangeSets, csID)
		if err != nil {
			return nil, err
		}
		if k := store.Str(cs, "kind"); force || k == "human" || k == "correction" || k == "curator" {
			return nil, opErr("locked", "%s", access.Yields)
		}
	}
	return s.RevertBy(ctx, csID, reviewer, force)
}

// Removed are the ids of the classes and properties that a revert took away.
func (r *Result) Removed() []string {
	var out []string
	for _, op := range r.Applied {
		out = append(out, strList(op, "remove")...)
	}
	return out
}

// revert is RevertBy for the one writer of the scope.
func (s *Store) revert(ctx context.Context, csID, reviewer string, force bool) (*Result, error) {
	log, err := s.undoLog(ctx, csID)
	if err != nil {
		return nil, err
	}
	sets, err := s.St.Rows(ctx, ChangeSets, store.Query{Where: expr.Eq("id", csID)})
	if err != nil {
		return nil, err
	}
	if len(sets) > 0 && store.Str(sets[0], "status") == "reverted" {
		return nil, opErr("reverted", "change set %s is already reverted", csID)
	}
	later, err := s.laterTouching(ctx, log)
	if err != nil {
		return nil, err
	}
	if len(later) > 0 && !force {
		return &Result{Conflicts: later}, nil
	}
	base, err := s.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	inverse := inversesOf(log)
	if err := undoable(base, csID, inverse); err != nil {
		return nil, err
	}
	cs, err := s.St.Insert(ctx, ChangeSets, store.Row{"status": "accepted", "kind": "revert", "author": reviewer,
		"rationale": "Revert " + csID, "base_version": base.VersionString(), "decided_at": store.Now()})
	if err != nil {
		return nil, err
	}
	applied, failed, version, err := s.ApplyOps(ctx, inverse, "seed", reviewer, cs)
	if err != nil {
		return nil, err
	}
	if _, err := s.St.Update(ctx, ChangeSets, expr.Eq("id", cs), "", store.Row{"version_after": version}); err != nil {
		return nil, err
	}
	_, err = s.St.Update(ctx, ChangeSets, expr.Eq("id", csID), "", store.Row{"status": "reverted"})
	return &Result{ChangesetID: cs, Applied: applied, Failed: failed, Version: version}, err
}

// undoLog reads the log rows of a change set, each with the op that takes it back. For merges, splits and retirements
// that op is worked out again: they change classes and properties that they do not name, and an older argus changed
// fewer of them than the replay of the log does today. One that is refused today keeps what was noted.
func (s *Store) undoLog(ctx context.Context, csID string) ([]store.Row, error) {
	log, err := s.tboxLog(ctx, expr.Eq("changeset_id", csID))
	if err != nil {
		return nil, err
	}
	if len(log) == 0 {
		return nil, &KeyError{Key: fmt.Sprintf("change set %s has no applied ops", csID)}
	}
	for _, l := range log {
		op := store.Map(l, "op")
		if !slices.Contains([]string{"merge", "split", "deprecate"}, Kind(op)) {
			continue
		}
		st, err := s.stateAt(ctx, store.Int(l, "seq")-1, instant(store.Str(l, "created_at")))
		if err != nil {
			return nil, err
		}
		if inv, err := st.o.Copy().Apply(op, "seed"); err == nil {
			l["inverse"] = inv
		}
	}
	return log, nil
}

// inversesOf are the ops that take back those of some log rows, the last one first.
func inversesOf(log []store.Row) []Op {
	out := make([]Op, 0, len(log))
	for _, l := range slices.Backward(log) {
		out = append(out, store.Map(l, "inverse"))
	}
	return out
}

// undoable tries the inverse of a change set on a copy, and refuses one that does nothing or that breaks the ontology.
// The undo of an undo did nothing before the log kept what an undo replaces.
func undoable(base *Ontology, csID string, inverse []Op) error {
	if !slices.ContainsFunc(inverse, func(op Op) bool { return Kind(op) != "_noop" }) {
		return opErr("invalid", "the log does not say what change set %s replaced. Make the change again instead", csID)
	}
	trial := base.Copy()
	for _, op := range inverse {
		if _, err := trial.Apply(op, "seed"); err != nil {
			return err
		}
	}
	had := checkTBox(base)
	var broken []string
	for _, v := range checkTBox(trial) {
		if !slices.Contains(had, v) {
			broken = append(broken, v.Detail)
		}
	}
	if len(broken) == 0 {
		return nil
	}
	return opErr("conflict", "undoing this would break the ontology, because of what changed since: %s",
		strings.Join(broken, ", "))
}

// changedBy returns the ids a log row touched: what its op names or carries, and what its inverse puts back or removes,
// which includes elements that a merge, split or deprecation changed without naming them.
func changedBy(r store.Row) []string {
	return append(reached(store.Map(r, "op")), reached(store.Map(r, "inverse"))...)
}

// laterTouching returns the ops after a change set's last one that touched what it touched, or what undoing it would
// put back.
func (s *Store) laterTouching(ctx context.Context, log []store.Row) ([]store.Row, error) {
	mine := map[string]bool{}
	for _, r := range log {
		for _, i := range changedBy(r) {
			mine[i] = true
		}
	}
	rows, err := s.tboxLog(ctx, expr.Gt("seq", store.Int(log[len(log)-1], "seq")))
	if err != nil {
		return nil, err
	}
	var out []store.Row
	for _, r := range rows {
		if slices.ContainsFunc(changedBy(r), func(id string) bool { return mine[id] }) {
			out = append(out, store.Row{"seq": r["seq"], "op": r["op"]})
		}
	}
	return out, nil
}

// ChangeSetRows lists change sets, newest first.
func (s *Store) ChangeSetRows(ctx context.Context) ([]store.Row, error) {
	return s.St.Rows(ctx, ChangeSets, store.Query{Order: []expr.Order{expr.Desc("created_at")}})
}

// OpsOf returns the ops of a change set: its recorded ops, else the ops of the log.
func (s *Store) OpsOf(ctx context.Context, csID string) ([]Op, error) {
	rows, err := s.St.Rows(ctx, ChangeOps, store.Query{Where: expr.Eq("changeset_id", csID),
		Order: []expr.Order{expr.Asc("idx")}})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		if rows, err = s.tboxLog(ctx, expr.Eq("changeset_id", csID)); err != nil {
			return nil, err
		}
	}
	out := make([]Op, len(rows))
	for i, r := range rows {
		out[i] = store.Map(r, "op")
	}
	return out, nil
}
