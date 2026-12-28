// The token budget of a loop. What a model reads is known only after it was asked, so the next request is measured
// first, and corrected by how far the measure of the last one was off. Every round reads the whole conversation again.

package agentloop

import (
	"encoding/json"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
)

const (
	// AnswerRoom is about how many tokens an answer takes. They are kept free for it.
	AnswerRoom = 800
	// LeastAnswer is the fewest tokens an answer can be written in.
	LeastAnswer = 200
)

// Room is how many tokens a model may write, out of a budget, a wish and what is used already. A budget of 0 is no
// limit. It returns false when too few are left for an answer.
func Room(budget, used int, wish int32) (int32, bool) {
	if budget <= 0 {
		return wish, true
	}
	left := budget - used
	if wish > 0 {
		left = min(left, int(wish))
	}
	return int32(left), left >= LeastAnswer
}

// used is how many tokens all rounds took so far.
func (s *session) used() int {
	return s.out.InputTokens() + s.out.OutputTokens()
}

// measure is about how many tokens the next request is.
func (s *session) measure(tools []Tool) int {
	n := Tokens(s.t.System)
	for _, t := range tools {
		b, _ := json.Marshal(t.Input)
		n += Tokens(t.Name + t.Description + string(b))
	}
	for _, m := range s.said {
		for _, p := range m.GetContent() {
			n += partTokens(p)
		}
	}
	if s.off > 1 {
		return int(float64(n) * s.off)
	}
	return n
}

// partTokens is about how many tokens a part of a message is.
func partTokens(p *gatewayv1.ContentPart) int {
	if u := p.GetToolUse(); u != nil {
		b, _ := json.Marshal(u.GetInput().AsMap())
		return Tokens(u.GetName() + string(b))
	}
	return Tokens(p.GetText() + p.GetToolResult().GetContent())
}

// outOfTokens tells whether another round, and an answer after it, could pass the budget.
func (s *session) outOfTokens() bool {
	budget := s.t.Limits.Tokens
	return budget > 0 && s.used()+2*(s.measure(append(s.t.Tools[:len(s.t.Tools):len(s.t.Tools)],
		s.t.Finish))+AnswerRoom) > budget
}
