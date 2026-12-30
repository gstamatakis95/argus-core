// Tests of clusters by groups that are there already, over the real domains: the fields of records and the subjects of
// a taxonomy, with a person who moves a document and a view inside one subject.

package rest

import (
	"context"
	"fmt"
	"testing"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	taxonomiesv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/clusters"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
)

// TestClustersByField uploads records and groups them by one of their fields, and by the kind of their source.
func TestClustersByField(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	for n := range 12 {
		l.do(201, "POST", "/documents", nil, map[string]any{"format": "json", "ref": fmt.Sprintf("event-%d", n),
			"content": fmt.Sprintf(`{"event":"e%d","rule":{"severity":%q},"host":"h%d"}`, n,
				[]string{"high", "low", "low"}[n%3], n)})
	}
	l.report("signin", 1)
	list := &pb.ListClusterSourcesResponse{}
	l.want(l.grouped("ListClusterSources", `{}`, list) == 200 && len(list.Sources) == 5, "sources %v", list)
	l.want(list.Sources[0].By == pb.By_BY_SUBJECT && list.Sources[0].Missing != "", "subjects %v", list.Sources[0])
	var names []string
	for _, c := range list.Sources[3].Choices {
		names = append(names, c.Of)
	}
	l.want(fmt.Sprint(names) == "[field:rule.severity]", "fields %v", names)
	got := l.clusters(`{"by":"BY_FIELD","of":"field:rule.severity"}`)
	l.want(len(got.Topics) == 3 && got.Topics[0].Label == "low" && got.Topics[0].Documents == 8 &&
		got.Topics[2].Rest == pb.Rest_REST_NONE && got.OfName == "rule.severity", "groups %v", got)
	one := l.clusters(`{"inside":{"by":"BY_FIELD","of":"field:rule.severity","label":"high"}}`)
	l.want(one.Documents == 4 && one.AllDocuments == 13 && one.InsideName == "high", "inside %v", one)
}

// TestClustersBySubject drafts a taxonomy and groups the documents by its subjects. A document counts where a person
// put it.
func TestClustersBySubject(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := l.drafted()
	refunds := l.on(tax, "refund")
	list := &pb.ListClusterSourcesResponse{}
	l.want(l.grouped("ListClusterSources", `{}`, list) == 200 && len(list.Sources[0].Choices) == 1, "%v", list)
	of := list.Sources[0].Choices[0].Of
	l.want(of == tax.Id && list.Sources[0].Choices[0].Name == "Letters", "%v", list.Sources[0])
	view := fmt.Sprintf(`{"by":"BY_SUBJECT","of":%q}`, of)
	before := l.clusters(view)
	l.want(before.Documents == 45 && before.Levels >= 1 && len(before.Topics) >= 3, "%v", before)
	was := topicOf(before, refunds.Id)
	l.want(was != nil && was.Name == refunds.Label && was.Documents >= 13, "%v", was)
	moved := l.letters("garden", 0, 1)[0]
	l.taxonomy(tax.Id)
	l.sorted("PlaceDocument", fmt.Sprintf(`{"taxonomyId":%q,"documentId":%q,"subjectId":%q,"author":{"id":"dana"}}`,
		of, moved, refunds.Id), &taxonomiesv1.PlaceDocumentResponse{})
	after := l.clusters(view)
	l.want(topicOf(after, refunds.Id).Documents == was.Documents+1, "%v after %v", topicOf(after, refunds.Id), was)
	usual, found := l.clusters(`{}`), l.clusters(`{"topics":2}`)
	l.want(usual.View.By == pb.By_BY_SUBJECT && usual.View.Of == of, "a taxonomy goes first: %v", usual.View)
	l.want(found.View.By == pb.By_BY_WORDS && len(found.Topics) == 2, "a number means found topics: %v", found.View)
	inside := l.clusters(fmt.Sprintf(`{"inside":{"by":"BY_SUBJECT","of":%q,"label":%q}}`, of, refunds.Id))
	l.want(inside.Documents == was.Documents+1 && inside.InsideName == refunds.Label, "%v", inside)
	l.want(l.grouped("GetClusters", `{"view":{"by":"BY_SUBJECT","of":"tax_gone"}}`, after) == 400, "a lost taxonomy")
}

// topicOf is the topic with a label.
func topicOf(c *pb.Clusters, label string) *pb.Topic {
	for _, t := range c.Topics {
		if t.Label == label {
			return t
		}
	}
	return nil
}

// TestGroupsMeasuredByMeaning compares groups that are there already by meaning once a model has read the documents,
// and finds topics by meaning inside one of them.
func TestGroupsMeasuredByMeaning(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	m := &reader{}
	d.Clusters.Embedder = func(context.Context) (docs.Embedder, error) { return m, nil }
	for n := 1; n <= 5; n++ {
		l.report("signin", n)
		l.report("backup", 100+n)
	}
	view := `{"by":"BY_FIELD","of":"source"}`
	got := l.clusters(view)
	l.want(got.Reading == nil && len(got.Topics) == 1 && got.Topics[0].Documents == 10, "%v", got)
	l.follows(clusters.ReadKind)
	got = l.clusters(view)
	l.want(m.read == 2 && got.Topics[0].Measures.Spread > 0.2, "read %d: %v", m.read, got)
	inside := l.clusters(fmt.Sprintf(
		`{"by":"BY_MEANING","topics":2,"inside":{"by":"BY_FIELD","of":"source","label":%q}}`,
		got.Topics[0].Label))
	l.want(m.read == 2 && len(inside.Topics) == 2 && inside.Topics[0].Measures.Separation > 0.9, "%v", inside)
}
