// Tests of what the samples say: every fact is in the words of its document, and in the terms of the ontology.

package samples

import (
	"html"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/docs"
)

// heading and row match what the guide to every feature lists: a heading, and a feature under it.
var (
	heading = regexp.MustCompile(`<h2 id="[^"]*">([^<]+)</h2>`)
	row     = regexp.MustCompile(`<tr><td>(.+?)</td>`)
	tag     = regexp.MustCompile(`<[^>]+>`)
)

// features are the features of the guide by the heading that each is under.
func features(t *testing.T) map[string]string {
	t.Helper()
	page, err := fs.ReadFile(docs.Files, "pages/features.html")
	if err != nil {
		t.Fatal(err)
	}
	text, _, _ := strings.Cut(string(page), `<h2 id="not-in-argus"`)
	out, under := map[string]string{}, ""
	for line := range strings.SplitSeq(text, "\n") {
		if m := heading.FindStringSubmatch(line); m != nil {
			under = html.UnescapeString(m[1])
		}
		if m := row.FindStringSubmatch(line); m != nil && !strings.HasPrefix(m[1], "<code>") {
			out[html.UnescapeString(tag.ReplaceAllString(m[1], ""))] = under
		}
	}
	return out
}

// TestEveryFeatureHasDemoData keeps the first sample complete: a feature of the guide is shown by a stop of its tour,
// or the sample says why it cannot be. So whoever adds a feature adds something to try it on.
func TestEveryFeatureHasDemoData(t *testing.T) {
	s, all := All()[0], features(t)
	if len(all) < 45 {
		t.Fatalf("only %d features were found in the guide", len(all))
	}
	shown, headings := map[string]bool{}, slices.Collect(maps.Values(all))
	for _, step := range s.Tour {
		if !slices.Contains(headings, step.Part) || len(step.Shows) == 0 {
			t.Errorf("the stop %q is under no heading of the guide, or shows nothing", step.Title)
		}
		for _, f := range step.Shows {
			shown[f] = true
		}
	}
	for f := range all {
		if shown[f] == (s.Elsewhere[f] != "") {
			t.Errorf("give %q data and a stop in the tour of %s, or a reason under elsewhere, and not both", f, s.ID)
		}
		delete(shown, f)
	}
	for f := range s.Elsewhere {
		if all[f] == "" {
			t.Errorf("the guide has no feature %q", f)
		}
	}
	for f := range shown {
		t.Errorf("the guide has no feature %q", f)
	}
}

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
