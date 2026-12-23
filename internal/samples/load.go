// Loading a sample: its sources and decisions are replayed day by day, each recorded as known from the morning after,
// so that the namespace has a past to go back to.

package samples

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	settingsv1 "github.com/gstamatakis95/argus-core/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-core/internal/alerts"
	"github.com/gstamatakis95/argus-core/internal/align"
	"github.com/gstamatakis95/argus-core/internal/extraction"
	"github.com/gstamatakis95/argus-core/internal/ingest"
	"github.com/gstamatakis95/argus-core/internal/ingest/parse"
	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/internal/review"
	"github.com/gstamatakis95/argus-core/internal/settings"
)

// Author is who the replay writes as when no person of the sample did it.
const Author = "sample"

// newsDays is how far back the changes go that the person who loads a sample is told about.
const newsDays = 75

// Loader fills a namespace with a sample through the domains.
type Loader struct {
	Settings   *settings.Service
	Registry   *store.Store
	Ingest     *ingest.Ingest
	Knowledge  *knowledge.Knowledge
	Review     *review.Review
	Extraction *extraction.Service
	Alerts     *alerts.Alerts
	Aligner    *align.Aligner
}

// replay is one loading: the domains bound to the namespace, the day it counts from and who asked.
type replay struct {
	s     *Sample
	today time.Time
	by    string
	last  time.Time
	reg   *registry.Store
	in    *ingest.Ingest
	k     *knowledge.Knowledge
	rv    *review.Review
	ex    *extraction.Service
	al    *alerts.Alerts
}

// Load fills an empty scope with a sample whose days count from today. Models stay off in the namespace until a person
// turns them on in its settings. by is put on the team, and gets the sample's alerts.
func (l *Loader) Load(ctx context.Context, sc scope.Scope, id string, today time.Time, by string) error {
	s := Find(id)
	if s == nil {
		return fmt.Errorf("there is no sample %q", id)
	}
	off := true
	quiet := &settingsv1.Settings{Llm: &settingsv1.LLM{Off: &off}}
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
	r.s, r.today, r.by = s, today.UTC().Truncate(24*time.Hour), by
	if err := r.run(ctx); err != nil {
		return fmt.Errorf("sample %s: %w", id, err)
	}
	a, err := l.Aligner.For(ctx, sc)
	if err != nil {
		return err
	}
	_, err = a.Refresh(ctx, Author)
	return err
}

// bind binds the domains to a scope.
func (l *Loader) bind(ctx context.Context, sc scope.Scope) (*replay, error) {
	r := &replay{ex: l.Extraction}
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
	if r.rv, err = l.Review.For(ctx, sc); err != nil {
		return nil, err
	}
	r.al, err = l.Alerts.For(ctx, sc)
	return r, err
}

// event is a source or a decision on its day.
type event struct {
	day int
	do  func(ctx context.Context) error
}

// run replays the sample.
func (r *replay) run(ctx context.Context) error {
	events := []event{}
	for _, x := range r.s.Sources {
		events = append(events, event{x.Day, func(ctx context.Context) error { return r.read(ctx, x) }})
	}
	for _, x := range r.s.Decisions {
		events = append(events, event{x.Day, func(ctx context.Context) error { return r.decide(ctx, x) }})
	}
	events = append(events, event{-newsDays, r.watch})
	slices.SortStableFunc(events, func(a, b event) int { return cmp.Compare(a.day, b.day) })
	if len(events) == 0 {
		return errors.New("it has no sources")
	}
	start := r.known(ctx, events[0].day-1)
	if err := r.ontology(start); err != nil {
		return err
	}
	if err := r.team(start); err != nil {
		return err
	}
	for _, e := range events {
		if err := e.do(r.known(ctx, e.day)); err != nil {
			return err
		}
	}
	return r.news(ctx)
}

// known is a context whose writes are recorded on the morning after a day, later than any write before it and never in
// the future.
func (r *replay) known(ctx context.Context, day int) context.Context {
	at := r.today.AddDate(0, 0, day+1).Add(9 * time.Hour)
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
		"range": over, "cardinality": cardinality, "definition": p.Definition, "aliases": list(p.Aliases),
		"enum_values": list(p.Values)}
}

// list turns strings into a JSON list.
func list(xs []string) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

// team adds the invented team, and the person who loads the sample as its admin.
func (r *replay) team(ctx context.Context) error {
	members := r.s.Team
	if r.by != "" {
		members = append([]Member{{Name: r.by, Role: "admin"}}, members...)
	}
	for i, m := range members {
		if i > 0 && m.Name == r.by {
			continue
		}
		if _, err := r.rv.AddMember(ctx, m.Name, m.Role, "", Author); err != nil {
			return err
		}
	}
	return nil
}

// document parses a source: a call when every line is somebody speaking, else a page.
func (r *replay) document(ctx context.Context, x Source) (parse.RawDoc, error) {
	text, day := written(x.Text, r.today), r.today.AddDate(0, 0, x.Day).Format(time.DateOnly)
	if ts := turns(text); ts != nil {
		return parse.TranscriptJSON(map[string]any{"id": x.ID, "date": day, "title": x.Title, "turns": ts}, x.ID), nil
	}
	raw, err := parse.Bytes(ctx, x.ID+".md", []byte(text), x.ID)
	if err != nil {
		return raw, err
	}
	raw.Title, raw.Meta["date"] = x.Title, day
	return raw, nil
}

// read stores a source and reads its facts.
func (r *replay) read(ctx context.Context, x Source) error {
	raw, err := r.document(ctx, x)
	if err != nil {
		return err
	}
	id, err := r.in.Ingest(ctx, raw)
	if err != nil {
		return err
	}
	got, err := r.ex.Run(ctx, nil, "population", []string{id}, &extraction.RunParams{Backend: "heuristic",
		Author: Author})
	if err == nil && store.Str(got, "status") != "done" {
		err = errors.New(store.Str(got, "error"))
	}
	if err != nil {
		return fmt.Errorf("source %s: %w", x.ID, err)
	}
	return nil
}

// decide does what a person decided.
func (r *replay) decide(ctx context.Context, x Decision) error {
	about, err := r.entity(ctx, x.About)
	if err != nil {
		return err
	}
	switch x.Do {
	case "merge":
		other, err := r.entity(ctx, x.Other)
		if err != nil {
			return err
		}
		_, err = r.k.MergeByPerson(ctx, about, []string{other}, x.By)
		return err
	case "comment":
		_, err := r.rv.Comment(ctx, "entity", about, x.Text, "", x.By)
		return err
	}
	fact, err := r.fact(ctx, about, x)
	if err != nil {
		return err
	}
	switch x.Do {
	case "accept":
		_, err = r.rv.Tag(ctx, "fact", fact, "ACCEPTED", x.By)
	case "correct":
		_, err = r.k.EditFact(ctx, fact, knowledge.FactEdit{Value: x.Value, HasValue: true}, x.By, x.Why)
	default:
		err = fmt.Errorf("a decision cannot %q", x.Do)
	}
	return err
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

// fact finds the current fact a decision is about.
func (r *replay) fact(ctx context.Context, about string, x Decision) (string, error) {
	rows, err := r.k.Store().Rows(ctx, knowledge.Assertions, store.Query{Where: expr.And(
		expr.Eq("subject_id", about), expr.Eq("property_id", x.Property), expr.Eq("status", "committed")), Limit: 1})
	if err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "", fmt.Errorf("%s has no fact of %s", x.About, x.Property)
	}
	return store.Str(rows[0], "id"), nil
}

// watch has the person who loads the sample watch some of it, long enough ago that its later changes became alerts.
func (r *replay) watch(ctx context.Context) error {
	if r.by == "" {
		return nil
	}
	for _, name := range r.s.Watches {
		id, err := r.entity(ctx, name)
		if err != nil {
			return err
		}
		if _, err := r.al.Watch(ctx, r.by, alerts.WatchIn{Kind: "entity", ID: id, Scope: "all"}); err != nil {
			return err
		}
	}
	return nil
}

// news raises the alerts about what changed since the watches began, and leaves the bookmark of the next scan at now.
func (r *replay) news(ctx context.Context) error {
	since := bitemporal.Micros(r.today.AddDate(0, 0, -newsDays))
	if _, err := r.al.Scan(ctx, alerts.ScanOptions{Since: since}); err != nil {
		return err
	}
	_, err := r.al.Scan(ctx, alerts.ScanOptions{})
	return err
}
