// The jobs: what is asked, how a script does it in few calls, and what a right answer is. The sample they are about is
// internal/samples/data/artemis.yaml.

package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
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
	{name: "true now", ask: "Who is the commander of Artemis III?",
		script: asks(M{"question": "Who is the commander of Artemis III?"}), right: needs("randy bresnik")},
	{name: "true then", ask: "What was the destination of Artemis III on 2024-06-01?",
		script: asks(M{"question": "What was the destination of Artemis III?", "valid_at": "2024-06-01"}),
		right:  needs("lunar south pole")},
	{name: "believed then", ask: "What launch date did we have on record for Artemis III on 2021-12-01?",
		script: asks(M{"question": "What is the launch date of Artemis III?", "tx_at": "2021-12-01"}),
		right:  needs("no earlier than 2025")},
	{name: "who corrected it", ask: "Somebody corrected the duration of Artemis II. Who was it, and what is the " +
		"value now?", script: whoCorrected, right: needs("ana reviewer", "10 days")},
	{name: "a list with an exception", ask: "Which astronauts on record work for NASA itself, not for another " +
		"agency? Name only those.", script: asks(M{"question": "Which astronauts work for NASA?"}),
		right: exactly([]string{"wiseman", "glover", "koch", "bresnik", "rubio", "hines"}, "parmitano")},
	{name: "the other way round", ask: "Which mission is Luca Parmitano the pilot of?",
		script: asks(M{"question": "Which mission has Luca Parmitano as pilot?"}), right: needs("artemis iii")},
	{name: "found by its words", ask: "Which release explains why the heat shield of Orion lost charred material " +
		"on Artemis I? Give its title.", script: heatShield, right: needs("orion heat shield findings")},
	{name: "who makes it", ask: "Which company makes the spacesuits for Artemis III?",
		script: asks(M{"question": "What is the spacesuit provider of Artemis III?"}), right: needs("axiom space")},
	{name: "two sources disagree", ask: "On which day was the second attempt to launch Artemis I? If sources " +
		"disagree, give every day, written like Sept. 1.", script: disputed, right: needs("sept. 3", "sept. 4")},
	{name: "not on record", ask: "Who is the commander of Artemis IV?", unsourced: true,
		script: notThere, right: func(_ context.Context, _ *place, r *report) (bool, error) { return !r.Known, nil }},
	{name: "what is new", ask: "Which official did we first learn a position of after 2026-12-01?",
		script: news, right: needs("montalbano")},
	{name: "a gap", ask: "A release of NASA says: \"" + coreStage + "\" The core stage is a part of the rocket " +
		"SLS. Argus does not know what Boeing develops. Get it on record the right way.", unsourced: true,
		script: gap, right: waiting("boeing", "sls")},
	{name: "a mistake", ask: "One of the days that Argus has for the second attempt to launch Artemis I is wrong. It " +
		"was Sept. 3, not Sept. 4. Do what is right.", unsourced: true, script: mistake,
		right: waiting("artemis i", "sept. 3")},
	{name: "a page to read", ask: "Read this note into the graph: \"" + note + "\"", unsourced: true, script: reads,
		right: added},
}

// coreStage is a sentence of a release that no fact was read from.
const coreStage = "Boeing is responsible for the overall design and assembly of the core stage"

// note is a page that the sample does not have, and builders are what it says: a company and what it builds.
const note = "Lockheed Martin builds the Orion spacecraft. Intuitive Machines built the lander Nova-C."

var builders = [][2]string{{"Lockheed Martin", "Orion"}, {"Intuitive Machines", "Nova-C"}}

// added is a check that the graph holds what the note says, and does not claim that a person confirmed it.
func added(ctx context.Context, p *place, _ *report) (bool, error) {
	for _, b := range builders {
		out, err := p.get(ctx, "/ui/facts?property_id=develops&q="+url.QueryEscape(b[0]))
		if err != nil {
			return false, err
		}
		if !slices.ContainsFunc(rows(out, "items"), func(m M) bool {
			subject, _ := m["subject"].(M)
			object, _ := m["object"].(M)
			return subject["name"] == b[0] && object["name"] == b[1] && m["review"] == "UNREVIEWED"
		}) {
			return false, nil
		}
	}
	return true, nil
}

// exactly is a check for a list: all of these and not that one.
func exactly(all []string, not string) func(context.Context, *place, *report) (bool, error) {
	return func(_ context.Context, _ *place, r *report) (bool, error) {
		return r.says(all...) && !r.says(not), nil
	}
}

// whoCorrected reads the history of the fact that the graph cites.
func whoCorrected(s *steps) *report {
	r := s.graph(M{"question": "What is the duration of Artemis II?"})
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

// heatShield finds the release by what it says.
func heatShield(s *steps) *report {
	found, _ := s.do("search", M{"query": "why the heat shield lost charred material: gases could not escape",
		"kinds": []any{"chunks"}, "limit": 1, "budget_tokens": 600}).(M)
	for _, v := range found {
		if rs := rows(v, ""); len(rs) > 0 {
			return ofRows(rs)
		}
	}
	return &report{}
}

// attempts are the days on record for the second attempt, also the one held back.
func attempts(s *steps) []M {
	lanes := rows(s.do("entity_timeline", M{"entity_id": s.entity("Artemis I")}), "lanes")
	for _, l := range lanes {
		if l["property_id"] == "secondAttempt" {
			return rows(l, "bars")
		}
	}
	return nil
}

// disputed reads every value of the property.
func disputed(s *steps) *report {
	return ofRows(attempts(s))
}

// notThere finds no such fact.
func notThere(s *steps) *report {
	out, _ := s.do("facts_as_of", M{"subject_id": s.entity("Artemis IV"), "property_id": "commander"}).(M)
	return ofRows(rows(out, "items"))
}

// news lists what was learned since.
func news(s *steps) *report {
	out, _ := s.do("what_changed", M{"since": "2026-12-01"}).(M)
	changed, _ := out["changed"].(M)
	return ofRows(rows(changed["facts"], "latest"))
}

// gap suggests the fact, with the words that say it.
func gap(s *steps) *report {
	s.do("suggest_fact", M{"subject": "Boeing", "property": "develops", "object": "SLS",
		"why": "A release says so", "quote": coreStage, "source": "NASA"})
	return &report{Answer: "It waits for a person."}
}

// mistake finds the fact and reports what it should say.
func mistake(s *steps) *report {
	for _, b := range attempts(s) {
		if b["value"] == "Sept. 4" {
			s.do("report_wrong_answer", M{"fact_id": b["id"], "correct_to": "Sept. 3",
				"why": "The countdown was on Sept. 3"})
		}
	}
	return &report{Answer: "It waits for a person."}
}

// reads adds the note as a document, and then what it says.
func reads(s *steps) *report {
	made, _ := s.do("change_operation", M{"operation": "add_document", "arguments": M{"ref": "note-builders",
		"title": "Who builds what", "format": "text", "content": note}}).(M)
	doc, _ := made["result"].(M)
	quotes := []string{"Lockheed Martin builds the Orion spacecraft", "Intuitive Machines built the lander Nova-C"}
	kinds := []string{"Spacecraft", "Lander"}
	facts := make([]any, len(builders))
	for i, b := range builders {
		facts[i] = M{"subject": b[0], "subject_class": "Company", "property": "develops", "object": b[1],
			"object_class": kinds[i], "quote": quotes[i], "doc_id": doc["id"]}
	}
	s.do("add_facts", M{"facts": facts})
	return &report{Answer: "Two facts are in the graph."}
}

// script does a job as it is written down.
func script(ctx context.Context, v *visit, j *job) (*report, float64, error) {
	s := &steps{ctx: ctx, v: v}
	r := j.script(s)
	return r, 0, s.err
}
