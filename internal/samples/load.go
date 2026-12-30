// Loading a sample: its documents are replayed day by day, each recorded as known from the morning after, so that the
// namespace has a past to go back to.

package samples

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/service"
	"github.com/gstamatakis95/argus-knowledge-base/internal/alerts"
	"github.com/gstamatakis95/argus-knowledge-base/internal/align"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answertests"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/livedocs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/reasoner"
	"github.com/gstamatakis95/argus-knowledge-base/internal/records"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules"
	"github.com/gstamatakis95/argus-knowledge-base/internal/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies"
)

// Author is who the replay writes as.
const Author = "sample"

// Loader fills a namespace with a sample through the domains.
type Loader struct {
	Settings   *settings.Service
	Registry   *store.Store
	Ingest     *ingest.Ingest
	Knowledge  *knowledge.Knowledge
	Extraction *extraction.Service
	Alerts     *alerts.Alerts
	Aligner    *align.Aligner
	Docs       docs.Reader
	Review     *review.Review
	Access     *service.Service
	Records    *records.Service
	Clusters   *clusters.Service
	Taxonomies *taxonomies.Service
	LiveDocs   *livedocs.Service
	Reasoner   *reasoner.Service
	Rules      *rules.Rules
	Tests      *answertests.Service
}

// replay is one loading: the domains bound to the namespace, and who asked.
type replay struct {
	*Loader
	s    *Sample
	sc   scope.Scope
	docs map[string]string // the source of each document
	by   string
	last time.Time
	reg  *registry.Store
	in   *ingest.Ingest
	k    *knowledge.Knowledge
	al   *alerts.Alerts
}

// Load fills an empty scope with a sample. Models stay off in the namespace until a person turns them on in its
// settings. by gets the sample's alerts.
func (l *Loader) Load(ctx context.Context, sc scope.Scope, id, by string) error {
	s := Find(id)
	if s == nil {
		return fmt.Errorf("there is no sample %q", id)
	}
	off := true
	quiet := &settingsv1.Settings{Llm: &settingsv1.LLM{Off: &off}, Guidance: s.Guidance.New()}
	if _, err := l.Settings.Store.Save(ctx, sc, quiet, true, &commonv1.Author{
		Kind: commonv1.AuthorKind_AUTHOR_KIND_IMPORT, Id: Author}); err != nil {
		return err
	}
	l.Settings.Resolver.Forget(sc)
	ctx = kset.WithOverrides(scope.With(ctx, sc), quiet)
	r, err := l.bind(ctx, sc)
	if err != nil {
		return err
	}
	r.s, r.by = s, by
	if err := r.run(ctx); err != nil {
		return fmt.Errorf("sample %s: %w", id, err)
	}
	if err := r.setUp(ctx); err != nil {
		return fmt.Errorf("sample %s: %w", id, err)
	}
	return nil
}

// bind binds the domains to a scope.
func (l *Loader) bind(ctx context.Context, sc scope.Scope) (*replay, error) {
	r := &replay{Loader: l, sc: sc, docs: map[string]string{}}
	st, err := l.Registry.For(ctx, sc)
	if err != nil {
		return nil, err
	}
	r.reg = registry.NewStore(st)
	if r.in, err = l.Ingest.For(ctx, sc); err != nil {
		return nil, err
	}
	if r.k, err = l.Knowledge.For(ctx, sc); err != nil {
		return nil, err
	}
	r.al, err = l.Alerts.For(ctx, sc)
	return r, err
}

// event is something that happens on a day.
type event struct {
	day time.Time
	do  func(ctx context.Context) error
}

// run replays the sample.
func (r *replay) run(ctx context.Context) error {
	events := []event{{r.s.Watches.Day, r.watch}}
	for _, x := range r.s.Sources {
		events = append(events, event{x.Known, func(ctx context.Context) error { return r.read(ctx, x) }})
	}
	slices.SortStableFunc(events, func(a, b event) int { return a.day.Compare(b.day) })
	if err := r.ontology(r.known(ctx, events[0].day.AddDate(0, 0, -1))); err != nil {
		return err
	}
	for _, e := range events {
		if err := e.do(r.known(ctx, e.day)); err != nil {
			return err
		}
	}
	return r.news(ctx)
}

// known is a context whose writes are recorded on the morning after a day, and later than any write before it.
func (r *replay) known(ctx context.Context, day time.Time) context.Context {
	at := day.AddDate(0, 0, 1).Add(9 * time.Hour)
	if !at.After(r.last) {
		at = r.last.Add(time.Minute)
	}
	r.last = at
	return store.Backdated(ctx, Author, bitemporal.Micros(at))
}

// ontology writes the classes and properties.
func (r *replay) ontology(ctx context.Context) error {
	var ops []registry.Op
	for _, c := range r.s.Ontology.Classes {
		op := registry.Op{"op": "add_class", "id": c.ID, "label": c.Label, "definition": c.Definition,
			"aliases": list(c.Aliases), "parent": nil}
		if c.Parent != "" {
			op["parent"] = c.Parent
		}
		ops = append(ops, op)
	}
	for _, p := range r.s.Ontology.Relations {
		ops = append(ops, property(p, "object", p.Range, p.Cardinality))
	}
	for _, p := range r.s.Ontology.Attributes {
		ops = append(ops, property(p, "data", p.Datatype, "one"))
	}
	for _, d := range r.s.Ontology.Disjoint {
		ops = append(ops, registry.Op{"op": "set_disjoint", "a": d[0], "b": d[1], "value": true})
	}
	cs, err := r.reg.St.Insert(ctx, registry.ChangeSets, store.Row{"status": "accepted", "kind": "seed",
		"author": Author, "base_version": "0.0.0", "rationale": "The ontology of the sample"})
	if err != nil {
		return err
	}
	_, failed, _, err := r.reg.ApplyOps(ctx, ops, "seed", Author, cs)
	if err == nil && len(failed) > 0 {
		err = fmt.Errorf("the ontology did not apply: %v", failed)
	}
	return err
}

// property is the op that adds a property.
func property(p Property, kind, over, cardinality string) registry.Op {
	return registry.Op{"op": "add_property", "id": p.ID, "kind": kind, "label": p.Label, "domain": p.Domain,
		"range": over, "cardinality": cardinality, "definition": p.Definition, "aliases": list(p.Aliases)}
}

// list turns strings into a JSON list.
func list(xs []string) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

// read stores a source and the facts written down for it.
func (r *replay) read(ctx context.Context, x Source) error {
	raw, err := parse.Bytes(ctx, x.ID+".txt", []byte(x.Text), x.URL)
	if err != nil {
		return err
	}
	raw.Title, raw.Meta["date"] = x.Title, x.Day.Format(time.DateOnly)
	id, err := r.in.Ingest(ctx, raw)
	if err != nil {
		return err
	}
	got, err := r.Extraction.Run(ctx, nil, "population", []string{id}, &extraction.RunParams{Author: Author,
		Kept: r.s.kept(x)})
	if err == nil && store.Str(got, "status") != "done" {
		err = errors.New(store.Str(got, "error"))
	}
	if err != nil {
		return fmt.Errorf("source %s: %w", x.ID, err)
	}
	r.docs[id] = x.ID
	return nil
}

// kept is what was written down about a source, in the words of the ontology.
func (s *Sample) kept(x Source) *extraction.Kept {
	out := &extraction.Kept{Names: map[string]string{}}
	for _, c := range s.Ontology.Classes {
		for _, name := range s.Things[c.ID] {
			out.Names[name] = c.Label
		}
	}
	labels := map[string]string{}
	for _, p := range slices.Concat(s.Ontology.Relations, s.Ontology.Attributes) {
		labels[p.ID] = p.Label
	}
	for _, f := range x.Facts {
		raw := extraction.RawFact{Subject: f.About, SubjectType: out.Names[f.About], Predicate: labels[f.Says],
			Quote: f.Quote, Status: "asserted", Confidence: 0.99, TimeRead: "none", ValidFrom: f.From, ValidTo: f.To}
		if f.From != "" || f.To != "" {
			raw.TimeRead = "read"
		}
		if label := out.Names[f.What]; label != "" {
			raw.Object, raw.HasObject, raw.ObjectType = f.What, true, label
		} else {
			raw.Value, raw.HasValue, raw.Datatype = f.What, true, "string"
		}
		out.Facts = append(out.Facts, raw)
	}
	return out
}

// entity finds an active entity by name.
func (r *replay) entity(ctx context.Context, name string) (string, error) {
	rows, err := r.k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.Eq("status", "active")})
	if err != nil {
		return "", err
	}
	for _, e := range rows {
		if strings.EqualFold(store.Str(e, "name"), name) {
			return store.Str(e, "id"), nil
		}
	}
	return "", fmt.Errorf("nothing was read about %s", name)
}

// watch has the person who loads the sample watch some of it, long enough ago that its later changes became alerts.
func (r *replay) watch(ctx context.Context) error {
	if r.by == "" {
		return nil
	}
	for _, name := range r.s.Watches.Names {
		id, err := r.entity(ctx, name)
		if err != nil {
			return err
		}
		if _, err := r.al.WatchFor(ctx, r.by, alerts.WatchIn{Kind: "entity", ID: id, Scope: "all"}); err != nil {
			return err
		}
	}
	return nil
}

// news raises the alerts about what changed since the watches began, and leaves the bookmark of the next scan at now.
func (r *replay) news(ctx context.Context) error {
	since := bitemporal.Micros(r.s.Watches.Day)
	if _, err := r.al.Scan(ctx, alerts.ScanOptions{Since: since}); err != nil {
		return err
	}
	_, err := r.al.Scan(ctx, alerts.ScanOptions{})
	return err
}
