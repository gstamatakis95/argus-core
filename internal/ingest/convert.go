// Conversions between stored rows and the protobuf messages of argus.ingest.v1. Metadata values are JSON-encoded
// unless they are strings, both ways.

package ingest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"

	"google.golang.org/protobuf/types/known/timestamppb"

	ingestv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ingest/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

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

// stamp reads a stored time or day, nil when it is not one.
func stamp(s string) *timestamppb.Timestamp {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return timestamppb.New(t)
		}
	}
	return nil
}

// docMessage shapes a document, with its body and segments when they are wanted.
func docMessage(d *documents.Document, body bool) *ingestv1.Document {
	sum := sha256.Sum256([]byte(d.Body))
	status := "chunked"
	if d.Superseded {
		status = superseded
	}
	m := &ingestv1.Document{Id: d.ID, Kind: kinds[d.SourceType], Title: d.Title, SourceRef: d.SourceRef,
		Sha256: hex.EncodeToString(sum[:]), AuthoredAt: stamp(d.Date), RecordedAt: stamp(d.CreatedAt),
		Metadata: encodeMeta(d.Meta), Revision: int32(d.Revision), Status: status}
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
func rawMessage(raw parse.RawDoc) *ingestv1.Document {
	sum := sha256.Sum256([]byte(raw.Body))
	m := &ingestv1.Document{Kind: kinds[raw.SourceType], Title: raw.Title, SourceRef: raw.SourceRef,
		Body: raw.Body, Sha256: hex.EncodeToString(sum[:]), Metadata: encodeMeta(raw.Meta)}
	if d, ok := raw.Meta["date"].(string); ok {
		m.AuthoredAt = stamp(d)
	}
	for _, s := range raw.Segments {
		m.Blocks = append(m.Blocks, &ingestv1.Block{Kind: s.Kind, Start: int32(s.Start), End: int32(s.End),
			Speaker: s.Speaker, Heading: s.Heading, Role: s.Role, TStart: s.TStart, Meta: encodeMeta(s.Meta)})
	}
	return m
}

// rawOf reads a document message as given, for storing without a parser.
func rawOf(d *ingestv1.Document, meta map[string]any) parse.RawDoc {
	raw := parse.RawDoc{SourceType: sourceType(d.GetKind()), SourceRef: d.GetSourceRef(), Title: d.GetTitle(),
		Body: d.GetBody(), Meta: meta}
	for _, b := range d.GetBlocks() {
		raw.Segments = append(raw.Segments, parse.Segment{Start: int(b.GetStart()), End: int(b.GetEnd()),
			Kind: b.GetKind(), Speaker: b.GetSpeaker(), Role: b.GetRole(), Heading: b.GetHeading(),
			TStart: b.GetTStart(), Meta: decodeMeta(b.GetMeta())})
	}
	return raw
}

// i32 narrows an optional number.
func i32(p *int64) *int32 {
	if p == nil {
		return nil
	}
	v := int32(*p)
	return &v
}

// uploadMessage shapes an upload view.
func uploadMessage(v UploadView) *ingestv1.Upload {
	m := &ingestv1.Upload{Id: v.ID, Filename: basic.Deref(v.Name), State: v.Status, Error: basic.Deref(v.Error),
		DocumentId: basic.Deref(v.DocID), At: stamp(basic.Deref(v.At)), Kind: basic.Deref(v.Kind),
		By:         basic.Deref(v.By),
		FinishedAt: stamp(basic.Deref(v.FinishedAt)), Stage: v.Stage, Title: basic.Deref(v.Title),
		SourceType: basic.Deref(v.SourceType),
		Revision:   i32(v.Revision), Pages: i32(v.Pages), Chars: i32(v.Chars), Records: i32(v.Records),
		Duplicate: v.Duplicate}
	if v.Size != nil {
		m.Size = *v.Size
	}
	return m
}
