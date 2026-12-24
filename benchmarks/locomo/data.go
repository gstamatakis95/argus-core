// LoCoMo as argus gets it: every session of a conversation is a dated transcript with all that was said and shared. The
// summaries, observations and event lists that come with the data stay out, since they give answers away.

package locomo

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-core/benchmarks/public"
)

// session is one chat, as it is stored.
type session struct {
	ref   string
	title string
	day   string
	body  string            // the transcript as JSON
	turns map[string]string // what was said, by the id of the turn
}

// question is one question, with the sessions and the words that hold its answer.
type question struct {
	kind     string
	text     string
	expected string
	last     int // the place of the last session it needs
	evidence []quote
}

// quote is words of a session.
type quote struct {
	session int
	text    string
}

// conversation is one part of the dataset, which gets an argus of its own.
type conversation struct {
	id        string
	sessions  []session
	questions []question
}

// squash writes a text on one line.
func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

// says is a turn with what its picture shows and the words that the picture was found with.
func says(t public.LoCoMoTurn) string {
	text := squash(t.Text)
	if t.Caption != "" {
		text += " [shares a picture: " + squash(t.Caption) + "]"
	}
	if t.Query != "" {
		text += " [picture found with: " + squash(t.Query) + "]"
	}
	return strings.TrimSpace(text)
}

// sessionOf writes a session down.
func sessionOf(id string, s public.LoCoMoSession) (session, error) {
	out := session{ref: fmt.Sprintf("%s-%d", id, s.N), title: "Chat of " + s.At.Format("Monday, 2 January 2006, 15:04"),
		day: s.At.Format(time.DateOnly), turns: map[string]string{}}
	turns := make([]map[string]string, len(s.Turns))
	for i, t := range s.Turns {
		out.turns[t.ID] = says(t)
		turns[i] = map[string]string{"speaker": t.Speaker, "text": out.turns[t.ID]}
	}
	b, err := json.Marshal(M{"title": out.title, "date": out.day, "turns": turns})
	out.body = string(b)
	return out, err
}

// conversationOf turns a conversation of the data into sessions, oldest first, and questions. Questions of category 5
// have no answer in the talk and are left out, as in the published results.
func conversationOf(t *public.LoCoMoTalk) (*conversation, error) {
	out, chats := &conversation{id: t.ID}, slices.Clone(t.Sessions)
	slices.SortStableFunc(chats, func(a, b public.LoCoMoSession) int { return a.At.Compare(b.At) })
	for _, s := range chats {
		one, err := sessionOf(t.ID, s)
		if err != nil {
			return nil, err
		}
		out.sessions = append(out.sessions, one)
	}
	for _, q := range t.QA {
		if q.Kind() == "" {
			continue
		}
		x := question{kind: q.Kind(), text: squash(q.Question), expected: squash(fmt.Sprint(q.Answer))}
		for _, id := range q.Turns() {
			x.rests(out.sessions, id)
		}
		out.questions = append(out.questions, x)
	}
	return out, nil
}

// rests notes a turn that holds the answer. A turn that the conversation does not have is left out.
func (q *question) rests(sessions []session, turn string) {
	for i, s := range sessions {
		if text, ok := s.turns[turn]; ok {
			q.last = max(q.last, i)
			q.evidence = append(q.evidence, quote{session: i, text: text})
		}
	}
}

// answerable are the questions whose answer was given in the first n sessions. A question that does not say where its
// answer is needs all of them.
func (c *conversation) answerable(n int) []question {
	var out []question
	for _, q := range c.questions {
		if n >= len(c.sessions) || len(q.evidence) > 0 && q.last < n {
			out = append(out, q)
		}
	}
	return out
}
