// Tests of taking parts of a standard over, of notes on decisions and of the history of a match.

package align

import (
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"

	alignv1 "github.com/gstamatakis95/argus-core/gen/go/argus/align/v1"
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

// offer finds an offer by its term.
func offer(t *testing.T, xs []Offer, term string) Offer {
	t.Helper()
	i := slices.IndexFunc(xs, func(x Offer) bool { return x.ID == term })
	if i < 0 {
		t.Fatalf("%s is not offered", term)
	}
	return xs[i]
}

// TestOffersKnowWhatIsThere looks at what schema.org has for a person, before and after a property is matched.
func TestOffersKnowWhatIsThere(t *testing.T) {
	f := newFixture(t)
	person, account := f.o.FindClass("contact"), f.o.FindClass("account")
	if x, err := f.al.Offers(f.ctx, person.ID, "schema"); err != nil || x.Term != "" || len(x.Properties) > 0 {
		t.Fatalf("offers without a match: %v %v", x, err)
	}
	if _, err := f.al.Taking(f.ctx, person.ID, "schema", "dana", []Take{{Term: "schema:email"}}); err == nil {
		t.Error("something was taken over without a match")
	}
	f.decide(&alignv1.DecideRequest{Id: person.ID, Vocab: "schema", Action: "accept", Term: "schema:Person"})
	f.decide(&alignv1.DecideRequest{Id: account.ID, Vocab: "schema", Action: "accept", Term: "schema:Organization"})
	x, err := f.al.Offers(f.ctx, person.ID, "schema")
	if err != nil {
		t.Fatal(err)
	}
	if o := offer(t, x.Properties, "schema:worksFor"); o.Range != account.ID || o.RangeLabel != "account" || o.From != nil {
		t.Errorf("worksFor: %+v", o)
	}
	if o := offer(t, x.Properties, "schema:birthDate"); o.Range != "date" || o.Name != "birth date" {
		t.Errorf("birthDate: %+v", o)
	}
	if o := offer(t, x.Properties, "schema:url"); o.Range != "string" || o.From == nil || o.From.ID != "schema:Thing" {
		t.Errorf("url: %+v", o)
	}
	if o := offer(t, x.Kinds, "schema:Patient"); o.Name != "patient" || o.Have != nil {
		t.Errorf("Patient: %+v", o)
	}
	f.likes(person.ID, x)
}

// likes checks that a property of the same name is matched instead of added, and then counts as there.
func (f *fixture) likes(person string, x *Offers) {
	t := f.t
	mail := offer(t, x.Properties, "schema:email")
	if mail.Like == nil || mail.Have != nil {
		t.Fatalf("email: %+v", mail)
	}
	plan, err := f.al.Taking(f.ctx, person, "schema", "dana", []Take{{Term: "schema:email"}, {Term: "schema:birthDate",
		Label: "born on", Range: "string"}, {Term: "schema:Patient"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Ops) != 2 || len(plan.Matches) != 3 || plan.Matches[0].ElementID != *mail.Like.ID {
		t.Fatalf("plan: %+v", plan)
	}
	if op := plan.Ops[0]; op["label"] != "born on" || op["range"] != "string" || op["domain"] != person {
		t.Errorf("birth date op: %v", op)
	}
	if op := plan.Ops[1]; op["op"] != "add_class" || op["parent"] != person || plan.Matches[2].Relation != "exactMatch" {
		t.Errorf("patient op: %v", op)
	}
	if _, err := f.al.Decide(f.ctx, plan.Matches[0]); err != nil {
		t.Fatal(err)
	}
	x, err = f.al.Offers(f.ctx, person, "schema")
	if err != nil {
		t.Fatal(err)
	}
	if o := offer(t, x.Properties, "schema:email"); o.Have == nil || o.Like != nil {
		t.Errorf("email after matching: %+v", o)
	}
	x, err = f.al.Offers(f.ctx, f.o.FindClass("account").ID, "schema")
	if err != nil {
		t.Fatal(err)
	}
	if o := offer(t, x.Properties, "schema:email"); o.Have != nil {
		t.Errorf("the email of a person is not one of an account: %+v", o)
	}
	if _, err := f.al.Taking(f.ctx, person, "schema", "dana", []Take{{Term: "schema:Ticket"}}); err == nil {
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
	for _, x := range [][5]string{{"accept", "schema:Person", "closeMatch", "", "dana"}, {"note", "", "", "agreed", "lee"},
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
