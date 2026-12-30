// Tests of whether a document names a thing.

package knowledge

import "testing"

// TestWhatADocumentNames asks for names that a text holds in some form, and for some that it does not.
func TestWhatADocumentNames(t *testing.T) {
	for _, c := range []struct {
		text, name string
		want       bool
	}{
		{"They moved to Leeds. Acme's office closed.", "Acme Corp", true},
		{"We use DataDog.", "Data Dog", true},
		{"IBM opened an office.", "International Business Machines", true},
		{"International Business Machines opened an office.", "IBM", true},
		{"Ana said that she left.", "Ana Silva", true},
		{"Η Μαρία μένει στην Αθήνα.", "Αθήνας", true},
		{"Η εταιρεία μετακόμισε στην πόλη.", "Athens", true},
		{"HP ships printers.", "HP", true},
		{"The company moved to Paris last year.", "Umbrella Inc", false},
		{"Initech Inc moved to Paris last year.", "Umbrella Inc", false},
		{"The shop ships printers.", "HP", false},
		{"Η εταιρεία μετακόμισε στην πόλη.", "Αθήνα", false},
		{"We spoke about the weather and the prices for next year.", "Zorblax Weather for Health and Sons", false},
		{"We spoke to the people of Health.", "Zorblax for Health", true},
		{"we spoke to the northwind people", "Zorblax Northwind", true},
	} {
		if got := NamingOf(c.text).Has(c.name); got != c.want {
			t.Errorf("%q in %q: %v", c.name, c.text, got)
		}
	}
	if !NamingOf("Paris").Has("Umbrella", "Paris SA") || !NamingOf("Paris").Has("") {
		t.Error("one of several names, or none asked for, is enough")
	}
}
