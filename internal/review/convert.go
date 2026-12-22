// Conversions between the domain's rows and the review protobuf messages.

package review

import (
	"encoding/json"
	"time"

	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	reviewv1 "github.com/gstamatakis95/argus-core/gen/go/argus/review/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
)

// kindNames maps target kinds to the names the domain uses. TERM is a class and STATEMENT a property.
var kindNames = map[reviewv1.TargetKind]string{reviewv1.TargetKind_TARGET_KIND_TERM: "class",
	reviewv1.TargetKind_TARGET_KIND_STATEMENT: "property", reviewv1.TargetKind_TARGET_KIND_ENTITY: "entity",
	reviewv1.TargetKind_TARGET_KIND_FACT: "fact", reviewv1.TargetKind_TARGET_KIND_MAPPING: "mapping",
	reviewv1.TargetKind_TARGET_KIND_CLASS: "class", reviewv1.TargetKind_TARGET_KIND_PROPERTY: "property",
	reviewv1.TargetKind_TARGET_KIND_PROPOSAL: "proposal", reviewv1.TargetKind_TARGET_KIND_DOCUMENT: "document"}

// kindEnums maps the domain's names back to target kinds.
var kindEnums = map[string]reviewv1.TargetKind{"class": reviewv1.TargetKind_TARGET_KIND_CLASS,
	"property": reviewv1.TargetKind_TARGET_KIND_PROPERTY, "entity": reviewv1.TargetKind_TARGET_KIND_ENTITY,
	"fact": reviewv1.TargetKind_TARGET_KIND_FACT, "mapping": reviewv1.TargetKind_TARGET_KIND_MAPPING,
	"proposal": reviewv1.TargetKind_TARGET_KIND_PROPOSAL, "document": reviewv1.TargetKind_TARGET_KIND_DOCUMENT}

// tagNames maps review statuses to tags.
var tagNames = map[commonv1.ReviewStatus]string{commonv1.ReviewStatus_REVIEW_STATUS_UNREVIEWED: "UNREVIEWED",
	commonv1.ReviewStatus_REVIEW_STATUS_REVIEWED: "REVIEWED", commonv1.ReviewStatus_REVIEW_STATUS_ACCEPTED: "ACCEPTED",
	commonv1.ReviewStatus_REVIEW_STATUS_REJECTED: "REJECTED"}

// actions maps verdicts to decisions.
var actions = map[reviewv1.Verdict]string{reviewv1.Verdict_VERDICT_ACCEPT: "accept",
	reviewv1.Verdict_VERDICT_REJECT: "reject", reviewv1.Verdict_VERDICT_EDIT: "edit",
	reviewv1.Verdict_VERDICT_SKIP: "defer"}

// targetMsg is a target as a message.
func targetMsg(kind, id string) *reviewv1.Target {
	return &reviewv1.Target{Kind: kindEnums[kind], Id: id}
}

// tsOf reads a stored instant, nil when empty or unreadable.
func tsOf(s string) *timestamppb.Timestamp {
	if s == "" {
		return nil
	}
	for _, f := range []string{"2006-01-02T15:04:05.000-07:00", time.RFC3339Nano, "2006-01-02"} {
		if t, err := time.Parse(f, s); err == nil {
			return timestamppb.New(t)
		}
	}
	return nil
}

// toStruct turns a JSON-shaped value into a protobuf Struct, nil when it is not an object.
func toStruct(v any) *structpb.Struct {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil || m == nil {
		return nil
	}
	s, err := structpb.NewStruct(m)
	if err != nil {
		return nil
	}
	return s
}

// reviewItemMsg is a stored review item as a message.
func reviewItemMsg(row store.Row) *reviewv1.Item {
	if row == nil {
		return nil
	}
	kind := store.Str(row, "kind")
	tk := "fact"
	switch kind {
	case "retype", "duplicate":
		tk = "entity"
	case "lock_conflict":
		tk = "class"
	}
	conf := store.Float(row, "confidence")
	return &reviewv1.Item{Id: store.Str(row, "id"), Target: targetMsg(tk, store.Str(row, "target_id")),
		Reason: kind, Priority: store.Float(row, "priority"), PWrong: 1 - conf, State: store.Str(row, "status"),
		CreatedAt: tsOf(store.Str(row, "created_at")), Detail: toStruct(store.Map(row, "payload"))}
}

// queueItemMsg is an item of the work queue as a message.
func queueItemMsg(it *QueueItem) *reviewv1.Item {
	reason := ""
	if len(it.Reasons) > 0 {
		reason = it.Reasons[0]
	}
	return &reviewv1.Item{Id: it.ID, Target: targetMsg(it.Kind, it.ID), Reason: reason,
		Priority: float64(it.Score) / 100, PWrong: it.Parts["uncertainty"], State: "open", Assignee: it.Assignee,
		Score: int32(it.Score), Reasons: it.Reasons, Parts: it.Parts, Owner: it.Owner, Spot: it.Spot,
		Learn: it.Learn, Detail: toStruct(it.Detail)}
}

// memberMsg is a member as a message.
func memberMsg(m store.Row) *reviewv1.Member {
	active := store.Bool(m, "active")
	return &reviewv1.Member{Id: store.Str(m, "id"), Name: store.Str(m, "name"), Role: store.Str(m, "role"),
		Email: store.Str(m, "email"), Active: &active, Token: store.Str(m, "token")}
}

// commentMsg is a comment as a message.
func commentMsg(c store.Row) *reviewv1.Comment {
	return &reviewv1.Comment{Id: store.Str(c, "id"), ThreadId: store.Str(c, "thread_id"),
		Target: targetMsg(store.Str(c, "target_kind"), store.Str(c, "target_id")), AuthorId: store.Str(c, "author"),
		Body: store.Str(c, "body"), At: tsOf(store.Str(c, "created_at")), Resolved: store.Bool(c, "resolved"),
		Mentions: store.Strings(c, "mentions"), ResolvedBy: store.Str(c, "resolved_by")}
}

// proposalMsg is a proposal as a message.
func proposalMsg(p store.Row, problems []string) *reviewv1.Proposal {
	votes := map[string]string{}
	for k, v := range store.Map(p, "votes") {
		if s, ok := v.(string); ok {
			votes[k] = s
		}
	}
	ops, _ := json.Marshal(store.List(p, "ops"))
	var ids []string
	seen := map[string]bool{}
	for _, op := range store.List(p, "ops") {
		m, _ := op.(map[string]any)
		for _, k := range []string{"id", "target", "source"} {
			if s, ok := m[k].(string); ok && !seen[s] {
				seen[s] = true
				ids = append(ids, s)
			}
		}
	}
	return &reviewv1.Proposal{Id: store.Str(p, "id"), Title: store.Str(p, "title"), Body: store.Str(p, "rationale"),
		State: store.Str(p, "status"), RegistryStatementIds: ids, Votes: votes, AuthorId: store.Str(p, "author"),
		Ops: ops, BaseVersion: store.Str(p, "base_version"), VersionAfter: store.Str(p, "version_after"),
		ChangesetId: store.Str(p, "changeset_id"), DecidedBy: store.Str(p, "decided_by"), Problems: problems,
		CreatedAt: tsOf(store.Str(p, "created_at"))}
}
