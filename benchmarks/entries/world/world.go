// Package world invents a company and writes down what happens in it as entries: who owns which service, deploy freezes,
// incidents, and what channels talked about. Later entries end earlier ones, some take an earlier one back, and they
// come in any order, some twice as long as others. Since the world knows what is true at every moment, it can also ask
// questions and give the answers. The same seed gives the same world.
package world

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-core/internal/quiz"
	"github.com/gstamatakis95/argus-core/ports/entries"
)

// Source is the name of the source that the entries come from.
const Source = "invented"

// Today is the day the questions are asked on.
var Today = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// days is how far back the world goes.
const days = 720

var (
	firstNames = strings.Fields("Ada Ben Cleo Dario Elif Femi Greta Hugo Ines Jonas Kira Liam Mona Nils Olga Pavel " +
		"Quinn Rosa Sven Tara Umar Vera Wes Xenia Yusuf Zoe Amir Bela Carla Deniz Esther Finn Gita Hana Ivo Jana")
	lastNames = strings.Fields("Abbott Berg Castro Dietz Eriksen Fuchs Garcia Hansen Ito Jensen Kaya Lindqvist " +
		"Moreau Novak Okafor Petrov Quist Rossi Santos Tanaka Ueda Vogel Weber Xu Yilmaz Zeller Arslan Brandt Conti")
	colours = strings.Fields("amber azure bronze cedar cobalt coral crimson ebony emerald flint granite hazel indigo " +
		"ivory jade lunar maple mint ochre onyx opal pearl quartz ruby sable saffron silver slate teal umber")
	topics = strings.Fields("billing search ledger catalog identity shipping pricing payroll alerts archive booking " +
		"consent export forecast gateway history inbox invoices loyalty mailer metrics orders profile quota refunds")
	forms  = strings.Fields("api worker store portal sync proxy")
	causes = []string{"an expired certificate", "a full disk", "a slow query", "a bad deploy", "a lost network link",
		"a memory leak", "a wrong feature flag", "a queue that ran over"}
	chatter = []string{"%s asked for a second pair of eyes on the dashboards of %s.",
		"%s shared notes from the reading group and a photo of the new office plants.",
		"%s wondered whether the tests of %s could run faster, and nobody had time to look.",
		"%s moved the weekly sync by an hour because of a dentist's appointment.",
		"%s thanked everyone who had helped to tidy the backlog of %s.",
		"%s posted a long thread on naming things, which ended without a decision.",
		"%s reminded the channel that the travel form changes next quarter.",
		"%s compared three charts of %s and found that they show the same thing."}
)

// World is what was invented.
type World struct {
	Entries   []entries.Entry
	Questions []quiz.Question
}

// maker invents.
type maker struct {
	rng    *rand.Rand
	people []string
	names  []string // of services
	out    World
	n      int
}

// New invents about n entries, at least 60.
func New(n int, seed uint64) World {
	n = max(n, 60)
	m := &maker{rng: rand.New(rand.NewPCG(seed, 1))}
	m.people = m.pick(cross(" ", firstNames, lastNames), max(12, n/40))
	m.names = m.pick(cross("-", colours, topics, forms), max(4, n/60))
	for _, s := range m.names {
		m.owners(s)
		m.freeze(s)
		m.incidents(s)
	}
	for len(m.out.Entries) < n {
		m.talk()
	}
	for i := range max(4, len(m.names)/20) {
		q := cross("-", topics, colours, forms)[i*7]
		m.ask("nothing", fmt.Sprintf("Who owns %s?", q), "", nil, nil)
	}
	m.rng.Shuffle(len(m.out.Entries), func(i, j int) {
		m.out.Entries[i], m.out.Entries[j] = m.out.Entries[j], m.out.Entries[i]
	})
	return m.out
}

// cross joins every word of each list with every word of the others.
func cross(sep string, lists ...[]string) []string {
	out := lists[0]
	for _, l := range lists[1:] {
		var next []string
		for _, a := range out {
			for _, b := range l {
				next = append(next, a+sep+b)
			}
		}
		out = next
	}
	return out
}

// pick draws n different ones, or all there are.
func (m *maker) pick(xs []string, n int) []string {
	xs = slices.Clone(xs)
	m.rng.Shuffle(len(xs), func(i, j int) { xs[i], xs[j] = xs[j], xs[i] })
	return xs[:min(n, len(xs))]
}

// one draws one.
func (m *maker) one(xs []string) string { return xs[m.rng.IntN(len(xs))] }

// day is a day counted from the first one.
func day(n int) time.Time { return Today.AddDate(0, 0, n-days) }

// iso and long write a day as data and as people do.
func iso(t time.Time) string  { return t.Format(time.DateOnly) }
func long(t time.Time) string { return t.Format("2 January 2006") }

// spelled are the ways an answer may write a day.
func spelled(t time.Time) string {
	return strings.Join([]string{long(t), t.Format("2 Jan 2006"), t.Format("January 2 2006"), t.Format("Jan 2 2006"),
		iso(t)}, "|")
}

// add stores an entry among small talk and returns its id.
func (m *maker) add(e entries.Entry, said string) string {
	m.n++
	e.ID = fmt.Sprintf("e%06d", m.n)
	var b strings.Builder
	few := 2 + m.rng.IntN(5)
	if m.rng.IntN(12) == 0 {
		few *= 10
	}
	at := m.rng.IntN(few)
	for i := range few {
		if i == at {
			b.WriteString(said + "\n")
		}
		line := m.one(chatter)
		if strings.Count(line, "%s") == 2 {
			line = fmt.Sprintf(line, m.one(m.people), m.one(m.names))
		} else {
			line = fmt.Sprintf(line, m.one(m.people))
		}
		b.WriteString(line + "\n")
	}
	e.Text = b.String()
	e.Data = map[string]any{"thread": fmt.Sprintf("t-%d", m.rng.IntN(1e6)), "reactions": m.rng.IntN(40)}
	m.out.Entries = append(m.out.Entries, e)
	return e.ID
}

// ask adds a question.
func (m *maker) ask(kind, text, expected string, items, wrong []string, from ...string) {
	q := quiz.Question{ID: fmt.Sprintf("%s-%d", kind, len(m.out.Questions)+1), Kind: kind, Question: text,
		Expected: expected, Items: items, Wrong: wrong, Today: iso(Today)}
	for _, id := range from {
		q.Sources = append(q.Sources, entries.Ref(Source, id))
	}
	m.out.Questions = append(m.out.Questions, q)
}

// tenure is one owner of a service.
type tenure struct {
	who, id string
	from    int
}

// owners hands a service on a few times. The last handover of some services was a mistake and is taken back.
func (m *maker) owners(service string) {
	who := m.pick(m.people, 2+m.rng.IntN(3))
	var held []tenure
	for i, p := range who {
		t := tenure{who: p, from: 20 + i*(days-60)/len(who) + m.rng.IntN(60)}
		e := entries.Entry{Kind: "event", Title: "Ownership of " + service, People: []string{p},
			Tags: []string{"ownership", service}, HappenedAt: iso(day(t.from - m.rng.IntN(9))), ValidFrom: iso(day(t.from))}
		if len(held) > 0 {
			e.Cancels = []entries.Cancel{{ID: held[len(held)-1].id}}
		}
		t.id = m.add(e, fmt.Sprintf("%s is owned by %s from %s on.", service, p, long(day(t.from))))
		held = append(held, t)
	}
	kind, wrong := "now", []string{}
	if m.rng.IntN(3) == 0 {
		last := held[len(held)-1]
		held = held[:len(held)-1]
		m.add(entries.Entry{Kind: "correction", Title: "Correction on " + service, People: []string{last.who},
			Tags: []string{"ownership", service}, HappenedAt: iso(day(last.from + 5 + m.rng.IntN(20))),
			Cancels: []entries.Cancel{{ID: last.id, Void: true}}},
			fmt.Sprintf("The note that hands %s to %s was sent by mistake. Nothing changes.", service, last.who))
		kind = "taken back"
		wrong = append(wrong, last.who)
	}
	now := held[len(held)-1]
	for _, t := range held[:len(held)-1] {
		wrong = append(wrong, t.who)
	}
	m.ask(kind, fmt.Sprintf("Who owns %s?", service), fmt.Sprintf("%s owns %s.", now.who, service), []string{now.who},
		wrong, now.id)
	if len(held) > 1 {
		i := m.rng.IntN(len(held) - 1)
		at := day(held[i].from + m.rng.IntN(held[i+1].from-held[i].from))
		var others []string
		for j, t := range held {
			if j != i {
				others = append(others, t.who)
			}
		}
		m.ask("then", fmt.Sprintf("Who owned %s on %s?", service, long(at)),
			fmt.Sprintf("%s owned %s on %s.", held[i].who, service, long(at)), []string{held[i].who}, others, held[i].id)
	}
}

// freeze stops the deploys of a service for some weeks. Every other freeze is lifted early.
func (m *maker) freeze(service string) {
	from := 40 + m.rng.IntN(days-120)
	to := from + 14 + m.rng.IntN(40)
	id := m.add(entries.Entry{Kind: "event", Title: "Deploy freeze", Tags: []string{"freeze", service},
		HappenedAt: iso(day(from - 3)), ValidFrom: iso(day(from)), ValidTo: iso(day(to))},
		fmt.Sprintf("Deploys of %s are frozen from %s until %s.", service, long(day(from)), long(day(to))))
	end, wrong := to, []string{}
	from2 := []string{id}
	if m.rng.IntN(2) == 0 {
		end = from + 3 + m.rng.IntN(8)
		wrong = append(wrong, spelled(day(to)))
		from2 = append(from2, m.add(entries.Entry{Kind: "event", Title: "Freeze lifted", Tags: []string{"freeze", service},
			HappenedAt: iso(day(end)), Cancels: []entries.Cancel{{ID: id, From: iso(day(end))}}},
			fmt.Sprintf("The deploy freeze of %s is lifted as of %s, earlier than planned.", service, long(day(end)))))
	}
	m.ask("window", fmt.Sprintf("Until when were the deploys of %s frozen?", service),
		fmt.Sprintf("Until %s.", long(day(end))), []string{spelled(day(end))}, wrong, from2...)
}

// incidents break a service some times. One question asks who worked on one, another for all of a month.
func (m *maker) incidents(service string) {
	type incident struct {
		code, id string
		at       time.Time
		who      []string
	}
	var all []incident
	for range 2 + m.rng.IntN(6) {
		x := incident{code: fmt.Sprintf("INC-%d", 10000+m.n), at: day(m.rng.IntN(days - 5)),
			who: m.pick(m.people, 2+m.rng.IntN(2))}
		x.id = m.add(entries.Entry{Kind: "event", Title: x.code, People: x.who, Tags: []string{"incident", service},
			HappenedAt: iso(x.at), RecordedAt: iso(x.at.AddDate(0, 0, 1)), ValidTo: iso(x.at.AddDate(0, 0, 1))},
			fmt.Sprintf("%s hit %s on %s because of %s. %s worked on it.", x.code, service, long(x.at), m.one(causes),
				strings.Join(x.who, " and ")))
		all = append(all, x)
	}
	x := all[0]
	m.ask("people", fmt.Sprintf("Who worked on %s?", x.code), strings.Join(x.who, " and ")+" worked on it.", x.who, nil,
		x.id)
	var codes, others, from []string
	for _, y := range all {
		if y.at.Format("2006-01") == x.at.Format("2006-01") {
			codes, from = append(codes, y.code), append(from, y.id)
		} else {
			others = append(others, y.code)
		}
	}
	m.ask("month", fmt.Sprintf("Which incidents hit %s in %s?", service, x.at.Format("January 2006")),
		strings.Join(codes, " and ")+".", codes, others, from...)
}

// talk sums up a day of a channel, in which nothing is said that a question asks for.
func (m *maker) talk() {
	at := day(m.rng.IntN(days))
	m.add(entries.Entry{Kind: "channel summary", Title: "#" + m.one(topics) + " on " + long(at),
		People: m.pick(m.people, 3), Tags: []string{"summary"}, HappenedAt: iso(at)}, "It was a quiet day.")
}
