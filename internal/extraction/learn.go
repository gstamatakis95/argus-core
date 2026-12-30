// Learning from one document: what the workbench starts for a dropped file. Discovery looks for new classes and
// properties in it first, when the settings say so, and population then reads its facts together with those of every
// document still unread. With no ontology and too little text to propose one, the document is held until there is.

package extraction

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// JobKind is the kind of the job that learns from a document.
const JobKind = "extraction.learn"

// heldNote is the note on a document stored while there was no ontology to read it with.
const heldNote = "Stored, not read yet. There is no ontology, and the files so far do not repeat themselves " +
	"enough to propose one. It is read as soon as more files arrive or you add classes."

// discoveryNote is the note on a document whose discovery run failed.
const discoveryNote = "The ontology could not be updated from this file. Facts were extracted with the ontology " +
	"as it was."

// unreadNote is the error on a document with a part that gave no usable answer.
const unreadNote = "The model gave no usable answer for a part of this file. What it did answer is stored, and the " +
	"file is read again with the next one."

// Every compareEvery-th document is compared with the ones read before it, compareWith in all, when discovery looks for
// new classes. So a document is read for this about three times.
const (
	compareEvery = 5
	compareWith  = 10
)

// lesson is what the job carries.
type lesson struct {
	DocumentID string `json:"document_id"`
}

// LearnJob is the job that learns from a document. The same key queues the same work once.
func LearnJob(docID, key string) jobs.Job {
	raw, _ := json.Marshal(lesson{DocumentID: docID})
	return jobs.Job{Kind: JobKind, Payload: raw, DedupeKey: docID + "@" + key}
}

// Handle runs a job of JobKind. While the settings of its scope cannot be read it fails and is tried again, since a
// document read without the model the namespace wants would count as read.
func (s *Service) Handle(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	var l lesson
	if err := json.Unmarshal(j.Payload, &l); err != nil {
		return nil, jobs.Fatal(err)
	}
	if j.Scope.Tenant != "" {
		ctx = scope.With(ctx, j.Scope)
	}
	if err := kset.Known(ctx); err != nil {
		return nil, err
	}
	if _, err := s.Follow(ctx); err != nil {
		return nil, err
	}
	return nil, s.Learn(ctx, l.DocumentID)
}

// Learn reads one document unless it was read before. A run that fails leaves its reason on the document, and only a
// failure of a store is returned. One document of a scope is learned from at a time, because a run also reads the
// others that wait.
func (s *Service) Learn(ctx context.Context, docID string) error {
	sc, err := rpc.ScopeOf(ctx, nil)
	if err != nil {
		return err
	}
	defer lockOf(&s.learning, sc)()
	p, err := s.Progress(ctx, []string{docID})
	if err != nil || (!p[docID].Unread() && p[docID].State != stateReading) {
		return err
	}
	b, err := s.bind(ctx, nil)
	if err != nil {
		return err
	}
	l := &learner{s: s, b: b, m: marks{st: b.st}, id: docID}
	return l.run(ctx)
}

// learner is one run of Learn.
type learner struct {
	s  *Service
	b  *bound
	m  marks
	id string
}

// stage records what is being done.
func (l *learner) stage(ctx context.Context, name string) error {
	return l.m.note(ctx, l.id, store.Row{"state": stateReading, "stage": name, "note": nil, "error": nil})
}

// unread lists the document and every other one that was not read yet.
func (l *learner) unread(ctx context.Context) ([]string, error) {
	waiting, err := l.b.docs.LatestDocs(ctx, true)
	if err != nil {
		return nil, err
	}
	out := []string{l.id}
	for _, id := range waiting {
		if id != l.id {
			out = append(out, id)
		}
	}
	return out, nil
}

// hasOntology tells whether there is any active class to read with.
func (l *learner) hasOntology(ctx context.Context) (bool, error) {
	o, err := l.b.reg.Ontology(ctx, "")
	if err != nil {
		return false, err
	}
	return len(o.ActiveClasses()) > 0, nil
}

// run runs discovery (when on) and population over the document and the ones still unread.
func (l *learner) run(ctx context.Context) error {
	todo, err := l.unread(ctx)
	if err != nil {
		return err
	}
	has, err := l.hasOntology(ctx)
	if err != nil {
		return err
	}
	note := ""
	if kset.Effective(ctx).GetExtraction().GetDiscoveryOnUpload() {
		if note, err = l.discover(ctx, todo); err != nil {
			return err
		}
		if has, err = l.hasOntology(ctx); err != nil {
			return err
		}
	}
	if !has {
		return l.m.note(ctx, l.id, store.Row{"state": stateHeld, "stage": nil, "note": heldNote})
	}
	if err := l.stage(ctx, "facts"); err != nil {
		return err
	}
	r, err := l.s.Run(ctx, nil, "population", todo, &RunParams{})
	if err != nil {
		return err
	}
	if store.Str(r, "status") != stateDone {
		why, _, _ := strings.Cut(store.Str(r, "error"), "\n")
		if store.Str(r, "status") == "cancelled" {
			why = errCancelled.Error()
		}
		if why == "" {
			why = "extraction failed"
		}
		err := l.m.note(context.WithoutCancel(ctx), l.id, store.Row{"state": stateFailed, "stage": nil, "error": why})
		return errors.Join(err, ctx.Err())
	}
	return l.finish(ctx, todo, r, note)
}

// finish records what each document that was read gave. The note is about the one that started the run.
func (l *learner) finish(ctx context.Context, read []string, run store.Row, note string) error {
	failed := store.Strings(store.Map(run, "stats"), "failed_documents")
	for _, id := range read {
		if _, err := l.m.hold(ctx, id, func(ctx context.Context) error {
			f, e, err := l.b.k.Yield(ctx, id)
			if err != nil {
				return err
			}
			vals := store.Row{"state": stateDone, "stage": nil, "note": nil, "error": nil,
				"stats": map[string]any{"facts": f, "entities": e, "population_run": store.Str(run, "id")}}
			if id == l.id {
				vals["note"] = loose.NilIfBlank(note)
			}
			r, err := l.m.st.Get(ctx, docReads, id)
			if err != nil {
				return err
			}
			switch {
			case slices.Contains(failed, id):
				vals["state"], vals["error"] = stateFailed, unreadNote
			case store.Str(r, "extracted") == "":
				vals = store.Row{"state": stateWaiting, "stage": nil}
			}
			return l.m.write(ctx, id, vals)
		}); err != nil {
			return err
		}
	}
	return nil
}

// compared adds to the documents to read, each time their number passes a multiple of compareEvery, the last ones that
// were read before, up to compareWith in all. A class needs two documents that speak of it, so files that arrive one by
// one would otherwise add none.
func (l *learner) compared(ctx context.Context, todo []string) ([]string, error) {
	where := expr.And(expr.NotNull("extracted"), expr.Ne("state", stateGone), expr.Not(expr.In("id", todo...)))
	n, err := l.b.st.Count(ctx, docReads, where)
	if err != nil || len(todo) >= compareWith || (n+len(todo))/compareEvery == n/compareEvery {
		return todo, err
	}
	rows, err := l.b.st.Rows(ctx, docReads, store.Query{Where: where,
		Order: []expr.Order{expr.Desc("updated_at"), expr.Desc("id")}, Limit: compareWith - len(todo)})
	if err != nil {
		return nil, err
	}
	out := slices.Clone(todo)
	for _, r := range rows {
		out = append(out, store.Str(r, "id"))
	}
	return out, nil
}

// discover looks for classes and properties in every unread document, and now and then in the last ones that were read
// as well. It returns the note to keep when it failed.
func (l *learner) discover(ctx context.Context, todo []string) (string, error) {
	if err := l.stage(ctx, "schema"); err != nil {
		return "", err
	}
	seen, err := l.compared(ctx, todo)
	if err != nil {
		return "", err
	}
	r, err := l.s.Run(ctx, nil, "discovery", seen, &RunParams{})
	if err != nil {
		return "", err
	}
	if store.Str(r, "status") != stateDone {
		return discoveryNote, nil
	}
	return "", nil
}
