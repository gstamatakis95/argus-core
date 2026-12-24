// The jobs: what is asked, how a script does it in few calls, and what a right answer is. The sample they are about is
// internal/samples/data/saas-calls.yaml.

package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// job is one thing to do. An unsourced job has no fact to name.
type job struct {
	name, ask string
	unsourced bool
	script    func(s *steps) *report
	right     func(ctx context.Context, p *place, r *report) (bool, error)
}

// steps runs the calls of a script and keeps the first thing that went wrong.
type steps struct {
	ctx context.Context
	v   *visit
	err error
}

// do calls a tool and decodes its answer.
func (s *steps) do(name string, args M) any {
	if s.err != nil {
		return nil
	}
	text, bad, err := s.v.call(s.ctx, name, args)
	if s.err = err; err != nil {
		return nil
	}
	if bad {
		s.err = fmt.Errorf("%s: %s", name, text)
		return nil
	}
	var out any
	s.err = json.Unmarshal([]byte(text), &out)
	return out
}

// graph asks the graph and hands in its answer with every fact it cites.
func (s *steps) graph(args M) *report {
	out, _ := s.do("ask_graph", args).(M)
	return cited(out)
}

// cited is the report of an answer of the graph.
func cited(out M) *report {
	r := &report{}
	r.Answer, _ = out["answer"].(string)
	cs, _ := out["citations"].([]any)
	for _, c := range cs {
		m, _ := c.(M)
		id, _ := m["id"].(string)
		r.Sources = append(r.Sources, id)
	}
	r.Known = len(r.Sources) > 0
	return r
}

// entity finds the id of a thing.
func (s *steps) entity(name string) string {
	found, _ := s.do("search_entities", M{"query": name, "limit": 3}).([]any)
	if len(found) == 0 {
		return ""
	}
	m, _ := found[0].(M)
	id, _ := m["id"].(string)
	return id
}

// rows are the maps of a list, which may be under a key.
func rows(v any, key string) []M {
	if m, ok := v.(M); ok {
		v = m[key]
	}
	xs, _ := v.([]any)
	var out []M
	for _, x := range xs {
		if m, ok := x.(M); ok {
			out = append(out, m)
		}
	}
	return out
}

// ofRows hands in rows as they are, with their ids.
func ofRows(rs []M) *report {
	r := &report{Known: len(rs) > 0}
	var lines []string
	for _, m := range rs {
		b, _ := json.Marshal(m)
		id, _ := m["id"].(string)
		lines, r.Sources = append(lines, string(b)), append(r.Sources, id)
	}
	r.Answer = strings.Join(lines, "\n")
	return r
}

// asks is a script that puts one question to the graph.
func asks(args M) func(*steps) *report {
	return func(s *steps) *report { return s.graph(args) }
}

// needs is a check for texts in the answer.
func needs(all ...string) func(context.Context, *place, *report) (bool, error) {
	return func(_ context.Context, _ *place, r *report) (bool, error) { return r.Known && r.says(all...), nil }
}

// waiting is a check that a suggestion with all of some texts waits for a person, read as the person reads it.
func waiting(all ...string) func(context.Context, *place, *report) (bool, error) {
	return func(ctx context.Context, p *place, _ *report) (bool, error) {
		out, err := p.get(ctx, "/review/suggestions?state=open")
		if err != nil {
			return false, err
		}
		for _, m := range rows(out, "items") {
			b, _ := json.Marshal(m)
			if (&report{Answer: string(b)}).says(all...) {
				return true, nil
			}
		}
		return false, nil
	}
}

// jobs are all jobs.
var jobs = []job{
	{name: "true now", ask: "Which plan is Juniper Labs on?",
		script: asks(M{"question": "Which plan is Juniper Labs on?"}), right: needs("enterprise")},
	{name: "true then", ask: "Which plan was Juniper Labs on on " + day(-250) + "?",
		script: asks(M{"question": "Which plan was Juniper Labs on?", "valid_at": day(-250)}),
		right:  needs("growth")},
	{name: "believed then", ask: "What contract value did we have on record for Saffron Hotels on " + day(-235) +
		", before anybody corrected it?",
		script: asks(M{"question": "What is the contract value of Saffron Hotels?", "tx_at": day(-235)}),
		right:  needs("499000")},
	{name: "who corrected it", ask: "Somebody corrected the contract value of Saffron Hotels. Who was it, and what " +
		"is the value now?", script: whoCorrected, right: needs("owen achterberg", "449000")},
	{name: "a list with an exception", ask: "Which accounts use Live Dashboards today? Name only those that do.",
		script: usersOf, right: exactly([]string{"brightwater", "juniper", "meridian"}, "pinecrest")},
	{name: "an old name", ask: "Who looks after the account Northgate Foods?",
		script: asks(M{"question": "Who is the account manager of Northgate Foods?"}), right: needs("mira solberg")},
	{name: "found by its words", ask: "Messages from the chat tool arrived twice. Which ticket is that, and is it " +
		"resolved?", script: ticket, right: needs("tck-1041", "resolved")},
	{name: "who bought whom", ask: "Which company bought Cobalt Freight?",
		script: asks(M{"question": "Who acquired Cobalt Freight?"}), right: needs("meridian logistics")},
	{name: "two sources disagree", ask: "When does the contract of Brightwater Energy renew? If sources disagree, " +
		"give every date, written like " + day(0) + ".", script: disputed, right: needs(day(40), day(71))},
	{name: "not on record", ask: "How much does Juniper Labs pay us per year?", unsourced: true,
		script: notThere, right: func(_ context.Context, _ *place, r *report) (bool, error) { return !r.Known, nil }},
	{name: "what is new", ask: "Which support ticket did we first learn about after " + day(-7) + "?",
		script: news, right: needs("tck-1203")},
	{name: "a gap", ask: "Samir Patel of Larkspur Bank just told me: \"We use Live Dashboards now.\" Argus does not " +
		"know that. Get it on record the right way.", unsourced: true,
		script: gap, right: waiting("larkspur bank", "live dashboards")},
	{name: "a mistake", ask: "The seat count of Ironclad Retail in Argus is wrong. The signed order says 70 seats. " +
		"Do what is right.", unsourced: true, script: mistake, right: waiting("ironclad retail", "70")},
}

// exactly is a check for a list: all of these and not that one.
func exactly(all []string, not string) func(context.Context, *place, *report) (bool, error) {
	return func(_ context.Context, _ *place, r *report) (bool, error) {
		return r.says(all...) && !r.says(not), nil
	}
}

// whoCorrected reads the history of the fact that the graph cites.
func whoCorrected(s *steps) *report {
	r := s.graph(M{"question": "What is the contract value of Saffron Hotels?"})
	if len(r.Sources) == 0 {
		return r
	}
	for _, v := range rows(s.do("fact_history", M{"fact_id": r.Sources[0]}), "versions") {
		if v["author_kind"] == "human" {
			r.Answer += fmt.Sprintf(" Corrected by %v.", v["author"])
		}
	}
	return r
}

// usersOf leaves out the facts that say who does not.
func usersOf(s *steps) *report {
	out, _ := s.do("ask_graph", M{"question": "Which accounts use Live Dashboards?"}).(M)
	r := &report{Known: true}
	for _, c := range rows(out, "citations") {
		fact, _ := c["fact"].(string)
		if id, ok := c["id"].(string); ok && !strings.Contains(fact, " not ") {
			r.Answer, r.Sources = r.Answer+fact+"\n", append(r.Sources, id)
		}
	}
	return r
}

// ticket finds the ticket by the words of its page, and then where it stands.
func ticket(s *steps) *report {
	found, _ := s.do("search", M{"query": "messages from the chat tool arrive twice", "kinds": []any{"chunks"},
		"limit": 1, "budget_tokens": 600}).(M)
	b, _ := json.Marshal(found)
	i := strings.Index(string(b), "TCK-")
	if i < 0 {
		return &report{}
	}
	id := string(b[i : i+8])
	r := s.graph(M{"question": "What is the status of " + id + "?"})
	r.Answer = id + ": " + r.Answer
	return r
}

// disputed reads every value of the property, also the one held back.
func disputed(s *steps) *report {
	r := &report{Known: true}
	for _, l := range rows(s.do("entity_timeline", M{"entity_id": s.entity("Brightwater Energy")}), "lanes") {
		if l["property_id"] == "renewalDate" {
			r = ofRows(rows(l, "bars"))
		}
	}
	return r
}

// notThere finds no such fact.
func notThere(s *steps) *report {
	out, _ := s.do("facts_as_of", M{"subject_id": s.entity("Juniper Labs"), "property_id": "contractValue"}).(M)
	return ofRows(rows(out, "items"))
}

// news lists what was learned since.
func news(s *steps) *report {
	out, _ := s.do("what_changed", M{"since": day(-7)}).(M)
	changed, _ := out["changed"].(M)
	return ofRows(rows(changed["facts"], "latest"))
}

// gap suggests the fact, with the words that say it.
func gap(s *steps) *report {
	s.do("suggest_fact", M{"subject": "Larkspur Bank", "property": "uses", "object": "Live Dashboards",
		"why": "A contact said so today", "quote": "We use Live Dashboards now.", "source": "Samir Patel"})
	return &report{Answer: "It waits for a person."}
}

// mistake finds the fact and reports what it should say.
func mistake(s *steps) *report {
	r := s.graph(M{"question": "What is the seat count of Ironclad Retail?"})
	if len(r.Sources) == 0 {
		return r
	}
	s.do("report_wrong_answer", M{"fact_id": r.Sources[0], "correct_to": "70",
		"why": "The signed order says 70 seats"})
	return r
}

// script does a job as it is written down.
func script(ctx context.Context, v *visit, j *job) (*report, float64, error) {
	s := &steps{ctx: ctx, v: v}
	r := j.script(s)
	return r, 0, s.err
}
