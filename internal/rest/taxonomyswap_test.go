// A test that swaps the algorithms of taxonomies for ones that work in another way than those that come with argus: one
// that starts from a list it knows and goes down, one that learns from filed documents, and one that moves subjects.

package rest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/taxonomies"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// init adds the algorithms of this test to the stages.
func init() {
	algo.Register(taxonomies.Builders, "listed", "Goes down a list it knows.", struct{}{},
		func(taxonomies.Tools, struct{}) (taxonomies.Builder, error) { return listed{}, nil })
	algo.Register(taxonomies.Filers, "votes", "Learns which words documents under a subject have.", votes{Least: 3},
		func(_ taxonomies.Tools, v votes) (taxonomies.Filer, error) { return &v, nil })
	algo.Register(taxonomies.Keepers, "mover", "Puts a subject under another.", struct{}{},
		func(taxonomies.Tools, struct{}) (taxonomies.Keeper, error) { return mover{}, nil })
}

// listed is a builder that knows its subjects before it reads. It says which texts belong to the narrow ones alone, has
// one subject that no text is about, and goes deeper than it may.
type listed struct{}

// Build answers with the list.
func (listed) Build(_ context.Context, c *taxonomies.Corpus, _ taxonomies.Plan) ([]*taxonomies.Branch, error) {
	about := func(word string) []int {
		var out []int
		for i, t := range c.Texts {
			if strings.Contains(t.Body, word) {
				out = append(out, i)
			}
		}
		return out
	}
	deep := &taxonomies.Branch{Label: "Too deep", Texts: about("refund")}
	cards := &taxonomies.Branch{Label: "Cards", Under: []*taxonomies.Branch{deep}}
	return []*taxonomies.Branch{
		{Label: "Money", Under: []*taxonomies.Branch{{Label: "Refunds", Under: []*taxonomies.Branch{cards}}}},
		{Label: "Sign-in", Texts: about("password")},
		{Label: "Shipping", Texts: about("parcel")},
		{Label: "Plants"}}, nil
}

// votes is a filer that compares a text with every subject at once, by the words it learned from filed documents.
type votes struct {
	Least int `json:"least"`
	words map[string][]string
}

// Flat says that it looks at the whole tree.
func (*votes) Flat() bool { return true }

// Learn keeps the words of the documents under each subject.
func (*votes) Learn(ctx context.Context, _ *taxonomies.Tree, from taxonomies.Lessons) (json.RawMessage, error) {
	out := map[string][]string{}
	for sub, ids := range from.Filed {
		ts, err := from.Read(ctx, ids)
		if err != nil {
			return nil, err
		}
		for _, t := range ts {
			out[sub] = append(out[sub], strings.Fields(strings.ReplaceAll(t.Body, ".", ""))...)
		}
		slices.Sort(out[sub])
		out[sub] = slices.Compact(out[sub])
	}
	return json.Marshal(out)
}

// Recall takes the words back.
func (v *votes) Recall(learned json.RawMessage) error { return json.Unmarshal(learned, &v.words) }

// File answers with the subject that has the most words of a text, without a quote, and with one that is not there.
func (v *votes) File(_ context.Context, _ *taxonomies.Tree, ts []taxonomies.Text) ([][]taxonomies.Place, error) {
	out := make([][]taxonomies.Place, len(ts))
	for i, t := range ts {
		best, most := "", 0
		for sub, words := range v.words {
			n := 0
			for _, w := range words {
				if strings.Contains(t.Body, w) {
					n++
				}
			}
			if n > most {
				best, most = sub, n
			}
		}
		if most >= v.Least {
			out[i] = []taxonomies.Place{{Subject: "gone", Score: 1}, {Subject: best, Score: 0.42}}
		}
	}
	return out, nil
}

// mover is a keeper with one idea: what is about parcels belongs under money.
type mover struct{}

// Look has the idea without a key, as long as the subject is at the top.
func (mover) Look(_ context.Context, f *taxonomies.Findings) ([]taxonomies.Idea, error) {
	at := map[string]taxonomies.Subject{}
	for _, s := range f.Tree.Subjects {
		at[s.Label] = s
	}
	if at["Shipping"].ID == "" || at["Shipping"].Parent != "" {
		return nil, nil
	}
	return []taxonomies.Idea{{Kind: taxonomies.Other, Title: "Move Shipping", Reason: "It is paid for",
		Moves: []taxonomies.Move{{Op: "move", Subject: at["Shipping"].ID, Parent: at["Money"].ID}}}}, nil
}

// picks saves which algorithms the taxonomies run.
func (l client) picks(names map[string]string) {
	l.t.Helper()
	on := map[string]any{}
	for stage, name := range names {
		on[stage] = map[string]any{"name": name}
	}
	l.do(http.StatusOK, "PUT", "/ui/settings", nil, map[string]any{"settings": map[string]any{"algorithms": on}})
}

// scores counts the documents under a subject that the votes placed, and checks that each has a quote.
func (l client) scores(t *pb.Taxonomy, subject string) (int, int) {
	l.t.Helper()
	voted, got := 0, l.under(t, subject).Documents
	for _, d := range got {
		l.want(d.Quote != "" && d.By == pb.By_BY_ARGUS, "document %v", d)
		if d.Score == 0.42 {
			voted++
		}
	}
	return voted, len(got)
}

// TestTaxonomySwapsAlgorithms runs all of the work with the other algorithms, and goes back to the standard ones.
func TestTaxonomySwapsAlgorithms(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.picks(map[string]string{"taxonomy_build": "listed", "taxonomy_filing": "votes", "taxonomy_upkeep": "mover"})
	tax := l.drafted()
	at := map[string]*pb.Subject{}
	for _, s := range tax.Subjects {
		at[s.Label] = s
	}
	l.want(len(tax.Subjects) == 6 && tax.Measures.Levels == 3 && at["Refunds"].ParentId == at["Money"].Id,
		"tree %v", tax)
	l.want(at["Shipping"].ParentId == at["Money"].Id, "the keeper moved nothing: %v", tax)
	l.want(tax.Filed == 45 && at["Cards"].Documents == 15 && at["Plants"].Documents == 0, "filed %v", tax)
	voted, all := l.scores(tax, at["Cards"].Id)
	l.want(voted == 15 && all == 15, "%d of %d documents by what was learned", voted, all)

	l.changed(tax.Id, fmt.Sprintf(`{"remove":{"id":%q}}`, at["Sign-in"].Id))
	tax = l.taxonomy(tax.Id)
	l.letters("refund", 100, 5)
	tax = l.taxonomy(tax.Id)
	voted, all = l.scores(tax, at["Cards"].Id)
	l.want(voted == all && all >= 20, "after a change %d of %d by what was learned", voted, all)

	l.picks(map[string]string{"taxonomy_filing": "words"})
	tax = l.taxonomy(tax.Id)
	voted, all = l.scores(tax, at["Cards"].Id)
	l.want(voted == 0 && all == 20, "%d of %d documents are still where the other algorithm put them", voted, all)
}

// newly reads what was filed after a cursor to the end, a few documents at a time.
func (l client) newly(id, after string) ([]taxonomies.Filed, string) {
	l.t.Helper()
	var out []taxonomies.Filed
	for {
		got, next, err := l.d.Taxonomies.FiledAfter(l.t.Context(), scope.Default, id, after, 7)
		if err != nil {
			l.t.Fatal(err)
		}
		if len(got) == 0 {
			return out, next
		}
		out, after = append(out, got...), next
	}
}

// TestTaxonomyIsFollowed reads the subjects and what is filed as another domain does, and then only what is new.
func TestTaxonomyIsFollowed(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := l.drafted()
	tree, version, err := d.Taxonomies.Tree(t.Context(), scope.Default, tax.Id)
	l.want(err == nil && len(tree.Subjects) == 3 && len(tree.Subjects[0].Words) > 0, "tree %v %v", tree, err)
	all, at := l.newly(tax.Id, "")
	seen := map[string]bool{}
	for _, f := range all {
		l.want(!seen[f.DocID] && len(f.Places) == 1 && f.Places[0].Subject != "", "filed %v", f)
		seen[f.DocID] = true
	}
	l.want(len(all) == 45, "%d documents", len(all))

	doc, refunds := l.letters("garden", 0, 1)[0], l.on(tax, "refund").Id
	l.taxonomy(tax.Id)
	all, at = l.newly(tax.Id, at)
	l.want(len(all) == 1 && all[0].DocID == doc && len(all[0].Places) == 0, "one that fits nowhere: %v", all)

	l.sorted("PlaceDocument", fmt.Sprintf(`{"taxonomyId":%q,"documentId":%q,"subjectId":%q}`, tax.Id, doc, refunds),
		&pb.PlaceDocumentResponse{})
	all, at = l.newly(tax.Id, at)
	l.want(len(all) == 1 && all[0].Places[0].Subject == refunds && all[0].Places[0].ByPerson, "by a person: %v", all)
	all, _ = l.newly(tax.Id, at)
	l.want(len(all) == 0, "nothing is new: %v", all)

	l.changed(tax.Id, fmt.Sprintf(`{"edit":{"id":%q,"label":"Money back"}}`, refunds))
	_, now, err := d.Taxonomies.Tree(t.Context(), scope.Default, tax.Id)
	l.want(err == nil && now != version, "the version of a changed tree is the same")
}
