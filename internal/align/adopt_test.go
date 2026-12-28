// Tests of taking parts of a standard over, of notes on decisions and of the history of a match.

package align

import (
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"

	alignv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/align/v1"
)

// TestStandardNamesAreSpoken writes the names of terms as people say them.
func TestStandardNamesAreSpoken(t *testing.T) {
	for in, want := range map[string]string{"legalName": "legal name", "vatID": "vat ID", "URLTemplate": "URL template",
		"LocalBusiness": "local business", "NGO": "NGO", "has authorized party": "has authorized party",
		"iso6523Code": "iso6523 code", "name": "name"} {
		if got := spoken(in); got != want {
			t.Errorf("%s is %q, not %q", in, got, want)
		}
	}
}

// offers reads what schema.org has for a class.
func (f *fixture) offers(id string) *Offers {
	f.t.Helper()
	x, err := f.al.Offers(f.ctx, id, "schema")
	if err != nil {
		f.t.Fatal(err)
	}
	return x
}

// offer writes an offer in one line: its name, what it holds, where it is inherited from, and ours that it meets.
func (f *fixture) offer(id, term string) string {
	f.t.Helper()
	x := f.offers(id)
	for _, o := range append(x.Properties, x.Kinds...) {
		if o.ID != term {
			continue
		}
		out := o.Name + ", " + o.RangeLabel
		if o.From != nil {
			out += ", from " + o.From.Label
		}
		if o.Have != nil {
			out += ", have " + o.Have.Label
		}
		if o.Like != nil {
			out += ", like " + o.Like.Label
		}
		return out
	}
	f.t.Fatalf("%s is not offered", term)
	return ""
}

// matched is a fixture whose contact and account are matched to schema.org.
func matched(t *testing.T) (f *fixture, contact, account string) {
	t.Helper()
	f = newFixture(t)
	contact, account = f.o.FindClass("contact").ID, f.o.FindClass("account").ID
	f.decide(&alignv1.DecideRequest{Id: contact, Vocab: "schema", Action: "accept", Term: "schema:Person"})
	f.decide(&alignv1.DecideRequest{Id: account, Vocab: "schema", Action: "accept", Term: "schema:Organization"})
	return f, contact, account
}

// TestNothingIsOfferedWithoutAMatch asks before anything is accepted.
func TestNothingIsOfferedWithoutAMatch(t *testing.T) {
	f := newFixture(t)
	id := f.o.FindClass("contact").ID
	if x := f.offers(id); x.Term != "" || len(x.Properties) > 0 {
		t.Errorf("offers: %v", x)
	}
	if _, err := f.al.Taking(f.ctx, id, "schema", "dana", []Take{{Term: "schema:email"}}); err == nil {
		t.Error("something was taken over")
	}
}

// TestOffersKnowWhatIsThere looks at what schema.org has for a person, before and after a property is matched.
func TestOffersKnowWhatIsThere(t *testing.T) {
	f, contact, account := matched(t)
	for term, want := range map[string]string{"schema:worksFor": "works for, account, like from",
		"schema:birthDate": "birth date, date", "schema:url": "url, string, from Thing",
		"schema:Patient": "patient, ", "schema:email": "email, string, like email"} {
		if got := f.offer(contact, term); got != want {
			t.Errorf("%s: %q, not %q", term, got, want)
		}
	}
	email := f.o.FindProperty("email", "data").ID
	f.decide(&alignv1.DecideRequest{Id: email, Vocab: "schema", Action: "accept", Term: "schema:email"})
	if got := f.offer(contact, "schema:email"); got != "email, string, have email" {
		t.Errorf("after matching: %q", got)
	}
	if got := f.offer(account, "schema:email"); got != "email, string" {
		t.Errorf("the email of a contact is not one of an account: %q", got)
	}
}

// TestTakingPlansOpsAndMatches takes over a property we have, a new one under another name, and a kind.
func TestTakingPlansOpsAndMatches(t *testing.T) {
	f, contact, _ := matched(t)
	plan, err := f.al.Taking(f.ctx, contact, "schema", "dana", []Take{{Term: "schema:email"},
		{Term: "schema:birthDate", Label: "born on", Range: "string"}, {Term: "schema:Patient"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Ops) != 2 || len(plan.Matches) != 3 {
		t.Fatalf("plan: %+v", plan)
	}
	if m := plan.Matches[0]; m.ElementID != f.o.FindProperty("email", "data").ID || m.Relation != "closeMatch" {
		t.Errorf("the email we have: %+v", m)
	}
	if op := plan.Ops[0]; op["label"] != "born on" || op["range"] != "string" || op["domain"] != contact {
		t.Errorf("birth date: %v", op)
	}
	if op := plan.Ops[1]; op["op"] != "add_class" || op["parent"] != contact {
		t.Errorf("patient: %v", op)
	}
	if plan.Matches[2].Relation != "exactMatch" {
		t.Errorf("patient: %+v", plan.Matches[2])
	}
	if _, err := f.al.Taking(f.ctx, contact, "schema", "dana", []Take{{Term: "schema:Ticket"}}); err == nil {
		t.Error("a term that is not offered was taken")
	}
}

// TestNotesAndHistory writes a note, changes a match and takes it back, and reads what happened.
func TestNotesAndHistory(t *testing.T) {
	f := newFixture(t)
	id := f.o.FindClass("person").ID
	say := func(action, term, relation, note, by string) connect.Code {
		_, code := f.decide(&alignv1.DecideRequest{Id: id, Vocab: "schema", Action: action, Term: term,
			Relation: relation, Note: note, Reviewer: by})
		return code
	}
	if say("note", "", "", "too early", "dana") != connect.CodeInvalidArgument {
		t.Error("a note without a decision")
	}
	for _, x := range [][5]string{{"accept", "schema:Person", "closeMatch", "", "dana"},
		{"note", "", "", "agreed", "lee"},
		{"accept", "schema:Person", "exactMatch", "", "dana"}, {"note", "schema:Person", "", "", "lee"},
		{"reject", "schema:Patient", "", "", "dana"}, {"reset", "", "", "", "dana"},
		{"no_match", "", "", "", "lee"}, {"note", "", "", "ours alone", "lee"}} {
		if code := say(x[0], x[1], x[2], x[3], x[4]); code != 0 {
			t.Fatalf("%v: %v", x, code)
		}
	}
	if n := f.element(f.view(nil), "class", "person").GetSlots()["schema"].GetNoMatch(); n.GetNote() != "ours alone" {
		t.Errorf("no equivalent: %v", n)
	}
	es, err := f.al.History(f.ctx, id, "schema")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range es {
		got = append(got, strings.TrimSpace(e.Action+" "+e.Label+" "+e.Note+" "+e.By))
	}
	want := []string{"note  ours alone lee", "no_match   lee", "taken_back Person", "rejected Patient  dana",
		"note Person  lee", "relation Person agreed dana", "note Person agreed lee", "accepted Person  dana"}
	if !slices.Equal(got, want) {
		t.Errorf("history:\n%s", strings.Join(got, "\n"))
	}
	if other, err := f.al.History(f.ctx, id, "fibo"); err != nil || len(other) != 0 {
		t.Errorf("fibo: %v %v", other, err)
	}
}
