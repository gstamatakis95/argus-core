// Tests of the whole way, from loading to the report, with a script in place of the model. Nothing is downloaded: the
// sessions are calls of the invented company of the gold set.

package locomo

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/public"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/replay"
	testsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	_ "github.com/gstamatakis95/argus-knowledge-base/ports/jobs"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

// script judges an answer as right when it has the expected words, and says nothing of use otherwise.
type script struct {
	calls, grades atomic.Int64
	told          sync.Map // the instructions of every step
}

// Generate answers one request.
func (s *script) Generate(_ context.Context, r *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	s.calls.Add(1)
	s.told.Store(r.GetContext().GetStep(), r.GetSystem())
	text := "nothing"
	if r.GetContext().GetStep() == "grade" {
		s.grades.Add(1)
		var sheet struct{ Answer, Expected string }
		if err := json.Unmarshal([]byte(r.GetMessages()[0].GetContent()[0].GetText()), &sheet); err != nil {
			return nil, err
		}
		verdict := wrong
		if strings.Contains(sheet.Answer, sheet.Expected) {
			verdict = right
		}
		text = `{"expected": {"verdict": "` + verdict + `", "reason": "as the script says"}, "statements": []}`
	}
	return &gatewayv1.GenerateResponse{StopReason: "end_turn", Usage: &gatewayv1.Usage{CostUsd: 0.01},
		Content: []*gatewayv1.ContentPart{{Part: &gatewayv1.ContentPart_Text{Text: text}}}}, nil
}

// calls makes a conversation of the first six calls of the gold set, one a day, with a question about each customer.
func calls(t *testing.T) *conversation {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "gold", "saas_support.json"))
	if err != nil {
		t.Fatal(err)
	}
	var set struct {
		Documents []struct {
			Type string `json:"source_type"`
			Date string `json:"date"`
			Raw  json.RawMessage
		} `json:"documents"`
	}
	if err := json.Unmarshal(b, &set); err != nil {
		t.Fatal(err)
	}
	out, days := &conversation{id: "calls"}, map[string]bool{}
	for _, d := range set.Documents {
		if d.Type == "transcript" && !days[d.Date] && len(out.sessions) < 6 {
			days[d.Date] = true
			out.sessions = append(out.sessions, session{ref: "calls-" + d.Date, title: "Call of " + d.Date, day: d.Date,
				body: string(d.Raw)})
		}
	}
	slices.SortFunc(out.sessions, func(a, b session) int { return strings.Compare(a.day, b.day) })
	for i, s := range out.sessions {
		var d struct{ Title string }
		if err := json.Unmarshal([]byte(s.body), &d); err != nil {
			t.Fatal(err)
		}
		name := strings.TrimPrefix(d.Title, "Call with ")
		out.questions = append(out.questions, question{kind: "one_session", text: "What does " + name + " use?",
			expected: name, last: i, evidence: []quote{{session: i, text: "words that nobody said"}}})
	}
	return out
}

// TestWholeWay loads calls, asks about them and reads the report. A second run finds every answer kept.
func TestWholeWay(t *testing.T) {
	live, answers, dir := &script{}, t.TempDir(), t.TempDir()
	var first M
	for i := range 2 {
		st, err := replay.Open(answers, live, 100)
		if err != nil {
			t.Fatal(err)
		}
		before := live.calls.Load()
		o := Options{Model: func() port.Generator { return st.Session() }, Again: 1, Dir: dir, Log: func(string) {}}
		got, err := score(t.Context(), o, []*conversation{calls(t)})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = got
			continue
		}
		if n := live.calls.Load() - before; n > 0 || got["right"] != first["right"] {
			t.Errorf("the second run asked the model %d times and scored %v after %v", n, got["right"], first["right"])
		}
	}
	steps := first["growth"].(M)["calls"].([]step)
	last := steps[len(steps)-1]
	if len(steps) != 6 || last.Classes == 0 || last.Facts <= steps[0].Facts || first["right"].(int) == 0 {
		t.Errorf("%d right, growth %+v", first["right"], steps)
	}
	b, err := os.ReadFile(filepath.Join(dir, reportFile))
	if err != nil || !strings.Contains(string(b), last.Session) || strings.Contains(string(b), "Since the last run") {
		t.Errorf("%s (%v)", b, err)
	}
}

// TestAtOnce loads all calls together, and asks twice, which the model answers and judges twice.
func TestAtOnce(t *testing.T) {
	live := &script{}
	st, err := replay.Open(t.TempDir(), live, 100)
	if err != nil {
		t.Fatal(err)
	}
	o := Options{Model: func() port.Generator { return st.Session() }, Way: Way{AtOnce: true}, Again: 1,
		Dir: t.TempDir(), Log: func(string) {}}
	got, err := score(t.Context(), o, []*conversation{calls(t)})
	if err != nil {
		t.Fatal(err)
	}
	if n := got["right_each_time"].([]int); len(n) != 2 || live.grades.Load() != 12 {
		t.Errorf("%d rounds and %d verdicts", len(n), live.grades.Load())
	}
	if steps := got["growth"].(M)["calls"].([]step); len(steps) != 1 || steps[0].Facts == 0 || got["right"].(int) == 0 {
		t.Errorf("%d right, growth %+v", got["right"], steps)
	}
}

// TestPast asks as of an earlier session about something that only the last one says, and about something it knew.
func TestPast(t *testing.T) {
	p, err := open(t.Context(), Options{Model: func() port.Generator { return &script{} }})
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	l, c := &loader{p: p, log: func(step) {}}, calls(t)
	if err := l.inTurn(t.Context(), c.sessions); err != nil {
		t.Fatal(err)
	}
	qs := []question{c.questions[0], c.questions[5]}
	then, err := l.ask(t.Context(), "then", qs, l.steps[4].knownAt, nil)
	if err != nil {
		t.Fatal(err)
	}
	now, err := l.ask(t.Context(), "now", qs, l.steps[5].knownAt, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{right, wrong} {
		if then[i].Verdict != want || now[i].Verdict != right {
			t.Errorf("%s: then %s (%s), now %s (%s)", qs[i].text, then[i].Verdict, then[i].Answer, now[i].Verdict,
				now[i].Answer)
		}
	}
}

// TestConversation checks what of the data goes into argus, in which order, and when a question can be answered.
func TestConversation(t *testing.T) {
	raw := `{"sample_id": "conv-1", "qa": [
		{"question": "When did Ann adopt a dog?", "answer": 2022, "evidence": ["D1:1"], "category": 2},
		{"question": "What pets does Ann have?", "answer": "a dog, a cat", "evidence": ["D1:1; D:2:1"], "category": 1},
		{"question": "What did Bob name the cat?", "evidence": ["D2:1"], "category": 5}]}`
	var x public.LoCoMoTalk
	if err := json.Unmarshal([]byte(raw), &x); err != nil {
		t.Fatal(err)
	}
	x.Sessions = []public.LoCoMoSession{{N: 1, Turns: []public.LoCoMoTurn{{Speaker: "Ann", ID: "D1:1",
		Text: "I adopted a dog last year.", Caption: "a brown dog", Query: "dog"}}},
		{N: 2, Turns: []public.LoCoMoTurn{{Speaker: "Ann", ID: "D2:1", Text: "Our new cat is called Tom."}}}}
	x.Sessions[0].At = x.Sessions[1].At.AddDate(0, 0, 1)
	c, err := conversationOf(&x)
	if err != nil {
		t.Fatal(err)
	}
	want := "I adopted a dog last year. [shares a picture: a brown dog] [picture found with: dog]"
	if len(c.sessions) != 2 || c.sessions[0].ref != "conv-1-2" || !strings.Contains(c.sessions[1].body, want) {
		t.Errorf("sessions %+v", c.sessions)
	}
	if len(c.questions) != 3 || c.questions[0].expected != "2022" || len(c.questions[1].evidence) != 2 ||
		c.questions[2].kind != public.Unsaid || c.questions[2].expected != notMentioned {
		t.Errorf("questions %+v", c.questions)
	}
	if len(c.answerable(1)) != 1 || len(c.answerable(2)) != 3 {
		t.Error("the questions need the later session")
	}
}

// TestExact stores texts with untidy spaces and line breaks. Each has to be in the document as it was published, and
// so have the question and its answer. A session that argus kept with other words stops the run.
func TestExact(t *testing.T) {
	p, err := open(t.Context(), Options{Model: func() port.Generator { return &script{} }})
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	said := public.LoCoMoTurn{Speaker: "Ann", ID: "D1:1", Text: "  Two  spaces,\n\na\ttab\u200b and an end. \n",
		Caption: "a dog  \n", Query: "dog  park "}
	c, err := conversationOf(&public.LoCoMoTalk{ID: "x", Sessions: []public.LoCoMoSession{{N: 1,
		Turns: []public.LoCoMoTurn{said, {Speaker: "Bob", ID: "D1:2", Text: "Fine."}}}},
		QA: []public.LoCoMoQuestion{{Question: "Which  dog? ", Answer: " Tom\n", Category: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	l := &loader{p: p}
	if err := l.store(t.Context(), c.sessions[0]); err != nil {
		t.Error(err)
	}
	body, err := p.body(t.Context(), l.docs[0])
	want := "Ann: " + said.Text + " [shares a picture: " + said.Caption + "] [picture found with: " + said.Query +
		"]\nBob: Fine.\n"
	if err != nil || body != want {
		t.Errorf("%q (%v)", body, err)
	}
	if _, _, err := p.dataset(t.Context(), "x", c.questions); err != nil || c.questions[0].text != "Which  dog? " {
		t.Errorf("%q (%v)", c.questions[0].text, err)
	}
	c.sessions[0].texts = append(c.sessions[0].texts, "words nobody said")
	if l.store(t.Context(), c.sessions[0]) == nil {
		t.Error("a changed session was taken")
	}
}

// TestCause checks at which step of the pipeline an answer is said to have failed.
func TestCause(t *testing.T) {
	l := &loader{docs: []string{"doc"}}
	q := question{evidence: []quote{{text: "Our new cat is called Tom."}}}
	read := map[string][]string{"doc": {"new cat is called Tom"}}
	cited := answer{Cites: []cite{{Quote: "new cat is called Tom"}}}
	for _, x := range []struct {
		q    question
		a    answer
		read map[string][]string
		want string
	}{{q, cited, read, misread}, {q, answer{}, read, notFound}, {q, answer{}, nil, neverRead},
		{question{}, cited, read, unknown}, {q, answer{Status: "ambiguous"}, nil, askedBack}} {
		if got := l.cause(x.q, x.a, x.read); got != x.want {
			t.Errorf("%s, not %s", got, x.want)
		}
	}
}

// TestReport checks the numbers, what changed since the last run, and that a missing verdict is an error.
func TestReport(t *testing.T) {
	as := []answer{{Kind: "time", Question: "a", Verdict: right},
		{Kind: "time", Question: "b", Verdict: wrong, Note: "It was refused."},
		{Kind: "one_session", Question: "c", Verdict: partly}, {Kind: "one_session", Question: "d", Verdict: right}}
	r := &report{parts: []*part{{id: "x", rounds: [][]answer{as}}}}
	head := r.scores()["headline"].(M)
	if head["right"] != 0.5 || len(head) != 1 {
		t.Errorf("headline %v", head)
	}
	before := []answer{{Question: "a", Verdict: wrong}, {Question: "b", Verdict: right},
		{Question: "c", Verdict: wrong}}
	if text := r.markdown(before); !strings.Contains(text,
		"2 of 3 answers changed sides: 1 are now right, 1 no longer. That can be") {
		t.Error(text)
	}
	if text := (moved{asked: 9, better: []string{"a", "b", "c", "d", "e", "f"}}).news(); !strings.Contains(text,
		"more than chance") {
		t.Error(text)
	}
	if text := r.markdown(before); !strings.Contains(text, "No longer right: 1\n\n- b\n\nNow right: 1\n\n- a\n") {
		t.Error(text)
	}
	if text := r.markdown(nil); !strings.Contains(text, "| It was refused. | 1 |") {
		t.Error(text)
	}
	if graded(as) != nil || graded(append(as, answer{Verdict: noGrade})) == nil {
		t.Error("only a missing verdict is an error")
	}
	if low, high := margin(0.9, 100); math.Abs(low-0.8256) > 0.001 || math.Abs(high-0.9448) > 0.001 {
		t.Errorf("margin %.4f to %.4f", low, high)
	}
}

// TestRefusals counts the questions about something that nobody said on a line of their own, and in no other number.
func TestRefusals(t *testing.T) {
	as := []answer{{Kind: "time", Question: "a", Verdict: right}}
	unsaid := []answer{{Kind: public.Unsaid, Question: "b", Verdict: right},
		{Kind: public.Unsaid, Question: "c", Verdict: wrong, Cause: madeUp}}
	r := &report{parts: []*part{{id: "x", rounds: [][]answer{append(as, unsaid...)}}}}
	s := r.scores()
	if s["questions"] != 1 || s["headline"].(M)["right"] != 1.0 || len(s["kinds"].(M)) != 1 {
		t.Errorf("scores %v", s)
	}
	if no := s["refused_rightly"].(M); no["questions"] != 2 || no["right"] != 1 {
		t.Errorf("refused %v", no)
	}
	if text := r.markdown(nil); !strings.Contains(text, "Refused rightly: 1 of 2") ||
		!strings.Contains(text, "1 of 1 answers are right") {
		t.Error(text)
	}
}

// TestSpread asks twice: the headline is the mean, and one question was right only once.
func TestSpread(t *testing.T) {
	one := []answer{{Question: "a", Verdict: right}, {Question: "b", Verdict: right}}
	two := []answer{{Question: "a", Verdict: right, Again: 1}, {Question: "b", Verdict: wrong, Again: 1}}
	r := &report{parts: []*part{{id: "x", rounds: [][]answer{one, two}}}}
	if s := r.spread(); s.mean != 0.75 || s.unsteady != 1 || !slices.Equal(s.right, []int{2, 1}) {
		t.Errorf("%+v", s)
	}
	if text := r.markdown(append(one, two...)); !strings.Contains(text, "75.0% on average, from 1 to 2") ||
		!strings.Contains(text, "No answer changed sides") {
		t.Error(text)
	}
}

// TestAskedOn asks on the day of the last chat, unless the options name a day.
func TestAskedOn(t *testing.T) {
	how := &testsv1.AskOptions{Today: "2024-01-01"}
	if a, b := askedOn(nil, "2023-10-22"), askedOn(how, "2023-10-22"); a.Today != "2023-10-22" || b.Today != how.Today {
		t.Errorf("asked on %s and %s", a.Today, b.Today)
	}
}

// TestSetup runs with a prompt and guidance of its own, which the model has to be told, and names the setup.
func TestSetup(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "chats")
	t.Cleanup(func() {
		if _, err := prompts.UseFolder(""); err != nil {
			t.Error(err)
		}
	})
	if err := os.MkdirAll(filepath.Join(dir, "prompts", "ask"), 0o750); err != nil {
		t.Fatal(err)
	}
	own := prompts.Text("ask/answer") + "\nThis prompt is our own."
	file := filepath.Join(dir, "argus.yaml")
	if err := errors.Join(os.WriteFile(filepath.Join(dir, "prompts", "ask", "answer.txt"), []byte(own), 0o600),
		os.WriteFile(file, []byte("prompts: "+filepath.Join(dir, "prompts")+
			"\nsettings: {guidance: {about: {text: These are chats.}}}\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	c, _, err := config.Load(file, nil)
	if err != nil {
		t.Fatal(err)
	}
	live := &script{}
	o := Options{Config: c, Setup: SetupOf(c, file), Model: func() port.Generator { return live }, Dir: t.TempDir(),
		Way: Way{AtOnce: true}, Log: func(string) {}}
	got, err := score(t.Context(), o, []*conversation{calls(t)})
	if err != nil {
		t.Fatal(err)
	}
	told, _ := live.told.Load("answer")
	if s, _ := told.(string); !strings.Contains(s, "our own") || !strings.Contains(s, "These are chats.") {
		t.Errorf("the model was told %q", s)
	}
	if got["setup"] != "chats" || SetupOf(config.Config{}, file) != Standard {
		t.Errorf("setup %v", got["setup"])
	}
}

// TestSettings checks that the file with the models of the suite can be read.
func TestSettings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := errors.Join(os.Mkdir(filepath.Join(home, ".argus"), 0o700),
		os.WriteFile(filepath.Join(home, ".argus", "openrouter.key"), []byte("none"), 0o600)); err != nil {
		t.Fatal(err)
	}
	c, _, err := config.Load("argus.yaml", nil)
	if err != nil {
		t.Fatal(err)
	}
	steps := c.Settings.GetLlm().GetModels().GetSteps()
	if c.Settings.GetExtraction().GetBackend() != "model" || steps["extract"].GetMaxTokens() != 64000 ||
		steps["grade"].GetModel() == "" {
		t.Errorf("settings %v", c.Settings)
	}
}

// TestWay reads the setting.
func TestWay(t *testing.T) {
	if w, err := ReadWay("after_10"); w != (Way{After: 10}) || err != nil {
		t.Errorf("%+v (%v)", w, err)
	}
	if w, err := ReadWay("at_once"); w != (Way{AtOnce: true}) || err != nil {
		t.Errorf("%+v (%v)", w, err)
	}
	for _, s := range []string{"10", "after_0", "after_x"} {
		if _, err := ReadWay(s); err == nil {
			t.Errorf("%q was taken", s)
		}
	}
}
