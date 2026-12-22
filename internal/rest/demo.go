// The demo seed (argus demo): the synthetic sample corpus of a gold set read through ingest, discovery and
// population, a small team with work in flight, the alerts demo and the first alignment suggestions, all through
// the Go domains.

package rest

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/alerts"
	"github.com/gstamatakis95/argus-core/internal/extraction"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/internal/review"
	"github.com/gstamatakis95/argus-core/ports/documents"
)

// DemoOptions say what the demo seeds.
type DemoOptions struct {
	GoldDir  string // the folder of the gold sets (benchmarks/gold)
	Domain   string // saas_support, insurance_claims, knowledge or temporal
	Alerts   bool   // also seed the alerts demo
	Backdate bool   // temporal only: learn each call the day after it took place
	Log      func(format string, args ...any)
}

// Demo fills an empty scope with the sample corpus and the demo team; a scope with documents is left as it is.
func (d *Domains) Demo(ctx context.Context, o DemoOptions) error {
	if o.Log == nil {
		o.Log = func(string, ...any) {}
	}
	if n, err := d.Docs.Count(ctx, documents.Query{}); err != nil || n > 0 {
		if n > 0 {
			o.Log("this database already has documents; serving it as it is")
		}
		return err
	}
	if err := d.demoData(ctx, o); err != nil {
		return err
	}
	if o.Alerts {
		got, err := d.Alerts.SeedDemo(ctx, demoPipeline{d: d})
		if err != nil {
			return err
		}
		b, _ := json.Marshal(got)
		o.Log("alerts: %s", b)
	}
	if err := d.demoRules(ctx, o.Log); err != nil {
		return err
	}
	a, err := d.Aligner.For(ctx, scoped(ctx))
	if err != nil {
		return err
	}
	if st, err := a.State(ctx); err != nil || st != nil {
		return err
	}
	st, err := a.Refresh(ctx, "demo")
	if err == nil {
		o.Log("alignment: %d candidate mappings", st.Suggestions)
	}
	return err
}

// demoData seeds the domain's data and its team: a demo of its own, else a gold set.
func (d *Domains) demoData(ctx context.Context, o DemoOptions) error {
	seeded, err := d.demoDomain(ctx, o)
	if err != nil || seeded {
		return err
	}
	return d.demoGoldSet(ctx, o)
}

// demoGoldSet seeds a gold-set domain: the corpus, the team and a review history to learn from.
func (d *Domains) demoGoldSet(ctx context.Context, o DemoOptions) error {
	dg, err := d.demoCorpus(ctx, o)
	if err != nil {
		return err
	}
	if err := d.demoTeam(ctx); err != nil {
		return err
	}
	n, err := d.demoLearning(ctx, dg)
	if err != nil {
		return err
	}
	o.Log("%d facts reviewed by the demo team, so the Learning screen has a history", n)
	return nil
}

// demoCorpus ingests the gold set's documents and runs discovery and population; it returns where each gold
// piece landed, for the known answers of the learning demo.
func (d *Domains) demoCorpus(ctx context.Context, o DemoOptions) (*demoGold, error) {
	if o.Domain != "saas_support" && o.Domain != "insurance_claims" {
		return nil, fmt.Errorf("demo domain %q is unknown (saas_support, insurance_claims, knowledge, temporal)",
			o.Domain)
	}
	dg, err := d.ingestLocated(ctx, filepath.Join(o.GoldDir, o.Domain+".json"))
	if err != nil {
		return nil, err
	}
	for _, kind := range []string{"discovery", "population"} {
		r, err := d.Extraction.Run(ctx, nil, kind, nil, &extraction.RunParams{Author: "demo"})
		if err != nil {
			return nil, err
		}
		o.Log("%s: %s %s", kind, store.Str(r, "status"), store.Str(r, "error"))
	}
	return dg, nil
}

// demoMembers are the demo team.
var demoMembers = [][2]string{{"George", "admin"}, {"Maria Keller", "steward"}, {"Tomás Ortiz", "curator"},
	{"Priya Nair", "curator"}, {"Lena Fischer", "viewer"}}

// demoTeam adds the demo team with owners, assignments and discussions (team.seed_demo).
func (d *Domains) demoTeam(ctx context.Context) error {
	r, err := d.R(ctx)
	if err != nil {
		return err
	}
	if ms, err := r.Members(ctx); err != nil || len(ms) > 0 {
		return err
	}
	for _, m := range demoMembers {
		if _, err := r.AddMember(ctx, m[0], m[1], "", "George"); err != nil {
			return err
		}
	}
	busy, err := d.busyClasses(ctx)
	if err != nil {
		return err
	}
	for i, who := range []string{"Maria Keller", "Tomás Ortiz", "Priya Nair", "Maria Keller"} {
		if i < len(busy) {
			if err := r.SetOwner(ctx, busy[i].ID, who, "George"); err != nil {
				return err
			}
		}
	}
	if err := demoWork(ctx, r); err != nil {
		return err
	}
	if err := d.demoEntityThread(ctx, r); err != nil {
		return err
	}
	if len(busy) > 0 {
		if err := demoClassThread(ctx, r, busy[0]); err != nil {
			return err
		}
	}
	if err := d.demoProposal(ctx, r, busy); err != nil {
		return err
	}
	return demoViews(ctx, r)
}

// busyClasses lists the active classes by how many entities they have, most first.
func (d *Domains) busyClasses(ctx context.Context) ([]*registry.ClassDef, error) {
	reg, err := d.Reg(ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	k, err := d.K(ctx)
	if err != nil {
		return nil, err
	}
	ents, err := k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.Eq("status", "active")})
	if err != nil {
		return nil, err
	}
	n := map[string]int{}
	for _, e := range ents {
		n[store.Str(e, "class_id")]++
	}
	cs := o.ActiveClasses()
	sort.SliceStable(cs, func(i, j int) bool { return cs[i].Label < cs[j].Label })
	sort.SliceStable(cs, func(i, j int) bool { return n[cs[i].ID] > n[cs[j].ID] })
	return cs, nil
}

// demoWork assigns the top facts of the queue and starts a discussion on the first.
func demoWork(ctx context.Context, r *review.Review) error {
	q, err := r.WorkQueue(ctx, review.QueueQuery{Actor: "George", Limit: 8, Order: "classic"})
	if err != nil {
		return err
	}
	var facts []review.TagTarget
	for _, it := range q.Items {
		if it.Kind == "fact" && len(facts) < 3 {
			facts = append(facts, review.TagTarget{Kind: "fact", ID: it.ID})
		}
	}
	if len(facts) == 0 {
		return nil
	}
	note := "Please check these against the call"
	if _, err := r.Assign(ctx, facts, "Tomás Ortiz", note, "Maria Keller"); err != nil {
		return err
	}
	t, err := r.Comment(ctx, "fact", facts[0].ID, "The customer corrects this later in the same call. @[Tomás Ortiz] "+
		"can you read the transcript to the end?", "", "Maria Keller")
	if err != nil {
		return err
	}
	_, err = r.Comment(ctx, "fact", facts[0].ID, "Reading it now. I think the later value is the right one.",
		store.Str(t, "id"), "Tomás Ortiz")
	return err
}

// demoClassThread opens and resolves a discussion on the busiest class.
func demoClassThread(ctx context.Context, r *review.Review, c *registry.ClassDef) error {
	t, err := r.Comment(ctx, "class", c.ID, fmt.Sprintf("The definition of “%s” is one line. Does it include ones "+
		"that are closed or cancelled? People in support will assume it does.", c.Label), "", "Lena Fischer")
	if err != nil {
		return err
	}
	if _, err := r.Comment(ctx, "class", c.ID, "It does. I will say so in the definition.", store.Str(t, "id"),
		"Maria Keller"); err != nil {
		return err
	}
	_, err = r.Resolve(ctx, store.Str(t, "id"), true, "Maria Keller")
	return err
}

// demoPipeline reads the alerts demo's calls through ingest and population, and accepts facts through review.
type demoPipeline struct {
	d *Domains
}

var _ alerts.Pipeline = demoPipeline{}

// Read ingests one call and extracts facts from it.
func (p demoPipeline) Read(ctx context.Context, c alerts.DemoCall) error {
	g, err := p.d.G(ctx)
	if err != nil {
		return err
	}
	turn := map[string]any{"speaker": c.Speaker, "role": c.Role, "text": c.Text}
	b, _ := json.Marshal(map[string]any{"id": c.Ref, "date": c.Date, "title": c.Title, "turns": []any{turn}})
	id, err := g.Content(ctx, string(b), "transcript_json", c.Ref, "", nil)
	if err != nil {
		return err
	}
	_, err = p.d.Extraction.Run(ctx, nil, "population", []string{id}, &extraction.RunParams{Author: "demo"})
	return err
}

// Accept tags a fact accepted on a person's word.
func (p demoPipeline) Accept(ctx context.Context, factID, by string) error {
	r, err := p.d.R(ctx)
	if err != nil {
		return err
	}
	_, err = r.Tag(ctx, "fact", factID, "ACCEPTED", strings.TrimSpace(by))
	return err
}
