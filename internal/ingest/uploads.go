// Files dropped on the workbench: accepted at once and read in the background. Nothing waits for a person. The upload
// is answered as soon as the bytes are stored. A job of kind ingest.parse then reads the file and stores it as a
// source revision, which is where the work of this layer ends. The state of an upload is a row in runs (kind upload),
// so it has history on both time axes, and the stage of the work is in stats.stage: queued, reading, done (or failed,
// with a reason a person can act on).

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
	"maps"
	"regexp"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/blob"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// JobKind is the kind of the job that reads an upload.
const JobKind = "ingest.parse"

// restarted is the reason given when the bytes of an upload are gone before it was read.
const restarted = "The service restarted before this file was read. Drop it again."

// notTaken is the reason given when the bytes of an upload or its place in the queue could not be stored.
const notTaken = "This file could not be taken in. Drop it again."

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
}

// payload is what the reading job carries.
type payload struct {
	Upload string `json:"upload"`
}

// Outcome is the result of the reading job: the document the file became, empty when it could not be read or when it
// became several.
type Outcome struct {
	DocumentID string `json:"document_id"`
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
	d.Name, d.By, d.Modified = CleanName(d.Name), cleanText(d.By), cleanText(d.Modified)
	format := parse.KindOf(d.Name)
	if format == "" {
		format = "unsupported"
	}
	out, err := g.accept(ctx, d, then)
	if errors.Is(err, fault.ErrInvalid) || errors.Is(err, fault.ErrTooLarge) {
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
		return UploadView{}, fault.Of(ErrUnreadKind, "%s: this kind of file is not read. Drop %s.", d.Name,
			strings.Join(parse.Supported(), ", "))
	}
	if len(d.Data) == 0 {
		return UploadView{}, fault.Invalid("%s is empty.", d.Name)
	}
	if limit := g.maxMB(ctx); len(d.Data) > limit*1024*1024 {
		return UploadView{}, fault.TooLarge("%s is larger than %d MB.", d.Name, limit)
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
		"ref": "upload:" + d.Name, "modified": loose.NilIfBlank(d.Modified)}
	actx := g.Acting(ctx, "human", by, "dropped "+d.Name, false)
	rid, err := g.st.Insert(actx, runTable, store.Row{"kind": "upload", "status": "queued", "params": params,
		"stats": map[string]any{"stage": "queued"}, "started_at": store.Now()})
	if err != nil {
		return UploadView{}, err
	}
	if err := g.pass(ctx, rid, d.Data, then); err != nil {
		return UploadView{}, errors.Join(err, g.finish(context.WithoutCancel(ctx), rid, "failed", notTaken, nil))
	}
	return g.Upload(ctx, rid)
}

// pass stores the bytes of a recorded upload and passes the upload on.
func (g *Ingest) pass(ctx context.Context, rid string, data []byte, then next) error {
	key, err := blob.Key(g.st.Scope(), "uploads/"+rid)
	if err != nil {
		return err
	}
	if _, err := g.o.Blobs.Put(ctx, key, bytes.NewReader(data), "application/octet-stream"); err != nil {
		return err
	}
	return then(ctx, key, payload{Upload: rid})
}

// enqueue queues the job that reads an upload.
func (g *Ingest) enqueue(ctx context.Context, key string, p payload) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = g.o.Jobs.Enqueue(ctx, g.st.Scope(), jobs.Job{Kind: JobKind, Payload: raw, BlobKey: key,
		DedupeKey: p.Upload})
	return err
}

// set merges stats into an upload and may change its status.
func (g *Ingest) set(ctx context.Context, rid, status string, stats map[string]any) error {
	r, err := g.st.Get(ctx, runTable, rid)
	if err != nil || r == nil {
		return err
	}
	vals := store.Row{"stats": merged(store.Map(r, "stats"), stats)}
	if status != "" {
		vals["status"], vals["error"], vals["finished_at"] = status, nil, nil
	}
	_, err = g.st.Update(ctx, runTable, expr.Eq("id", rid), "", vals)
	return err
}

// finish closes an upload with a status, a reason and its last stats, and lets its bytes go.
func (g *Ingest) finish(ctx context.Context, rid, status, reason string, stats map[string]any) error {
	if err := g.end(ctx, rid, status, reason, stats); err != nil {
		return err
	}
	return g.dropBytes(ctx, rid)
}

// end closes an upload with a status, a reason and its last stats.
func (g *Ingest) end(ctx context.Context, rid, status, reason string, stats map[string]any) error {
	r, err := g.st.Get(ctx, runTable, rid)
	if err != nil || r == nil {
		return err
	}
	s := merged(store.Map(r, "stats"), stats)
	s["stage"] = status
	_, err = g.st.Update(ctx, runTable, expr.Eq("id", rid), "", store.Row{"status": status,
		"error": loose.NilIfBlank(reason), "finished_at": store.Now(), "stats": s})
	return err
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
	maps.Copy(out, a)
	maps.Copy(out, b)
	return out
}

// Handle is the job handler of JobKind: it reads one upload, and its result is an Outcome. A file that cannot be
// read or stored fails its upload with a reason. Any other error is returned so the job is retried, and the last
// attempt fails the upload too.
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
		g = h
	}
	out, err := g.handle(ctx, p)
	if err != nil && j.MaxAttempts > 0 && j.Attempts >= j.MaxAttempts {
		reason := fmt.Sprintf("This file could not be read or stored after %d tries (%s).", j.Attempts, short(err))
		err = errors.Join(err, g.end(context.WithoutCancel(ctx), p.Upload, "failed", reason,
			map[string]any{again: true}))
	}
	return out, err
}

// again marks a failed upload that still has its bytes, in its stats. Its dead job can be given new attempts.
const again = "again"

// short is the message of an error, cut to what a person reads.
func short(err error) string {
	msg := []rune(err.Error())
	return string(msg[:min(len(msg), 200)])
}

// Permanent tells whether storing the same source again would fail the same way. It would when the request is refused,
// or when the database says that a value is wrong (SQLSTATE class 22) or over a limit of its own (class 54).
func Permanent(err error) bool {
	var state interface{ SQLState() string }
	if errors.As(err, &state) {
		return strings.HasPrefix(state.SQLState(), "22") || strings.HasPrefix(state.SQLState(), "54")
	}
	return errors.Is(err, fault.ErrInvalid)
}

// waits tells whether an upload is still to be read.
func waits(run store.Row) bool {
	switch store.Str(run, "status") {
	case "queued", "running":
		return true
	}
	return store.Bool(store.Map(run, "stats"), again)
}

// handle reads one upload of this scope. One that was read before answers with its document again.
func (g *Ingest) handle(ctx context.Context, p payload) (json.RawMessage, error) {
	run, err := g.st.Get(ctx, runTable, p.Upload)
	if err != nil || run == nil {
		return nil, err
	}
	docID := store.Str(store.Map(run, "stats"), "doc_id")
	if waits(run) {
		if docID, err = g.read(ctx, run); err != nil {
			return nil, err
		}
	}
	return json.Marshal(Outcome{DocumentID: docID})
}

// read parses one file and stores it as a source, or as one for each record in it. It returns the document, or "" for a
// file that failed or became several.
func (g *Ingest) read(ctx context.Context, run store.Row) (string, error) {
	rid, p := store.Str(run, "id"), store.Map(run, "params")
	known := store.Str(store.Map(run, "stats"), "doc_id")
	if err := g.set(ctx, rid, "running", map[string]any{"stage": "reading", again: false}); err != nil {
		return "", err
	}
	data, err := g.bytesOf(ctx, rid)
	switch {
	case errors.Is(err, blob.ErrNotFound) && known != "":
		return known, g.finish(ctx, rid, "done", "", nil)
	case errors.Is(err, blob.ErrNotFound):
		return "", g.finish(ctx, rid, "failed", restarted, nil)
	case err != nil:
		return "", err
	}
	raws, err := parse.All(ctx, store.Str(p, "name"), data, store.Str(p, "ref"))
	var bad *parse.Unreadable
	switch {
	case errors.As(err, &bad):
		return "", g.finish(ctx, rid, "failed", bad.Msg, nil)
	case ctx.Err() != nil:
		return "", ctx.Err()
	case err != nil:
		return "", g.finish(ctx, rid, "failed", "This file could not be read ("+short(err)+").", nil)
	}
	docID := ""
	if len(raws) == 1 {
		docID, err = g.store1(ctx, run, raws[0])
	} else {
		err = g.storeMany(ctx, run, raws)
	}
	if Permanent(err) {
		return "", g.finish(ctx, rid, "failed", "This file was read but could not be stored ("+short(err)+").", nil)
	}
	return docID, err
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

// metaUpload is the key of a document's metadata that says which file it came from and who dropped it.
const metaUpload = "upload"

// dated gives a parsed file its date (the document's own, else the file's, else the day it was dropped, the first of
// them that is a day of the calendar) and the upload's details.
func dated(raw parse.RawDoc, run store.Row) map[string]any {
	p := store.Map(run, "params")
	date, source := dayOf(raw.Meta["date"]), "document"
	if _, fields := record.Of(raw.Meta); fields {
		date = momentOf(raw.Meta["date"])
	}
	if date == "" {
		date, source = dayOf(p["modified"]), "file"
	}
	if date == "" {
		date, source = dayOf(store.Now()), "upload"
	}
	meta := merged(raw.Meta, map[string]any{"date": date, "date_source": source, metaUpload: map[string]any{
		"name": p["name"], "size": p["size"], "sha256": p["sha256"], "by": p["by"], "at": run["started_at"],
		"kind": loose.NilIfBlank(parse.KindOf(store.Str(p, "name")))}})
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
	doc, err := g.st.Get(ctx, docTable, docID)
	if err != nil || doc == nil {
		return "", errors.Join(err, fault.Missing(docID))
	}
	pages := raw.Meta["pages"]
	if !loose.Present(pages) {
		pages = raw.Meta["slides"]
	}
	info := map[string]any{"doc_id": docID, "title": doc["title"], "source_type": doc["source_type"],
		"revision": doc["revision"], "chars": len([]rune(store.Str(doc, "body"))), "pages": pages}
	if prev != nil && store.Str(prev, "id") == docID {
		info["duplicate"] = true
	}
	return docID, g.finish(ctx, rid, "done", "", info)
}

// storeMany stores the records of an upload as a source each, and records how many there are. Whoever follows the
// documents hears of them once, at the end. A second try finds the ones that are stored already.
func (g *Ingest) storeMany(ctx context.Context, run store.Row, raws []parse.RawDoc) error {
	p := store.Map(run, "params")
	actx := g.Acting(ctx, "human", store.Str(p, "by"), "dropped "+store.Str(p, "name"), false)
	fresh, chars := 0, 0
	for _, raw := range raws {
		raw.Meta = dated(raw, run)
		prev, err := g.latest(ctx, raw.SourceRef)
		if err != nil {
			return err
		}
		id, err := g.put(actx, raw)
		if err != nil {
			return err
		}
		if store.Str(prev, "id") != id {
			fresh++
		}
		chars += len([]rune(raw.Body))
	}
	g.changed(ctx)
	info := map[string]any{"title": p["name"], "records": len(raws), "chars": chars}
	if fresh == 0 {
		info["duplicate"] = true
	}
	return g.finish(ctx, store.Str(run, "id"), "done", "", info)
}
