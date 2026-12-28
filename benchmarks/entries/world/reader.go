// A stand-in for the model that reads entries: it knows the few sentences of the invented world that matter, and
// answers in the shape that a model is asked for. With it the whole way from an entry to an answer runs at any size,
// without a key and without cost.

package world

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// Reader reads without a model.
type Reader struct{}

// Info names it.
func (Reader) Info() *gatewayv1.ProviderInfo { return &gatewayv1.ProviderInfo{Name: "script"} }

// ReaderSettings have every text read by the reader once, and no other step ask a model.
func ReaderSettings() *settingsv1.Settings {
	return &settingsv1.Settings{Extraction: &settingsv1.Extraction{Backend: proto.String("model"),
		Gleanings: proto.Int32(0)}, Llm: &settingsv1.LLM{DisabledSteps: strings.Fields(
		"answer ask_model canon_preds canon_types choose_parent cluster contradict curate define grade investigate " +
			"judge rerank same_concept summarize taxonomy verify")}}
}

// Schema is the ontology that the reader reads with.
func Schema() []registry.Op {
	class := func(id, about string) registry.Op {
		return registry.Op{"op": "add_class", "id": id, "label": id, "definition": about}
	}
	property := func(id, kind, label, domain, of, many, about string, also ...any) registry.Op {
		return registry.Op{"op": "add_property", "id": id, "kind": kind, "label": label, "domain": domain, "range": of,
			"cardinality": many, "definition": about, "aliases": also}
	}
	return []registry.Op{class("service", "Software that a team runs"), class("person", "Somebody who works here"),
		class("incident", "Something that broke"),
		property("owned", "object", "owned by", "service", "person", "one", "Who answers for a service", "owner",
			"owns"),
		property("hit", "object", "hit", "incident", "service", "many", "The service that an incident broke"),
		property("worked", "object", "worked on by", "incident", "person", "many", "Who worked on an incident",
			"worked on"),
		property("frozen", "data", "frozen until", "service", "date", "one", "The day a deploy freeze ends", "freeze",
			"frozen")}
}

var (
	ownedRe  = regexp.MustCompile(`(\S+) is owned by (.+?) from .+? on\.`)
	frozenRe = regexp.MustCompile(`Deploys of (\S+) are frozen from .+? until (.+?)\.`)
	hitRe    = regexp.MustCompile(`(INC-\d+) hit (\S+) on .+? because of [^.]+\. (.+?) worked on it\.`)
)

// fact is one fact as a model gives it.
func fact(quote, subject, subjectType, predicate, object, objectType, value, datatype string) map[string]any {
	return map[string]any{"subject": subject, "subject_type": subjectType, "predicate": predicate, "object": object,
		"object_type": objectType, "value": value, "datatype": datatype, "status": "asserted", "quote": quote,
		"speaker": "", "confidence": 0.95, "valid_from": "", "valid_to": "", "time_phrase": ""}
}

// read finds the facts of a text.
func read(text string) []any {
	var out []any
	for _, m := range ownedRe.FindAllStringSubmatch(text, -1) {
		out = append(out, fact(m[0], m[1], "service", "owned by", m[2], "person", "", ""))
	}
	for _, m := range frozenRe.FindAllStringSubmatch(text, -1) {
		out = append(out, fact(m[0], m[1], "service", "frozen until", "", "", m[2], "date"))
	}
	for _, m := range hitRe.FindAllStringSubmatch(text, -1) {
		out = append(out, fact(m[0], m[1], "incident", "hit", m[2], "service", "", ""))
		for who := range strings.SplitSeq(m[3], " and ") {
			out = append(out, fact(m[0], m[1], "incident", "worked on by", who, "person", "", ""))
		}
	}
	return out
}

// Generate answers the step that reads texts.
func (Reader) Generate(_ context.Context, r *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	if s := r.GetContext().GetStep(); s != "extract" {
		return nil, errors.New("the stand-in only reads, it cannot do the step " + s)
	}
	text := r.GetMessages()[0].GetContent()[0].GetText()
	facts, mentions := read(text), []any{}
	for _, f := range facts {
		m := f.(map[string]any)
		mentions = append(mentions, map[string]any{"text": m["subject"], "type": m["subject_type"]})
		if m["object"] != "" {
			mentions = append(mentions, map[string]any{"text": m["object"], "type": m["object_type"]})
		}
	}
	if facts == nil {
		facts = []any{}
	}
	out, err := structpb.NewStruct(map[string]any{"facts": facts, "mentions": mentions, "hints": []any{}})
	return &gatewayv1.GenerateResponse{Structured: out, StopReason: "end_turn", Model: "script",
		Usage: &gatewayv1.Usage{InputTokens: int32(len(text) / 4), OutputTokens: 100}}, err
}
