// Tests of the way from a document to its facts.

package core

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	settingsv1 "github.com/gstamatakis95/argus-core/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-core/internal/extraction"
	"github.com/gstamatakis95/argus-core/internal/kit/config"
	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-core/internal/kit/docs"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
)

// TestLearnFromTwice queues the reading of one document twice.
func TestLearnFromTwice(t *testing.T) {
	all := config.Settings{Settings: &settingsv1.Settings{Extraction: &settingsv1.Extraction{
		ReadNew: proto.String("all")}}}
	ctx := scope.With(context.Background(), scope.Default)
	d, err := Open(ctx, Options{URL: dbtest.Database(t), Config: config.Config{Settings: all}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	g, err := d.IngestIn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id, err := g.Content(ctx, "Dana: Acme is on the Pro plan.", "transcript_text", "call-1", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if ps, err := d.Extraction.Progress(ctx, []string{id}); err != nil || !ps[id].Unread() {
			t.Errorf("the document is %v %v", ps[id], err)
		}
		if err := d.learnFrom(ctx, id, ""); err != nil {
			t.Error(err)
		}
	}
}

// TestEveryPartOfALongTableIsReadWithItsHeader reads a Confluence table that is stored in several passages by rules.
func TestEveryPartOfALongTableIsReadWithItsHeader(t *testing.T) {
	const rows = 200
	ctx := scope.With(context.Background(), scope.Default)
	d, err := Open(ctx, Options{URL: dbtest.Database(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	g, err := d.IngestIn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var page strings.Builder
	page.WriteString("<h1>Tickets</h1><table><tbody><tr><th>Ticket</th><th>Account</th><th>Priority</th></tr>")
	for i := range rows {
		fmt.Fprintf(&page, "<tr><td>TCK-%d</td><td>Juniper Retail Holdings</td><td>low</td></tr>", 1000+i)
	}
	page.WriteString("</tbody></table>")
	id, err := g.Content(ctx, page.String(), "confluence_storage", "tickets", "Tickets", nil)
	if err != nil {
		t.Fatal(err)
	}
	stored := extraction.StoredDocs{R: docs.Reader{Store: g.Library()}, Marks: extraction.NewMemMarks()}
	if parts, err := stored.Chunks(ctx, id); err != nil || len(parts) < 2 {
		t.Fatalf("the table is not cut: %d parts, %v", len(parts), err)
	}
	dx, err := extraction.ExtractDocument(ctx, stored, extraction.NewHeuristic(), id, &extraction.SchemaView{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, f := range dx.Facts {
		got[f.SubjectType+" "+f.Predicate]++
	}
	if want := map[string]int{"ticket account": rows, "ticket priority": rows}; !maps.Equal(got, want) {
		t.Errorf("read %v, want %v", got, want)
	}
}
