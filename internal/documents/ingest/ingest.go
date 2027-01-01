// Package ingest turns sources into documents. Every source becomes an immutable, revisioned document with a canonical
// text body. Segments (speaker turns, page sections, tables) and chunks carry offsets into that body, so each extracted
// fact can cite a stable span. PII is redacted before anything is stored. Files dropped on the workbench are stored at
// once and read in the background. It is the lower of the two layers: it needs no model, knows nothing of facts and
// entities, and what is read out of documents follows its change feed (ports/documents, ingest.go).
package ingest

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/structpb"

	ingestv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ingest/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ingest/v1/ingestv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/outbound"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/blob"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/search"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// ErrUnreadKind is the kind of refusal of a file whose format nothing here reads. It is an invalid request too.
var ErrUnreadKind = fault.Invalid("this kind of file is not read")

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
	Embedder func(ctx context.Context) (docs.Embedder, error)
}

// Ingest is the domain over its store for one scope.
type Ingest struct {
	st   *store.Store
	o    Options
	find *docs.Finder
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
	g.find = docs.NewFinder(g.Library(), docs.FinderOptions{Index: o.Index, DB: d, Embedder: o.Embedder})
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
// makes revision n+1 and supersedes the previous one. What no store can hold is taken out first. The same
// body with another period, or that cancels something else, stays the same revision. A source without a
// reference gets one from its text, so that two of them are two sources.
func (g *Ingest) Ingest(ctx context.Context, raw RawDoc) (string, error) {
	id, err := g.put(ctx, raw)
	if err == nil {
		g.changed(ctx)
	}
	return id, err
}

// put is Ingest for a caller that tells whoever follows the feed itself.
func (g *Ingest) put(ctx context.Context, raw RawDoc) (_ string, err error) {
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
	return textRef + hex.EncodeToString(sum[:8])
}

// sourceLock names the lock that keeps two changes of one source apart: two new revisions, or one and a deletion.
func sourceLock(ref string) string {
	return "source\x1f" + ref
}

// overtaken tells whether a message is older than the one that the newest revision of its source came with. That
// happens when a process that the queue has given up on still stores what it had, after another one has gone further.
func overtaken(newest store.Row, raw RawDoc) bool {
	return newest != nil && raw.Line != "" && store.Str(newest, "line") == raw.Line &&
		raw.Rank < store.Str(newest, "rank")
}

// store writes the rows of one revision unless the newest one already says the same or came later.
func (g *Ingest) store(ctx context.Context, raw RawDoc, mapping []PII) (string, error) {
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
		"revision": revision, "body": raw.Body, "meta": meta, "status": "chunked", "line": basic.NilIfBlank(raw.Line),
		"rank": basic.NilIfBlank(raw.Rank)}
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
	return store.Row{"kind": kind, "doc_id": docID, "source_ref": ref, "previous": basic.NilIfBlank(previous),
		"purged": purged, "author": name, "author_kind": by}
}

// changed tells whoever follows the feed that it grew.
func (g *Ingest) changed(ctx context.Context) {
	if g.o.Changed != nil {
		g.o.Changed(ctx, g.st.Scope())
	}
}

// storeParts writes the segments, chunks and PII map of a new revision.
func (g *Ingest) storeParts(ctx context.Context, id string, raw RawDoc, mapping []PII) error {
	segs := make([]store.Row, len(raw.Segments))
	for i, s := range raw.Segments {
		meta := s.Meta
		if meta == nil {
			meta = map[string]any{}
		}
		segs[i] = store.Row{"doc_id": id, "idx": i, "start": s.Start, "end": s.End, "kind": s.Kind,
			"speaker": basic.NilIfBlank(s.Speaker), "role": basic.NilIfBlank(s.Role),
			"heading": basic.NilIfBlank(s.Heading),
			"t_start": basic.NilIfBlank(s.TStart), "meta": meta}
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

// Bundle holds documents of one scope on their way into another, with what is cut from them.
type Bundle struct {
	docs                           []store.Row
	segments, chunks, pii, cancels map[string][]store.Row
}

// Pack reads documents to take them to another scope: those with some ids, or all of them when all is set.
func (g *Ingest) Pack(ctx context.Context, ids []string, all bool) (*Bundle, error) {
	where, of := expr.In("id", ids...), expr.In("doc_id", ids...)
	if all {
		where, of = nil, nil
	}
	b := &Bundle{}
	var err error
	if b.docs, err = g.st.Rows(ctx, docTable, store.Query{Where: where, Order: []expr.Order{expr.Asc("source_ref"),
		expr.Asc("revision")}}); err != nil {
		return nil, err
	}
	for t, into := range map[*store.Table]*map[string][]store.Row{segmentTable: &b.segments, chunkTable: &b.chunks,
		piiTable: &b.pii, cancelTable: &b.cancels} {
		rows, err := g.st.Rows(ctx, t, store.Query{Where: of})
		if err != nil {
			return nil, err
		}
		*into = map[string][]store.Row{}
		for _, r := range rows {
			(*into)[store.Str(r, "doc_id")] = append((*into)[store.Str(r, "doc_id")], r)
		}
	}
	return b, nil
}

// Len is how many documents a bundle holds.
func (b *Bundle) Len() int { return len(b.docs) }

// Unpack stores the documents of a bundle under the ids and times they had, and returns the id that each has here and
// the ids of the new ones. A document that is here already, with the same source and text, is that one. Another text
// under the same source reference gets the name of where it came from behind the reference. The caller tells whoever
// follows the feed.
func (g *Ingest) Unpack(ctx context.Context, b *Bundle, from string) (ids map[string]string, added []string,
	err error) {
	ctx, done := telemetry.Work(ctx, "ingest", "unpack")
	defer func() { done(err) }()
	have, err := g.st.Rows(ctx, docTable, store.Query{Cols: []string{"id", "source_ref", "body"}})
	if err != nil {
		return nil, nil, err
	}
	taken, byRef := map[string]bool{}, map[string][]store.Row{}
	for _, d := range have {
		taken[store.Str(d, "id")] = true
		byRef[store.Str(d, "source_ref")] = append(byRef[store.Str(d, "source_ref")], d)
	}
	ids = map[string]string{}
	rows := map[*store.Table][]store.Row{}
	for _, d := range b.docs {
		id, ref := store.Str(d, "id"), store.Str(d, "source_ref")
		for _, h := range byRef[ref] {
			if store.Str(h, "body") == store.Str(d, "body") {
				ids[id] = store.Str(h, "id")
			}
		}
		if ids[id] != "" {
			continue
		}
		d = store.Copy(d)
		if ids[id] = id; taken[id] {
			ids[id] = textutil.NewIDIn(ctx, "doc")
		}
		for n := 1; len(byRef[store.Str(d, "source_ref")]) > 0; n++ {
			d["source_ref"] = fmt.Sprintf("%s (%s)", ref, strings.TrimSuffix(fmt.Sprintf("%s %d", from, n), " 1"))
		}
		d["id"], d["line"], d["rank"] = ids[id], nil, nil
		added = append(added, ids[id])
		rows[docTable] = append(rows[docTable], d)
		rows[eventTable] = append(rows[eventTable], event(ctx, documents.Put, ids[id], store.Str(d, "source_ref"), "",
			false))
		for t, parts := range map[*store.Table][]store.Row{segmentTable: b.segments[id], chunkTable: b.chunks[id],
			piiTable: b.pii[id], cancelTable: b.cancels[id]} {
			for _, p := range parts {
				p = store.Copy(p)
				delete(p, "id")
				p["doc_id"] = ids[id]
				rows[t] = append(rows[t], p)
			}
		}
	}
	for _, t := range []*store.Table{docTable, segmentTable, chunkTable, piiTable, cancelTable, eventTable} {
		if err := g.st.InsertMany(ctx, t, rows[t]); err != nil {
			return nil, nil, err
		}
	}
	return ids, added, nil
}

// Content parses text in a format that package parse reads and stores it as a document.
func (g *Ingest) Content(ctx context.Context, content, format, ref, title string, meta map[string]any) (string,
	error) {
	if meta == nil {
		meta = map[string]any{}
	}
	raw, err := Content(ctx, content, format, ref, title, meta)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", fault.Invalid("%v", err)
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

// Removing a source. Deleting a document is a statement on the transaction axis: from now on it is no longer part of
// what we know. Nothing is erased: every revision of the source, its segments, chunks and PII map leave current
// belief (their versions get tx_to). The change feed says so, and whoever derived something from the document settles
// that on its own. Asking what was believed before the deletion still returns all of it. Purge additionally erases
// the stored text of the source from the version log, for the case where the content itself must go.

// Deletion is what deleting a document did: the revisions that went, and with purge how many versions lost their words.
type Deletion struct {
	Documents      []string `json:"documents"`
	SourceRef      string   `json:"-"`
	PurgedVersions *int     `json:"purged_versions,omitempty"`
}

// DeleteDocument deletes every revision of a document's source. author defaults to reviewer and kind to human.
func (g *Ingest) DeleteDocument(ctx context.Context, docID, author, kind string, purge bool) (*Deletion, error) {
	if author == "" {
		author = "reviewer"
	}
	if kind == "" {
		kind = "human"
	}
	doc, err := g.st.Get(ctx, docTable, docID)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, fault.Missing(docID)
	}
	ref := store.Str(doc, "source_ref")
	out := &Deletion{SourceRef: ref}
	actx := g.Acting(ctx, kind, author, "source "+ref+" deleted", true)
	err = g.alone(actx, ref, false, func(ctx context.Context) error {
		return g.deleteSource(ctx, docID, out, purge)
	})
	if err != nil {
		return nil, err
	}
	g.changed(ctx)
	return out, nil
}

// deleteSource removes every revision the source has now and, with purge, erases their words. Both happen or neither
// does, so a purge that failed can be asked for again.
func (g *Ingest) deleteSource(ctx context.Context, docID string, out *Deletion, purge bool) error {
	docs, err := g.st.Rows(ctx, docTable, store.Query{Where: expr.Eq("source_ref", out.SourceRef),
		Cols: []string{"id"}})
	if err != nil {
		return err
	}
	if len(docs) == 0 {
		return fault.Missing(docID)
	}
	out.Documents = make([]string, len(docs))
	for i, d := range docs {
		out.Documents[i] = store.Str(d, "id")
	}
	if err := g.remove(ctx, out, purge); err != nil {
		return err
	}
	if err := g.uncancel(ctx, out.SourceRef); err != nil || !purge {
		return err
	}
	if err := g.purgeUploads(ctx, out.Documents); err != nil {
		return err
	}
	n, err := g.PurgeText(ctx, out.Documents)
	out.PurgedVersions = &n
	return err
}

// purgeUploads erases the title of the documents from the uploads that they came from, now and in earlier versions. The
// name of the file stays: it is the reference of the source.
func (g *Ingest) purgeUploads(ctx context.Context, docIDs []string) error {
	rows, err := g.st.Rows(ctx, runTable, store.Query{Where: expr.InField("stats", "doc_id", docIDs...)})
	if err != nil || len(rows) == 0 {
		return err
	}
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = store.Str(r, "id")
		if _, err := g.st.Update(ctx, runTable, expr.Eq("id", ids[i]), "",
			store.Row{"stats": withoutTitle(store.Map(r, "stats"))}); err != nil {
			return err
		}
	}
	_, err = g.st.Redact(ctx, expr.And(expr.Eq("kind", runTable.Name), expr.In("id", ids...)),
		func(_ string, data map[string]any) (map[string]any, []string) {
			return merged(data, map[string]any{"stats": withoutTitle(store.Map(data, "stats"))}), nil
		})
	return err
}

// withoutTitle is what a purge leaves of what an upload became.
func withoutTitle(stats map[string]any) map[string]any {
	if !basic.Present(stats["title"]) {
		return stats
	}
	return merged(stats, map[string]any{"title": purged})
}

// remove deletes the documents and what is cut from them, and tells the feed.
func (g *Ingest) remove(ctx context.Context, d *Deletion, purge bool) error {
	ids := d.Documents
	for _, t := range []*store.Table{chunkTable, segmentTable, piiTable} {
		if _, err := g.st.Delete(ctx, t, expr.In("doc_id", ids...)); err != nil {
			return err
		}
	}
	if _, err := g.st.Delete(ctx, docTable, expr.In("id", ids...)); err != nil {
		return err
	}
	ev := make([]store.Row, len(ids))
	for i, id := range ids {
		ev[i] = event(ctx, documents.Deleted, id, d.SourceRef, "", purge)
	}
	return g.st.InsertMany(ctx, eventTable, ev)
}

// purged stands where a purge erased words.
const purged = "[purged]"

var purgedKeys = map[string]bool{"quote": true, "context": true, "text": true, "title": true, "token": true,
	"label": true, "speaker": true, "heading": true}

// PurgeText erases the stored words of deleted sources from the version log of documents, segments, chunks and
// the PII map: the versions stay (so counts and intervals still add up) with their text replaced by a marker, and
// the hashed text they point at is deleted. It cannot be undone.
func (g *Ingest) PurgeText(ctx context.Context, docIDs []string) (int, error) {
	where := expr.And(expr.In("kind", "documents", "segments", "chunks", "pii_map"),
		expr.Or(expr.InField("data", "doc_id", docIDs...), expr.And(expr.Eq("kind", "documents"),
			expr.In("id", docIDs...))))
	return g.st.Redact(ctx, where, purgeOne)
}

// purgeOne erases the words of one version and names the hashed text it points at.
func purgeOne(kind string, data map[string]any) (map[string]any, []string) {
	red := make(map[string]any, len(data))
	var shas []string
	for k, val := range data {
		red[k] = val
		if purgedKeys[k] && basic.Present(val) {
			red[k] = purged
		}
		if sha, ok := val.(string); ok && sha != "" && strings.HasSuffix(k, "_sha") {
			shas = append(shas, sha)
		}
	}
	switch kind {
	case "documents":
		red["meta"] = keptMeta(store.Map(data, "meta"))
	case "segments":
		red["meta"] = map[string]any{}
	}
	return red, shas
}

// Chunking: structure-aware spans of a document body that extraction reads one at a time. Offsets count code
// points, as everywhere else in a document.

// maxChunkChars is the default longest chunk, about 1,200 tokens.
const maxChunkChars = 4800

// span is one chunk's [Start, End) in the body.
type span struct {
	Start, End int
}

// makeChunks cuts a document into spans: whole speaker turns up to maxChars with one turn of overlap, or one page
// section per chunk. A turn or a section over maxChars, and a body with no structure, is cut into several.
func makeChunks(raw RawDoc, maxChars int) []span {
	body := []rune(raw.Body)
	var spans []span
	if raw.SourceType == "transcript" {
		spans = turnChunks(raw.Segments, body, maxChars, 1)
	} else {
		spans = sectionChunks(raw.Segments, body, maxChars)
	}
	if len(spans) == 0 {
		return cutUp(nil, body, 0, len(body), maxChars)
	}
	return spans
}

// cutUp adds [a, end) to the spans, in parts of at most maxChars that end at the last line break that fits, else at
// the last space, else where the room is used up. A row of a table that is too long is cut between two cells, and in a
// way that the rest does not begin like a row, because its first cell is not what the row is about.
func cutUp(spans []span, body []rune, a, end, maxChars int) []span {
	line := -1
	for end-a > maxChars {
		room := slice(body, a, a+maxChars)
		cut := lastIn(room, isBreak)
		if cut <= 0 {
			if line < 0 {
				line = lastIn(body[:a], isBreak) + 1
			}
			cut = cellEnd(body, line, a, len(room))
		} else {
			line = a + cut + 1
		}
		if cut <= 0 {
			cut = lastIn(room, isSpace)
		}
		if cut <= 0 {
			cut = maxChars - 1
		}
		spans = append(spans, span{a, a + cut + 1})
		a += cut + 1
	}
	if !blank(slice(body, a, end)) {
		spans = append(spans, span{a, end})
	}
	return spans
}

// cellEnd is where the last whole cell in the room ends when the room lies in a row of a table, -1 when it does not.
// row is where the line of the room starts.
func cellEnd(body []rune, row, a, room int) int {
	if row >= len(body) || body[row] != '|' {
		return -1
	}
	return lastIn(body[a:a+room], func(r rune) bool { return r == '|' })
}

// turnChunks groups whole turns into chunks that start at the beginning of a line.
func turnChunks(segs []Segment, body []rune, maxChars, overlap int) []span {
	var turns []Segment
	for _, s := range segs {
		if s.Kind == "turn" {
			turns = append(turns, s)
		}
	}
	var spans []span
	for i := 0; i < len(turns); {
		j := i
		lineStart := lastIn(slice(body, 0, turns[i].Start), isBreak) + 1
		for j+1 < len(turns) && turns[j+1].End-lineStart <= maxChars {
			j++
		}
		spans = cutUp(spans, body, lineStart, min(len(body), turns[j].End+1), maxChars+1)
		if j+1 >= len(turns) {
			break
		}
		i = max(i+1, j+1-overlap)
	}
	return spans
}

// sectionChunks gives each section, and the fields of a record, a chunk, or several when it is long.
func sectionChunks(segs []Segment, body []rune, maxChars int) []span {
	var spans []span
	for _, s := range segs {
		if s.Kind == "section" || s.Kind == record.Kind {
			spans = cutUp(spans, body, s.Start, s.End, maxChars)
		}
	}
	return spans
}

// lastIn is the place of the last code point of a kind, -1 when there is none.
func lastIn(text []rune, kind func(rune) bool) int {
	for i := len(text) - 1; i >= 0; i-- {
		if kind(text[i]) {
			return i
		}
	}
	return -1
}

// isBreak tells whether a code point ends a line.
func isBreak(r rune) bool { return r == '\n' }

// slice is a part of a text by code points, with its bounds clamped.
func slice(body []rune, a, b int) []rune {
	a, b = max(0, min(a, len(body))), max(0, min(b, len(body)))
	if a >= b {
		return nil
	}
	return body[a:b]
}

// blank tells whether text is empty or only whitespace.
func blank(text []rune) bool {
	for _, r := range text {
		if !isSpace(r) {
			return false
		}
	}
	return true
}

// isSpace tells whether a code point is whitespace.
func isSpace(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\v', '\f', '\r', 0x1c, 0x1d, 0x1e, 0x1f, 0x85, 0xa0, 0x1680, 0x2028, 0x2029, 0x202f,
		0x205f, 0x3000:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

// What a source may bring that no store can hold: NUL characters, broken UTF-8 and dates that are no days. All three
// are taken out before anything is stored, so that a source is never refused for them.

// nul is the one character that a Postgres text cannot hold.
const nul = "\x00"

// cleanText leaves NUL characters out and puts the replacement character for every byte that is not UTF-8.
func cleanText(s string) string {
	if !utf8.ValidString(s) {
		s = string([]rune(s))
	}
	return strings.ReplaceAll(s, nul, "")
}

// changedValue changes every text inside a JSON value. It works on a copy.
func changedValue(v any, change func(string) string) any {
	switch x := v.(type) {
	case string:
		return change(x)
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = changedValue(item, change)
		}
		return out
	case map[string]any:
		return changedTexts(x, change)
	}
	return v
}

// changedTexts changes the names and the values of metadata. It works on a copy.
func changedTexts(m map[string]any, change func(string) string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[change(k)] = changedValue(v, change)
	}
	return out
}

// cleaned is a parsed source without what no store can hold. A document whose date is left out is valid from the day
// it was stored.
func cleaned(raw RawDoc) RawDoc {
	gone := nulsOf(raw.Body)
	raw.Body, raw.Title, raw.SourceRef = cleanText(raw.Body), cleanText(raw.Title), cleanText(raw.SourceRef)
	raw.SourceType = cleanText(raw.SourceType)
	raw.Meta = changedTexts(raw.Meta, cleanText)
	cleanDate(raw.Meta)
	cleanPeriod(raw.SourceRef, raw.Meta)
	segs := make([]Segment, len(raw.Segments))
	for i, s := range raw.Segments {
		s.Start, s.End = s.Start-countBefore(gone, s.Start), s.End-countBefore(gone, s.End)
		s.Kind, s.Speaker, s.Role = cleanText(s.Kind), cleanText(s.Speaker), cleanText(s.Role)
		s.Heading, s.TStart = cleanText(s.Heading), cleanText(s.TStart)
		s.Meta = changedTexts(s.Meta, cleanText)
		segs[i] = s
	}
	raw.Segments = segs
	return raw
}

// cleanDate turns a date that is a month or a year into its first day, and leaves one out that is no day.
func cleanDate(meta map[string]any) {
	given, ok := meta["date"].(string)
	if !ok || given == "" {
		return
	}
	day := dayOf(given)
	switch {
	case day == "":
		delete(meta, "date")
	case !realDay(given):
		meta["date"] = day
	}
}

// nulsOf lists where the NUL characters of a text are, in code points.
func nulsOf(s string) []int {
	if !strings.Contains(s, nul) {
		return nil
	}
	var at []int
	for i, r := range []rune(s) {
		if r == 0 {
			at = append(at, i)
		}
	}
	return at
}

// countBefore counts the positions of a sorted list that come before one.
func countBefore(sorted []int, at int) int {
	return sort.SearchInts(sorted, at)
}

// dayOf is the day that a date, a month, a year or an instant begins with, as the source wrote it. It is empty for
// anything that is not on the calendar.
func dayOf(v any) string {
	if !basic.Present(v) {
		return ""
	}
	given := strings.TrimSpace(fmt.Sprint(v))
	norm, err := bitemporal.NormTime(given)
	if err != nil || !realDay(norm) {
		return ""
	}
	if realDay(given) {
		return given[:len(time.DateOnly)]
	}
	return norm[:len(time.DateOnly)]
}

// realDay tells whether a text begins with a day between the years 1 and 9999.
func realDay(s string) bool {
	if len(s) < len(time.DateOnly) {
		return false
	}
	t, err := time.Parse(time.DateOnly, s[:len(time.DateOnly)])
	return err == nil && t.Year() >= 1
}

// What a cloned namespace must not take over from its source as it was: uploads that were still being read.

// CloseClonedRuns ends the uploads that were under way at the moment of the clone: the file is read in the source only.
func CloseClonedRuns(ctx context.Context, _, to *store.Store) error {
	_, err := to.Update(ctx, runTable, expr.In("status", "queued", "running"), "", store.Row{"status": "failed",
		"error":       "This namespace was cloned while the file was being read. Drop the file again to add it here.",
		"finished_at": store.Now()})
	return err
}

// The Confluence Cloud connector (REST v2): the pages of a space, newest change first, each stored as a document
// whose upstream version number travels in its metadata. Links are followed only on the site the caller named, so
// the credentials never go to another host, and a site inside the private network is refused unless the operator allows
// it.

// Confluence is one space of a Confluence Cloud site.
type Confluence struct {
	BaseURL  string
	Email    string
	APIToken string
	SpaceID  string

	http *http.Client
}

// answerWait is how long one answer of a site may take.
const answerWait = 30 * time.Second

// confluenceVersion is the version of a page.
type confluenceVersion struct {
	Number    any    `json:"number"`
	CreatedAt string `json:"createdAt"`
}

// confluencePage is a page, with its body when it was asked for.
type confluencePage struct {
	ID       string            `json:"id"`
	Title    *string           `json:"title"`
	SpaceID  any               `json:"spaceId"`
	ParentID any               `json:"parentId"`
	Version  confluenceVersion `json:"version"`
	Body     struct {
		Storage struct {
			Value string `json:"value"`
		} `json:"storage"`
	} `json:"body"`
}

// get reads one JSON answer of the site.
func (c Confluence) get(ctx context.Context, path string, out any) error {
	base, err := url.Parse(strings.TrimRight(c.BaseURL, "/"))
	if err != nil {
		return fault.Invalid("base_url: %v", err)
	}
	u, err := base.Parse(path)
	if err != nil || u.Host != base.Host || u.Scheme != base.Scheme {
		return fault.Invalid("confluence linked to another site")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.Email, c.APIToken)
	res, err := c.http.Do(req)
	if err != nil {
		return fault.Invalid("cannot reach confluence: %v", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fault.Invalid("confluence answered %s", res.Status)
	}
	if err := json.NewDecoder(res.Body).Decode(out); err != nil {
		return fmt.Errorf("confluence: %w", err)
	}
	return nil
}

// changed lists the ids of the pages changed after since (every page when empty), newest first.
func (c Confluence) changed(ctx context.Context, since string) ([]string, error) {
	var refs []string
	next := "/wiki/api/v2/spaces/" + url.PathEscape(c.SpaceID) + "/pages?limit=100&sort=-modified-date"
	for next != "" {
		var list struct {
			Results []confluencePage `json:"results"`
			Links   struct {
				Next string `json:"next"`
			} `json:"_links"`
		}
		if err := c.get(ctx, next, &list); err != nil {
			return nil, err
		}
		for _, p := range list.Results {
			if since != "" && p.Version.CreatedAt <= since {
				return refs, nil
			}
			refs = append(refs, p.ID)
		}
		next = list.Links.Next
	}
	return refs, nil
}

// fetch reads one page.
func (c Confluence) fetch(ctx context.Context, ref string) (RawDoc, error) {
	var p confluencePage
	if err := c.get(ctx, "/wiki/api/v2/pages/"+url.PathEscape(ref)+"?body-format=storage", &p); err != nil {
		return RawDoc{}, err
	}
	title := ref
	if p.Title != nil {
		title = *p.Title
	}
	day := p.Version.CreatedAt
	meta := map[string]any{"space_id": p.SpaceID, "upstream_version": p.Version.Number,
		"date": day[:min(10, len(day))], "parent_id": p.ParentID}
	return Content(ctx, p.Body.Storage.Value, "confluence_storage", "confluence:"+ref, title, meta)
}

// SyncConfluence stores the pages of a space changed after since and returns the document ids.
func (g *Ingest) SyncConfluence(ctx context.Context, c Confluence, since string) ([]string, error) {
	if err := outbound.CheckURL(c.BaseURL, g.o.PrivateHosts); err != nil {
		return nil, fault.Invalid("base_url: %v", err)
	}
	c.http = outbound.Client("confluence", answerWait, g.o.PrivateHosts)
	refs, err := c.changed(ctx, since)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(refs))
	for _, ref := range refs {
		raw, err := c.fetch(ctx, ref)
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

// Conversions between stored rows and the protobuf messages of argus.ingest.v1. Metadata values are JSON-encoded
// unless they are strings, both ways.

// kinds maps a source type to its DocKind.
var kinds = map[string]ingestv1.DocKind{"transcript": ingestv1.DocKind_DOC_KIND_TRANSCRIPT,
	"page": ingestv1.DocKind_DOC_KIND_PAGE, "file": ingestv1.DocKind_DOC_KIND_FILE}

// sourceType is the source type of a DocKind, page when unset.
func sourceType(k ingestv1.DocKind) string {
	for t, v := range kinds {
		if v == k {
			return t
		}
	}
	return "page"
}

// encodeMeta turns metadata into strings: strings as they are, anything else as JSON.
func encodeMeta(m map[string]any) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if s, ok := v.(string); ok {
			out[k] = s
			continue
		}
		b, err := json.Marshal(v)
		if err != nil {
			b = []byte(fmt.Sprint(v))
		}
		out[k] = string(b)
	}
	return out
}

// decodeMeta reads metadata back: values that are JSON are decoded, the rest stay strings.
func decodeMeta(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		var x any
		if json.Unmarshal([]byte(v), &x) == nil {
			out[k] = x
		} else {
			out[k] = v
		}
	}
	return out
}

// docMessage shapes a document, with its body and segments when they are wanted.
func docMessage(d *documents.Document, body bool) *ingestv1.Document {
	sum := sha256.Sum256([]byte(d.Body))
	status := "chunked"
	if d.Superseded {
		status = superseded
	}
	m := &ingestv1.Document{Id: d.ID, Kind: kinds[d.SourceType], Title: d.Title, SourceRef: d.SourceRef,
		Sha256: hex.EncodeToString(sum[:]), AuthoredAt: bitemporal.Stamp(d.Date),
		RecordedAt: bitemporal.Stamp(d.CreatedAt),
		Metadata:   encodeMeta(d.Meta), Revision: int32(d.Revision), Status: status}
	if body {
		m.Body = d.Body
		for _, s := range d.Segments {
			m.Blocks = append(m.Blocks, &ingestv1.Block{Kind: s.Kind, Start: int32(s.Start), End: int32(s.End),
				Speaker: s.Speaker, Heading: s.Heading, Role: s.Role, TStart: s.TStart, Meta: encodeMeta(s.Meta)})
		}
	}
	return m
}

// rawMessage shapes a parsed file that was not stored.
func rawMessage(raw RawDoc) *ingestv1.Document {
	sum := sha256.Sum256([]byte(raw.Body))
	m := &ingestv1.Document{Kind: kinds[raw.SourceType], Title: raw.Title, SourceRef: raw.SourceRef,
		Body: raw.Body, Sha256: hex.EncodeToString(sum[:]), Metadata: encodeMeta(raw.Meta)}
	if d, ok := raw.Meta["date"].(string); ok {
		m.AuthoredAt = bitemporal.Stamp(d)
	}
	for _, s := range raw.Segments {
		m.Blocks = append(m.Blocks, &ingestv1.Block{Kind: s.Kind, Start: int32(s.Start), End: int32(s.End),
			Speaker: s.Speaker, Heading: s.Heading, Role: s.Role, TStart: s.TStart, Meta: encodeMeta(s.Meta)})
	}
	return m
}

// rawOf reads a document as given, for storing without a parser.
func rawOf(m *ingestv1.PutDocumentRequest, content string) RawDoc {
	raw := RawDoc{SourceType: sourceType(m.GetKind()), SourceRef: m.GetRef(), Title: m.GetTitle(),
		Body: content, Meta: m.GetMeta().AsMap()}
	for _, b := range m.GetBlocks() {
		raw.Segments = append(raw.Segments, Segment{Start: int(b.GetStart()), End: int(b.GetEnd()),
			Kind: b.GetKind(), Speaker: b.GetSpeaker(), Role: b.GetRole(), Heading: b.GetHeading(),
			TStart: b.GetTStart(), Meta: decodeMeta(b.GetMeta())})
	}
	return raw
}

// Reading a folder of the machine that Argus runs on. Whoever may add sources can ask for it, so only the folders that
// the operator named can be read, and what lies below them. A link that leads out of such a folder is not followed.

// within opens the named folder that a path lies in, and returns the rest of the path below it.
func (g *Ingest) within(dir string) (*os.Root, string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, "", err
	}
	for _, f := range g.o.Folders {
		base, err := filepath.Abs(f)
		if err != nil {
			return nil, "", err
		}
		rel, err := filepath.Rel(base, abs)
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		root, err := os.OpenRoot(base)
		if err != nil {
			return nil, "", fault.Invalid("cannot read the folder: %v", err)
		}
		return root, filepath.ToSlash(rel), nil
	}
	return nil, "", fault.Invalid("this folder cannot be read: it is in none of the sync_folders of argus.yaml")
}

// SyncDirectory stores every file under a folder that can be read, in path order. It returns the ids of the documents,
// and a line for each file that failed. The reference of a file is its path below the folder that the operator named.
func (g *Ingest) SyncDirectory(ctx context.Context, dir string) (ids, failed []string, err error) {
	root, below, err := g.within(dir)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = root.Close() }()
	var names []string
	err = fs.WalkDir(root.FS(), below, func(name string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && KindOf(d.Name()) != "" {
			names = append(names, name)
		}
		return err
	})
	if err != nil {
		return nil, nil, fault.Invalid("cannot read the folder: %v", err)
	}
	ids, failed = []string{}, []string{}
	named := sync.OnceValue(func() map[string]int { return countNames(root) })
	for _, name := range names {
		stored, why, err := g.syncFile(ctx, root, name, named)
		switch {
		case err != nil:
			return ids, failed, err
		case why != nil:
			failed = append(failed, name+": "+short(why))
		default:
			ids = append(ids, stored...)
		}
	}
	return ids, failed, nil
}

// countNames counts the files of each name in a folder and everything below it. What cannot be opened is left out.
func countNames(root *os.Root) map[string]int {
	out := map[string]int{}
	_ = fs.WalkDir(root.FS(), ".", func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out[d.Name()]++
		}
		return nil
	})
	return out
}

// syncFile stores one file, which is several documents when it has several records. why is the reason when the file
// itself is at fault, and err stops the whole folder. named counts the files of each name in the folder.
func (g *Ingest) syncFile(ctx context.Context, root *os.Root, name string, named func() map[string]int) (ids []string,
	why, err error) {
	data, err := root.ReadFile(filepath.FromSlash(name))
	if err != nil {
		return nil, err, nil
	}
	raws, err := All(ctx, filepath.Base(name), data, name)
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	if err != nil {
		return nil, err, nil
	}
	defer g.changed(ctx)
	for _, raw := range raws {
		if err := g.takeOver(ctx, raw, named); err != nil {
			return nil, nil, err
		}
		id, err := g.put(ctx, raw)
		if Permanent(err) {
			return nil, err, nil
		}
		if err != nil {
			return nil, nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil, nil
}

// takeOver gives a source its new reference when it was stored under the name of its file only, as every file was
// before December 2026. Else the file would count twice. It does so only when a single file of the folder has that
// name, because the source could be any of several.
func (g *Ingest) takeOver(ctx context.Context, raw RawDoc, named func() map[string]int) error {
	old := path.Base(raw.SourceRef)
	if old == raw.SourceRef {
		return nil
	}
	if doc, err := g.stale(ctx, raw, old); err != nil || doc == nil || named()[old] != 1 {
		return err
	}
	return g.alone(ctx, old, true, func(ctx context.Context) error {
		return g.st.Exclusive(ctx, sourceLock(raw.SourceRef), func(ctx context.Context) error {
			doc, err := g.stale(ctx, raw, old)
			if err != nil || doc == nil {
				return err
			}
			return g.rename(ctx, store.Str(doc, "id"), old, raw.SourceRef)
		})
	})
}

// stale is the newest document under the old reference of a file, nil when there is none or when the file has a source
// under its own reference.
func (g *Ingest) stale(ctx context.Context, raw RawDoc, old string) (store.Row, error) {
	if own, err := g.latest(ctx, raw.SourceRef); err != nil || own != nil {
		return nil, err
	}
	doc, err := g.latest(ctx, old)
	if err != nil || store.Str(doc, "source_type") != raw.SourceType {
		return nil, err
	}
	return doc, nil
}

// rename changes the reference of a source in all of its revisions and in what cancels it, and tells the feed. docID is
// its newest document.
func (g *Ingest) rename(ctx context.Context, docID, old, ref string) error {
	if _, err := g.st.Update(ctx, docTable, expr.Eq("source_ref", old), "", store.Row{"source_ref": ref}); err != nil {
		return err
	}
	for _, col := range []string{"source_ref", "target_ref"} {
		if _, err := g.st.Update(ctx, cancelTable, expr.Eq(col, old), "", store.Row{col: ref}); err != nil {
			return err
		}
	}
	_, err := g.st.Insert(ctx, eventTable, event(ctx, documents.Timed, docID, ref, "", false))
	return err
}

// The argus.ingest.v1.IngestService handler: each call is bound to its scope (the request's, else the call's) and
// answered from the domain.

// The access actions of IngestService: reading documents is ontology.read, and adding them sources.upload.

// Calls are the procedures that the domain serves, each with the right it takes.
func (g *Ingest) Calls() []rpc.Mount {
	read, upload := access.OntologyRead, access.SourcesUpload
	return []rpc.Mount{
		rpc.Call(ingestv1connect.IngestServiceGetDocumentProcedure, read, rpc.On(g.For, (*Ingest).getDocument)),
		rpc.Stream(ingestv1connect.IngestServiceWatchProcedure, read, g.follow),
		rpc.Call(ingestv1connect.IngestServiceSearchProcedure, read, rpc.On(g.For, (*Ingest).search)),
		rpc.Upload(ingestv1connect.IngestServiceUploadProcedure, upload, g.receive),
		rpc.Call(ingestv1connect.IngestServiceParseProcedure, upload, parsed),
		rpc.Call(ingestv1connect.IngestServicePutDocumentProcedure, upload, rpc.On(g.For, (*Ingest).putDocument)),
		rpc.Call(ingestv1connect.IngestServicePutDocumentsProcedure, upload, rpc.On(g.For, (*Ingest).putDocuments)),
	}
}

// receive takes a header and the file's bytes, stores them and queues the reading.
func (g *Ingest) receive(ctx context.Context, st *connect.ClientStream[ingestv1.UploadChunk]) (
	*ingestv1.UploadResponse, error) {
	var head *ingestv1.UploadHeader
	var data bytes.Buffer
	for st.Receive() {
		if hd := st.Msg().GetHeader(); hd != nil {
			head = hd
			continue
		}
		if head == nil {
			return nil, fault.Invalid("the header comes first")
		}
		if int64(data.Len()) <= int64(g.maxMB(ctx))*1024*1024 {
			data.Write(st.Msg().GetData())
		}
	}
	if err := st.Err(); err != nil {
		return nil, err
	}
	if head == nil {
		return nil, fault.Invalid("no header")
	}
	g, err := rpc.Open(ctx, head, g.For)
	if err != nil {
		return nil, err
	}
	d := Drop{Name: head.GetFilename(), Data: data.Bytes(), By: head.GetAuthor().GetId(),
		Modified: head.GetModified()}
	v, err := g.Accept(ctx, d)
	if err != nil {
		return nil, err
	}
	return &ingestv1.UploadResponse{UploadId: v.ID, Duplicate: v.Duplicate}, nil
}

// parsed reads a file and writes nothing.
func parsed(ctx context.Context, m *ingestv1.ParseRequest) (*ingestv1.ParseResponse, error) {
	raw, err := Bytes(ctx, CleanName(m.GetFilename()), m.GetData(), "")
	if err != nil {
		return nil, err
	}
	return &ingestv1.ParseResponse{Document: rawMessage(raw)}, nil
}

// putDocument stores a document given as text: parsed in its format, else as given.
func (g *Ingest) putDocument(ctx context.Context, m *ingestv1.PutDocumentRequest) (
	*ingestv1.PutDocumentResponse, error) {
	content := m.GetContent().GetStringValue()
	if _, text := m.GetContent().GetKind().(*structpb.Value_StringValue); !text && m.GetContent() != nil {
		b, err := m.GetContent().MarshalJSON()
		if err != nil {
			return nil, err
		}
		content = string(b)
	}
	if m.GetRef() == "" || content == "" {
		return nil, fault.Invalid("ref and content are required")
	}
	var id string
	var err error
	if format := givenFormat(m); format != "" {
		id, err = g.Content(ctx, content, format, m.GetRef(), m.GetTitle(), m.GetMeta().AsMap())
	} else {
		id, err = g.Ingest(ctx, rawOf(m, content))
	}
	if err != nil {
		return nil, err
	}
	d, err := g.document(ctx, id)
	return &ingestv1.PutDocumentResponse{Id: id, Revision: d.GetRevision()}, err
}

// maxPut is the most documents of one call.
const maxPut = 100

// putDocuments stores several documents given as text. What is wrong with one is said beside it, and anything else
// stops the call, which can then be made again: a document that is there already stays as it is.
func (g *Ingest) putDocuments(ctx context.Context, m *ingestv1.PutDocumentsRequest) (*ingestv1.PutDocumentsResponse,
	error) {
	if n := len(m.GetDocuments()); n == 0 || n > maxPut {
		return nil, fault.Invalid("give between 1 and %d documents", maxPut)
	}
	out, seen := &ingestv1.PutDocumentsResponse{}, map[string]bool{}
	for _, d := range m.GetDocuments() {
		one := &ingestv1.Stored{Ref: d.GetRef()}
		out.Documents = append(out.Documents, one)
		got, err := &ingestv1.PutDocumentResponse{}, error(nil)
		switch {
		case d.GetScope() != nil:
			err = fault.Invalid("all documents of a call go where the call goes, so give no scope for one of them")
		case seen[d.GetRef()]:
			err = fault.Invalid("another document of this call has the same ref")
		default:
			got, err = g.putDocument(ctx, d)
		}
		if err != nil && fault.KindOf(err) == nil || ctx.Err() != nil {
			return nil, cmp.Or(ctx.Err(), err)
		}
		if err != nil {
			one.Error = fault.Says(err)
			out.Refused++
			continue
		}
		seen[d.GetRef()] = true
		one.Id, one.Revision = got.GetId(), got.GetRevision()
		out.Stored++
	}
	return out, nil
}

// givenFormat is the format that content is read in: the one given, else the one it looks like. It is empty for content
// that comes with its blocks.
func givenFormat(m *ingestv1.PutDocumentRequest) string {
	fields := m.GetContent().GetStructValue().GetFields()
	switch {
	case m.GetFormat() != "" || len(m.GetBlocks()) > 0:
		return m.GetFormat()
	case fields["turns"].GetListValue() != nil:
		return "transcript_json"
	case fields != nil:
		return "json"
	case m.GetKind() == ingestv1.DocKind_DOC_KIND_TRANSCRIPT:
		return "transcript_text"
	}
	return "text"
}

// Unstored reads a text the way it is read before it is stored, and stores nothing. An empty format finds out whether
// it is a conversation.
func Unstored(ctx context.Context, id, text, format string) (*documents.Document, []documents.Passage, error) {
	raw, err := Content(ctx, text, cmp.Or(format, "text"), id, id, map[string]any{})
	if err != nil {
		return nil, nil, fault.Invalid("%v", err)
	}
	d := &documents.Document{ID: id, Title: raw.Title, SourceType: raw.SourceType, Body: raw.Body, Meta: raw.Meta,
		Revision: 1}
	for _, s := range raw.Segments {
		d.Segments = append(d.Segments, documents.Segment{Start: s.Start, End: s.End, Kind: s.Kind, Speaker: s.Speaker,
			Role: s.Role, Heading: s.Heading, TStart: s.TStart, Meta: s.Meta})
	}
	body := []rune(raw.Body)
	var ps []documents.Passage
	for i, sp := range makeChunks(raw, maxChunkChars) {
		ps = append(ps, documents.Passage{ID: fmt.Sprintf("%s-%d", id, i), DocID: id, Idx: i, Start: sp.Start,
			End: sp.End, Text: string(slice(body, sp.Start, sp.End)),
			Segments: documents.Overlapping(d.Segments, sp.Start, sp.End)})
	}
	return d, ps, nil
}

// document reads one document with its body and blocks.
func (g *Ingest) document(ctx context.Context, id string) (*ingestv1.Document, error) {
	d, err := g.Library().Get(ctx, g.st.Scope(), id, atOf(ctx))
	if err != nil {
		return nil, err
	}
	return docMessage(d, true), nil
}

// getDocument reads one document with its body and blocks.
func (g *Ingest) getDocument(ctx context.Context, m *ingestv1.GetDocumentRequest) (*ingestv1.Document, error) {
	return g.document(ctx, m.GetId())
}

// atOf is the time a context looks at.
func atOf(ctx context.Context) documents.At {
	if p := store.ViewOf(ctx); p != nil {
		return documents.At{Valid: p.ValidAt, Recorded: p.TxAt}
	}
	return documents.At{}
}

// search ranks passages, or whole documents, for a text.
func (g *Ingest) search(ctx context.Context, m *ingestv1.SearchRequest) (*ingestv1.SearchResponse, error) {
	limit := int(m.GetLimit())
	if limit <= 0 {
		limit = 10
	}
	q := documents.SearchQuery{Text: m.GetQuery(), Whole: m.GetWhole(), SourceType: m.GetSourceType(),
		Limit: min(limit, 200), At: atOf(ctx)}
	q.Pool = max(50, q.Limit)
	if ids := m.GetDocumentIds(); len(ids) > 0 {
		q.DocIDs = ids
	}
	most, err := kset.SearchTimeout(ctx, m.GetTimeoutMs())
	if err != nil {
		return nil, err
	}
	ctx, stop := fault.Within(ctx, most, "The search")
	defer stop()
	hits, err := g.Library().Search(ctx, g.st.Scope(), q)
	if err != nil {
		return nil, fault.InTime(ctx, err)
	}
	out := &ingestv1.SearchResponse{}
	for _, x := range hits {
		out.Hits = append(out.Hits, hitMessage(x))
	}
	return out, nil
}

// hitMessage shapes one hit.
func hitMessage(x documents.Hit) *ingestv1.SearchHit {
	m := &ingestv1.SearchHit{Document: docMessage(&x.Document, false), Score: x.Score,
		Methods: map[string]*ingestv1.Placed{}}
	for name, at := range x.Methods {
		m.Methods[name] = &ingestv1.Placed{Score: at.Score, Rank: int32(at.Rank)}
	}
	if p := x.Passage; p != nil {
		m.Passage = &ingestv1.Passage{Id: p.ID, Idx: int32(p.Idx), Start: int32(p.Start), End: int32(p.End),
			Text: p.Text}
	}
	return m
}

// followPoll is how often follow looks for new events.
var followPoll = 500 * time.Millisecond

// follow streams document events after a sequence number until the call ends.
func (g *Ingest) follow(ctx context.Context, m *ingestv1.WatchRequest,
	st *connect.ServerStream[ingestv1.DocumentEvent]) error {
	g, err := rpc.Open(ctx, m, g.For)
	if err != nil {
		return err
	}
	after, log := m.GetAfterSeq(), &store.Patience{}
	for {
		evs, err := g.settledEvents(ctx, log, after, 500)
		if err != nil {
			return err
		}
		for _, e := range evs {
			if err := st.Send(g.message(ctx, e)); err != nil {
				return err
			}
			after = store.Int(e, "seq")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(followPoll):
		}
	}
}

// message shapes one feed row. A document that is gone carries only its id and its source.
func (g *Ingest) message(ctx context.Context, e store.Row) *ingestv1.DocumentEvent {
	id := store.Str(e, "doc_id")
	doc := &ingestv1.Document{Id: id, SourceRef: store.Str(e, "source_ref")}
	if d, err := g.Library().Get(ctx, g.st.Scope(), id, documents.At{}); err == nil {
		doc = docMessage(d, false)
	}
	return &ingestv1.DocumentEvent{Seq: store.Int(e, "seq"), Kind: store.Str(e, "kind"), Document: doc,
		Previous: store.Str(e, "previous"), Purged: store.Bool(e, "purged")}
}

// The document layer as others read it: ingest's tables behind the public port (ports/documents). The facts and
// entities read out of documents live above this port, and nothing outside this package names a table of it.

// StoreName is what evidence calls the store core ships.
const StoreName = "argus"

// superseded is the status of a document with a newer revision.
const superseded = "superseded"

// Library is ingest as a document store.
type Library struct {
	g *Ingest
}

var (
	_ documents.Store   = Library{}
	_ documents.Indexed = Library{}
)

// Library returns the domain as a document store, for every scope.
func (g *Ingest) Library() Library {
	return Library{g: g}
}

// Name is argus.
func (Library) Name() string {
	return StoreName
}

// Capabilities say that revisions, offsets and history are kept, that there is a feed and that passages are ranked.
func (Library) Capabilities() documents.Capabilities {
	return documents.Capabilities{Revisions: true, Offsets: true, History: true, Search: true, Feed: true}
}

// at binds a read to its scope and its time, whatever the context looked at before.
func (l Library) at(ctx context.Context, s scope.Scope, at documents.At) (*Ingest, context.Context, error) {
	g, err := l.g.For(ctx, s)
	if err != nil {
		return nil, nil, err
	}
	p, err := bitemporal.PointOf(at.Valid, at.Recorded)
	if err != nil {
		return nil, nil, fault.Invalid("%v", err)
	}
	return g, store.WithView(ctx, p), nil
}

// Get reads one document with its body and segments.
func (l Library) Get(ctx context.Context, s scope.Scope, id string, at documents.At) (*documents.Document, error) {
	g, ctx, err := l.at(ctx, s, at)
	if err != nil {
		return nil, err
	}
	r, err := g.st.Get(ctx, docTable, id)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, fmt.Errorf("%w: %s", documents.ErrNotFound, id)
	}
	segs, err := g.segments(ctx, []string{id})
	if err != nil {
		return nil, err
	}
	d := documentOf(r)
	d.Segments = segs[id]
	return &d, nil
}

// documentOf shapes a row.
func documentOf(r store.Row) documents.Document {
	meta := store.Map(r, "meta")
	if meta == nil {
		meta = map[string]any{}
	}
	rev := int(store.Int(r, "revision"))
	return documents.Document{ID: store.Str(r, "id"), SourceRef: store.Str(r, "source_ref"),
		SourceType: store.Str(r, "source_type"), Title: store.Str(r, "title"), Revision: rev,
		Superseded: store.Str(r, "status") == superseded, Date: store.Str(meta, "date"),
		CreatedAt: store.Str(r, "created_at"), Stamp: "r" + strconv.Itoa(rev), Meta: meta, Body: store.Str(r, "body"),
		Period: periodOf(r, meta)}
}

// segments reads the segments of documents, in order.
func (g *Ingest) segments(ctx context.Context, ids []string) (map[string][]documents.Segment, error) {
	q := store.Query{Order: []expr.Order{expr.Asc("doc_id"), expr.Asc("idx")}}
	if ids != nil {
		q.Where = expr.In("doc_id", ids...)
	}
	rows, err := g.st.Rows(ctx, segmentTable, q)
	if err != nil {
		return nil, err
	}
	out := map[string][]documents.Segment{}
	for _, r := range rows {
		meta := store.Map(r, "meta")
		if meta == nil {
			meta = map[string]any{}
		}
		id := store.Str(r, "doc_id")
		out[id] = append(out[id], documents.Segment{ID: store.Str(r, "id"), Idx: int(store.Int(r, "idx")),
			Start: int(store.Int(r, "start")), End: int(store.Int(r, "end")), Kind: store.Str(r, "kind"),
			Speaker: store.Str(r, "speaker"), Role: store.Str(r, "role"), Heading: store.Str(r, "heading"),
			TStart: store.Str(r, "t_start"), Meta: meta})
	}
	return out, nil
}

// where is the part of a query the database answers.
func where(q documents.Query) expr.Expr {
	var all []expr.Expr
	if q.IDs != nil {
		all = append(all, expr.In("id", q.IDs...))
	}
	if q.SourceRef != "" {
		all = append(all, expr.Eq("source_ref", q.SourceRef))
	}
	if q.SourceType != "" {
		all = append(all, expr.Eq("source_type", q.SourceType))
	}
	if q.Current {
		all = append(all, expr.Ne("status", superseded))
	}
	if len(all) == 0 {
		return nil
	}
	return expr.And(all...)
}

// pageOf is the database's part of a query, and whether the database cuts the page.
func pageOf(q documents.Query, text string) (store.Query, bool) {
	sq := store.Query{Where: where(q), Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}}
	paged := text == "" && q.Offset == 0 && q.Limit > 0 && q.Order != documents.LatestDate
	if paged {
		sq.Limit = q.Limit
	}
	if paged && q.Order == documents.Newest {
		sq.Order = []expr.Order{expr.Desc("created_at"), expr.Desc("id")}
	}
	if !q.Body && text == "" {
		sq.Cols = []string{"id", "source_type", "source_ref", "title", "revision", "meta", "status", "created_at",
			"ended_at", "voided"}
	}
	return sq, paged
}

// List reads documents without their segments. The database cuts the page unless the text or the order needs every
// row.
func (l Library) List(ctx context.Context, s scope.Scope, q documents.Query) ([]documents.Document, error) {
	if q.IDs != nil && len(q.IDs) == 0 {
		return []documents.Document{}, nil
	}
	g, ctx, err := l.at(ctx, s, q.At)
	if err != nil {
		return nil, err
	}
	text := strings.ToLower(strings.TrimFunc(q.Text, isSpace))
	sq, paged := pageOf(q, text)
	rows, err := g.st.Rows(ctx, docTable, sq)
	if err != nil {
		return nil, err
	}
	out := make([]documents.Document, 0, len(rows))
	for _, r := range rows {
		d := documentOf(r)
		if text != "" && !strings.Contains(strings.ToLower(d.Body), text) &&
			!strings.Contains(strings.ToLower(d.Title), text) {
			continue
		}
		if !q.Body {
			d.Body = ""
		}
		out = append(out, d)
	}
	if paged {
		return out, nil
	}
	documents.Sort(out, q.Order)
	return documents.Cut(out, q.Offset, q.Limit), nil
}

// Count says how many documents a query selects.
func (l Library) Count(ctx context.Context, s scope.Scope, q documents.Query) (int, error) {
	q.Offset, q.Limit = 0, 0
	if q.Text != "" || (q.IDs != nil && len(q.IDs) == 0) {
		docs, err := l.List(ctx, s, q)
		return len(docs), err
	}
	g, ctx, err := l.at(ctx, s, q.At)
	if err != nil {
		return 0, err
	}
	return g.st.Count(ctx, docTable, where(q))
}

// Passages reads the chunks of documents.
func (l Library) Passages(ctx context.Context, s scope.Scope, q documents.PassageQuery) ([]documents.Passage, error) {
	if q.DocIDs != nil && len(q.DocIDs) == 0 {
		return []documents.Passage{}, nil
	}
	g, ctx, err := l.at(ctx, s, q.At)
	if err != nil {
		return nil, err
	}
	sq := store.Query{Order: []expr.Order{expr.Asc("doc_id"), expr.Asc("idx")}}
	if q.DocIDs != nil {
		sq.Where = expr.In("doc_id", q.DocIDs...)
	}
	rows, err := g.st.Rows(ctx, chunkTable, sq)
	if err != nil {
		return nil, err
	}
	var segs map[string][]documents.Segment
	if q.Segments {
		if segs, err = g.segments(ctx, q.DocIDs); err != nil {
			return nil, err
		}
	}
	out := make([]documents.Passage, 0, len(rows))
	for _, r := range rows {
		p := documents.Passage{ID: store.Str(r, "id"), DocID: store.Str(r, "doc_id"), Idx: int(store.Int(r, "idx")),
			Start: int(store.Int(r, "start")), End: int(store.Int(r, "end")), Text: store.Str(r, "text")}
		if q.Segments {
			p.Segments = documents.Overlapping(segs[p.DocID], p.Start, p.End)
		}
		out = append(out, p)
	}
	return out, nil
}

// Changes reads the feed after a cursor. No change with a lower number can appear after what it returns.
func (l Library) Changes(ctx context.Context, s scope.Scope, after string, limit int) ([]documents.Change, error) {
	seq := int64(0)
	if after != "" {
		var err error
		if seq, err = strconv.ParseInt(after, 10, 64); err != nil {
			return nil, fault.Invalid("not a cursor: %s", after)
		}
	}
	g, ctx, err := l.at(ctx, s, documents.At{})
	if err != nil {
		return nil, err
	}
	rows, err := g.allEvents(ctx, seq, limit)
	if err != nil {
		return nil, err
	}
	out := make([]documents.Change, len(rows))
	for i, r := range rows {
		out[i] = documents.Change{Cursor: strconv.FormatInt(store.Int(r, "seq"), 10), Kind: store.Str(r, "kind"),
			DocID: store.Str(r, "doc_id"), SourceRef: store.Str(r, "source_ref"), Previous: store.Str(r, "previous"),
			Purged: store.Bool(r, "purged"), By: store.Str(r, "author"), ByKind: store.Str(r, "author_kind")}
	}
	return out, nil
}

// settledEvents reads rows of the feed after a number once the writes under way have ended, so that no row with a lower
// number appears after them. It waits for writers only when there is something to read. When log runs out of patience
// there are none, and a later call from the same number has them.
func (g *Ingest) settledEvents(ctx context.Context, log *store.Patience, after int64, limit int) ([]store.Row, error) {
	rows, err := g.events(ctx, after, 1)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	ok, err := log.Settled(ctx, g.st, func(ctx context.Context) error {
		rows, err = g.events(ctx, after, limit)
		return err
	})
	if err != nil || !ok {
		return nil, err
	}
	return rows, nil
}

// allEvents is settledEvents for a reader that takes an empty answer for the end of the feed: it goes on until it gets
// through, and lets writers in between its waits.
func (g *Ingest) allEvents(ctx context.Context, after int64, limit int) ([]store.Row, error) {
	rows, err := g.events(ctx, after, 1)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	err = new(store.Patience).Wait(ctx, g.st, func(ctx context.Context) error {
		rows, err = g.events(ctx, after, limit)
		return err
	})
	return rows, err
}

// events reads rows of the feed after a number.
func (g *Ingest) events(ctx context.Context, after int64, limit int) ([]store.Row, error) {
	return g.st.Rows(ctx, eventTable, store.Query{Where: expr.Gt("seq", after), Order: []expr.Order{expr.Asc("seq")},
		Limit: limit})
}

// Version is the number of documents and of the last change.
func (l Library) Version(ctx context.Context, s scope.Scope) (string, error) {
	g, ctx, err := l.at(ctx, s, documents.At{})
	if err != nil {
		return "", err
	}
	n, err := g.st.Count(ctx, docTable, nil)
	if err != nil {
		return "", err
	}
	last, err := g.st.Aggregate(ctx, eventTable, nil, store.Agg{Fn: "max", Col: "seq"})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d.%v", n, last[0]), nil
}

// Search ranks passages or documents.
func (l Library) Search(ctx context.Context, s scope.Scope, q documents.SearchQuery) ([]documents.Hit, error) {
	return l.g.find.Search(ctx, s, q)
}

// Refresh brings the search index up to date.
func (l Library) Refresh(ctx context.Context, s scope.Scope) (int, error) {
	return l.g.find.Refresh(ctx, s)
}

// Counts says how many documents and passages the search index holds.
func (l Library) Counts(ctx context.Context, s scope.Scope) (map[string]int, error) {
	return l.g.find.Counts(ctx, s)
}

// Reindex builds the search index again.
func (l Library) Reindex(ctx context.Context, s scope.Scope) (map[string]int, error) {
	return l.g.find.Reindex(ctx, s)
}

// When a document holds. A source may state its own period and may cancel other sources (documents.MetaFrom, MetaTo and
// MetaCancels in its metadata). What a source cancels is kept by source reference, so it does not matter which of the
// two arrives first. Each document carries what follows from that for itself: the day another source ends it, and
// whether another source takes it back. It is worked out again whenever a cancelling source comes, changes or goes.
//
// A document that is ended still counts as a source that ended others, so in a chain of replacements only the last one
// holds. A document that is taken back does not, and what it cancelled holds again.

// cancelLock names the lock that sources which cancel others take before any lock of a source, so that no two of them
// wait for each other.
const cancelLock = "cancels"

// rounds is how often one source is worked out again for one change.
const rounds = 8

// periodKeys are the keys of a document's metadata that say when it holds and what it cancels.
var periodKeys = []string{documents.MetaDate, documents.MetaFrom, documents.MetaTo, documents.MetaCancels}

// cancelling is one source ending another, or taking it back.
type cancelling struct {
	ref  string
	at   string
	void bool
}

// periodOf is the period of a document row: what its metadata states and what other sources did to it.
func periodOf(r store.Row, meta map[string]any) documents.Period {
	return documents.Period{From: store.Str(meta, documents.MetaFrom), To: store.Str(meta, documents.MetaTo),
		Ended: store.Str(r, "ended_at"), Void: store.Bool(r, "voided")}
}

// keptMeta is what a purge leaves of a document's metadata: the day it was about and its period.
func keptMeta(meta map[string]any) map[string]any {
	return map[string]any{documents.MetaDate: meta[documents.MetaDate], documents.MetaFrom: meta[documents.MetaFrom],
		documents.MetaTo: meta[documents.MetaTo]}
}

// momentOf is a day or an instant in the form that periods are compared in, empty for anything else.
func momentOf(v any) string {
	s, _ := v.(string)
	if dayOf(s) == "" {
		return ""
	}
	n, err := bitemporal.NormTime(s)
	if err != nil {
		return ""
	}
	return bitemporal.Day(n)
}

// cleanPeriod writes the period and the cancellations of a source in one form and leaves out what cannot be read. An
// end that is not after the start is left out as well.
func cleanPeriod(ref string, meta map[string]any) {
	for _, k := range []string{documents.MetaFrom, documents.MetaTo} {
		if _, ok := meta[k]; !ok {
			continue
		}
		if meta[k] = momentOf(meta[k]); meta[k] == "" {
			delete(meta, k)
		}
	}
	from := cmp.Or(store.Str(meta, documents.MetaFrom), store.Str(meta, documents.MetaDate))
	if to := store.Str(meta, documents.MetaTo); to != "" && to <= from {
		delete(meta, documents.MetaTo)
	}
	if _, ok := meta[documents.MetaCancels]; !ok {
		return
	}
	list := []any{}
	for _, c := range cancelsOf(ref, meta) {
		one := map[string]any{documents.CancelRef: c.ref}
		if c.at != "" {
			one[documents.CancelFrom] = c.at
		}
		if c.void {
			one[documents.CancelVoid] = true
		}
		list = append(list, one)
	}
	meta[documents.MetaCancels] = list
	if len(list) == 0 {
		delete(meta, documents.MetaCancels)
	}
}

// cancelsOf lists what the metadata of a source cancels, each other source once and never the source itself.
func cancelsOf(ref string, meta map[string]any) []cancelling {
	list, ok := meta[documents.MetaCancels].([]any)
	if !ok {
		list = []any{meta[documents.MetaCancels]}
	}
	var out []cancelling
	for _, v := range list {
		c := cancelling{}
		switch x := v.(type) {
		case string:
			c.ref = x
		case map[string]any:
			c.ref, c.at = store.Str(x, documents.CancelRef), momentOf(x[documents.CancelFrom])
			c.void, _ = x[documents.CancelVoid].(bool)
		}
		if c.ref == "" || c.ref == ref ||
			slices.ContainsFunc(out, func(o cancelling) bool { return o.ref == c.ref }) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// alone runs fn while nothing else changes a source. A source that cancels others, now or until now, also keeps every
// other such source out, because its change reaches the documents of those others.
func (g *Ingest) alone(ctx context.Context, ref string, cancels bool, fn func(ctx context.Context) error) error {
	source := func(ctx context.Context) error { return g.st.Exclusive(ctx, sourceLock(ref), fn) }
	if !cancels {
		n, err := g.st.Count(ctx, cancelTable, expr.Eq("source_ref", ref))
		if err != nil {
			return err
		}
		cancels = n > 0
	}
	if cancels {
		return g.st.Exclusive(ctx, cancelLock, source)
	}
	return source(ctx)
}

// standing fills in what the other sources do to a document: the earliest day on which one ends it, and whether one
// takes it back. A source that is itself taken back does nothing.
func (g *Ingest) standing(ctx context.Context, doc store.Row) error {
	rows, err := g.st.Rows(ctx, cancelTable, store.Query{Where: expr.Eq("target_ref", store.Str(doc, "source_ref"))})
	if err != nil {
		return err
	}
	ended, void := "", false
	if len(rows) > 0 {
		by := make([]string, len(rows))
		for i, r := range rows {
			by[i] = store.Str(r, "doc_id")
		}
		live, err := g.st.Rows(ctx, docTable, store.Query{Where: expr.In("id", by...), Cols: []string{"id", "voided"}})
		if err != nil {
			return err
		}
		counts := map[string]bool{}
		for _, d := range live {
			counts[store.Str(d, "id")] = !store.Bool(d, "voided")
		}
		for _, r := range rows {
			switch {
			case !counts[store.Str(r, "doc_id")]:
			case store.Bool(r, "void"):
				void = true
			default:
				ended = documents.Earlier(ended, store.Str(r, "at"))
			}
		}
	}
	doc["ended_at"], doc["voided"] = basic.NilIfBlank(ended), void
	return nil
}

// cancel keeps what the newest revision of a source cancels in place of what the one before it did, and works out the
// documents of every source that either of them names.
func (g *Ingest) cancel(ctx context.Context, doc, prev store.Row) error {
	ref, meta := store.Str(doc, "source_ref"), store.Map(doc, "meta")
	now := cancelsOf(ref, meta)
	if len(now) == 0 && prev == nil {
		return nil
	}
	refs, err := g.dropCancels(ctx, ref)
	if err != nil {
		return err
	}
	from, _ := docOwnValid(ctx, g.st, doc, store.Now())
	rows := make([]store.Row, len(now))
	for i, c := range now {
		rows[i] = store.Row{"doc_id": doc["id"], "source_ref": ref, "target_ref": c.ref,
			"at": cmp.Or(c.at, bitemporal.Day(from)), "void": c.void}
		refs[c.ref] = true
	}
	if err := g.st.InsertMany(ctx, cancelTable, rows); err != nil {
		return err
	}
	return g.settle(ctx, refs)
}

// dropCancels forgets what a source cancelled and names the sources it did.
func (g *Ingest) dropCancels(ctx context.Context, ref string) (map[string]bool, error) {
	rows, err := g.st.Rows(ctx, cancelTable, store.Query{Where: expr.Eq("source_ref", ref)})
	if err != nil {
		return nil, err
	}
	refs := map[string]bool{}
	for _, r := range rows {
		refs[store.Str(r, "target_ref")] = true
	}
	if len(rows) > 0 {
		_, err = g.st.Delete(ctx, cancelTable, expr.Eq("source_ref", ref))
	}
	return refs, err
}

// uncancel lets go of everything that a deleted source cancelled.
func (g *Ingest) uncancel(ctx context.Context, ref string) error {
	refs, err := g.dropCancels(ctx, ref)
	if err != nil {
		return err
	}
	return g.settle(ctx, refs)
}

// settle works out the newest document of each source again. When one is taken back, or no longer is, so are the
// sources that it cancels. Sources that take each other back in a circle are left after a few rounds.
func (g *Ingest) settle(ctx context.Context, refs map[string]bool) error {
	seen := map[string]int{}
	todo := slices.Sorted(maps.Keys(refs))
	for len(todo) > 0 {
		ref := todo[0]
		todo = todo[1:]
		if seen[ref]++; seen[ref] > rounds {
			continue
		}
		more, err := g.resettle(ctx, ref)
		if err != nil {
			return err
		}
		todo = append(todo, more...)
	}
	return nil
}

// resettle works out one source's document again, tells the feed when something changed, and names the sources whose
// documents depend on it.
func (g *Ingest) resettle(ctx context.Context, ref string) ([]string, error) {
	var more []string
	err := g.st.Exclusive(ctx, sourceLock(ref), func(ctx context.Context) error {
		doc, err := g.latest(ctx, ref)
		if err != nil || doc == nil {
			return err
		}
		ended, void := store.Str(doc, "ended_at"), store.Bool(doc, "voided")
		if err := g.standing(ctx, doc); err != nil {
			return err
		}
		if store.Str(doc, "ended_at") == ended && store.Bool(doc, "voided") == void {
			return nil
		}
		if err := g.timed(ctx, doc, store.Row{"ended_at": doc["ended_at"], "voided": doc["voided"]}); err != nil {
			return err
		}
		if store.Bool(doc, "voided") == void {
			return nil
		}
		for _, c := range cancelsOf(ref, store.Map(doc, "meta")) {
			more = append(more, c.ref)
		}
		return nil
	})
	return more, err
}

// timed changes when a document holds and tells the feed.
func (g *Ingest) timed(ctx context.Context, doc, vals store.Row) error {
	id := store.Str(doc, "id")
	if _, err := g.st.Update(ctx, docTable, expr.Eq("id", id), "", vals); err != nil {
		return err
	}
	_, err := g.st.Insert(ctx, eventTable, event(ctx, documents.Timed, id, store.Str(doc, "source_ref"), "", false))
	return err
}

// restate takes over the period and the cancellations of a source that came again with the same text.
func (g *Ingest) restate(ctx context.Context, doc store.Row, raw RawDoc) error {
	meta, had, now := raw.Meta, store.Map(doc, "meta"), map[string]any{}
	maps.Copy(now, had)
	same := true
	for _, k := range periodKeys[1:] {
		if !reflect.DeepEqual(had[k], meta[k]) {
			same = false
		}
	}
	if same {
		return nil
	}
	for _, k := range periodKeys {
		delete(now, k)
		if v, ok := meta[k]; ok {
			now[k] = v
		}
	}
	doc["meta"] = now
	if err := g.timed(ctx, doc, store.Row{"meta": now, "line": basic.NilIfBlank(raw.Line),
		"rank": basic.NilIfBlank(raw.Rank)}); err != nil {
		return err
	}
	return g.cancel(ctx, doc, doc)
}

// PII redaction. The default redactor replaces e-mail addresses, card numbers, social security numbers and phone
// numbers with stable tokens (the same value always gives the same token), so identity keys such as e-mail addresses
// still resolve entities. Letters and digits of every script count. Offsets count code points.

// Edit is one replacement: the span [Start, End) of the input became [NewStart, NewEnd) of the output.
type Edit struct {
	Start, End, NewStart, NewEnd int
}

// PII is one value a redactor replaced.
type PII struct {
	Token    string `json:"token"`
	Original string `json:"original"`
	Kind     string `json:"kind"`
}

// Redactor takes PII out of a text, saying where it edited and what it replaced.
type Redactor interface {
	Redact(text string) (string, []Edit, []PII)
}

// piiPatterns find each kind of PII in the shape of a text. The first group is the value. What stands before it may be
// part of the match.
var piiPatterns = []struct {
	kind string
	rx   *regexp.Regexp
}{
	{"EMAIL", regexp.MustCompile(`\b([\w.+-]+@[\w-]+(?:\.[\w-]+)+)\b`)},
	{"CARD", regexp.MustCompile(`\b((?:\d[ -]?){13,16})\b`)},
	{"SSN", regexp.MustCompile(`\b(\d{3}-\d{2}-\d{4})\b`)},
	{"PHONE", regexp.MustCompile(`(?:^|[^\w-])(\+?\d{1,3}[ .-]?\(?\d{2,4}\)?[ .-]\d{3,4}[ .-]\d{3,4})\b`)},
}

// shape writes a text with one byte for each code point, so that the patterns, which know ASCII only, see the letters
// and digits of every script, and a place in the shape is a place in the text.
func shape(text []rune) []byte {
	out := make([]byte, len(text))
	for i, r := range text {
		switch {
		case r <= unicode.MaxASCII:
			out[i] = byte(r)
		case unicode.IsDigit(r):
			out[i] = '0'
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			out[i] = 'x'
		}
	}
	return out
}

// RegexRedactor is the default redactor.
type RegexRedactor struct{}

// hit is one match of a PII pattern, in code points.
type hit struct {
	start, end int
	kind       string
}

// hitsOf finds the PII of a text in the order of the text. A match that overlaps an earlier kind's is skipped.
func hitsOf(text []rune) []hit {
	var hits []hit
	shaped, taken := shape(text), make([]bool, len(text))
	for _, p := range piiPatterns {
		for _, m := range p.rx.FindAllSubmatchIndex(shaped, -1) {
			start, end := m[2], m[3]
			if slices.Contains(taken[start:end], true) {
				continue
			}
			for i := start; i < end; i++ {
				taken[i] = true
			}
			hits = append(hits, hit{start, end, p.kind})
		}
	}
	slices.SortFunc(hits, func(a, b hit) int { return a.start - b.start })
	return hits
}

// Redact replaces every PII value with its token.
func (RegexRedactor) Redact(text string) (string, []Edit, []PII) {
	runes := []rune(text)
	var out []rune
	var edits []Edit
	var mapping []PII
	pos := 0
	for _, h := range hitsOf(runes) {
		val := string(runes[h.start:h.end])
		sum := sha256.Sum256([]byte(strings.ToLower(val)))
		token := "[" + h.kind + "_" + hex.EncodeToString(sum[:])[:8] + "]"
		out = append(out, runes[pos:h.start]...)
		edits = append(edits, Edit{h.start, h.end, len(out), len(out) + len(token)})
		out = append(out, []rune(token)...)
		mapping = append(mapping, PII{Token: token, Original: val, Kind: h.kind})
		pos = h.end
	}
	return string(append(out, runes[pos:]...)), edits, mapping
}

// notRedacted are the metadata that keep their words: what says when a document holds, which has to name other sources
// as they are called, and which file was dropped by whom.
var notRedacted = append([]string{metaUpload}, periodKeys...)

// redacted is a source without PII in its body, its title, its segments and its metadata, and what was replaced.
func redacted(r Redactor, raw RawDoc) (RawDoc, []PII) {
	body, edits, found := r.Redact(raw.Body)
	hide := func(s string) string {
		out, _, more := r.Redact(s)
		for _, p := range more {
			if !slices.Contains(found, p) {
				found = append(found, p)
			}
		}
		return out
	}
	raw.Body, raw.Title = body, hide(raw.Title)
	segs := make([]Segment, len(raw.Segments))
	for i, s := range raw.Segments {
		s.Start, s.End = remap(s.Start, edits), remap(s.End, edits)
		s.Speaker, s.Heading, s.Meta = hide(s.Speaker), hide(s.Heading), changedTexts(s.Meta, hide)
		segs[i] = s
	}
	raw.Segments = segs
	meta := changedTexts(raw.Meta, hide)
	for _, k := range notRedacted {
		if v, ok := raw.Meta[k]; ok {
			meta[k] = v
		}
	}
	raw.Meta = meta
	return raw, found
}

// remap moves an offset of the input to the output: past an edit it shifts, inside one it goes to its end.
func remap(pos int, edits []Edit) int {
	shift := 0
	for _, e := range edits {
		switch {
		case pos >= e.End:
			shift = e.NewEnd - e.End
		case pos > e.Start:
			return e.NewEnd
		default:
			return pos + shift
		}
	}
	return pos + shift
}

// Remap moves an offset of a text to where it lands after redaction.
func Remap(pos int, edits []Edit) int {
	return remap(pos, edits)
}

// The tables of the ingest schema, as the store reads, versions and snapshots them. A document is valid from the day
// its source was said or written, or for the period the source states. What is cut from it (segments, chunks, the PII
// map) from the same day, an upload for as long as it ran.

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrations returns what makes the tables of the schema.
func Migrations() []fs.FS {
	return store.Migrations(migrationFiles, tables...)
}

// docTable holds one row per revision of a source, with its canonical text body.
var docTable = &store.Table{Name: "documents", Hashed: []string{"body"}, ValidOf: docOwnValid,
	Defaults: store.Row{"revision": 1, "status": "chunked"},
	Unique:   [][]string{{"source_ref", "revision"}}, Columns: store.Cols(
		"id", store.Text, "source_type", store.Text, "source_ref", store.Text, "title", store.Text,
		"revision", store.Integer, "body", store.Text, "meta", store.JSON, "status", store.Text, "created_at",
		store.Stamp, "ended_at", store.Moment, "voided", store.Boolean, "line", store.Text, "rank", store.Text)}

// segmentTable are the speaker turns, page sections and tables of a document, as offsets into its body.
var segmentTable = &store.Table{Name: "segments", ValidOf: docValid, Index: []string{"doc_id"}, Columns: store.Cols(
	"id", store.Text, "doc_id", store.Text, "idx", store.Integer, "start", store.Integer, "end", store.Integer,
	"kind", store.Text, "speaker", store.Text, "role", store.Text, "heading", store.Text, "t_start", store.Text,
	"meta", store.JSON)}

// chunkTable are the spans of a document that extraction reads one at a time.
var chunkTable = &store.Table{Name: "chunks", Hashed: []string{"text"}, ValidOf: docValid,
	Index: []string{"doc_id"}, Columns: store.Cols(
		"id", store.Text, "doc_id", store.Text, "idx", store.Integer, "start", store.Integer, "end", store.Integer,
		"text", store.Text)}

// piiTable maps each redaction token of a document to the value it replaced. The value never reaches the version
// log.
var piiTable = &store.Table{Name: "pii_map", Dropped: []string{"original"}, ValidOf: docValid, Columns: store.Cols(
	"id", store.Text, "doc_id", store.Text, "token", store.Text, "original", store.Text, "kind", store.Text)}

// runTable holds the uploads (kind upload): what was dropped, by whom, and how far its reading got.
var runTable = &store.Table{Name: "runs", ValidOf: store.WhileRun, Columns: store.Cols(
	"id", store.Text, "kind", store.Text, "status", store.Text, "params", store.JSON, "stats", store.JSON,
	"error", store.Text, "started_at", store.Stamp, "finished_at", store.Stamp)}

// eventTable is the change feed: a document was put or deleted, by whom, and which revision it replaces.
var eventTable = &store.Table{Name: "doc_events", Key: "seq", Serial: true, Unversioned: true, Columns: store.Cols(
	"seq", store.Integer, "kind", store.Text, "doc_id", store.Text, "created_at", store.Stamp, "source_ref", store.Text,
	"previous", store.Text, "purged", store.Boolean, "author", store.Text, "author_kind", store.Text)}

// cancelTable says which source cancels which other source: from when, and whether the other one never held. Its rows
// belong to the newest revision of the cancelling source and go with it.
var cancelTable = &store.Table{Name: "doc_cancels", IDPrefix: "can", Unversioned: true,
	Index: []string{"doc_id", "target_ref"}, Columns: store.Cols(
		"id", store.Text, "doc_id", store.Text, "source_ref", store.Text, "target_ref", store.Text, "at", store.Text,
		"void", store.Boolean)}

// tables lists every table of the schema.
var tables = []*store.Table{docTable, segmentTable, chunkTable, piiTable, runTable, eventTable, cancelTable}

// docOwnValid is when a document holds: from the start of its period, else the day it is about, else when it was
// stored, until its period ends. One that was cancelled before it began keeps its start and has no end, because an
// interval cannot be empty, and its row says that it never held.
func docOwnValid(_ context.Context, _ *store.Store, r store.Row, tx string) (string, string) {
	d := documentOf(r)
	from := cmp.Or(d.Start(), d.CreatedAt, tx)
	if to := d.Period.Until(); to > from {
		return from, to
	}
	return from, ""
}

// docValid dates a row cut from a document by the start of that document.
func docValid(ctx context.Context, s *store.Store, r store.Row, tx string) (string, string) {
	did := store.Str(r, "doc_id")
	if did == "" {
		return tx, ""
	}
	d, err := s.Get(ctx, docTable, did)
	if err != nil || d == nil {
		return tx, ""
	}
	from, _ := docOwnValid(ctx, s, d, tx)
	return from, ""
}

// Files dropped on the workbench: accepted at once and read in the background. Nothing waits for a person. The upload
// is answered as soon as the bytes are stored. A job of kind ingest.parse then reads the file and stores it as a
// source revision, which is where the work of this layer ends. The state of an upload is a row in runs (kind upload),
// so it has history on both time axes, and the stage of the work is in stats.stage: queued, reading, done (or failed,
// with a reason a person can act on).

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

// Drop is one dropped file, or a text that somebody wrote or pasted.
type Drop struct {
	Name     string
	Data     []byte
	By       string
	Modified string
	Text     bool   // the data is a text without a file, so it has no name
	Title    string // what a text is called, "" when its own words say it
}

// textFile is the name that a text is read under, which decides how it is read.
const textFile = "text.txt"

// textRef starts the reference of a source that came as a text.
const textRef = "text:"

// longestTitle is how many characters the title of a text has at most, and longestLine how many of its first line
// stand in when it has none.
const longestTitle, longestLine = 200, 80

// cleanTitle is a title in one line, without control characters and not too long.
func cleanTitle(title string, longest int) string {
	t := []rune(strip(controls.ReplaceAllString(cleanText(title), " ")))
	return strip(string(t[:min(len(t), longest)]))
}

// origin is the reference of the source that a drop becomes. A file is known by its name, so a changed one is a new
// revision. A text is known by its words, so two texts with one title stay two sources.
func (d Drop) origin() string {
	if d.Text {
		return refOf(string(d.Data))
	}
	return "upload:" + d.Name
}

// label says in the log what was added.
func label(name, ref string) string {
	if strings.HasPrefix(ref, textRef) {
		return "added a text"
	}
	return "dropped " + name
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
	if d.Text {
		d.Name = textFile
	}
	d.Name, d.By, d.Modified = CleanName(d.Name), cleanText(d.By), cleanText(d.Modified)
	format := KindOf(d.Name)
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
	if KindOf(d.Name) == "" {
		return UploadView{}, fault.Of(ErrUnreadKind, "%s: this kind of file is not read. Drop %s.", d.Name,
			strings.Join(Supported(), ", "))
	}
	what := d.Name
	if d.Text {
		what = "This text"
	}
	if len(d.Data) == 0 {
		return UploadView{}, fault.Invalid("%s is empty.", what)
	}
	if limit := g.maxMB(ctx); len(d.Data) > limit*1024*1024 {
		return UploadView{}, fault.TooLarge("%s is larger than %d MB.", what, limit)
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
		"ref": d.origin(), "modified": basic.NilIfBlank(d.Modified)}
	stats := map[string]any{"stage": "queued"}
	if title := cleanTitle(d.Title, longestTitle); d.Text && title != "" {
		stats["title"] = title
	}
	actx := g.Acting(ctx, "human", by, label(d.Name, d.origin()), false)
	rid, err := g.st.Insert(actx, runTable, store.Row{"kind": "upload", "status": "queued", "params": params,
		"stats": stats, "started_at": store.Now()})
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
		"error": basic.NilIfBlank(reason), "finished_at": store.Now(), "stats": s})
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
	raws, err := All(ctx, store.Str(p, "name"), data, store.Str(p, "ref"))
	var bad *Unreadable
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
func dated(raw RawDoc, run store.Row) map[string]any {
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
		"kind": basic.NilIfBlank(KindOf(store.Str(p, "name")))}})
	return meta
}

// named gives a text its title: the one it came with, else its first heading, else the start of its first line.
func named(raw RawDoc, run store.Row) string {
	if !strings.HasPrefix(raw.SourceRef, textRef) {
		return raw.Title
	}
	given := store.Str(store.Map(run, "stats"), "title")
	if given == "" && raw.Title == titleOf(stem(textFile)) {
		given = cleanTitle(firstLine(strip(raw.Body)), longestLine)
	}
	return cmp.Or(given, raw.Title)
}

// store1 stores a parsed upload as a source revision and records what it became.
func (g *Ingest) store1(ctx context.Context, run store.Row, raw RawDoc) (string, error) {
	rid, p := store.Str(run, "id"), store.Map(run, "params")
	raw.Meta, raw.Title = dated(raw, run), named(raw, run)
	prev, err := g.latest(ctx, raw.SourceRef)
	if err != nil {
		return "", err
	}
	actx := g.Acting(ctx, "human", store.Str(p, "by"), label(store.Str(p, "name"), raw.SourceRef), false)
	docID, err := g.Ingest(actx, raw)
	if err != nil {
		return "", err
	}
	doc, err := g.st.Get(ctx, docTable, docID)
	if err != nil || doc == nil {
		return "", errors.Join(err, fault.Missing(docID))
	}
	pages := raw.Meta["pages"]
	if !basic.Present(pages) {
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
func (g *Ingest) storeMany(ctx context.Context, run store.Row, raws []RawDoc) error {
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

// Reads of uploads, in the shape the workbench shows them.

// UploadView is one upload as the workbench shows it. A missing value is nil.
type UploadView struct {
	ID         string  `json:"id"`
	Name       *string `json:"name"`
	Size       *int64  `json:"size"`
	Kind       *string `json:"kind"`
	By         *string `json:"by"`
	At         *string `json:"at"`
	FinishedAt *string `json:"finished_at"`
	Status     string  `json:"status"`
	Stage      string  `json:"stage"`
	DocID      *string `json:"doc_id"`
	Title      *string `json:"title"`
	SourceType *string `json:"source_type"`
	Revision   *int64  `json:"revision"`
	Pages      *int64  `json:"pages"`
	Chars      *int64  `json:"chars"`
	Records    *int64  `json:"records"` // how many documents a file with several records became
	Duplicate  bool    `json:"duplicate"`
	Text       bool    `json:"text"` // it came as a text, not as a file
	Error      *string `json:"error"`
}

// UploadList is a page of uploads with what the workbench accepts.
type UploadList struct {
	Items   []UploadView `json:"items"`
	Accepts []string     `json:"accepts"`
	MaxMB   int          `json:"max_mb"`
}

// optStr is a text value or nil.
func optStr(m map[string]any, k string) *string {
	s, ok := m[k].(string)
	if !ok {
		return nil
	}
	return &s
}

// optInt is a whole number or nil.
func optInt(m map[string]any, k string) *int64 {
	switch m[k].(type) {
	case int, int32, int64, float64:
		n := store.Int(m, k)
		return &n
	}
	return nil
}

// viewOf shapes an upload row.
func viewOf(r store.Row) UploadView {
	p, s := store.Map(r, "params"), store.Map(r, "stats")
	stage := store.Str(s, "stage")
	if stage == "" {
		stage = store.Str(r, "status")
	}
	v := UploadView{ID: store.Str(r, "id"), Name: optStr(p, "name"), Size: optInt(p, "size"),
		By: optStr(p, "by"), At: optStr(r, "started_at"), FinishedAt: optStr(r, "finished_at"),
		Status: store.Str(r, "status"), Stage: stage, DocID: optStr(s, "doc_id"), Title: optStr(s, "title"),
		SourceType: optStr(s, "source_type"), Revision: optInt(s, "revision"), Pages: optInt(s, "pages"),
		Chars: optInt(s, "chars"), Records: optInt(s, "records"), Duplicate: store.Bool(s, "duplicate"),
		Text: strings.HasPrefix(store.Str(p, "ref"), textRef)}
	if k := KindOf(store.Str(p, "name")); k != "" {
		v.Kind = &k
	}
	if e := firstLine(store.Str(r, "error")); e != "" {
		v.Error = &e
	}
	return v
}

// UploadRow reads the stored row of an upload, nil when there is none.
func (g *Ingest) UploadRow(ctx context.Context, id string) (store.Row, error) {
	return g.st.Get(ctx, runTable, id)
}

// UploadRows reads the stored rows of the newest uploads.
func (g *Ingest) UploadRows(ctx context.Context, limit int) ([]store.Row, error) {
	return g.st.Rows(ctx, runTable, store.Query{Order: []expr.Order{expr.Desc("started_at")}, Limit: limit})
}

// recentUploads is how many of the newest uploads Unsettled looks at.
const recentUploads = 200

// Unsettled counts the files that are on their way in, and those whose last upload of the last 30 days failed. A file
// that came in under the same name later is not among them.
func (g *Ingest) Unsettled(ctx context.Context) (coming, failed int, err error) {
	rows, err := g.st.Rows(ctx, runTable, store.Query{Where: expr.And(expr.Eq("kind", "upload"),
		expr.Ge("started_at", bitemporal.Micros(time.Now().AddDate(0, 0, -30)))),
		Order: []expr.Order{expr.Desc("started_at"), expr.Desc("id")}, Limit: recentUploads})
	seen := map[string]bool{}
	for _, r := range rows {
		name := store.Str(store.Map(r, "params"), "name")
		if seen[name] {
			continue
		}
		seen[name] = true
		switch store.Str(r, "status") {
		case "queued", "running":
			coming++
		case "failed":
			failed++
		}
	}
	return coming, failed, err
}

// Upload reads one upload.
func (g *Ingest) Upload(ctx context.Context, id string) (UploadView, error) {
	r, err := g.st.Get(ctx, runTable, id)
	if err != nil {
		return UploadView{}, err
	}
	if r == nil || store.Str(r, "kind") != "upload" {
		return UploadView{}, fault.Missing(id)
	}
	return viewOf(r), nil
}

// Uploads lists the newest uploads first, only those named when ids are given.
func (g *Ingest) Uploads(ctx context.Context, ids []string, limit int) (UploadList, error) {
	if limit <= 0 {
		limit = 30
	}
	where := expr.Eq("kind", "upload")
	if len(ids) > 0 {
		where = expr.And(where, expr.In("id", ids...))
	}
	rows, err := g.st.Rows(ctx, runTable, store.Query{Where: where, Order: []expr.Order{expr.Desc("started_at")},
		Limit: limit})
	if err != nil {
		return UploadList{}, err
	}
	out := UploadList{Items: []UploadView{}, Accepts: Supported(), MaxMB: g.maxMB(ctx)}
	for _, r := range rows {
		out.Items = append(out.Items, viewOf(r))
	}
	return out, nil
}
