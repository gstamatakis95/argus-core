// Files dropped on the workbench: accepted at once, read and extracted in the background. Nothing waits for a
// person. The upload is answered as soon as the bytes are stored; a job of kind ingest.parse then reads the file,
// stores it as a source revision, lets discovery look for new classes and properties in it, and extracts facts
// from it. The state of an upload is a row in runs (kind upload), so it has history on both time axes; the stage
// of the work is in stats.stage: queued, reading, schema, facts, done (or failed, with a reason a person can act
// on).

package ingest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"google.golang.org/protobuf/encoding/protojson"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-core/internal/ingest/parse"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/jobs"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/ports/blob"
	"github.com/gstamatakis95/argus-core/ports/telemetry"
)

// JobKind is the kind of the job that reads an upload.
const JobKind = "ingest.parse"

// restarted is the reason given when the bytes of an upload are gone before it was read.
const restarted = "The service restarted before this file was read. Drop it again."

// pendingNote is the note on a file stored while there was no ontology to read it with.
const pendingNote = "Stored, not read yet. There is no ontology, and the files so far do not repeat themselves " +
	"enough to propose one. It is read as soon as more files arrive or you add classes."

// discoveryNote is the note on a file whose discovery run failed.
const discoveryNote = "The ontology could not be updated from this file; facts were extracted with the ontology " +
	"as it was."

var (
	pathSep  = regexp.MustCompile(`[\\/]`)
	controls = regexp.MustCompile("[\x00-\x1f\x7f]")
)

// CleanName keeps the last part of a dropped file's path, without control characters and at most 200 characters.
func CleanName(name string) string {
	parts := pathSep.Split(strings.TrimFunc(name, isSpace), -1)
	n := []rune(strings.TrimFunc(controls.ReplaceAllString(parts[len(parts)-1], ""), isSpace))
	if len(n) > 200 {
		n = n[len(n)-200:]
	}
	if len(n) == 0 {
		return "file"
	}
	return string(n)
}

// Drop is one dropped file.
type Drop struct {
	Name     string
	Data     []byte
	By       string
	Modified string
	Models   *commonv1.Models
	Extract  *bool
}

// payload is what the reading job carries.
type payload struct {
	Upload  string          `json:"upload"`
	Models  json.RawMessage `json:"models,omitempty"`
	Extract bool            `json:"extract"`
}

// Accept stores the bytes and queues the work, and returns the upload as the workbench shows it.
func (g *Ingest) Accept(ctx context.Context, d Drop) (UploadView, error) {
	return g.take(ctx, d, g.enqueue)
}

// Read takes one file and reads it before returning, for a caller that is itself a job.
func (g *Ingest) Read(ctx context.Context, d Drop) (UploadView, error) {
	return g.take(ctx, d, func(ctx context.Context, _ string, p payload) error {
		_, err := g.handle(ctx, p)
		return err
	})
}

// next is what happens to an accepted file whose bytes are stored under key.
type next func(ctx context.Context, key string, p payload) error

// take accepts one file, counts it and passes it on.
func (g *Ingest) take(ctx context.Context, d Drop, then next) (UploadView, error) {
	d.Name = CleanName(d.Name)
	format := parse.KindOf(d.Name)
	if format == "" {
		format = "unsupported"
	}
	out, err := g.accept(ctx, d, then)
	if errors.Is(err, ErrInvalid) || errors.Is(err, ErrTooLarge) {
		telemetry.Count("argus.uploads.files", 1, map[string]string{"format": format, "outcome": "refused"})
	}
	if err != nil {
		return UploadView{}, err
	}
	telemetry.Count("argus.uploads.files", 1, map[string]string{"format": format, "outcome": "accepted"})
	telemetry.Count("argus.uploads.bytes", float64(len(d.Data)), map[string]string{"format": format})
	return out, nil
}

// accept checks the file, records the upload, stores the bytes and passes the upload on.
func (g *Ingest) accept(ctx context.Context, d Drop, then next) (UploadView, error) {
	if parse.KindOf(d.Name) == "" {
		return UploadView{}, invalid("%s: this kind of file is not read. Drop %s.", d.Name,
			strings.Join(parse.Supported(), ", "))
	}
	if len(d.Data) == 0 {
		return UploadView{}, invalid("%s is empty.", d.Name)
	}
	if limit := g.maxMB(ctx); len(d.Data) > limit*1024*1024 {
		return UploadView{}, &refused{ErrTooLarge, fmt.Sprintf("%s is larger than %d MB.", d.Name, limit)}
	}
	if g.o.Blobs == nil || g.o.Jobs == nil {
		return UploadView{}, errors.New("uploads need a blob store and a job queue")
	}
	by := d.By
	if by == "" {
		by = "someone"
	}
	sum := sha256.Sum256(d.Data)
	params := map[string]any{"name": d.Name, "size": len(d.Data), "sha256": hex.EncodeToString(sum[:]), "by": by,
		"ref": "upload:" + d.Name, "modified": nullable(d.Modified)}
	actx := g.Acting(ctx, "human", by, "dropped "+d.Name, false)
	rid, err := g.st.Insert(actx, Runs, store.Row{"kind": "upload", "status": "queued", "params": params,
		"stats": map[string]any{"stage": "queued"}, "started_at": store.Now()})
	if err != nil {
		return UploadView{}, err
	}
	key, err := blob.Key(g.st.Scope(), "uploads/"+rid)
	if err != nil {
		return UploadView{}, err
	}
	if _, err := g.o.Blobs.Put(ctx, key, bytes.NewReader(d.Data), "application/octet-stream"); err != nil {
		return UploadView{}, err
	}
	p := payload{Upload: rid, Extract: d.Extract == nil || *d.Extract}
	if d.Models != nil {
		if p.Models, err = protojson.Marshal(d.Models); err != nil {
			return UploadView{}, err
		}
	}
	if err := then(ctx, key, p); err != nil {
		return UploadView{}, err
	}
	return g.Upload(ctx, rid)
}

// enqueue queues the job that reads an upload.
func (g *Ingest) enqueue(ctx context.Context, key string, p payload) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = jobs.Enqueue(ctx, g.o.Jobs, g.st.Scope(), jobs.Job{Kind: JobKind, Payload: raw, BlobKey: key,
		DedupeKey: p.Upload})
	return err
}

// set merges stats into an upload and may change its status.
func (g *Ingest) set(ctx context.Context, rid, status string, stats map[string]any) error {
	r, err := g.st.Get(ctx, Runs, rid)
	if err != nil || r == nil {
		return err
	}
	vals := store.Row{"stats": merged(store.Map(r, "stats"), stats)}
	if status != "" {
		vals["status"] = status
	}
	_, err = g.st.Update(ctx, Runs, expr.Eq("id", rid), "", vals)
	return err
}

// finish closes an upload with a status, a reason and its last stats, and lets its bytes go.
func (g *Ingest) finish(ctx context.Context, rid, status, reason string, stats map[string]any) error {
	r, err := g.st.Get(ctx, Runs, rid)
	if err != nil || r == nil {
		return err
	}
	s := merged(store.Map(r, "stats"), stats)
	s["stage"] = status
	if _, err := g.st.Update(ctx, Runs, expr.Eq("id", rid), "", store.Row{"status": status,
		"error": nullable(reason), "finished_at": store.Now(), "stats": s}); err != nil {
		return err
	}
	return g.dropBytes(ctx, rid)
}

// dropBytes deletes the stored bytes of an upload, if they are still there.
func (g *Ingest) dropBytes(ctx context.Context, rid string) error {
	if g.o.Blobs == nil {
		return nil
	}
	key, err := blob.Key(g.st.Scope(), "uploads/"+rid)
	if err != nil {
		return err
	}
	if err := g.o.Blobs.Delete(ctx, key); err != nil && !errors.Is(err, blob.ErrNotFound) {
		return err
	}
	return nil
}

// merged returns a copy of a with b over it.
func merged(a, b map[string]any) map[string]any {
	out := make(map[string]any, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

// counts says how many facts and entities a document gave, as stats.
func (g *Ingest) counts(ctx context.Context, docID string) (map[string]any, error) {
	if g.o.Derived == nil {
		return map[string]any{"facts": 0, "entities": 0}, nil
	}
	f, e, err := g.o.Derived.Counts(ctx, docID)
	return map[string]any{"facts": f, "entities": e}, err
}

// Handle is the job handler of JobKind: it reads one upload and has it extracted. A file that cannot be read
// fails its upload with a reason; a store or queue error is returned so the job is retried.
func (g *Ingest) Handle(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	var p payload
	if err := json.Unmarshal(j.Payload, &p); err != nil {
		return nil, jobs.Fatal(err)
	}
	if s := j.Scope; s != g.st.Scope() && s.Tenant != "" {
		h, err := g.For(ctx, s)
		if err != nil {
			return nil, err
		}
		return h.handle(ctx, p)
	}
	return g.handle(ctx, p)
}

// handle reads one upload of this scope and extracts from it.
func (g *Ingest) handle(ctx context.Context, p payload) (json.RawMessage, error) {
	run, err := g.st.Get(ctx, Runs, p.Upload)
	if err != nil {
		return nil, err
	}
	if run == nil || (store.Str(run, "status") != "queued" && store.Str(run, "status") != "running") {
		return nil, nil
	}
	var models *commonv1.Models
	if len(p.Models) > 0 {
		models = &commonv1.Models{}
		if err := protojson.Unmarshal(p.Models, models); err != nil {
			return nil, jobs.Fatal(err)
		}
	}
	docID, err := g.read(ctx, run)
	if err != nil || docID == "" {
		return nil, err
	}
	if !p.Extract || g.o.Extractor == nil {
		c, err := g.counts(ctx, docID)
		if err != nil {
			return nil, err
		}
		return nil, g.finish(ctx, p.Upload, "done", "", c)
	}
	return nil, g.extract(ctx, p.Upload, docID, models)
}

// read parses one file and stores it as a source. It returns the document to extract from, or "" when there is
// nothing more to do (a duplicate, or a file that failed).
func (g *Ingest) read(ctx context.Context, run store.Row) (string, error) {
	rid, p := store.Str(run, "id"), store.Map(run, "params")
	known := store.Str(store.Map(run, "stats"), "doc_id")
	if err := g.set(ctx, rid, "running", map[string]any{"stage": "reading"}); err != nil {
		return "", err
	}
	data, err := g.bytesOf(ctx, rid)
	switch {
	case errors.Is(err, blob.ErrNotFound) && known != "":
		return known, nil
	case errors.Is(err, blob.ErrNotFound):
		return "", g.finish(ctx, rid, "failed", restarted, nil)
	case err != nil:
		return "", err
	}
	raw, err := parse.Bytes(store.Str(p, "name"), data, store.Str(p, "ref"))
	var bad *parse.Unreadable
	switch {
	case errors.As(err, &bad):
		return "", g.finish(ctx, rid, "failed", bad.Msg, nil)
	case err != nil:
		msg := err.Error()
		if r := []rune(msg); len(r) > 200 {
			msg = string(r[:200])
		}
		return "", g.finish(ctx, rid, "failed", "This file could not be read ("+msg+").", nil)
	}
	return g.store1(ctx, run, raw)
}

// bytesOf reads the stored bytes of an upload.
func (g *Ingest) bytesOf(ctx context.Context, rid string) ([]byte, error) {
	key, err := blob.Key(g.st.Scope(), "uploads/"+rid)
	if err != nil {
		return nil, err
	}
	rc, _, err := g.o.Blobs.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	return io.ReadAll(rc)
}

// dated gives a parsed file its date (the document's own, else the file's, else the day it was dropped) and the
// upload's details.
func dated(raw parse.RawDoc, run store.Row) map[string]any {
	p := store.Map(run, "params")
	date, source := "", "document"
	if v := raw.Meta["date"]; parse.Truthy(v) {
		date = fmt.Sprint(v)
	}
	if mod := store.Str(p, "modified"); date == "" && mod != "" {
		date, source = mod, "file"
	}
	if date == "" {
		date, source = store.Now(), "upload"
	}
	if r := []rune(date); len(r) > 10 {
		date = string(r[:10])
	}
	meta := merged(raw.Meta, map[string]any{"date": date, "date_source": source, "upload": map[string]any{
		"name": p["name"], "size": p["size"], "sha256": p["sha256"], "by": p["by"], "at": run["started_at"],
		"kind": nullable(parse.KindOf(store.Str(p, "name")))}})
	return meta
}

// store1 stores a parsed upload as a source revision and records what it became.
func (g *Ingest) store1(ctx context.Context, run store.Row, raw parse.RawDoc) (string, error) {
	rid, p := store.Str(run, "id"), store.Map(run, "params")
	raw.Meta = dated(raw, run)
	prev, err := g.latest(ctx, raw.SourceRef)
	if err != nil {
		return "", err
	}
	actx := g.Acting(ctx, "human", store.Str(p, "by"), "dropped "+store.Str(p, "name"), false)
	docID, err := g.Ingest(actx, raw)
	if err != nil {
		return "", err
	}
	doc, err := g.st.Get(ctx, Documents, docID)
	if err != nil || doc == nil {
		return "", errors.Join(err, notFound(docID))
	}
	pages := raw.Meta["pages"]
	if !parse.Truthy(pages) {
		pages = raw.Meta["slides"]
	}
	info := map[string]any{"doc_id": docID, "title": doc["title"], "source_type": doc["source_type"],
		"revision": doc["revision"], "chars": len([]rune(store.Str(doc, "body"))), "pages": pages}
	if err := g.dropBytes(ctx, rid); err != nil {
		return "", err
	}
	if prev != nil && store.Str(prev, "id") == docID && store.Str(doc, "status") == "extracted" {
		c, err := g.counts(ctx, docID)
		if err != nil {
			return "", err
		}
		info["duplicate"] = true
		return "", g.finish(ctx, rid, "done", "", merged(info, c))
	}
	return docID, g.set(ctx, rid, "", info)
}

// extract runs discovery (when on) and population over the new document and the sources still unread.
func (g *Ingest) extract(ctx context.Context, rid, docID string, models *commonv1.Models) error {
	waiting, err := g.LatestDocs(ctx, true)
	if err != nil {
		return err
	}
	docs, rest := []string{docID}, []string{docID}
	for _, d := range waiting {
		if d != docID {
			rest = append(rest, d)
		}
	}
	has, err := g.o.Extractor.HasOntology(ctx)
	if err != nil {
		return err
	}
	note := ""
	if g.discovery(ctx) {
		if note, err = g.discover(ctx, rid, docs, rest, !has, models); err != nil {
			return err
		}
		if has, err = g.o.Extractor.HasOntology(ctx); err != nil {
			return err
		}
	}
	if !has {
		return g.finish(ctx, rid, "done", "", map[string]any{"pending": true, "facts": 0, "entities": 0,
			"note": pendingNote})
	}
	if err := g.set(ctx, rid, "", map[string]any{"stage": "facts"}); err != nil {
		return err
	}
	pop, err := g.o.Extractor.Populate(ctx, rest, models)
	if err != nil {
		return err
	}
	if pop.Status != "done" {
		first := pop.Error
		if first == "" {
			first = "extraction failed"
		}
		return g.finish(ctx, rid, "failed", "The file was stored, but extraction failed: "+firstLine(first),
			map[string]any{"population_run": pop.ID})
	}
	c, err := g.counts(ctx, docID)
	if err != nil {
		return err
	}
	c["population_run"] = pop.ID
	if note != "" {
		c["note"] = note
	}
	return g.finish(ctx, rid, "done", "", c)
}

// discover runs discovery: over every unread source when there is no ontology yet (one file rarely repeats itself
// enough to propose one), else over the new document. It returns the note to keep when it failed.
func (g *Ingest) discover(ctx context.Context, rid string, docs, rest []string, cold bool,
	models *commonv1.Models) (string, error) {
	if err := g.set(ctx, rid, "", map[string]any{"stage": "schema"}); err != nil {
		return "", err
	}
	over := docs
	if cold {
		over = rest
	}
	d, err := g.o.Extractor.Discover(ctx, over, models)
	if err != nil {
		return "", err
	}
	if err := g.set(ctx, rid, "", map[string]any{"discovery_run": d.ID}); err != nil {
		return "", err
	}
	if d.Status != "done" {
		return discoveryNote, nil
	}
	return "", nil
}
