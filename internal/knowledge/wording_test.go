// Tests of what a sentence says about one fact: whether it ended, whether it is denied, or neither. The table holds
// what reviews of these rules found, next to the plain cases.

package knowledge

import "testing"

// TestWhatAWordingSaysAboutAFact reads each sentence for one fact, and once more as part of its valid time.
func TestWhatAWordingSaysAboutAFact(t *testing.T) {
	works := Statement{Subject: "Alice", Predicate: "works for", Objects: []string{"Acme"}}
	uses := func(object string) Statement {
		return Statement{Subject: "Acme", Predicate: "uses", Objects: []string{object}}
	}
	for _, c := range []struct {
		text string
		s    Statement
		want string
	}{
		{"Alice works for Acme.", works, ""},
		{"Alice, formerly of Globex, works for Acme.", works, ""},
		{"Globex cancelled the offer and Alice works for Acme.", works, ""},
		{"Alice previously said she works for Acme.", works, ""},
		{"Alice was at the summit and works for Acme.", works, ""},
		{"Alice was with Bob when she said she works for Acme.", works, ""},
		{"Alice stopped by the office because she works for Acme.", works, ""},
		{"Alice no longer works for Globex and works for Acme.", works, ""},
		{"Alice no longer works for Globex, she works for Acme.", works, ""},
		{"Alice no longer works for Globex but works for Acme.", works, ""},
		{"Alice stopped working for Globex and now works for Acme.", works, ""},
		{"Alice moved away from Globex to Acme.", works, ""},
		{"Does Alice work for Acme anymore?", works, ""},
		{"Doesn't Alice work for Acme?", works, ""},
		{"Alice doesn't work for Acme?", works, ""},
		{"Alice no longer works for Acme, right?", works, ""},
		{`Bob said "Alice no longer works for Acme", which is wrong: Alice works for Acme.`, works, ""},
		{"Alice doesn't just work for Acme, she owns it.", works, ""},
		{"Alice not only works for Acme, she owns it.", works, ""},
		{"Alice can't wait to tell you she works for Acme.", works, ""},
		{"Alice works for Acme and never complains.", works, ""},
		{"Alice works for Acme and stopped smoking.", works, ""},
		{"Alice works for Acme, which cancelled the offer.", works, ""},
		{"Everyone who works for Acme no longer smokes.", works, ""},
		{"Alice works for the formerly independent Acme.", works, ""},
		{"Alice is used to working for Acme.", works, ""},
		{"Alice never stopped working for Acme.", works, ""},
		{"Alice hasn't stopped working for Acme.", works, ""},
		{"Alice works for Acme since Globex stopped using Acme.", works, ""},
		{"Bob no longer works for Globex and Acme hired Alice.", works, ""},
		{"Acme cancelled Slack and bought Teams.", uses("Teams"), ""},
		{"Acme cancelled Slack, bought Jira and Teams.", uses("Teams"), ""},
		{"Teams is used since Slack was cancelled by Acme.", uses("Teams"), ""},
		{"Acme moved away from Slack in favour of Teams.", uses("Teams"), ""},

		{"Acme cancelled Slack and bought Teams.", uses("Slack"), "ended"},
		{"Acme no longer uses Slack and Teams.", uses("Teams"), "ended"},
		{"Acme no longer uses Slack or Teams.", uses("Teams"), "ended"},
		{"Acme no longer uses Slack, Jira, or Teams.", uses("Teams"), "ended"},
		{"Slack is no longer used by Acme.", uses("Slack"), "ended"},
		{"The Slack contract was cancelled last week.", uses("Slack"), "ended"},
		{"They no longer use it.", uses("Slack"), "ended"},
		{"As of May, they stopped using it.", uses("Slack"), "ended"},
		{"Acme uses Slack but stopped in March.", uses("Slack"), "ended"},
		{"Alice no longer works for Acme.", works, "ended"},
		{"As of today, Alice no longer works for Acme.", works, "ended"},
		{"Alice used to work for Acme.", works, "ended"},
		{"Alice stopped working for Acme.", works, "ended"},
		{"Alice moved away from Globex to Acme.", Statement{Subject: "Alice", Predicate: "works for",
			Objects: []string{"Globex"}}, "ended"},
		{"Alice, formerly of Acme, works for Globex.", works, "ended"},
		{"Previously, Alice worked for Acme.", works, "ended"},
		{"Alice was at Acme.", works, "ended"},
		{"Alice worked for Acme but no longer does.", works, "ended"},
		{"Alice left Globex and no longer works for Acme.", works, "ended"},
		{"Alice worked for Acme Inc. and no longer works for Acme.", works, "ended"},

		{"Alice doesn't work for Acme.", works, "denied"},
		{"Alice doesn’t work for Acme.", works, "denied"},
		{"Alice isn't working for Acme.", works, "denied"},
		{"Alice isn’t working for Acme.", works, "denied"},
		{"Alice cannot work for Acme.", works, "denied"},
		{"Alice can't currently work for Acme.", works, "denied"},
		{"Alice never worked for Acme.", works, "denied"},
		{"Alice works for neither Acme.", works, "denied"},
		{"Alice works for Globex, not Acme.", works, "denied"},
		{"Alice doesn't work for Globex or Acme.", works, "denied"},
		{"Alice is not an employee of Acme.", Statement{Subject: "Alice", Predicate: "employee of",
			Objects: []string{"Acme"}}, "denied"},
	} {
		_, ended := c.s.Ended(c.text)
		denied := c.s.Denied(c.text)
		got := map[bool]string{true: "ended"}[ended] + map[bool]string{true: "denied"}[denied]
		errIf(t, got != c.want, "%q says %q about %v, want %q", c.text, got, c.s, c.want)
		h := ResolveFact(c.text, "2026-05-01", c.s)
		errIf(t, h.Ended != ended, "%q: the time says ended %v, the wording %v", c.text, h.Ended, ended)
	}
	_, both := works.Ended("Alice doesn't work for Acme any more.")
	errIf(t, !both || !works.Denied("Alice doesn't work for Acme any more."), "not any more ends and denies")
}

// TestSinceWhenAFactIsGone tells a start that is the day a fact stopped from one that is when it began.
func TestSinceWhenAFactIsGone(t *testing.T) {
	s := Statement{Subject: "Acme", Predicate: "uses", Objects: []string{"Slack"}}
	for text, want := range map[string]string{
		"As of 1 April 2026, Acme no longer uses Slack.":         "..2026-04-01",
		"As of today, Acme no longer uses Slack.":                "..2026-05-01",
		"Acme no longer uses Slack since 1 April 2026.":          "..2026-04-01",
		"Acme used Slack since 1 April 2024 but no longer does.": "2024-04-01..2026-05-01",
		"Acme was using Slack since 1 April 2024.":               "2024-04-01..2026-05-01",
	} {
		h := ResolveFact(text, "2026-05-01", s)
		errIf(t, h.ValidFrom+".."+h.ValidTo != want, "%q: %+v, want %s", text, h, want)
	}
}

// TestPredicatesInOtherAlphabets checks that predicates have a key in every alphabet, and one key for their forms.
func TestPredicatesInOtherAlphabets(t *testing.T) {
	seen := map[string]string{}
	for _, w := range []string{"εργάζεται σε", "αγόρασε", "работает в", "купил", "所属", "works for"} {
		k := PredKey(w)
		errIf(t, k == "" || seen[k] != "", "%q has the key %q, like %q", w, k, seen[k])
		seen[k] = w
	}
	errIf(t, PredKey("créé par") != PredKey("CREE PAR"), "créé par is %q", PredKey("créé par"))
	errIf(t, PredKey("Moved to") != PredKey("moves to"), "moved to is %q", PredKey("Moved to"))
}
