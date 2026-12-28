// The document layer by itself: a file goes in and a question is answered, without a model and without any table of the
// knowledge layer in the database.

package ingest

import (
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"

	"connectrpc.com/connect"

	ingestv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ingest/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// TestTheDocumentLayerAnswersByItself drops a file, searches it, and searches it as it was before it was deleted.
func TestTheDocumentLayerAnswersByItself(t *testing.T) {
	e := open(t)
	v := e.drop(t, Drop{Name: "plans.md", By: "George",
		Data: []byte("# Plans\n\nAcme runs on the Summit plan.\n\n# Support\n\nGlobex asked for bulk export.\n")})
	h := &Handler{G: e.g}
	ask := func(q string, whole bool) []*ingestv1.SearchHit {
		return must(h.Search(e.ctx, connect.NewRequest(&ingestv1.SearchRequest{Query: q, Whole: whole}))).Msg.GetHits()
	}
	hits := ask("which plan is Acme on", false)
	check(t, all(len(hits) > 0), "nothing found")
	p, d := hits[0].GetPassage(), hits[0].GetDocument()
	check(t, all(strings.Contains(p.GetText(), "Summit"), d.GetId() == basic.Deref(v.DocID), d.GetBody() == "",
		hits[0].GetMethods()["lexical"].GetRank() == 1, hits[0].GetMethods()["vector"].GetRank() > 0), "%v", hits)
	check(t, all(len(ask("bulk export", true)) == 1), "whole documents")

	stored := bitemporal.Today()
	_ = must(e.g.DeleteDocument(e.ctx, d.GetId(), "George", "human", false))
	check(t, all(len(ask("Summit plan", false)) == 0), "a deleted document is found")
	past := must(e.g.Library().Search(e.ctx, e.g.st.Scope(), documents.SearchQuery{Text: "Summit plan",
		At: documents.At{Recorded: stored}}))
	check(t, all(len(past) > 0), "the past does not find it")
}
