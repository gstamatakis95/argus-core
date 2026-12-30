// LoCoMo (Maharana et al., ACL 2024): ten long friendships in dated chat sessions, and questions about them. Each
// question names the turns that hold its answer. This suite asks no model anything: it reads the sessions in, searches
// for each question and counts how many of those turns are in what the search returns. Whatever answers the questions
// afterwards cannot do better than that. Licence CC BY-NC 4.0, so the data is downloaded and never committed.
//
// Questions of category 5 ask about something that nobody said, so there is nothing to find and this suite leaves them
// out. The suite locomo-answers asks them too, and counts how many were rightly refused.

package public

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway/hash"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// LoCoMo location and licence.
const (
	locomoURL = "https://raw.githubusercontent.com/snap-research/locomo/main/data/locomo10.json"
	// LoCoMoLicense is the licence of the data.
	LoCoMoLicense = "CC BY-NC 4.0: research use only"
)

// locomoDepths are how many of the first results count.
var locomoDepths = []int{5, 10, 20}

// locomoKinds are the names of the question categories.
var locomoKinds = map[int]string{1: "several_sessions", 2: "time", 3: "outside_knowledge", 4: "one_session"}

// Unsaid is the kind of the questions about something that nobody said. The right answer is that nothing is known.
const Unsaid = "not_said"

// unsaidCategory is the number that the data gives them.
const unsaidCategory = 5

// locomoTurnRE finds the turns that the evidence of a question names, also where the data is untidy, such as "D:11:26".
var locomoTurnRE = regexp.MustCompile(`D:?(\d+):(\d+)`)

// LoCoMoTurn is one message of a session.
type LoCoMoTurn struct {
	Speaker string `json:"speaker"`
	ID      string `json:"dia_id"`
	Text    string `json:"text"`
	Caption string `json:"blip_caption"`
	Query   string `json:"query"` // the words that the picture was found with
}

// LoCoMoSession is a dated chat.
type LoCoMoSession struct {
	N     int
	At    time.Time
	Turns []LoCoMoTurn
}

// LoCoMoQuestion is a question and the turns that hold its answer.
type LoCoMoQuestion struct {
	Question string   `json:"question"`
	Evidence []string `json:"evidence"`
	Category int      `json:"category"`
	Answer   any      `json:"answer"` // text or a number, nothing in category 5
}

// LoCoMoTalk is everything two people said, and what is asked about it.
type LoCoMoTalk struct {
	ID       string                     `json:"sample_id"`
	Raw      map[string]json.RawMessage `json:"conversation"`
	QA       []LoCoMoQuestion           `json:"qa"`
	Sessions []LoCoMoSession            `json:"-"`
}

// LoadLoCoMo reads the first n conversations, all of them when n is negative.
func LoadLoCoMo(ctx context.Context, n int) ([]*LoCoMoTalk, error) {
	var all []*LoCoMoTalk
	if err := fetchJSON(ctx, "locomo/locomo10.json", locomoURL, &all); err != nil {
		return nil, err
	}
	if n >= 0 && n < len(all) {
		all = all[:n]
	}
	for _, t := range all {
		if err := t.open(); err != nil {
			return nil, fmt.Errorf("%s: %w", t.ID, err)
		}
	}
	return all, nil
}

// open reads the sessions, which the file keeps under numbered names.
func (t *LoCoMoTalk) open() error {
	for n := 1; ; n++ {
		key := "session_" + strconv.Itoa(n)
		if t.Raw[key+"_date_time"] == nil {
			return nil
		}
		s := LoCoMoSession{N: n}
		var at string
		if err := json.Unmarshal(t.Raw[key+"_date_time"], &at); err != nil {
			return err
		}
		var err error
		if s.At, err = time.Parse("3:04 pm on 2 January, 2006", at); err != nil {
			return err
		}
		if t.Raw[key] == nil {
			continue
		}
		if err := json.Unmarshal(t.Raw[key], &s.Turns); err != nil {
			return err
		}
		t.Sessions = append(t.Sessions, s)
	}
}

// Words is what a message says, with the description of its picture and the words that the picture was found with.
// Every text is in it exactly as it was published. Only the labels in brackets are ours. The published evaluation gives
// a system the description and not the words, see benchmarks/README.md.
func (t LoCoMoTurn) Words() string {
	text := t.Text
	if t.Caption != "" {
		text += " [shares a picture: " + t.Caption + "]"
	}
	if t.Query != "" {
		text += " [picture found with: " + t.Query + "]"
	}
	return text
}

// document is a session as a transcript that says when it took place.
func (t *LoCoMoTalk) document(s LoCoMoSession) (string, error) {
	turns := make([]M, len(s.Turns))
	for i, x := range s.Turns {
		turns[i] = M{"speaker": x.Speaker, "text": x.Words()}
	}
	return jsonText(M{"title": "Chat of " + s.At.Format("2 January 2006"), "date": s.At.Format(time.DateOnly),
		"turns": turns})
}

// locomoIndex is a conversation that was read in: the search over it, and each turn's document and line.
type locomoIndex struct {
	ctx   context.Context
	find  *search.Bound
	turns map[string][2]string
}

// index reads the sessions of a conversation into a namespace of their own.
func (t *LoCoMoTalk) index(ctx context.Context, env *pipeline.Env) (*locomoIndex, error) {
	w, err := env.NewWorld(ctx)
	if err != nil {
		return nil, err
	}
	x := &locomoIndex{ctx: w.Ctx, turns: map[string][2]string{}}
	for _, s := range t.Sessions {
		text, err := t.document(s)
		if err != nil {
			return nil, err
		}
		id, err := w.Ing.Content(w.Ctx, text, "transcript_json", fmt.Sprintf("%s-%d", t.ID, s.N), "", nil)
		if err != nil {
			return nil, err
		}
		for _, u := range s.Turns {
			x.turns[u.ID] = [2]string{id, u.Speaker + ": " + u.Words()}
		}
	}
	gw := llmgateway.New(nil)
	gw.Register(hash.New(0))
	x.find, err = search.New(search.Options{Knowledge: w.K, Docs: w.Library, Embed: gw}).For(w.Ctx)
	return x, err
}

// Kind is the name of the question's category, empty for one that the data does not explain.
func (q LoCoMoQuestion) Kind() string {
	if q.Category == unsaidCategory {
		return Unsaid
	}
	return locomoKinds[q.Category]
}

// Turns are the ids of the turns that hold the answer, written one way however the data writes them.
func (q LoCoMoQuestion) Turns() []string {
	var out []string
	for _, m := range locomoTurnRE.FindAllStringSubmatch(strings.Join(q.Evidence, " "), -1) {
		n, _ := strconv.Atoi(m[2])
		out = append(out, "D"+m[1]+":"+strconv.Itoa(n))
	}
	return out
}

// evidence are the turns a question needs, as documents and lines. Turns that the conversation does not have, which
// the data names a few times, are left out.
func (x *locomoIndex) evidence(q LoCoMoQuestion) map[[2]string]bool {
	out := map[[2]string]bool{}
	for _, id := range q.Turns() {
		if at, ok := x.turns[id]; ok {
			out[at] = true
		}
	}
	return out
}

// locomoScore adds up the questions of one kind: the share of the turns found and whether all were, at each depth.
type locomoScore struct {
	asked              int
	recall, all, chars []float64
}

// add counts one question.
func (s *locomoScore) add(need map[[2]string]bool, rows []map[string]any) {
	if s.recall == nil {
		s.recall, s.all, s.chars = make([]float64, len(locomoDepths)), make([]float64, len(locomoDepths)),
			make([]float64, len(locomoDepths))
	}
	s.asked++
	for i, depth := range locomoDepths {
		found := map[[2]string]bool{}
		for _, r := range rows[:min(depth, len(rows))] {
			text, _ := r["text"].(string)
			s.chars[i] += float64(utf8.RuneCountInString(text))
			for at := range need {
				if r["doc_id"] == at[0] && strings.Contains(text, at[1]) {
					found[at] = true
				}
			}
		}
		s.recall[i] += float64(len(found)) / float64(len(need))
		if len(found) == len(need) {
			s.all[i]++
		}
	}
}

// json is the scores by name, averaged over the questions. A token is four characters.
func (s *locomoScore) json() M {
	out, n := M{"questions": s.asked}, float64(s.asked)
	for i, depth := range locomoDepths {
		out[fmt.Sprintf("first_%d", depth)] = M{"turns_found": basic.Round(metrics.Div(s.recall[i], n), 4),
			"all_found": basic.Round(metrics.Div(s.all[i], n), 4),
			"tokens":    basic.Round(metrics.Div(s.chars[i], 4*n), 0)}
	}
	return out
}

// runLoCoMo searches for every question and scores what came back.
func runLoCoMo(ctx context.Context, env *pipeline.Env, _ pipeline.BackendFactory, o Options) (M, error) {
	talks, err := LoadLoCoMo(ctx, o.N)
	if err != nil {
		return nil, err
	}
	total, per := &locomoScore{}, map[int]*locomoScore{}
	for _, t := range talks {
		if err := t.ask(ctx, env, total, per); err != nil {
			return nil, fmt.Errorf("%s: %w", t.ID, err)
		}
		o.Log(fmt.Sprintf("    %s: %d questions so far", t.ID, total.asked))
	}
	kinds := M{}
	for k, s := range per {
		kinds[locomoKinds[k]] = s.json()
	}
	return M{"scores": kinds, "headline": total.json()}, nil
}

// ask puts the questions of one conversation to the search.
func (t *LoCoMoTalk) ask(ctx context.Context, env *pipeline.Env, total *locomoScore, per map[int]*locomoScore) error {
	x, err := t.index(ctx, env)
	if err != nil {
		return err
	}
	for _, q := range t.QA {
		need := x.evidence(q)
		if locomoKinds[q.Category] == "" || len(need) == 0 {
			continue
		}
		got, err := x.find.Search(x.ctx, search.Request{Q: q.Question, Kinds: []string{"chunks"},
			Limit: locomoDepths[len(locomoDepths)-1]})
		if err != nil {
			return err
		}
		if per[q.Category] == nil {
			per[q.Category] = &locomoScore{}
		}
		rows, _ := got["results"].([]map[string]any)
		total.add(need, rows)
		per[q.Category].add(need, rows)
	}
	return nil
}
