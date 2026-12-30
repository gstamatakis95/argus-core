// Setting up what a sample holds besides its documents. It comes last and counts from now, as if a team had begun to
// work with the documents today. Whatever takes long in a used namespace is done here at once, since a sample is small.

package samples

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"

	answertestsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	clustersv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	recordsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/records/v1"
	taxonomiesv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/align"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// writer is who sets the sample up.
var writer = &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN, Id: Author}

// setUp does everything. The questions and pages come at the end, since jobs work them out from all the rest.
func (r *replay) setUp(ctx context.Context) error {
	for _, step := range []struct {
		what string
		do   func(ctx context.Context) error
	}{{"files", r.drop}, {"team", r.team}, {"agents", r.agents}, {"statements", r.assert}, {"taxonomy", r.file},
		{"cluster", r.pin}, {"standards", r.match}, {"automations", r.automate}, {"pages", r.describe},
		{"tests", r.test}} {
		if err := step.do(ctx); err != nil {
			return fmt.Errorf("%s: %w", step.what, err)
		}
	}
	return nil
}

// drop reads the files as if somebody had dropped them. The records are taken in as documents that nothing is read
// from but the names they say: their fields say the rest, and captions are no sentences for the rules.
func (r *replay) drop(ctx context.Context) error {
	for _, f := range r.s.Files {
		if f.Kind != nil {
			continue
		}
		up, err := r.dropOne(ctx, f)
		if err != nil {
			return err
		}
		if err := r.Extraction.Learn(ctx, *up.DocID); err != nil {
			return err
		}
	}
	for _, f := range r.s.Files {
		if f.Kind == nil {
			continue
		}
		if _, err := r.dropOne(ctx, f); err != nil {
			return err
		}
		if err := r.sort(ctx, f.Kind.New()); err != nil {
			return fmt.Errorf("%s: %w", f.Name, err)
		}
	}
	return nil
}

// dropOne stores one file.
func (r *replay) dropOne(ctx context.Context, f File) (ingest.UploadView, error) {
	up, err := r.in.Read(ctx, ingest.Drop{Name: f.Name, Data: f.Data, By: Author})
	if err == nil && (up.Status != "done" || f.Kind == nil && up.DocID == nil) {
		why := "it holds nothing"
		if up.Error != nil {
			why = *up.Error
		}
		err = fmt.Errorf("%s was not read: %s", f.Name, why)
	}
	return up, err
}

// sort marks the records of the last file as read, and has their fields written to the graph.
func (r *replay) sort(ctx context.Context, want *recordsv1.Kind) error {
	docs, err := r.Docs.List(ctx, documents.Query{Current: true})
	if err != nil {
		return err
	}
	var ids []string
	for _, d := range docs {
		if r.docs[d.ID] == "" {
			ids = append(ids, d.ID)
		}
	}
	got, err := r.Extraction.Run(ctx, nil, "population", ids, &extraction.RunParams{Author: Author,
		Kept: r.s.kept(Source{})})
	if err != nil {
		return err
	}
	if store.Str(got, "status") != "done" {
		return fmt.Errorf("the records were not read: %s", store.Str(got, "error"))
	}
	return r.write(ctx, want)
}

// write sets the kind of the records, and writes their fields to the graph.
func (r *replay) write(ctx context.Context, want *recordsv1.Kind) error {
	if _, err := r.Records.CatchUp(ctx, r.sc, time.Time{}); err != nil {
		return err
	}
	have, err := r.Records.Kinds(ctx, r.sc)
	if err != nil {
		return err
	}
	at := slices.IndexFunc(have.Kinds, func(k *recordsv1.Kind) bool { return k.Author.GetId() != Author })
	if at < 0 {
		return errors.New("its records are of no kind")
	}
	m := &recordsv1.Kind{Id: have.Kinds[at].Id, Name: want.Name, NameField: want.NameField, Rules: want.Rules,
		Active: true}
	if _, err := r.Records.Set(ctx, r.sc, &recordsv1.SetKindRequest{Kind: m}, writer); err != nil {
		return err
	}
	_, err = r.Records.CatchUp(ctx, r.sc, time.Time{})
	return err
}

// fact finds the fact that holds or waits and says something about a thing.
func (r *replay) fact(ctx context.Context, x On) (string, error) {
	about, err := r.entity(ctx, x.About)
	if err != nil {
		return "", err
	}
	rows, err := r.k.Store().Rows(ctx, knowledge.Assertions, store.Query{Where: expr.And(
		expr.Eq("subject_id", about), expr.Eq("property_id", x.Says), expr.In("status", "committed", "pending"))})
	if err != nil {
		return "", err
	}
	what, _ := r.entity(ctx, x.What)
	for _, f := range rows {
		if what != "" && store.Str(f, "object_id") == what || what == "" && loose.Show(f["value"]) == x.What {
			return store.Str(f, "id"), nil
		}
	}
	return "", fmt.Errorf("the graph does not say that %s %s %s", x.About, x.Says, x.What)
}

// assert gives the reasoner its statements.
func (r *replay) assert(ctx context.Context) error {
	m := &reasonerv1.AssertRequest{Author: writer}
	for i := range r.s.Statements {
		m.Statements = append(m.Statements, r.s.Statements[i].New())
	}
	if len(m.Statements) == 0 {
		return nil
	}
	got, err := r.Reasoner.Assert(ctx, connect.NewRequest(m))
	if err == nil && !got.Msg.Committed {
		err = fmt.Errorf("they contradict: %v", got.Msg.Contradictions)
	}
	return err
}

// match looks for the terms of the standards, and accepts some of them.
func (r *replay) match(ctx context.Context) error {
	a, err := r.Aligner.For(ctx, r.sc)
	if err != nil {
		return err
	}
	if _, err := a.Refresh(ctx, Author); err != nil {
		return err
	}
	for _, x := range r.s.Standards {
		if _, err := a.Decide(ctx, align.Decision{ElementID: x.Element, Vocab: x.Vocab, Action: "accept", Term: x.Term,
			Relation: "closeMatch", By: x.By}); err != nil {
			return fmt.Errorf("%s: %w", x.Element, err)
		}
	}
	return nil
}

// file makes the taxonomy and files the documents under it.
func (r *replay) file(ctx context.Context) error {
	t := r.s.Taxonomy
	if t.Name == "" {
		return nil
	}
	if _, err := r.Taxonomies.Create(ctx, r.sc, &taxonomiesv1.CreateTaxonomyRequest{Name: t.Name, Purpose: t.Purpose,
		Depth: t.Depth, Content: t.Tree, Format: taxonomiesv1.Format_FORMAT_CSV}, writer); err != nil {
		return err
	}
	_, err := r.Taxonomies.CatchUp(ctx, r.sc, time.Now().Add(time.Minute))
	return err
}

// pin has the documents grouped for the first time, and keeps the patterns that the named documents follow as one
// cluster in the graph.
func (r *replay) pin(ctx context.Context) error {
	p := r.s.Pinned
	if p.Name == "" {
		return nil
	}
	docs, err := r.Docs.List(ctx, documents.Query{Current: true})
	if err != nil {
		return err
	}
	var ids []string
	for _, d := range docs {
		if strings.Contains(d.Title, p.Titled) {
			ids = append(ids, d.ID)
		}
	}
	view := &clustersv1.View{By: clustersv1.By_BY_WORDS}
	if _, err := r.Clusters.All(ctx, r.sc, view); err != nil {
		return err
	}
	got, err := r.Clusters.Find(ctx, r.sc, &clustersv1.FindClustersRequest{DocumentIds: ids})
	if err != nil {
		return err
	}
	if len(got.Patterns) == 0 {
		return fmt.Errorf("no pattern for the %d documents about %s", len(ids), p.Titled)
	}
	m := &clustersv1.PinClusterRequest{View: view, Id: got.Patterns[0].Id, Name: p.Name, LinkClassId: p.LinkClass}
	for _, x := range got.Patterns[1:] {
		m.WithIds = append(m.WithIds, x.Id)
	}
	_, err = r.Clusters.Pin(ctx, r.sc, m, writer)
	return err
}

// automate writes the rules. A live one runs for what changes from now on.
func (r *replay) automate(ctx context.Context) error {
	x, err := r.Rules.For(ctx, r.sc)
	if err != nil {
		return err
	}
	for _, a := range r.s.Automations {
		f := a.Rule.New()
		src, err := flow.WriteForm(*f)
		if err != nil {
			return err
		}
		if _, err := x.Save(ctx, Author, "", src, time.Time{}); err != nil {
			return err
		}
		if !a.Live {
			continue
		}
		if _, _, err := x.Publish(ctx, Author, f.Name, rules.Publishing{Now: true}); err != nil {
			return err
		}
	}
	return nil
}

// describe describes the live documents, which a job writes.
func (r *replay) describe(ctx context.Context) error {
	for i := range r.s.Pages {
		if _, err := r.LiveDocs.Put(ctx, r.sc, "", r.s.Pages[i].New(), writer); err != nil {
			return err
		}
	}
	return nil
}

// test writes the questions with what is right, and has them asked by jobs.
func (r *replay) test(ctx context.Context) error {
	w := r.s.Tests
	if w.Name == "" {
		return nil
	}
	d, err := r.Tests.PutDataset(ctx, r.sc.Tenant, &answertestsv1.Dataset{Name: w.Name, Description: w.Description,
		OnlyIn: r.sc.Namespace, By: writer})
	if err != nil {
		return err
	}
	qs := make([]*answertestsv1.Question, len(w.Questions))
	for i := range w.Questions {
		qs[i] = w.Questions[i].New()
	}
	if _, err := r.Tests.PutQuestions(ctx, r.sc.Tenant, d.Id, qs, writer); err != nil {
		return err
	}
	_, err = r.Tests.StartRun(ctx, r.sc, &answertestsv1.StartRunRequest{DatasetId: d.Id, Author: writer})
	return err
}
