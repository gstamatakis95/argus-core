// Tests of what the samples say: every fact is in the words of its document, and in the terms of the ontology.

package samples

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// TestFactsAreInTheirDocuments holds every quote to its text, and what it says to the quote.
func TestFactsAreInTheirDocuments(t *testing.T) {
	for _, s := range All() {
		for _, x := range s.Sources {
			for _, f := range x.Facts {
				if !strings.Contains(x.Text, f.Quote) {
					t.Errorf("%s does not say %q", x.ID, f.Quote)
				}
				if !strings.Contains(f.Quote, f.What) {
					t.Errorf("%s: %q is not in %q", x.ID, f.What, f.Quote)
				}
				for _, day := range []string{f.From, f.To} {
					if _, err := time.Parse(time.DateOnly, day); day != "" && err != nil {
						t.Errorf("%s: %q is not a day", x.ID, day)
					}
				}
			}
		}
	}
}

// TestFactsFitTheOntology checks that every fact is about a known thing and uses a property that takes what it says.
func TestFactsFitTheOntology(t *testing.T) {
	for _, s := range All() {
		class := map[string]string{}
		for id, names := range s.Things {
			if !slices.ContainsFunc(s.Ontology.Classes, func(c Class) bool { return c.ID == id }) {
				t.Errorf("there is no class %s", id)
			}
			for _, n := range names {
				class[n] = id
			}
		}
		for _, x := range s.Sources {
			for _, f := range x.Facts {
				link := slices.ContainsFunc(s.Ontology.Relations, func(p Property) bool { return p.ID == f.Says })
				value := slices.ContainsFunc(s.Ontology.Attributes, func(p Property) bool { return p.ID == f.Says })
				if class[f.About] == "" || link != (class[f.What] != "") || link == value {
					t.Errorf("%s: %s %s %s does not fit", x.ID, f.About, f.Says, f.What)
				}
			}
		}
	}
}

// TestSourcesArePublished checks that every document names where it is from and is not from the future.
func TestSourcesArePublished(t *testing.T) {
	for _, s := range All() {
		for _, x := range s.Sources {
			if !strings.HasPrefix(x.URL, "https://") || x.Known.Before(x.Day) || x.Known.After(time.Now()) {
				t.Errorf("%s: %s, %s, %s", x.ID, x.URL, x.Day, x.Known)
			}
			if first, _, _ := strings.Cut(x.Text, "\n"); first != "# "+x.Title {
				t.Errorf("%s is headed %q", x.ID, first)
			}
		}
	}
}
