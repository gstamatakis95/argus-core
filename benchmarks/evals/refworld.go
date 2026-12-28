// An invented chat full of numbers and codes, for the references suite. Threads name incidents, orders, tickets,
// devices and pods the way people do, each written in more than one way, between trace ids and commit hashes that
// name nothing anybody talks about. Every name is known to mean one thing, so the graph that comes out can be
// checked.

package evals

import (
	"context"
	"fmt"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/seeded"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
)

// refThing is something the chat talks about: its kind, and the ways its name is written.
type refThing struct {
	kind  string
	names []string
}

// refChat is the invented chat: its threads, which thing each name means, and the facts of each sentence.
type refChat struct {
	rng     *seeded.Rand
	threads []string
	means   map[string]*refThing
	idle    map[string]bool
	facts   map[string]extraction.RawFact
}

var (
	refServices = []string{"Checkout", "Billing", "Search", "Mailer", "Ledger", "Gateway"}
	refTeams    = []string{"Payments", "Platform", "Growth", "Support"}
)

// refKinds are the kinds of things the chat holds, in the words people use for them.
var refKinds = []string{"incident", "order", "ticket", "device", "pod", "service", "team"}

// hex is a random run of hexadecimal characters.
func (c *refChat) hex(n int) string {
	var b strings.Builder
	for range n {
		b.WriteByte("0123456789abcdef"[c.rng.Below(16)])
	}
	return b.String()
}

// thing adds something with the ways its name is written.
func (c *refChat) thing(kind string, names ...string) *refThing {
	t := &refThing{kind: kind, names: names}
	for _, n := range names {
		c.means[n] = t
	}
	return t
}

// line writes a sentence that says one fact, naming both sides in one of their ways.
func (c *refChat) line(s *refThing, verb string, o *refThing) string {
	a, b := seeded.Choice(c.rng, s.names), seeded.Choice(c.rng, o.names)
	quote := fmt.Sprintf("%s %s %s.", a, verb, b)
	c.facts[quote] = extraction.RawFact{Subject: a, SubjectType: s.kind, Predicate: verb, Object: b, HasObject: true,
		ObjectType: o.kind, Status: "asserted", Quote: quote, Confidence: 0.9}
	return quote
}

// code is a new code that nothing is said about.
func (c *refChat) code(kind string, n int) *refThing {
	t := &refThing{kind: kind, names: []string{c.hex(n)}}
	c.idle[t.names[0]] = true
	return t
}

// newRefChat invents a chat with n incidents. The numbers of each kind follow one another, as they do in real systems.
func newRefChat(n int, seed uint64) *refChat {
	c := &refChat{rng: seeded.New(seed), means: map[string]*refThing{}, idle: map[string]bool{},
		facts: map[string]extraction.RawFact{}}
	var services, teams []*refThing
	for _, s := range refServices {
		services = append(services, c.thing("service", s))
	}
	for _, s := range refTeams {
		teams = append(teams, c.thing("team", s))
	}
	for i := range n {
		service, team := seeded.Choice(c.rng, services), seeded.Choice(c.rng, teams)
		incident := c.thing("incident", fmt.Sprintf("#incident-%d", 1200+i), fmt.Sprintf("incident %d", 1200+i),
			fmt.Sprintf("INC-%d", 1200+i))
		order := c.thing("order", fmt.Sprintf("ORD-%d", 50300+i), fmt.Sprintf("order #%d", 50300+i))
		ticket := c.thing("ticket", fmt.Sprintf("TCK-%d", 8100+i), fmt.Sprintf("ticket %d", 8100+i))
		h := c.hex(32)
		device := c.thing("device", strings.Join([]string{h[:8], h[8:12], h[12:16], h[16:20], h[20:]}, "-"))
		pod := c.thing("pod", fmt.Sprintf("%s-%s-%s", strings.ToLower(service.names[0]), c.podHash(), "x"+c.podTail()))
		c.threads = append(c.threads, strings.Join([]string{c.line(incident, "affects", service),
			c.line(incident, "was handled by", team), c.line(incident, "has the trace", c.code("trace id", 32)),
			c.line(ticket, "reports", incident)}, "\n"), strings.Join([]string{
			c.line(order, "was delayed by", incident), c.line(pod, "runs", service),
			c.line(incident, "was fixed by", c.code("commit hash", 40)),
			c.line(device, "sent", ticket)}, "\n"), strings.Join([]string{c.line(device, "placed", order),
			c.line(incident, "restarted", pod)}, "\n"))
	}
	return c
}

// podHash is the first code in the name of a pod, which always mixes letters and digits.
func (c *refChat) podHash() string {
	return fmt.Sprintf("%d%s%d", c.rng.RandInt(1, 9), "f"+c.hex(3), c.rng.RandInt(1, 9))
}

// podTail is the end of the name of a pod.
func (c *refChat) podTail() string { return fmt.Sprintf("%d%s", c.rng.RandInt(1, 9), "k") }

// slipping reads the chat as a language model does, slips included: it leaves the type of a quarter of the numbered and
// coded names out, takes the name itself for the type of a tenth, and holds every two names it is asked about for one
// thing. It costs nothing and slips in the same places every time.
type slipping struct {
	*extraction.Heuristic
	chat *refChat
}

// Name names the reader.
func (slipping) Name() string { return "slipping" }

// NeedsLexiconPasses is false: it knows the kinds from the start.
func (slipping) NeedsLexiconPasses() bool { return false }

// ClusterEntities takes all names for one thing.
func (slipping) ClusterEntities(_ context.Context, names []string) ([][]int, error) {
	all := make([]int, len(names))
	for i := range all {
		all[i] = i
	}
	return [][]int{all}, nil
}

// slip is the type the reader gives a name in a sentence.
func slip(name, kind, quote string) string {
	if !strings.ContainsAny(name, "0123456789") {
		return kind
	}
	switch r := seeded.NewString(name + "|" + quote).Random(); {
	case r < 0.25:
		return ""
	case r < 0.35:
		return strings.ToLower(name)
	}
	return kind
}

// Extract hands out the facts of the sentences in a chunk.
func (s slipping) Extract(_ context.Context, ch extraction.Chunk, _ *extraction.SchemaView, _ map[string]any) (
	*extraction.Extraction, error) {
	out, at := &extraction.Extraction{}, 0
	for line := range strings.SplitSeq(ch.Text, "\n") {
		if f, ok := s.chat.facts[line]; ok {
			f.SubjectType, f.ObjectType = slip(f.Subject, f.SubjectType, line), slip(f.Object, f.ObjectType, line)
			f.Start, f.End = at, at+len(line)
			object := at + strings.LastIndex(line, f.Object)
			out.Facts = append(out.Facts, &f)
			out.Mentions = append(out.Mentions, extraction.Mention{Text: f.Subject, Start: at, End: at + len(f.Subject),
				TypeLabel: f.SubjectType}, extraction.Mention{Text: f.Object, Start: object,
				End: object + len(f.Object), TypeLabel: f.ObjectType})
		}
		at += len(line) + 1
	}
	return out, nil
}
