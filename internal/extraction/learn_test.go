// Tests of what happens next to a run that reads: deletions, changes, cancelling, answers that fail, and a second run.

package extraction

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	extractionv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/extraction/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// modelled is a context that reads with a model, one request at a time so that each document is asked about after its
// text was fetched.
func modelled(ctx context.Context, t *testing.T) context.Context {
	t.Helper()
	ctx, err := kset.WithAlgorithms(kset.WithOverrides(ctx, &settingsv1.Settings{Extraction: &settingsv1.Extraction{
		Backend: new("model"), DiscoveryOnUpload: new(false)}}),
		algo.Choices{"reader": {Name: "model", Params: map[string]any{"workers": 1}}})
	if err != nil {
		t.Fatal(err)
	}
	return ctx
}

// withModel has the service read with a model. Its answers name an account, and during is called before the first.
func (l *layers) withModel(during func(), stop func(user string) string) {
	var once sync.Once
	l.ctx = modelled(l.ctx, l.t)
	l.s.Gen = answerFunc(func(req *gatewayv1.GenerateRequest) (map[string]any, string, error) {
		if req.GetContext().GetStep() != "extract" {
			return map[string]any{"supported": true, "confidence": 0.9}, "end_turn", nil
		}
		once.Do(during)
		user := userText(req)
		if stop != nil && stop(user) != "" {
			return nil, stop(user), nil
		}
		_, text, _ := strings.Cut(user, "<<<\n")
		name, _, _ := strings.Cut(text, " ")
		return map[string]any{"mentions": []any{map[string]any{"text": name, "type": "account"}}, "facts": []any{},
			"hints": []any{}}, "end_turn", nil
	})
}

// mentions lists where a stored document names something.
func (l *layers) mentions(id string) []store.Row {
	l.t.Helper()
	rows, err := l.s.K.Store().Rows(l.ctx, knowledge.Mentions, store.Query{Where: expr.Eq("doc_id", id)})
	if err != nil {
		l.t.Fatal(err)
	}
	return rows
}

// ready seeds the ontology, follows one document and returns its id.
func (l *layers) ready() string {
	l.t.Helper()
	l.seed()
	l.follow()
	return l.ids[l.fx.Train[0]]
}

// TestADocumentDeletedWhileItIsReadStaysGone deletes and follows between the model's answer and the writing.
func TestADocumentDeletedWhileItIsReadStaysGone(t *testing.T) {
	onStores(t, func(l *layers) {
		id := l.ready()
		l.withModel(func() {
			if err := l.mem.Delete(scope.Default, id, false); err != nil {
				t.Error(err)
			}
			if _, err := l.s.Follow(l.ctx); err != nil {
				t.Error(err)
			}
		}, nil)
		if err := l.s.Learn(l.ctx, id); err != nil {
			t.Fatal(err)
		}
		r, err := l.s.St.Get(l.ctx, docReads, id)
		if err != nil || store.Str(r, "state") != stateGone || store.Str(r, "extracted") != "" {
			t.Errorf("the row of the deleted document says %v %v", r, err)
		}
		if n := len(l.evidence(id)) + len(l.mentions(id)); n != 0 {
			t.Errorf("%d rows rest on a deleted document", n)
		}
	})
}

// TestATextThatChangesWhileItIsReadIsReadAgain stores another text under the same id in a store without revisions.
func TestATextThatChangesWhileItIsReadIsReadAgain(t *testing.T) {
	onStores(t, func(l *layers) {
		if l.mem.Capabilities().Revisions {
			return
		}
		id := l.ready()
		l.withModel(func() {
			in := l.input(l.fx.Train[0])
			in.Body += "\nOne more line."
			if got := l.mem.Put(scope.Default, in); got != id {
				t.Errorf("the new text is %s", got)
			}
		}, nil)
		l.learn(id)
		if n := len(l.mentions(id)); n != 0 {
			t.Errorf("%d mentions of the old text were stored", n)
		}
		if waiting := l.follow(); !slices.Equal(waiting, []string{id}) {
			t.Fatalf("waiting %v", waiting)
		}
		if p := l.learn(id); p.State != stateDone || len(l.mentions(id)) == 0 {
			t.Errorf("the new text: %+v", p)
		}
	})
}

// TestFollowReturnsWhatAnotherCallFound follows twice before anything is read.
func TestFollowReturnsWhatAnotherCallFound(t *testing.T) {
	onStores(t, func(l *layers) {
		l.put(l.fx.Train[:2]...)
		first := l.follow()
		if again := l.follow(); len(first) != 2 || !slices.Equal(first, again) {
			t.Errorf("first %v, then %v", first, again)
		}
	})
}

// TestADocumentWithAFailedPartIsReadAgain refuses to answer about one document, and answers the next time.
func TestADocumentWithAFailedPartIsReadAgain(t *testing.T) {
	onStores(t, func(l *layers) {
		id := l.ready()
		d, err := l.s.Read.Get(l.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		refusing := true
		l.withModel(func() {}, func(user string) string {
			if refusing && strings.Contains(user, "Document: "+d.Title+" (") {
				return "refusal"
			}
			return ""
		})
		if p := l.learn(id); p.State != stateFailed || p.Error != unreadNote || !p.Unread() {
			t.Errorf("a refused document shows as %+v", p)
		}
		if p := l.progress(l.ids[l.fx.Train[1]]); p.State != stateDone {
			t.Errorf("the others were read: %+v", p)
		}
		rows, err := l.s.St.Rows(l.ctx, Runs, store.Query{Where: expr.Eq("kind", "population")})
		if err != nil || len(rows) != 1 {
			t.Fatalf("runs %v %v", rows, err)
		}
		stats := store.Map(rows[0], "stats")
		refused := loose.Number(store.Map(stats, "model_failures"), "extract: refusal", 0)
		if loose.Number(stats, "chunks_failed", 0) == 0 || refused == 0 {
			t.Errorf("the run does not say what failed: %v", stats)
		}
		refusing = false
		if p := l.learn(id); p.State != stateDone || p.Error != "" {
			t.Errorf("read again %+v", p)
		}
	})
}

// TestReadingADocumentTwiceKeepsItsMentions populates twice from the same documents.
func TestReadingADocumentTwiceKeepsItsMentions(t *testing.T) {
	s, fx := openService(t)
	ctx := context.Background()
	discover(t, s, fx)
	count := func() [2]int {
		r, err := s.Run(ctx, nil, "population", fx.Train, &RunParams{})
		if err != nil || store.Str(r, "status") != "done" {
			t.Fatalf("%v %v", r, err)
		}
		m, err := s.K.Store().Count(ctx, knowledge.Mentions, nil)
		if err != nil {
			t.Fatal(err)
		}
		u, err := s.St.Count(ctx, Unmapped, nil)
		if err != nil {
			t.Fatal(err)
		}
		return [2]int{m, u}
	}
	if first, again := count(), count(); first != again || first[0] == 0 || first[1] == 0 {
		t.Errorf("mentions and unmapped rows: %v, then %v", first, again)
	}
}

// TestChangedMentions keeps what is the same and tells the rest apart.
func TestChangedMentions(t *testing.T) {
	row := func(id string, start int, eid string) store.Row {
		return store.Row{"id": id, "start": start, "end": start + 4, "text": "Acme", "entity_id": eid, "class_id": "c"}
	}
	fresh, stale := changedMentions([]store.Row{row("m1", 0, "e1"), row("m2", 9, "e1"), row("m3", 0, "e1")},
		[]store.Row{row("", 0, "e1"), row("", 9, "e2")})
	if len(fresh) != 1 || store.Str(fresh[0], "entity_id") != "e2" || !slices.Equal(stale, []string{"m3", "m2"}) {
		t.Errorf("fresh %v, stale %v", fresh, stale)
	}
}

// TestACancelledRunStopsAndStaysCancelled cancels a run from inside its first answer.
func TestACancelledRunStopsAndStaysCancelled(t *testing.T) {
	onStores(t, func(l *layers) {
		id := l.ready()
		l.withModel(func() {
			rows, err := l.s.St.Rows(l.ctx, Runs, store.Query{Where: expr.Eq("status", "running")})
			if err != nil || len(rows) != 1 {
				t.Errorf("running %v %v", rows, err)
				return
			}
			if _, err := l.s.CancelRun(l.ctx, connect.NewRequest(&extractionv1.GetRunRequest{
				Id: store.Str(rows[0], "id")})); err != nil {
				t.Error(err)
			}
		}, nil)
		r, err := l.s.Run(l.ctx, nil, "population", []string{id}, &RunParams{})
		if err != nil || store.Str(r, "status") != "cancelled" || len(l.mentions(id)) != 0 {
			t.Errorf("run %v %v, %d mentions", r, err, len(l.mentions(id)))
		}
	})
}

// TestARunWhoseCallerLeavesIsClosed ends the context in the middle of learning.
func TestARunWhoseCallerLeavesIsClosed(t *testing.T) {
	onStores(t, func(l *layers) {
		id := l.ready()
		ctx, leave := context.WithCancel(l.ctx)
		l.withModel(leave, nil)
		ctx = modelled(ctx, t)
		if err := l.s.Learn(ctx, id); !errors.Is(err, context.Canceled) {
			t.Errorf("learning ended with %v", err)
		}
		if p := l.progress(id); p.State != stateFailed {
			t.Errorf("the document is %+v", p)
		}
		if n, err := l.s.St.Count(l.ctx, Runs, expr.Eq("status", "running")); err != nil || n != 0 {
			t.Errorf("%d runs are left running, %v", n, err)
		}
	})
}

// TestPreviewReadsInTheScopeOfTheRequest previews a document of another namespace than the caller's.
func TestPreviewReadsInTheScopeOfTheRequest(t *testing.T) {
	onStores(t, func(l *layers) {
		id := l.mem.Put(scope.Scope{Tenant: "default", Namespace: "other"}, l.input(l.fx.Train[0]))
		got, err := l.s.Preview(l.ctx, connect.NewRequest(&extractionv1.PreviewRequest{DocumentId: id,
			Scope: &commonv1.Scope{Tenant: "default", Namespace: "other"}}))
		if err != nil || len(got.Msg.GetTriples()) == 0 {
			t.Errorf("preview %v %v", got, err)
		}
	})
}

// TestTheDateOfADocumentReachesTheReader stores a date that the source's own words do not repeat.
func TestTheDateOfADocumentReachesTheReader(t *testing.T) {
	onStores(t, func(l *layers) {
		id := l.mem.Put(scope.Default, documents.Input{SourceRef: "x", SourceType: "page", Date: "2026-05-01",
			Body: "Alice no longer works for Acme."})
		chunks, err := StoredDocs{R: l.s.Read, Marks: NewMemMarks()}.Chunks(l.ctx, id)
		if err != nil || len(chunks) == 0 {
			t.Fatalf("%v %v", chunks, err)
		}
		if got := newModel(nil, defaultModelConfig()).Prepare(l.ctx, chunks)["date"]; got != "2026-05-01" {
			t.Errorf("the reader is told %q", got)
		}
	})
}

// TestADocumentWaitsForReadableSettings runs the job of a document while the settings cannot be read: it fails before
// it follows or reads anything, and the next try reads the document.
func TestADocumentWaitsForReadableSettings(t *testing.T) {
	prev := kset.Current()
	defer kset.Install(prev)
	s, fx := openService(t)
	mem := documents.NewMemory()
	s.Docs, s.Read = nil, docs.Reader{Store: mem}
	l := &layers{t: t, ctx: context.Background(), fx: fx, mem: mem, s: s, ids: map[string]string{}}
	id := l.ready()
	down := errors.New("the database is away")
	kset.Install(&kset.Resolver{Namespace: func(context.Context, scope.Scope) (*settingsv1.Settings, error) {
		return nil, down
	}})
	job := LearnJob(id, "one")
	job.Scope = scope.Default
	if _, err := s.Handle(l.ctx, job); !errors.Is(err, kset.ErrUnreadable) {
		t.Errorf("the job ended with %v", err)
	}
	if p := l.progress(id); !p.Unread() {
		t.Errorf("the document was read without settings: %+v", p)
	}
	down = nil
	if _, err := s.Handle(l.ctx, job); err != nil {
		t.Fatal(err)
	}
	if p := l.progress(id); p.State != stateDone {
		t.Errorf("the next try: %+v", p)
	}
}

// TestFilesDroppedOneByOneAreCompared learns from documents one at a time, then from three at once, and reads how many
// discovery looked at each time.
func TestFilesDroppedOneByOneAreCompared(t *testing.T) {
	onStores(t, func(l *layers) {
		if _, err := l.s.Reg.Change(l.ctx, []registry.Op{{"op": "add_class", "id": "c1", "label": "customer"}},
			"human", "t", ""); err != nil {
			t.Fatal(err)
		}
		var seen []int
		for i := 0; i < 14; i++ {
			names := l.fx.Train[i : i+1]
			if i == 11 {
				names = l.fx.Train[i:14]
				i = 14
			}
			l.put(names...)
			l.follow()
			l.learn(l.ids[names[0]])
			r, err := l.s.LastRun(l.ctx, "discovery")
			if err != nil {
				t.Fatal(err)
			}
			seen = append(seen, len(store.Strings(store.Map(r, "params"), "doc_ids")))
		}
		if want := []int{1, 1, 1, 1, 5, 1, 1, 1, 1, 10, 1, 3}; !slices.Equal(seen, want) {
			t.Errorf("discovery looked at %v documents, want %v", seen, want)
		}
	})
}
