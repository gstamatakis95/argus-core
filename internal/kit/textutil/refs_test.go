// Tests of the names that number or code a thing.

package textutil

import "testing"

// TestParseRef reads names that hold a number or a code, and names that only look like it.
func TestParseRef(t *testing.T) {
	for _, c := range []struct {
		name, word string
		ref        bool
		random     bool
		capitals   bool
	}{
		{name: "#incident-123", word: "incident", ref: true},
		{name: "Incident #123", word: "incident", ref: true},
		{name: "INC0048213", word: "inc", ref: true, capitals: true},
		{name: "PAY-12", word: "pay", ref: true, capitals: true},
		{name: "#inc-2026-03-12-checkout-down", word: "inc", ref: true},
		{name: "Συμβάν 42", word: "συμβαν", ref: true},
		{name: "checkout-7f9c4-x2k", word: "checkout", ref: true, random: true},
		{name: "api-6d4cf56db6-kqzvb", word: "api", ref: true, random: true},
		{name: "550e8400-e29b-41d4-a716-446655440000", ref: true, random: true},
		{name: "9fceb02d0ae598e95dc970b74767f19372d61af8", ref: true, random: true},
		{name: "U024BE7LH", ref: true, random: true},
		{name: "Checkout"}, {name: "S3"}, {name: "log4j"}, {name: "k8s cluster"}, {name: "Ada Lovelace"}, {name: ""},
	} {
		r, ok := ParseRef(c.name)
		if ok != c.ref || r.Word != c.word || r.Random != c.random || r.Capitals != c.capitals {
			t.Errorf("%q read as %+v, %v", c.name, r, ok)
		}
	}
}

// TestSameCodes keeps numbered things apart and forgives how they are written.
func TestSameCodes(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"#incident-123", "Incident 123", true}, {"#incident-123", "#incidnet-123", true},
		{"#incident-123", "#incident-124", false}, {"checkout-7f9c4-x2k", "checkout-7f9c4-x2m", false},
		{"Northwind", "Nortwind", true}, {"Gate 7", "Gate", false},
	} {
		if SameCodes(c.a, c.b) != c.same {
			t.Errorf("%s and %s", c.a, c.b)
		}
	}
}
