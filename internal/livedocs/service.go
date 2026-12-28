// Package livedocs is the live documents domain: people describe a document in plain words, argus writes it from the
// facts and passages of the namespace with its sources, and writes it again when what it rests on changes.
//
// A document has sections, and each is written on its own. With a section goes a mark of every source that was read for
// it. When the graph changes, a check reads the same sources again, without a model, and compares the marks. Only the
// sections with a difference are written again, so a model is paid only for real changes and the rest of the document
// stays word for word. A check starts from the write that changed the graph. Nothing runs while nothing happens.
//
// The domain writes and reads sources through the port Writer, which core fills with Ask.
package livedocs

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	askv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ask/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/livedocs/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// Task is one section to write or to look up, in the scope of the call's context.
type Task struct {
	Document string   // the name of the document
	About    string   // what the document is about
	Title    string   // of the section
	Asks     string   // what belongs in the section, empty for a document of one part
	Others   []string // the titles of the other sections
	Before   string   // the text of the last time
	AsOf     string   // the day in the world it is about, empty for today
	KnownAt  string   // the moment whose knowledge it is written from, empty for now
	UseModel bool
	Include  *askv1.Include
	Models   *commonv1.Models
	Budget   float64 // in dollars
}

// Mark is one source as it was read. Two marks of one source with the same Sum say the same.
type Mark struct {
	Kind string   `json:"kind"`
	ID   string   `json:"id"`
	Sum  string   `json:"sum"`
	Text string   `json:"text,omitempty"`
	Docs []string `json:"docs,omitempty"`
}

// key names the source of a mark.
func (m Mark) key() string { return m.Kind + ":" + m.ID }

// made tells whether the source was made from facts, as a summary and an inference are.
func (m Mark) made() bool { return m.Kind != "fact" && m.Kind != "passage" }

// Draft is a section as it was written, with the marks of every source that was read for it.
type Draft struct {
	Section  *pb.Section
	Read     []Mark
	SpendUSD float64
	Failed   string // why rules wrote it although a model was asked for
	Passing  bool   // the failure goes away by itself
}

// Writer writes sections and reads what they rest on.
type Writer interface {
	Write(ctx context.Context, t Task) (*Draft, error)
	// Look returns the marks of the sources that Write starts from. It asks no model to write.
	Look(ctx context.Context, t Task) ([]Mark, error)
	// Standing returns the cited facts and passages that are still there, with the marks they have now.
	Standing(ctx context.Context, t Task, cited []Mark) ([]Mark, error)
}

// Service is the domain. Home is any store of the schema.
type Service struct {
	Home   *store.Store
	Jobs   jobs.Store
	Writer Writer

	mu    sync.Mutex
	filed map[scope.Scope]int64 // the last window that a check was filed for
}

// in is the store of a scope, and a context in it that reads the present.
func (s *Service) in(ctx context.Context, sc scope.Scope) (context.Context, *store.Store, error) {
	st, err := s.Home.For(ctx, sc)
	return store.Live(scope.With(ctx, sc)), st, err
}

// acting is ctx with who writes and why.
func acting(ctx context.Context, st *store.Store, by *commonv1.Author, reason string) context.Context {
	return st.Acting(ctx, kindOf(by), by.GetId(), reason, true)
}

// argus is the author of what the service writes on its own.
var argus = &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_AGENT, Id: "argus"}

// kindOf is the kind of an author as rows hold it.
func kindOf(by *commonv1.Author) string {
	if by.GetKind() == commonv1.AuthorKind_AUTHOR_KIND_AGENT {
		return "agent"
	}
	return "human"
}

// authorOf reads an author from a row.
func authorOf(r store.Row) *commonv1.Author {
	kind := commonv1.AuthorKind_AUTHOR_KIND_HUMAN
	if store.Str(r, "author_kind") == "agent" {
		kind = commonv1.AuthorKind_AUTHOR_KIND_AGENT
	}
	return &commonv1.Author{Kind: kind, Id: store.Str(r, "author")}
}

// toJSON is a message as a JSON column holds it.
func toJSON(m proto.Message) (any, error) {
	b, err := protojson.Marshal(m)
	if err != nil {
		return nil, err
	}
	var out any
	return out, json.Unmarshal(b, &out)
}

// fromJSON reads a message from a JSON column.
func fromJSON(v any, m proto.Message) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(b, m)
}

// when reads an instant from a row, zero when there is none.
func when(v any) time.Time {
	s, _ := v.(string)
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// stamp is an instant of a row for a message.
func stamp(v any) *timestamppb.Timestamp {
	t := when(v)
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}
