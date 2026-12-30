// Reading one document: every chunk through the backend and the grounding filter, offsets made document-level,
// facts deduplicated, and each fact's speaker and cited context read from the stored body.

package extraction

import (
	"context"
	"sync"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Document is what extraction needs of a stored document.
type Document struct {
	ID         string
	Title      string
	SourceType string
	Body       string
	Date       string
	Period     documents.Period // when it holds, as far as that is known
	Revision   int
	Status     string
	Stamp      string // of the text in Body, empty when the store gives none
	About      string // its speakers and what else is known about it
}

// Docs reads documents and their chunks, and remembers which of them population has read.
type Docs interface {
	Document(ctx context.Context, id string) (*Document, error)
	Chunks(ctx context.Context, id string) ([]Chunk, error)
	// MarkExtracted records that the text with a stamp was read, the text as it is now when the stamp is empty.
	MarkExtracted(ctx context.Context, id, stamp string) error
	// Hold runs write, which stores what was read from the text with a stamp, while no deletion or revision of the
	// document is applied. It returns false, without running it, when the document is gone or says something else now.
	Hold(ctx context.Context, id, stamp string, write func(ctx context.Context) error) (bool, error)
	LatestDocs(ctx context.Context, onlyNew bool) ([]string, error)
}

// DocExtraction is what was read from one document, with document-level offsets. Failed counts the chunks that could
// not be read, and Stamp is the one of the text that was.
type DocExtraction struct {
	DocID      string
	SourceType string
	Date       string
	Period     documents.Period
	Revision   int
	Mentions   []Mention
	Facts      []*RawFact
	Hints      []TypeHint
	Dropped    int
	Failed     int
	Stamp      string
}

// factKey identifies a fact inside one document for deduplication.
type factKey struct {
	start         int
	subject, pred string
	target        string
}

// ExtractDocument reads every chunk of a document.
func ExtractDocument(ctx context.Context, docs Docs, be Backend, docID string, schema *SchemaView) (
	_ *DocExtraction, err error) {
	ctx, done := telemetry.Work(ctx, "extraction", "document")
	defer func() { done(err) }()
	if err := cancelled(ctx); err != nil {
		return nil, err
	}
	doc, err := docs.Document(ctx, docID)
	if err != nil {
		return nil, err
	}
	chunks, err := docs.Chunks(ctx, docID)
	if err != nil {
		return nil, err
	}
	dc := be.Prepare(ctx, chunks)
	out := &DocExtraction{DocID: docID, SourceType: doc.SourceType, Date: doc.Date, Period: doc.Period,
		Revision: doc.Revision, Stamp: doc.Stamp}
	names := knowledge.NamingOf(doc.Title, doc.Body, doc.About)
	seenF := map[factKey]bool{}
	seenM := map[[2]int]bool{}
	for _, ch := range chunks {
		raw, err := be.Extract(ctx, ch, schema, dc)
		if err != nil {
			return nil, err
		}
		if raw.Failed {
			out.Failed++
		}
		ex, dropped := ground(ch, raw)
		out.Dropped += raw.Dropped + dropped
		for _, m := range ex.Mentions {
			m.Start, m.End = m.Start+ch.Start, m.End+ch.Start
			if k := [2]int{m.Start, m.End}; !seenM[k] {
				seenM[k] = true
				m.Speaker = inLabel(doc, m.Start, m.End)
				out.Mentions = append(out.Mentions, m)
			}
		}
		for _, f := range ex.Facts {
			if k := placeFact(doc, ch, f); !seenF[k] {
				seenF[k] = true
				if !names.Has(f.Subject) {
					f.Unnamed = f.Subject
				}
				out.Facts = append(out.Facts, f)
			}
		}
		for _, h := range ex.Hints {
			h.Start, h.End = h.Start+ch.Start, h.End+ch.Start
			out.Hints = append(out.Hints, h)
		}
	}
	return out, nil
}

// placeFact moves a fact of a chunk to its place in the document, with who says it and the words around it, and returns
// what identifies it there.
func placeFact(doc *Document, ch Chunk, f *RawFact) factKey {
	f.Start, f.End = f.Start+ch.Start, f.End+ch.Start
	transcript := doc.SourceType == "transcript"
	if transcript {
		if sp := speakerAt(doc.Body, f.Start); sp != "" {
			f.Speaker = sp
		}
	}
	f.CitedContext = citeContext(doc.Body, ch, f, transcript)
	k := factKey{f.Start, textutil.EntityKey(f.Subject), f.Predicate, f.Object}
	if f.Object == "" {
		k.target = f.Value
	}
	return k
}

// about is the document as far as the time of its facts depends on it.
func (dx *DocExtraction) about() documents.Document {
	return documents.Document{ID: dx.DocID, Date: dx.Date, Period: dx.Period}
}

// evidenceOf is the evidence span of a fact read from a document.
func evidenceOf(dx *DocExtraction, f *RawFact) knowledge.Span {
	return knowledge.Span{DocID: dx.DocID, Revision: dx.Revision, Start: f.Start, End: f.End, Quote: f.Quote,
		Speaker: f.Speaker, Context: f.CitedContext}
}

// datedEvidence is the evidence span of a fact that holds from vf to vt. A start that is the document's own is not one
// that the quote states.
func datedEvidence(dx *DocExtraction, f *RawFact, vf, vt string) knowledge.Span {
	sp := evidenceOf(dx, f)
	if vf == dx.about().Start() {
		vf = ""
	}
	sp.Dated, sp.From, sp.To = true, vf, vt
	return sp
}

// prefetch warms a caching backend in parallel: every chunk's extraction and, optionally, every grounded fact's
// verification. The sequential pipeline then reads the answers from the backend's cache, so results do not
// depend on timing. A no-op for a backend with one worker or none (the heuristic one).
func prefetch(ctx context.Context, docs Docs, be Backend, docIDs []string, schema *SchemaView, verify bool) {
	n := workers(be)
	if n <= 1 {
		return
	}
	type job struct {
		ch Chunk
		dc map[string]any
	}
	var jobs []job
	for _, d := range docIDs {
		chunks, err := docs.Chunks(ctx, d)
		if err != nil {
			continue
		}
		dc := be.Prepare(ctx, chunks)
		for _, ch := range chunks {
			jobs = append(jobs, job{ch, dc})
		}
	}
	check := newVerifier(ctx, be, n)
	defer check.wait()
	parallel(n, len(jobs), func(i int) {
		if cancelled(ctx) != nil {
			return
		}
		raw, err := be.Extract(ctx, jobs[i].ch, schema, jobs[i].dc)
		if err != nil || !verify {
			return
		}
		ex, _ := ground(jobs[i].ch, raw)
		check.add(ex.Facts)
	})
}

// verifier has a backend verify facts on a few goroutines of its own, so that the facts of one chunk are checked while
// others are still being read. How long a model thinks about a chunk differs widely.
type verifier struct {
	ctx  context.Context
	be   Backend
	free chan struct{}
	wg   sync.WaitGroup
}

// newVerifier makes a verifier that asks n times at once.
func newVerifier(ctx context.Context, be Backend, n int) *verifier {
	return &verifier{ctx: ctx, be: be, free: make(chan struct{}, n)}
}

// add lines up facts and returns at once.
func (v *verifier) add(facts []*RawFact) {
	for _, f := range facts {
		v.wg.Go(func() {
			v.free <- struct{}{}
			defer func() { <-v.free }()
			if cancelled(v.ctx) == nil {
				_, _, _ = v.be.Verify(v.ctx, f, f.Quote)
			}
		})
	}
}

// wait returns once every fact was checked.
func (v *verifier) wait() { v.wg.Wait() }

// parallel runs fn over [0, n) on at most w goroutines.
func parallel(w, n int, fn func(i int)) {
	var wg sync.WaitGroup
	next := make(chan int)
	for range min(w, max(n, 1)) {
		wg.Go(func() {
			for i := range next {
				fn(i)
			}
		})
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
}
