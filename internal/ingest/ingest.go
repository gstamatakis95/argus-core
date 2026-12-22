// Package ingest turns sources into documents (the port of ingest.py, uploads.py and the document half of
// cascade.py). Every source becomes an immutable, revisioned document with a canonical text body; segments (speaker
// turns, page sections, tables) and chunks carry offsets into that body, so each extracted fact can cite a stable
// span. PII is redacted before anything is stored. Files dropped on the workbench are stored at once and read in
// the background; deleting a document asks the knowledge domain to settle what was derived from it.
package ingest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/ingest/parse"
	"github.com/gstamatakis95/argus-core/internal/kit/db"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/jobs"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/ports/blob"
	"github.com/gstamatakis95/argus-core/ports/telemetry"
)

// ErrNotFound is returned for a document or upload that does not exist.
var ErrNotFound = errors.New("not found")

// ErrInvalid is returned for a request that cannot be served as asked.
var ErrInvalid = errors.New("invalid")

// ErrTooLarge is returned for a file over the upload limit.
var ErrTooLarge = errors.New("too large")

// refused wraps a sentinel with the message a person reads, so the message is exactly Python's.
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
	Blobs     blob.Store  // where dropped files wait until they are read
	Jobs      jobs.Store  // the work queue the reading runs on
	Derived   DerivedData // the knowledge domain, for revisions, counts and deletions
	Extractor Extractor   // discovery and population after a file is read
	Redactor  Redactor    // RegexRedactor when nil
	MaxMB     int         // fixed limit; zero means the effective settings' uploads.max_mb
	Discovery *bool       // fixed choice; nil means the effective settings' extraction.discovery_on_upload
}

// Ingest is the domain over its store for one scope.
type Ingest struct {
	st *store.Store
	o  Options
}

// Open makes the ingest domain over its database for one scope.
func Open(ctx context.Context, d db.DB, s scope.Scope, o Options) (*Ingest, error) {
	st, err := store.Open(ctx, d, s, Tables...)
	if err != nil {
		return nil, err
	}
	if o.Redactor == nil {
		o.Redactor = RegexRedactor{}
	}
	return &Ingest{st: st, o: o}, nil
}

// maxMB is the largest upload: the fixed option, else the effective settings of the call's namespace.
func (g *Ingest) maxMB(ctx context.Context) int {
	if g.o.MaxMB > 0 {
		return g.o.MaxMB
	}
	return int(kset.Effective(ctx).GetUploads().GetMaxMb())
}

// discovery reports whether an upload runs schema discovery: the fixed option, else the effective settings.
func (g *Ingest) discovery(ctx context.Context) bool {
	if g.o.Discovery != nil {
		return *g.o.Discovery
	}
	return kset.Effective(ctx).GetExtraction().GetDiscoveryOnUpload()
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

// nullable stores an empty string as NULL, as Python's None.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// latest is the newest revision of a source, nil when there is none.
func (g *Ingest) latest(ctx context.Context, ref string) (store.Row, error) {
	rows, err := g.st.Rows(ctx, Documents, store.Query{Where: expr.Eq("source_ref", ref),
		Order: []expr.Order{expr.Desc("revision")}, Limit: 1})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return rows[0], nil
}

// Ingest stores a document revision and returns its id. It is idempotent on identical content; a changed body
// makes revision n+1, supersedes the previous one and re-validates the evidence that pointed at it.
func (g *Ingest) Ingest(ctx context.Context, raw parse.RawDoc) (string, error) {
	body, edits, mapping := g.o.Redactor.Redact(raw.Body)
	segs := make([]parse.Segment, len(raw.Segments))
	for i, s := range raw.Segments {
		s.Start, s.End = remap(s.Start, edits), remap(s.End, edits)
		segs[i] = s
	}
	raw.Body, raw.Segments = body, segs
	var id string
	err := g.st.InTx(ctx, func(ctx context.Context) error {
		var err error
		id, err = g.store(ctx, raw, mapping)
		return err
	})
	return id, err
}

// store writes the rows of one revision unless the newest one already says the same.
func (g *Ingest) store(ctx context.Context, raw parse.RawDoc, mapping []PII) (string, error) {
	prev, err := g.latest(ctx, raw.SourceRef)
	if err != nil {
		return "", err
	}
	if prev != nil && store.Str(prev, "body") == raw.Body {
		return store.Str(prev, "id"), nil
	}
	revision := int64(1)
	if prev != nil {
		revision = store.Int(prev, "revision") + 1
	}
	meta := raw.Meta
	if meta == nil {
		meta = map[string]any{}
	}
	id, err := g.st.Insert(ctx, Documents, store.Row{"source_type": raw.SourceType, "source_ref": raw.SourceRef,
		"title": raw.Title, "revision": revision, "body": raw.Body, "meta": meta, "status": "chunked"})
	if err != nil {
		return "", err
	}
	if err := g.storeParts(ctx, id, raw, mapping); err != nil {
		return "", err
	}
	if _, err := g.st.Insert(ctx, DocEvents, store.Row{"kind": "put", "doc_id": id}); err != nil {
		return "", err
	}
	if prev == nil {
		return id, nil
	}
	if _, err := g.st.Update(ctx, Documents, expr.Eq("id", store.Str(prev, "id")), "",
		store.Row{"status": "superseded"}); err != nil {
		return "", err
	}
	if g.o.Derived != nil {
		if err := g.o.Derived.Revised(ctx, store.Str(prev, "id"), id, raw.Body, int(revision)); err != nil {
			return "", err
		}
	}
	return id, nil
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
	if err := g.st.InsertMany(ctx, Segments, segs); err != nil {
		return err
	}
	body := []rune(raw.Body)
	spans := MakeChunks(raw, MaxChunkChars)
	chunks := make([]store.Row, len(spans))
	for i, sp := range spans {
		chunks[i] = store.Row{"doc_id": id, "idx": i, "start": sp.Start, "end": sp.End,
			"text": string(slice(body, sp.Start, sp.End))}
	}
	if err := g.st.InsertMany(ctx, Chunks, chunks); err != nil {
		return err
	}
	pii := make([]store.Row, len(mapping))
	for i, m := range mapping {
		pii[i] = store.Row{"doc_id": id, "token": m.Token, "original": m.Original, "kind": m.Kind}
	}
	return g.st.InsertMany(ctx, PIIMap, pii)
}

// Formats are the formats Content parses.
var Formats = []string{"transcript_json", "vtt", "srt", "transcript_text", "confluence_storage"}

// Content parses text in one of the Formats and stores it as a document.
func (g *Ingest) Content(ctx context.Context, content, format, ref, title string, meta map[string]any) (string,
	error) {
	if meta == nil {
		meta = map[string]any{}
	}
	var raw parse.RawDoc
	switch format {
	case "transcript_json":
		var err error
		if raw, err = parse.TranscriptJSONText(content, ref); err != nil {
			return "", invalid("%v", err)
		}
	case "vtt", "srt":
		raw = parse.VTTSRT(content, ref, title, meta)
	case "transcript_text":
		raw = parse.TranscriptText(content, ref, title, meta)
	case "confluence_storage":
		raw = parse.ConfluenceStorage(content, ref, title, meta)
	default:
		return "", invalid("unknown format '%s' (transcript_json, vtt, srt, transcript_text, confluence_storage)",
			format)
	}
	id, err := g.Ingest(ctx, raw)
	if err != nil {
		return "", err
	}
	telemetry.Count("argus.ingest.documents", 1, map[string]string{"format": format})
	return id, nil
}

// Chunk is one chunk as extraction reads it, with the segments inside it (offsets relative to the chunk) and the
// document's metadata.
type Chunk struct {
	ID         string           `json:"id"`
	DocID      string           `json:"doc_id"`
	Idx        int              `json:"idx"`
	Start      int              `json:"start"`
	End        int              `json:"end"`
	Text       string           `json:"text"`
	SourceType string           `json:"source_type"`
	Segments   []map[string]any `json:"segments"`
	DocMeta    map[string]any   `json:"doc_meta"`
}

// LoadChunks reads a document's chunks in order.
func (g *Ingest) LoadChunks(ctx context.Context, docID string) ([]Chunk, error) {
	doc, err := g.st.Get(ctx, Documents, docID)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, notFound(docID)
	}
	byIdx := store.Query{Where: expr.Eq("doc_id", docID), Order: []expr.Order{expr.Asc("idx")}}
	segs, err := g.st.Rows(ctx, Segments, byIdx)
	if err != nil {
		return nil, err
	}
	rows, err := g.st.Rows(ctx, Chunks, byIdx)
	if err != nil {
		return nil, err
	}
	out := make([]Chunk, 0, len(rows))
	for _, c := range rows {
		a, b := int(store.Int(c, "start")), int(store.Int(c, "end"))
		meta := map[string]any{}
		for k, v := range store.Map(doc, "meta") {
			meta[k] = v
		}
		meta["title"], meta["revision"] = doc["title"], store.Int(doc, "revision")
		out = append(out, Chunk{ID: store.Str(c, "id"), DocID: docID, Idx: int(store.Int(c, "idx")), Start: a,
			End: b, Text: store.Str(c, "text"), SourceType: store.Str(doc, "source_type"),
			Segments: inside(segs, a, b), DocMeta: meta})
	}
	return out, nil
}

// inside returns the segments overlapping [a, b), cut to it and relative to a.
func inside(segs []store.Row, a, b int) []map[string]any {
	out := []map[string]any{}
	for _, s := range segs {
		ss, se := int(store.Int(s, "start")), int(store.Int(s, "end"))
		if ss >= b || se <= a {
			continue
		}
		meta := store.Map(s, "meta")
		if meta == nil {
			meta = map[string]any{}
		}
		out = append(out, map[string]any{"start": max(ss, a) - a, "end": min(se, b) - a, "kind": s["kind"],
			"speaker": s["speaker"], "role": s["role"], "heading": s["heading"], "meta": meta})
	}
	return out
}

// Doc is what other domains need of a document.
type Doc struct {
	ID        string
	Title     string
	SourceRef string
	Date      string
	CreatedAt string
}

// Documents reads documents by id; ids that do not exist are left out.
func (g *Ingest) Documents(ctx context.Context, ids []string) (map[string]Doc, error) {
	out := map[string]Doc{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := g.st.Rows(ctx, Documents, store.Query{Where: expr.In("id", ids...),
		Cols: []string{"id", "title", "source_ref", "meta", "created_at"}})
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[store.Str(r, "id")] = Doc{ID: store.Str(r, "id"), Title: store.Str(r, "title"),
			SourceRef: store.Str(r, "source_ref"), Date: store.Str(store.Map(r, "meta"), "date"),
			CreatedAt: store.Str(r, "created_at")}
	}
	return out, nil
}

// LatestDocs returns the newest revision of every source that is not superseded; with onlyNew, only those not
// extracted yet.
func (g *Ingest) LatestDocs(ctx context.Context, onlyNew bool) ([]string, error) {
	rows, err := g.st.Rows(ctx, Documents, store.Query{Cols: []string{"id", "source_ref", "revision", "status"}})
	if err != nil {
		return nil, err
	}
	latest := map[string]store.Row{}
	var order []string
	for _, d := range rows {
		ref := store.Str(d, "source_ref")
		if store.Str(d, "status") == "superseded" {
			continue
		}
		cur, ok := latest[ref]
		if !ok {
			order = append(order, ref)
		}
		if !ok || store.Int(d, "revision") > store.Int(cur, "revision") {
			latest[ref] = d
		}
	}
	var out []string
	for _, ref := range order {
		if d := latest[ref]; !onlyNew || store.Str(d, "status") != "extracted" {
			out = append(out, store.Str(d, "id"))
		}
	}
	return out, nil
}

// MarkExtracted records that population has read a document.
func (g *Ingest) MarkExtracted(ctx context.Context, docID string) error {
	_, err := g.st.Update(ctx, Documents, expr.Eq("id", docID), "", store.Row{"status": "extracted"})
	return err
}

// SyncDirectory stores every readable file under a folder, in path order, and returns the document ids.
func (g *Ingest) SyncDirectory(ctx context.Context, root string) ([]string, error) {
	var paths []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && parse.KindOf(d.Name()) != "" {
			paths = append(paths, p)
		}
		return err
	})
	if err != nil {
		return nil, invalid("cannot read the folder: %v", err)
	}
	sort.Strings(paths)
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	ids := make([]string, 0, len(paths))
	for _, p := range paths {
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return nil, err
		}
		data, err := dir.ReadFile(rel)
		if err != nil {
			return nil, err
		}
		raw, err := parse.Bytes(filepath.Base(p), data, "")
		if err != nil {
			return nil, err
		}
		id, err := g.Ingest(ctx, raw)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// firstLine is the first line of a message.
func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}
