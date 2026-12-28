// Asking and judging, with the answer tests that argus has for its users: the questions become a dataset, a run asks
// them the way the Ask screen does, and the model of the step "grade" holds each answer against the expected one.

package locomo

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/public"
	testsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
)

// The reasons why an answer was not right, in the order of the pipeline.
const (
	madeUp    = "argus answered what nobody said"
	askedBack = "argus asked back which one was meant"
	neverRead = "no fact was read from the message"
	notFound  = "a fact was read and not found"
	misread   = "the message was found, the answer is wrong"
	unknown   = "the data does not name the message"
)

const (
	leastOverlap = 12  // letters that two texts share before they count as the same words
	unlimited    = 1e6 // dollars: the budget of the benchmark holds, and answers from disk count here as if paid
	batch        = 100 // questions put at once
	firstLook    = time.Second / 4
	longestWait  = 15 * time.Second
)

// answer is one question answered and judged.
type answer struct {
	Conversation string  `json:"conversation"`
	Kind         string  `json:"kind"`
	Question     string  `json:"question"`
	Expected     string  `json:"expected"`
	Answer       string  `json:"answer"`
	Writer       string  `json:"writer"`                // model or rules
	Note         string  `json:"writer_note,omitempty"` // why rules wrote it and not the model
	Status       string  `json:"status"`
	Verdict      string  `json:"verdict"`
	Reason       string  `json:"reason"`
	Cause        string  `json:"cause,omitempty"`
	Cites        []cite  `json:"cites"`
	CostUSD      float64 `json:"cost_usd"`
	Again        int     `json:"again,omitempty"` // 0 the first time, 1 when it was asked again, and so on
}

// cite is what an answer rests on.
type cite struct {
	Kind  string `json:"kind"`
	Text  string `json:"text"`
	Quote string `json:"quote,omitempty"`
}

// dataset stores the questions as an answer test and returns its id, and the questions by theirs.
func (p *place) dataset(ctx context.Context, name string, qs []question) (string, map[string]question, error) {
	d, err := p.tests.PutDataset(ctx, connect.NewRequest(&testsv1.PutDatasetRequest{Name: name}))
	if err != nil {
		return "", nil, err
	}
	by := map[string]question{}
	for part := range slices.Chunk(qs, batch) {
		req := &testsv1.PutQuestionsRequest{DatasetId: d.Msg.GetId()}
		for _, q := range part {
			req.Questions = append(req.Questions, &testsv1.Question{Text: q.text, Tags: []string{q.kind},
				Checks: &testsv1.Checks{Answer: q.expected}})
		}
		r, err := p.tests.PutQuestions(ctx, connect.NewRequest(req))
		if err != nil {
			return "", nil, err
		}
		for i, q := range r.Msg.GetQuestions() {
			if q.GetText() != part[i].text || q.GetChecks().GetAnswer() != part[i].expected {
				return "", nil, fmt.Errorf("a question was changed on its way in: %q", part[i].text)
			}
			by[q.GetId()] = part[i]
		}
	}
	return d.Msg.GetId(), by, nil
}

// ask asks every question once, as of a moment or now when it is zero, and returns the judged answers. Asked again in
// the same view of the kept answers, the model answers anew.
func (l *loader) ask(ctx context.Context, name string, qs []question, at time.Time,
	how *testsv1.AskOptions) ([]answer, error) {
	id, by, err := l.p.dataset(ctx, name, qs)
	if err != nil {
		return nil, err
	}
	req := &testsv1.StartRunRequest{DatasetId: id, UseModel: true, Grade: true, BudgetUsd: unlimited,
		Ask: how}
	if !at.IsZero() {
		req.KnownAt = timestamppb.New(at)
	}
	run, err := l.p.tests.StartRun(ctx, connect.NewRequest(req))
	if err != nil {
		return nil, err
	}
	if err := l.p.finished(ctx, run.Msg.GetId()); err != nil {
		return nil, err
	}
	rs, err := l.p.tests.ListResults(ctx, connect.NewRequest(&testsv1.ListResultsRequest{RunId: run.Msg.GetId()}))
	if err != nil {
		return nil, err
	}
	quotes, err := l.p.quotes(ctx)
	if err != nil {
		return nil, err
	}
	var out []answer
	for _, r := range rs.Msg.GetResults() {
		q := by[r.GetQuestion().GetId()]
		a := answerOf(name, q, r)
		if a.Verdict != right {
			a.Cause = l.cause(q, a, quotes)
		}
		out = append(out, a)
	}
	return out, nil
}

// finished waits for a run, looking less often the longer it takes.
func (p *place) finished(ctx context.Context, id string) error {
	for wait := firstLook; ; wait = min(2*wait, longestWait) {
		r, err := p.tests.GetRun(ctx, connect.NewRequest(&testsv1.GetRunRequest{Id: id}))
		if err != nil || r.Msg.GetState() == testsv1.RunState_RUN_STATE_DONE {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-p.worked:
			p.worked <- err
			return errors.Join(errors.New("the worker that asks the questions stopped"), err)
		case <-time.After(wait):
		}
	}
}

// The verdicts of a report.
const (
	right   = "right"
	partly  = "partly right"
	wrong   = "wrong"
	noGrade = "not graded"
)

// answerOf is a result as the report keeps it.
func answerOf(name string, q question, r *testsv1.Result) answer {
	a := answer{Conversation: name, Kind: q.kind, Question: q.text, Expected: q.expected,
		Answer: r.GetAnswer().GetText(),
		Writer: r.GetAnswer().GetWriter(), Note: r.GetAnswer().GetWriterNote(),
		Status:  r.GetAnswer().GetStatus(),
		Verdict: noGrade, Reason: r.GetError(), CostUSD: r.GetSpendUsd()}
	switch r.GetVerdict() {
	case testsv1.Verdict_VERDICT_RIGHT:
		a.Verdict = right
	case testsv1.Verdict_VERDICT_PARTLY:
		a.Verdict = partly
	case testsv1.Verdict_VERDICT_WRONG:
		a.Verdict = wrong
	}
	for _, c := range r.GetChecks() {
		a.Reason = strings.TrimSpace(a.Reason + " " + c.GetReason())
	}
	for _, c := range r.GetAnswer().GetCitations() {
		a.Cites = append(a.Cites, cite{Kind: c.GetKind(), Text: c.GetText(), Quote: c.GetQuote()})
	}
	return a
}

// cause finds the first step of the pipeline that lost a message with a part of the answer, unless there was nothing to
// answer, or argus did not answer and asked which thing of that name was meant.
func (l *loader) cause(q question, a answer, quotes map[string][]string) string {
	if q.kind == public.Unsaid {
		return madeUp
	}
	if a.Status == "ambiguous" {
		return askedBack
	}
	if len(q.evidence) == 0 {
		return unknown
	}
	out := misread
	for _, e := range q.evidence {
		if slices.ContainsFunc(a.Cites, func(c cite) bool {
			return overlap(c.Text, e.text) || overlap(c.Quote, e.text)
		}) {
			continue
		}
		read := quotes[l.docs[e.session]]
		if !slices.ContainsFunc(read, func(s string) bool { return overlap(s, e.text) }) {
			return neverRead
		}
		out = notFound
	}
	return out
}

// squash writes a text on one line, to compare it.
func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

// overlap tells whether one text holds the other.
func overlap(a, b string) bool {
	a, b = strings.ToLower(squash(a)), strings.ToLower(squash(b))
	return min(len(a), len(b)) >= leastOverlap && (strings.Contains(a, b) || strings.Contains(b, a))
}

// graded is an error when a question could not be asked or judged, which would make the score say too little.
func graded(as []answer) error {
	n, why := 0, ""
	for _, a := range as {
		if a.Verdict == noGrade {
			n, why = n+1, a.Reason
		}
	}
	if n == 0 {
		return nil
	}
	return fmt.Errorf("%d of %d questions have no verdict. Run again, answers that came are kept. The last reason: %s",
		n, len(as), why)
}
