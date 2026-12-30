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
	"sync"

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

// acting is ctx with who writes and why.
func acting(ctx context.Context, st *store.Store, by *commonv1.Author, reason string) context.Context {
	return st.Acting(ctx, store.AuthorKind(by), by.GetId(), reason, true)
}

// argus is the author of what the service writes on its own.
var argus = &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_AGENT, Id: "argus"}
