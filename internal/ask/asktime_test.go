// Tests of reading the time of a question (tests/test_ask.py: the time expressions land on the right axis).

package ask_test

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/ask"
)

// today is the fixed day of the first version's tests.
var today = time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)

// TestTimeExpressionsLandOnTheRightAxis mirrors test_time_expressions_land_on_the_right_axis.
func TestTimeExpressionsLandOnTheRightAxis(t *testing.T) {
	cases := []struct {
		q     string
		valid map[string]string
		known string
	}{
		{"Which plan was Acme on in March?", map[string]string{"from": "2026-03-01", "to": "2026-04-01"}, ""},
		{"Which plan was Acme on last March?", map[string]string{"from": "2026-03-01", "to": "2026-04-01"}, ""},
		{"Which plan was Acme on in January 2025?", map[string]string{"from": "2025-01-01", "to": "2025-02-01"}, ""},
		{"How many seats did Acme have on 1 March 2026?", map[string]string{"at": "2026-03-01"}, ""},
		{"How many seats did Acme have on March 3rd, 2026?", map[string]string{"at": "2026-03-03"}, ""},
		{"seats on 2026-03-01", map[string]string{"at": "2026-03-01"}, ""},
		{"What was Acme's plan at the end of Q2?", map[string]string{"at": "2026-06-30"}, ""},
		{"What was Acme's plan before June 2026?", map[string]string{"at": "2026-05-31"}, ""},
		{"What was Acme's plan two weeks ago?", map[string]string{"at": "2026-12-03"}, ""},
		{"What was Acme's plan yesterday?", map[string]string{"at": "2026-12-16"}, ""},
		{"What did we believe last March about Acme's plan?", nil, "2026-03-31T23:59:59.999999+00:00"},
		{"What did we know on 1 April 2026?", nil, "2026-04-01T23:59:59.999999+00:00"},
		{"What did the system say in Q1 about Acme?", nil, "2026-03-31T23:59:59.999999+00:00"},
		{"In April, what did we believe Acme's plan was in February?",
			map[string]string{"from": "2026-02-01", "to": "2026-03-01"}, "2026-04-30T23:59:59.999999+00:00"},
		{"Acme may upgrade, which plan is it on?", nil, ""},
	}
	for _, c := range cases {
		got := ask.ReadTime(c.q, today)
		valid := map[string]string{}
		if v := got.Valid; v != nil {
			valid = map[string]string{"at": string(v.At), "from": string(v.From), "to": string(v.To)}
			maps.DeleteFunc(valid, func(_, x string) bool { return x == "" })
		}
		if !maps.Equal(valid, c.valid) {
			t.Errorf("%q: valid %v, want %v", c.q, valid, c.valid)
		}
		known := ""
		if got.Known != nil {
			known = string(got.Known.At)
		}
		if known != c.known {
			t.Errorf("%q: known %q, want %q", c.q, known, c.known)
		}
	}
}

// TestIntentsAndExplicitNow mirrors test_intents_and_explicit_now.
func TestIntentsAndExplicitNow(t *testing.T) {
	got := ask.ReadTime("What did we learn since June 2026?", today)
	if got.Intent != "changes" || !strings.HasPrefix(string(got.Known.From), "2026-06-01") {
		t.Errorf("learn since June: %v", got)
	}
	if ask.ReadTime("How did Acme's seat count change over time?", today).Intent != "history" {
		t.Error("change over time is history")
	}
	if now := ask.ReadTime("Which plan is Acme on today?", today).Valid; now == nil || now.At != "" ||
		now.Label != "now" {
		t.Error("today is an explicit now")
	}
}

// TestWhatNew tells a question about what our knowledge gained from one about something new in the world.
func TestWhatNew(t *testing.T) {
	for q, want := range map[string]string{"What is new since June 2026?": "changes", "What's new?": "changes",
		"What new facts came in last week?": "changes", "What new plan did Acme choose in June 2026?": "lookup",
		"What new hobby did Ann take up?": "lookup"} {
		if got := ask.ReadTime(q, today).Intent; got != want {
			t.Errorf("%q is read as %s, not %s", q, got, want)
		}
	}
}

// TestPeriodsOfAQuestion reads ranges between two times, a few units back or ahead, the end of a time and a month in
// digits, takes a verb for no month and "have" for no belief, and says which time it could not read.
func TestPeriodsOfAQuestion(t *testing.T) {
	const march = "2026-03-01"
	for _, c := range []struct{ q, from, to, at, known string }{
		{q: "Which plan was Acme on between March and May?", from: march, to: "2026-06-01"},
		{q: "Which plan was Acme on from November to January?", from: "2025-11-01", to: "2026-02-01"},
		{q: "Which plan was Acme on from January to March 2025?", from: "2025-01-01", to: "2025-04-01"},
		{q: "Which plans did Acme use between 2023 and 2025?", from: "2023-01-01", to: "2026-01-01"},
		{q: "Which plan was Acme on at the end of 2025?", at: "2025-12-31"},
		{q: "Which plan was Acme on since the end of March 2026?", from: "2026-03-31"},
		{q: "What happened in early 2025?", from: "2025-01-01", to: "2025-05-01"},
		{q: "What happened in late 2025?", from: "2025-09-01", to: "2026-01-01"},
		{q: "Which plan was Acme on in early Q2?", from: "2026-04-01", to: "2026-05-01"},
		{q: "Which plan was Acme on in late March 2026?", from: "2026-03-22", to: "2026-04-01"},
		{q: "Which plan was Acme on from late 2024 to early 2025?", from: "2024-09-01", to: "2025-05-01"},
		{q: "Which plan was Acme on by late 2025?", at: "2025-12-31"},
		{q: "What did we learn in early March 2026?", known: "2026-03-01T00:00:00.000000+00:00 " +
			"2026-03-10T23:59:59.999999+00:00"},
		{q: "Which calls did Acme have in the last 3 months?", from: "2026-09-17"},
		{q: "Which contracts end next year?", from: "2027-01-01", to: "2028-01-01"},
		{q: "Which plan was Acme on in 2026-03?", from: march, to: "2026-04-01"},
		{q: "Which plan did we have in March 2026?", from: march, to: "2026-04-01"},
		{q: "Which of the 2 may have changed plans?"},
		{q: "What did we learn between March and April 2026?", known: "2026-03-01T00:00:00.000000+00:00 " +
			"2026-04-30T23:59:59.999999+00:00"},
	} {
		got := ask.ReadTime(c.q, today)
		var from, to, at, known string
		if v := got.Valid; v != nil {
			from, to, at = string(v.From), string(v.To), string(v.At)
		}
		if k := got.Known; k != nil {
			known = string(k.From) + " " + string(k.At)
		}
		if from != c.from || to != c.to || at != c.at || known != c.known {
			t.Errorf("%q: from %q to %q at %q, known %q", c.q, from, to, at, known)
		}
		if len(got.Unread) > 0 {
			t.Errorf("%q: %q was not read", c.q, got.Unread)
		}
	}
	if got := ask.ReadTime("Which plan was Acme on in the winter of 2025?", today); len(got.Unread) == 0 {
		t.Errorf("nothing says that the winter was not read: %+v", got)
	}
}
