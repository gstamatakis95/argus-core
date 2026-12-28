// Rows to messages and back: entities and facts as argus.knowledge.v1 messages, times as timestamps, review tags
// as the ReviewStatus enum and authors as the AuthorKind enum.

package knowledge

import (
	"cmp"
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"

	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	knowledgev1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// timeLayouts are the forms dates and instants are written in.
var timeLayouts = []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02"}

// tsOf reads a date or instant column as a timestamp, nil when empty or unreadable.
func tsOf(s string) *timestamppb.Timestamp {
	if s == "" {
		return nil
	}
	for _, l := range timeLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return timestamppb.New(t)
		}
	}
	return nil
}

// dateOf writes a timestamp as a day (UTC), empty for nil.
func dateOf(t *timestamppb.Timestamp) string {
	if t == nil {
		return ""
	}
	return t.AsTime().UTC().Format("2006-01-02")
}

// instantOf writes a timestamp as a store instant, empty for nil.
func instantOf(t *timestamppb.Timestamp) string {
	if t == nil {
		return ""
	}
	return bitemporal.Micros(t.AsTime())
}

// pointOf turns a time point into a point of the plane, nil is now.
func pointOf(t *commonv1.TimePoint) bitemporal.Point {
	if t == nil {
		return bitemporal.Point{}
	}
	return bitemporal.Point{ValidAt: instantOf(t.GetValidAt()), TxAt: instantOf(t.GetKnownAt())}
}

// validityOf is the valid interval of a row.
func validityOf(r store.Row) *commonv1.Validity {
	from, to := tsOf(store.Str(r, "valid_from")), tsOf(store.Str(r, "valid_to"))
	if from == nil && to == nil {
		return nil
	}
	return &commonv1.Validity{From: from, To: to}
}

// reviewOf maps a review tag to its enum.
func reviewOf(tag string) commonv1.ReviewStatus {
	return commonv1.ReviewStatus(commonv1.ReviewStatus_value["REVIEW_STATUS_"+tag])
}

// tagFromReview maps the enum back to a tag, empty for unspecified.
func tagFromReview(r commonv1.ReviewStatus) string {
	if r == commonv1.ReviewStatus_REVIEW_STATUS_UNSPECIFIED {
		return ""
	}
	return strings.TrimPrefix(r.String(), "REVIEW_STATUS_")
}

// authorKindOf maps an origin to an author kind.
func authorKindOf(origin string) commonv1.AuthorKind {
	if origin == originSuggested {
		return commonv1.AuthorKind_AUTHOR_KIND_AGENT
	}
	return commonv1.AuthorKind(commonv1.AuthorKind_value["AUTHOR_KIND_"+strings.ToUpper(origin)])
}

// originOf maps an author to the origin and author name written on rows, an agent "pipeline" by default.
func originOf(a *commonv1.Author, def string) (string, string) {
	kind := strings.ToLower(strings.TrimPrefix(a.GetKind().String(), "AUTHOR_KIND_"))
	if a.GetKind() == commonv1.AuthorKind_AUTHOR_KIND_UNSPECIFIED {
		kind = "agent"
	}
	return kind, cmp.Or(a.GetId(), def)
}

// conv turns rows into messages with the review tags and evidence of one request.
type conv struct {
	k    *Knowledge
	tags map[string]string
	sup  map[string]string
}

// newConv loads what conversions need.
func (k *Knowledge) newConv(ctx context.Context) (*conv, error) {
	tags, err := k.review.Tags(ctx)
	if err != nil {
		return nil, err
	}
	links, err := k.Links(ctx, "", "applied")
	if err != nil {
		return nil, err
	}
	sup := map[string]string{}
	for _, l := range links {
		sup[store.Str(l, "a_id")] = store.Str(l, "b_id")
	}
	return &conv{k: k, tags: tags, sup: sup}, nil
}

// entity is an entity row as a message.
func (c *conv) entity(e store.Row) *knowledgev1.Entity {
	if e == nil {
		return nil
	}
	return &knowledgev1.Entity{Id: store.Str(e, "id"), Name: store.Str(e, "name"), ClassIri: store.Str(e, "class_id"),
		Aliases: aliasesOf(e), Validity: validityOf(e), Review: reviewOf(ReviewTag(e, c.tags)),
		Locked: store.Bool(e, "locked"), MergedInto: store.Str(e, "merged_into"),
		RecordedAt: tsOf(store.Str(e, "created_at"))}
}

// fact is a fact row as a message, with its evidence.
func (c *conv) fact(ctx context.Context, a store.Row) (*knowledgev1.Fact, error) {
	evs, err := c.k.EvidenceFor(ctx, store.Str(a, "id"))
	if err != nil {
		return nil, err
	}
	return c.factWith(a, evs), nil
}

// factWith is a fact row as a message with the evidence given.
func (c *conv) factWith(a store.Row, evs []store.Row) *knowledgev1.Fact {
	spans := make([]*commonv1.Span, 0, len(evs))
	for _, e := range evs {
		spans = append(spans, &commonv1.Span{DocId: store.Str(e, "doc_id"), Start: int32(store.Int(e, "start")),
			End: int32(store.Int(e, "end")), Quote: store.Str(e, "quote")})
	}
	origin := store.Str(a, "origin")
	f := &knowledgev1.Fact{Id: store.Str(a, "id"), SubjectId: store.Str(a, "subject_id"),
		PropertyIri: store.Str(a, "property_id"), Object: valueOf(a), Validity: validityOf(a),
		TimeSource: timeSourceOf(a), Review: reviewOf(ReviewTag(a, c.tags)), Status: store.Str(a, "status"),
		Negated: store.Str(a, "assertion_status") == "negated", Locked: store.Bool(a, "locked"),
		RecordedAt: tsOf(store.Str(a, "created_at")), Supersedes: c.sup[store.Str(a, "id")],
		Provenance: &commonv1.Provenance{Author: &commonv1.Author{Kind: authorKindOf(origin), Id: origin},
			Evidence: spans, Confidence: store.Float(a, "confidence"), RunId: store.Str(a, "run_id")}}
	return f
}

// facts converts fact rows.
func (c *conv) facts(ctx context.Context, rows []store.Row) ([]*knowledgev1.Fact, error) {
	out := make([]*knowledgev1.Fact, 0, len(rows))
	for _, r := range rows {
		f, err := c.fact(ctx, r)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

// version is a version of a fact as a message: its data at that version, with the version's valid interval and
// the time it was learned as recorded_at, and retracted_at is when the belief ended.
func (c *conv) version(v store.Row) *knowledgev1.Fact {
	a := store.Map(v, "data")
	if a == nil {
		a = store.Row{}
	}
	a = store.Copy(a)
	a["id"] = v["id"]
	a["valid_from"], a["valid_to"] = v["valid_from"], v["valid_to"]
	f := c.factWith(a, nil)
	f.RecordedAt = tsOf(store.Str(v, "tx_from"))
	f.RetractedAt = tsOf(store.Str(v, "tx_to"))
	return f
}

// timeSourceOf says where a fact's valid time came from: stated in the text, the document's date, or none.
func timeSourceOf(a store.Row) string {
	switch {
	case loose.Present(store.Map(a, "features")["temporal"]):
		return "stated"
	case store.Str(a, "valid_from") != "":
		return "document_date"
	}
	return ""
}

// valueOf is the object of a fact: an entity, or the value as read.
func valueOf(a store.Row) *knowledgev1.Value {
	if id := store.Str(a, "object_id"); id != "" {
		return &knowledgev1.Value{V: &knowledgev1.Value_EntityId{EntityId: id}}
	}
	v := a["value"]
	out := &knowledgev1.Value{Raw: rawOf(v)}
	switch x := v.(type) {
	case nil:
		return out
	case bool:
		out.V = &knowledgev1.Value_Boolean{Boolean: x}
	case float64:
		out.V = &knowledgev1.Value_Number{Number: x}
	case int64:
		out.V = &knowledgev1.Value_Number{Number: float64(x)}
	case int:
		out.V = &knowledgev1.Value_Number{Number: float64(x)}
	default:
		out.V = &knowledgev1.Value_Text{Text: out.Raw}
	}
	return out
}

// rawOf writes a value as read.
func rawOf(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// valueIn reads a message value as what a fact stores: an entity id, or a value.
func valueIn(v *knowledgev1.Value) (string, any, bool) {
	switch x := v.GetV().(type) {
	case *knowledgev1.Value_EntityId:
		return x.EntityId, nil, false
	case *knowledgev1.Value_Text:
		return "", x.Text, true
	case *knowledgev1.Value_Number:
		return "", x.Number, true
	case *knowledgev1.Value_Boolean:
		return "", x.Boolean, true
	case *knowledgev1.Value_Date:
		return "", dateOf(x.Date), true
	}
	if v.GetRaw() != "" {
		return "", v.GetRaw(), true
	}
	return "", nil, false
}

// pageOf reads a page request as an offset and a size (50 by default).
func pageOf(p *commonv1.PageRequest) (int, int) {
	off, _ := strconv.Atoi(p.GetCursor())
	return max(off, 0), limitOf(int(p.GetSize()), 50)
}

// window cuts one page out of n items and says where the next starts.
func window(n, off, size int) (int, int, *commonv1.PageResponse) {
	lo, hi := min(off, n), min(off+size, n)
	next := ""
	if hi < n {
		next = strconv.Itoa(hi)
	}
	return lo, hi, &commonv1.PageResponse{Next: next, Total: int64(n)}
}
