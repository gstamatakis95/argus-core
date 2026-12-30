// Package ingest turns sources into documents. Every source becomes an immutable, revisioned document with a canonical
// text body. Segments (speaker turns, page sections, tables) and chunks carry offsets into that body, so each extracted
// fact can cite a stable span. PII is redacted before anything is stored. Files dropped on the workbench are stored at
// once and read in the background. It is the lower of the two layers: it needs no model, knows nothing of facts and
// entities, and what is read out of documents follows its change feed (ports/documents, library.go).
package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docsearch"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/blob"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/search"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// ErrNotFound is returned for a document or upload that does not exist.
var ErrNotFound = errors.New("not found")

// ErrInvalid is returned for a request that cannot be served as asked.
var ErrInvalid = errors.New("invalid")

// ErrTooLarge is returned for a file over the upload limit.
var ErrTooLarge = errors.New("too large")

// refused wraps a sentinel with the message a person reads.
type refused struct {
	kind error
	msg  string
}

// Error returns the message.
func (r *refused) Error() string { return r.msg }

// Unwrap returns the sentinel.
func (r *refused) Unwrap() error { return r.kind }

// invalid makes an ErrInvalid with a message.
func invalid(format string, args ...any) error {
	return &refused{ErrInvalid, fmt.Sprintf(format, args...)}
}

// notFound makes an ErrNotFound naming the id.
func notFound(id string) error {
	return &refused{ErrNotFound, id}
}

// Options are the ports and settings of the domain. Every one may be left out.
type Options struct {
	Blobs    blob.Store                               // where dropped files wait until they are read
	Jobs     jobs.Store                               // the work queue the reading runs on
	Redactor Redactor                                 // RegexRedactor when nil
	MaxMB    int                                      // fixed limit, zero means the effective settings' uploads.max_mb
	Changed  func(ctx context.Context, s scope.Scope) // called after the feed grew, so that a reader need not poll
	Index    search.Index                             // holds the passages for searching, in memory when nil
	// Folders are the folders of this machine that SyncDirectory may read, with everything below them.
	Folders []string
	// PrivateHosts lets SyncConfluence reach a site inside the private network.
	PrivateHosts bool
	// Embedder makes the vectors of the scope in the context, from a hash of words when nil.
	Embedder func(ctx context.Context) (index.Embedder, error)
}

// Ingest is the domain over its store for one scope.
type Ingest struct {
	st   *store.Store
	o    Options
	find *docsearch.Finder
}

// Open makes the ingest domain over its database for one scope.
func Open(ctx context.Context, d db.DB, s scope.Scope, o Options) (*Ingest, error) {
	st, err := store.Open(ctx, d, s, tables...)
	if err != nil {
		return nil, err
	}
	if o.Redactor == nil {
		o.Redactor = RegexRedactor{}
	}
	g := &Ingest{st: st, o: o}
	g.find = docsearch.New(g.Library(), docsearch.Options{Index: o.Index, DB: d, Embedder: o.Embedder})
	return g, nil
}

// maxMB is the largest upload: the fixed option, else the effective settings of the call's namespace.
func (g *Ingest) maxMB(ctx context.Context) int {
	if g.o.MaxMB > 0 {
		return g.o.MaxMB
	}
	return int(kset.Effective(ctx).GetUploads().GetMaxMb())
}

// For returns the domain bound to another scope.
func (g *Ingest) For(ctx context.Context, s scope.Scope) (*Ingest, error) {
	if s == g.st.Scope() {
		return g, nil
	}
	st, err := g.st.For(ctx, s)
	if err != nil {
		return nil, err
	}
	out := *g
	out.st = st
	return &out, nil
}

// Store is the underlying bitemporal store.
func (g *Ingest) Store() *store.Store {
	return g.st
}

// Acting says who writes what follows, and why.
func (g *Ingest) Acting(ctx context.Context, kind, author, reason string, atomic bool) context.Context {
	return g.st.Acting(ctx, kind, author, reason, atomic)
}

// nullable stores an empty string as NULL.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// latest is the newest revision of a source, nil when there is none.
func (g *Ingest) latest(ctx context.Context, ref string) (store.Row, error) {
	rows, err := g.st.Rows(ctx, docTable, store.Query{Where: expr.Eq("source_ref", ref),
		Order: []expr.Order{expr.Desc("revision")}, Limit: 1})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return rows[0], nil
}

// Ingest stores a document revision and returns its id. It is idempotent on identical content. A changed body
// makes revision n+1 and supersedes the previous one. What no store can hold is taken out first (clean.go). The same
// body with another period, or that cancels something else, stays the same revision (period.go). A source without a
// reference gets one from its text, so that two of them are two sources.
func (g *Ingest) Ingest(ctx context.Context, raw parse.RawDoc) (string, error) {
	id, err := g.put(ctx, raw)
	if err == nil {
		g.changed(ctx)
	}
	return id, err
}

// put is Ingest for a caller that tells whoever follows the feed itself.
func (g *Ingest) put(ctx context.Context, raw parse.RawDoc) (_ string, err error) {
	ctx, done := telemetry.Work(ctx, "ingest", "store")
	defer func() { done(err) }()
	raw, mapping := redacted(g.o.Redactor, cleaned(raw))
	if raw.SourceRef == "" {
		raw.SourceRef = refOf(raw.Body)
	}
	var id string
	err = g.alone(ctx, raw.SourceRef, len(cancelsOf(raw.SourceRef, raw.Meta)) > 0, func(ctx context.Context) error {
		var err error
		id, err = g.store(ctx, raw, mapping)
		return err
	})
	return id, err
}

// refOf is the reference of a source that came without one, the same for the same text.
func refOf(body string) string {
	sum := sha256.Sum256([]byte(body))
	return "text:" + hex.EncodeToString(sum[:8])
}

// sourceLock names the lock that keeps two changes of one source apart: two new revisions, or one and a deletion.
func sourceLock(ref string) string {
	return "source\x1f" + ref
}

// overtaken tells whether a message is older than the one that the newest revision of its source came with. That
// happens when a process that the queue has given up on still stores what it had, after another one has gone further.
func overtaken(newest store.Row, raw parse.RawDoc) bool {
	return newest != nil && raw.Line != "" && store.Str(newest, "line") == raw.Line &&
		raw.Rank < store.Str(newest, "rank")
}

// store writes the rows of one revision unless the newest one already says the same or came later.
func (g *Ingest) store(ctx context.Context, raw parse.RawDoc, mapping []PII) (string, error) {
	prev, err := g.latest(ctx, raw.SourceRef)
	if err != nil {
		return "", err
	}
	if overtaken(prev, raw) {
		return store.Str(prev, "id"), nil
	}
	if prev != nil && store.Str(prev, "body") == raw.Body {
		return store.Str(prev, "id"), g.restate(ctx, prev, raw)
	}
	revision := int64(1)
	if prev != nil {
		revision = store.Int(prev, "revision") + 1
	}
	meta := raw.Meta
	if meta == nil {
		meta = map[string]any{}
	}
	row := store.Row{"source_type": raw.SourceType, "source_ref": raw.SourceRef, "title": raw.Title,
		"revision": revision, "body": raw.Body, "meta": meta, "status": "chunked", "line": nullable(raw.Line),
		"rank": nullable(raw.Rank)}
	if err := g.standing(ctx, row); err != nil {
		return "", err
	}
	id, err := g.st.Insert(ctx, docTable, row)
	if err != nil {
		return "", err
	}
	if err := g.storeParts(ctx, id, raw, mapping); err != nil {
		return "", err
	}
	if _, err := g.st.Insert(ctx, eventTable, event(ctx, documents.Put, id, raw.SourceRef,
		store.Str(prev, "id"), false)); err != nil {
		return "", err
	}
	if prev != nil {
		if _, err := g.st.Update(ctx, docTable, expr.Eq("id", store.Str(prev, "id")), "",
			store.Row{"status": superseded}); err != nil {
			return "", err
		}
	}
	row["id"] = id
	return id, g.cancel(ctx, row, prev)
}

// event is a row of the change feed, written by whoever the context says.
func event(ctx context.Context, kind, docID, ref, previous string, purged bool) store.Row {
	by, name := store.Writer(ctx)
	return store.Row{"kind": kind, "doc_id": docID, "source_ref": ref, "previous": nullable(previous),
		"purged": purged, "author": name, "author_kind": by}
}

// changed tells whoever follows the feed that it grew.
func (g *Ingest) changed(ctx context.Context) {
	if g.o.Changed != nil {
		g.o.Changed(ctx, g.st.Scope())
	}
}

// storeParts writes the segments, chunks and PII map of a new revision.
func (g *Ingest) storeParts(ctx context.Context, id string, raw parse.RawDoc, mapping []PII) error {
	segs := make([]store.Row, len(raw.Segments))
	for i, s := range raw.Segments {
		meta := s.Meta
		if meta == nil {
			meta = map[string]any{}
		}
		segs[i] = store.Row{"doc_id": id, "idx": i, "start": s.Start, "end": s.End, "kind": s.Kind,
			"speaker": nullable(s.Speaker), "role": nullable(s.Role), "heading": nullable(s.Heading),
			"t_start": nullable(s.TStart), "meta": meta}
	}
	if err := g.st.InsertMany(ctx, segmentTable, segs); err != nil {
		return err
	}
	body := []rune(raw.Body)
	spans := makeChunks(raw, maxChunkChars)
	chunks := make([]store.Row, len(spans))
	for i, sp := range spans {
		chunks[i] = store.Row{"doc_id": id, "idx": i, "start": sp.Start, "end": sp.End,
			"text": string(slice(body, sp.Start, sp.End))}
	}
	if err := g.st.InsertMany(ctx, chunkTable, chunks); err != nil {
		return err
	}
	pii := make([]store.Row, len(mapping))
	for i, m := range mapping {
		pii[i] = store.Row{"doc_id": id, "token": m.Token, "original": m.Original, "kind": m.Kind}
	}
	return g.st.InsertMany(ctx, piiTable, pii)
}

// Content parses text in a format that package parse reads and stores it as a document.
func (g *Ingest) Content(ctx context.Context, content, format, ref, title string, meta map[string]any) (string,
	error) {
	if meta == nil {
		meta = map[string]any{}
	}
	raw, err := parse.Content(ctx, content, format, ref, title, meta)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", invalid("%v", err)
	}
	id, err := g.Ingest(ctx, raw)
	if err != nil {
		return "", err
	}
	telemetry.Count("argus.ingest.documents", 1, map[string]string{"format": format})
	return id, nil
}

// firstLine is the first line of a message.
func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}
