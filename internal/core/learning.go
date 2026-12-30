// From documents to facts: what the knowledge layer does when the document store changed, and how far the reading of an
// upload got. The document store does not know of it.

package core

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// DocumentsChanged is Catch for a caller that cannot do anything about a failure. It is logged: the next change, or
// the next dropped file, catches up.
func (d *Domains) DocumentsChanged(ctx context.Context, s scope.Scope) {
	if d.Extraction == nil || ctx.Value(followLater{}) != nil {
		d.checkers.follow(s)
		return
	}
	if err := d.Catch(ctx, s); err != nil {
		slog.WarnContext(ctx, "following the document store", "scope", s.Key(), "error", err)
	}
}

// Catch follows the document store of a scope after it changed, and queues the documents that facts are read from
// without being asked. Live documents are checked too, since they rest on passages as well.
func (d *Domains) Catch(ctx context.Context, s scope.Scope) error {
	d.checkers.follow(s)
	ctx = scope.With(ctx, s)
	waiting, err := d.Extraction.Follow(ctx)
	if ctx.Value(learnHere{}) != nil {
		waiting = nil
	}
	for _, id := range waiting {
		err = errors.Join(err, d.learnFrom(ctx, id, ""))
	}
	return err
}

// followLater marks a context whose caller follows the document store itself.
type followLater struct{}

// FollowLater returns a context in which nobody is told of new documents, because the caller stores many of them and
// follows them once at the end.
func FollowLater(ctx context.Context) context.Context {
	return context.WithValue(ctx, followLater{}, true)
}

// learnHere marks a context whose caller reads the facts itself.
type learnHere struct{}

// LearnHere returns a context in which a new document is not queued for reading, because the caller reads it with
// LearnUpload.
func LearnHere(ctx context.Context) context.Context {
	return context.WithValue(ctx, learnHere{}, true)
}

// LearnUpload reads the facts out of an upload that was just stored, and returns it with what was found.
func (d *Domains) LearnUpload(ctx context.Context, u ingest.UploadView) (UploadView, error) {
	if u.DocID != nil {
		if _, err := d.Extraction.Follow(ctx); err != nil {
			return UploadView{}, err
		}
		if err := d.Extraction.Learn(ctx, *u.DocID); err != nil {
			return UploadView{}, err
		}
	}
	vs, err := d.UploadViews(ctx, []ingest.UploadView{u})
	if err != nil {
		return UploadView{}, err
	}
	return vs[0], nil
}

// learnFrom queues the reading of a document that is still unread. The same text is queued once, which is no error for
// who asks again, and again names a further try for one that was held back or failed.
func (d *Domains) learnFrom(ctx context.Context, docID, again string) error {
	ps, err := d.Extraction.Progress(ctx, []string{docID})
	if err != nil || !ps[docID].Unread() {
		return err
	}
	key := ps[docID].Stamp
	if !ps[docID].Waiting() {
		key += "@" + again
	}
	if _, err = d.Jobs.Enqueue(ctx, scope.Of(ctx), extraction.LearnJob(docID, key)); errors.Is(err, jobs.ErrDuplicate) {
		return nil
	}
	return err
}

// UploadView is an upload with how far the reading of its document got: the two layers as one line of progress.
type UploadView struct {
	ingest.UploadView
	Facts    *int    `json:"facts"`
	Entities *int    `json:"entities"`
	Pending  bool    `json:"pending"`
	Note     *string `json:"note"`
}

// UploadViews adds to uploads what became of their documents.
func (d *Domains) UploadViews(ctx context.Context, ups []ingest.UploadView) ([]UploadView, error) {
	var ids []string
	for _, u := range ups {
		if u.Status == "done" && u.DocID != nil {
			ids = append(ids, *u.DocID)
		}
	}
	ps, err := d.Extraction.Progress(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]UploadView, len(ups))
	for i, u := range ups {
		out[i] = UploadView{UploadView: u}
		if u.Status == "done" && u.DocID != nil {
			out[i].learned(ps[*u.DocID])
		}
	}
	return out, nil
}

// learned carries the progress of the document over to its upload.
func (v *UploadView) learned(p extraction.Progress) {
	switch p.State {
	case "waiting", "reading":
		v.Status, v.Stage, v.FinishedAt = "running", p.Stage, nil
		if v.Stage == "" {
			v.Stage = "reading"
		}
		return
	case "failed":
		why := "The file was stored, but extraction failed: " + p.Error
		v.Status, v.Stage, v.Error = "failed", "failed", &why
		return
	case "held":
		v.Pending = true
	}
	v.Facts, v.Entities = &p.Facts, &p.Entities
	if p.Note != "" {
		v.Note = &p.Note
	}
}

// followEvery is how often another document store is asked what is new, in case it did not say so itself
// (DocumentsChanged). Core's own always does.
const followEvery = 30 * time.Second

// FollowDocuments takes notice of what is new, changed and gone in the document store, in every scope, and queues what
// facts are read from.
func (d *Domains) FollowDocuments(ctx context.Context) error {
	scopes, err := d.Search.Scopes(ctx)
	for _, s := range scopes {
		d.DocumentsChanged(ctx, s)
	}
	return err
}

// followOther follows a document store other than core's own until ctx ends.
func (d *Domains) followOther(ctx context.Context) {
	t := time.NewTicker(followEvery)
	defer t.Stop()
	for {
		if err := d.FollowDocuments(ctx); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "following the document store", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
