// Live documents over the other domains: Ask reads the sources and writes the sections, and whatever changes the graph
// or the documents has the live documents checked.

package core

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	askv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ask/v1"
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/livedocs/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ask"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/livedocs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
)

// openLiveDocs opens the live documents over Ask.
func (d *Domains) openLiveDocs(ctx context.Context, o Options) error {
	x, err := d.migrated(ctx, o.URL, livedocs.Schema, livedocs.Migrations())
	if err != nil {
		return err
	}
	st, err := store.Open(ctx, x, scope.Default, livedocs.Tables...)
	if err != nil {
		return err
	}
	d.LiveDocs = &livedocs.Service{Home: st, Jobs: d.Jobs, Writer: sectionWriter{d}}
	return nil
}

// checkDocuments has the live documents, the pinned clusters, the records and the taxonomies of a scope checked. It
// runs in the background after a save.
func (d *Domains) checkDocuments(ctx context.Context, s scope.Scope) error {
	if d.LiveDocs == nil || d.Clusters == nil || d.Records == nil || d.Taxonomies == nil {
		return nil
	}
	return errors.Join(d.LiveDocs.Changed(ctx, s), d.Clusters.Changed(ctx, s),
		d.Records.Changed(ctx, s), d.Taxonomies.Changed(ctx, s))
}

// onFreshSearch makes a handler of jobs that finds the search up to date with the graph.
func (d *Domains) onFreshSearch(h jobs.Handler) jobs.Handler {
	return func(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
		if err := d.Search.Touch(ctx, j.Scope); err != nil {
			return nil, err
		}
		return h(ctx, j)
	}
}

// sectionWriter writes the sections of live documents through the domain of the Ask screen.
type sectionWriter struct{ d *Domains }

// Write writes a section.
func (w sectionWriter) Write(ctx context.Context, t livedocs.Task) (*livedocs.Draft, error) {
	a, err := w.d.Asker(ctx)
	if err != nil {
		return nil, err
	}
	got, err := a.Write(store.Live(ctx), requestOf(t), partOf(t))
	if err != nil {
		return nil, unwritable(err)
	}
	x := &pb.Section{Statements: ask.StatementsOf(got.Statements), Writer: got.Writer, Model: got.Model}
	for _, n := range got.Notes {
		if x.Note != "" {
			x.Note += " "
		}
		x.Note += n
	}
	for _, c := range got.Citations {
		x.Sources = append(x.Sources, sourceOf(c))
	}
	out := &livedocs.Draft{Section: x, Read: marksOf(got.Read), SpendUSD: got.CostUSD}
	if got.Failed != nil {
		out.Failed, out.Passing = got.Failed.Error(), ask.Passing(got.Failed)
	}
	return out, nil
}

// Look reads the sources of a section.
func (w sectionWriter) Look(ctx context.Context, t livedocs.Task) ([]livedocs.Mark, error) {
	a, err := w.d.Asker(ctx)
	if err != nil {
		return nil, err
	}
	got, err := a.Look(store.Live(ctx), requestOf(t), partOf(t))
	return marksOf(got), unwritable(err)
}

// Standing returns the cited sources that are still there.
func (w sectionWriter) Standing(ctx context.Context, t livedocs.Task, cited []livedocs.Mark) ([]livedocs.Mark, error) {
	a, err := w.d.Asker(ctx)
	if err != nil {
		return nil, err
	}
	ms := make([]ask.Mark, len(cited))
	for i, m := range cited {
		ms[i] = ask.Mark(m)
	}
	got, err := a.Standing(store.Live(ctx), requestOf(t), ms)
	return marksOf(got), unwritable(err)
}

// requestOf is what a task sets of a question.
func requestOf(t livedocs.Task) ask.Request {
	r := ask.Request{World: t.AsOf, KnownAt: t.KnownAt, Mode: "rules", Models: t.Models, BudgetUSD: t.Budget,
		Options: ask.Included(t.Include)}
	if t.UseModel {
		r.Mode = "model"
	}
	return r
}

// partOf is a task as Ask takes it.
func partOf(t livedocs.Task) ask.Part {
	return ask.Part{Document: t.Document, About: t.About, Title: t.Title, Asks: t.Asks, Others: t.Others,
		Before: t.Before}
}

// marksOf are marks as the live documents keep them.
func marksOf(in []ask.Mark) []livedocs.Mark {
	out := make([]livedocs.Mark, len(in))
	for i, m := range in {
		out[i] = livedocs.Mark(m)
	}
	return out
}

// sourceOf is a citation as a source of a section.
func sourceOf(c ask.Citation) *pb.Source {
	out := &pb.Source{N: int32(c.N), Kind: c.Kind, Id: c.ID, Text: c.Text}
	if f := c.CitedFact; f != nil {
		out.ValidFrom, out.ValidTo, out.Review = string(f.ValidFrom), string(f.ValidTo), f.Review
	}
	for _, q := range c.Evidence {
		out.Quotes = append(out.Quotes, &pb.Quote{Quote: q.Quote, DocId: q.DocID, DocTitle: string(q.DocTitle),
			Start: int32(q.Start), End: int32(q.End)})
	}
	return out
}

// unwritable gives a refusal of Ask the kind that the live documents know.
func unwritable(err error) error {
	if errors.Is(err, ask.ErrInvalid) || errors.Is(err, search.ErrInvalid) {
		return livedocs.Refused(ask.Message(err))
	}
	return err
}

// writings are the live documents as a source of answers.
type writings struct{ d *Domains }

// Sections lists the sections that an answer may start from.
func (w writings) Sections(ctx context.Context, knownAt string) ([]ask.WrittenSection, error) {
	docs, err := w.d.LiveDocs.Current(ctx, scope.Of(ctx), knownAt)
	if err != nil {
		return nil, err
	}
	var out []ask.WrittenSection
	for _, d := range docs {
		for _, x := range d.Text.Sections {
			s := ask.WrittenSection{ID: d.Id + "/" + x.Id, Name: d.Definition.Name}
			if x.Title != "" {
				s.Name += ", " + x.Title
			}
			if x.OwnWords != "" {
				s.Own, s.Lines = true, []ask.WrittenLine{{Text: x.OwnWords}}
			}
			for _, l := range x.Statements {
				if len(l.Citations) > 0 {
					s.Lines = append(s.Lines, lineOf(l, x.Sources))
				}
			}
			if len(s.Lines) > 0 {
				out = append(out, s)
			}
		}
	}
	return out, nil
}

// lineOf is a statement with the facts it rests on.
func lineOf(l *askv1.Statement, sources []*pb.Source) ask.WrittenLine {
	out := ask.WrittenLine{Text: l.Text}
	for _, s := range sources {
		switch {
		case !slices.Contains(l.Citations, s.N):
		case s.Kind == "fact":
			out.Facts = append(out.Facts, s.Id)
		default:
			out.Other = true
		}
	}
	return out
}
