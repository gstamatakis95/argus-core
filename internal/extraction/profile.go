// The profile discovery. It reads the documents openly once, counts in which relations and attributes each type word
// takes part, and joins and places the words by those profiles (profile_classes.go). Then it reads again with the
// draft ontology in hand, adds what the first reading missed, and builds the ontology from both. How it observes,
// names and proposes is shared with the evidence discovery, and it runs without a model.

package extraction

import (
	"context"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// ProfileParams tune the profile discovery. The first ones mean what they mean in Params.
type ProfileParams struct {
	MinInstances    int     `json:"min_instances"`
	MinDocs         int     `json:"min_docs"`
	MinPairs        int     `json:"min_pairs"`
	LinkPairs       int     `json:"link_pairs"`
	SynContainment  float64 `json:"syn_containment"`
	CoverShare      float64 `json:"cover_share"`
	PairOverlap     float64 `json:"pair_overlap"`
	FunctionalShare float64 `json:"functional_share"`
	MaxPasses       int     `json:"max_passes"`
	EmbedNeighbours float64 `json:"embed_neighbours"`
	SameProfile     float64 `json:"same_profile"`
	AskProfile      float64 `json:"ask_profile"`
	SharedInstances float64 `json:"shared_instances"`
	MinRelations    int     `json:"min_relations"`
	MinUses         int     `json:"min_uses"`
	SplitSides      bool    `json:"split_sides"`
	SecondReading   bool    `json:"second_reading"`
	WholeTree       bool    `json:"propose_tree"`
}

// DefaultProfileParams are the tuned ones.
func DefaultProfileParams() ProfileParams {
	d := DefaultParams()
	return ProfileParams{MinInstances: d.MinInstances, MinDocs: d.MinDocs, MinPairs: d.MinPairs,
		LinkPairs: d.LinkPairs, SynContainment: d.SynContainment, CoverShare: d.CoverShare, PairOverlap: d.PairOverlap,
		FunctionalShare: d.FunctionalShare, MaxPasses: d.MaxPasses, EmbedNeighbours: d.EmbedNeighbours,
		SameProfile: 0.7, AskProfile: 0.4, SharedInstances: 0.2, MinRelations: 2, MinUses: 3, SplitSides: true,
		SecondReading: true}
}

// Check refuses the shares and counts that the algorithm cannot work with.
func (p ProfileParams) Check() error {
	if p.SameProfile <= 0 || p.SameProfile > 1 || p.AskProfile < 0 || p.AskProfile > p.SameProfile {
		return errors.New("same_profile must be above 0 and at most 1, and ask_profile between 0 and same_profile")
	}
	if p.SharedInstances < 0 || p.SharedInstances > 1 {
		return errors.New("shared_instances must be between 0 and 1")
	}
	if p.MinRelations < 1 || p.MinUses < 1 {
		return errors.New("min_relations and min_uses must be at least 1")
	}
	return nil
}

// draftSeed seeds the ids of the draft, which is thrown away, so that they do not depend on the ids of the proposal.
const draftSeed = 1

// profiler is one profile discovery over a set of documents.
type profiler struct {
	*Discovery
	pp ProfileParams
}

// newProfiler prepares a profile discovery.
func newProfiler(in DiscoveryInput, pp ProfileParams) *profiler {
	return &profiler{pp: pp, Discovery: newDiscovery(in.Docs, in.Registry, in.Review, in.Reader, Params{
		MinInstances: pp.MinInstances, MinDocs: pp.MinDocs, MinPairs: pp.MinPairs, LinkPairs: pp.LinkPairs,
		SynContainment: pp.SynContainment, CoverShare: pp.CoverShare,
		PairOverlap: pp.PairOverlap, FunctionalShare: pp.FunctionalShare,
		MaxPasses: pp.MaxPasses, EmbedNeighbours: pp.EmbedNeighbours, WholeTree: pp.WholeTree,
		AutoApply: in.AutoApply, Views: 1})}
}

// Run reads the documents twice, proposes the change set and, with auto-apply, applies it.
func (p *profiler) Run(ctx context.Context, docIDs []string, runID, author string) (*Result, error) {
	if author == "" {
		author = "discovery"
	}
	o, err := p.reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	if err := p.loadRules(ctx); err != nil {
		return nil, err
	}
	dxs, err := p.Gather(ctx, p.backend, docIDs, o)
	if err != nil {
		return nil, err
	}
	p.build(ctx, dxs, o)
	added := 0
	if p.pp.SecondReading && p.err == nil {
		if added, err = p.readAgain(ctx, dxs, docIDs, o); err != nil {
			return nil, err
		}
		if added > 0 {
			p.build(ctx, dxs, o)
		}
	}
	if p.err != nil {
		return nil, p.err
	}
	stats := p.stats()
	stats["second_reading"] = added
	return p.proposer().propose(ctx, o, p.Ops(ctx, o), proposal{algorithm: "profile", documents: len(docIDs),
		runID: runID, author: author, stats: stats})
}

// build makes the classes, their hierarchy and the properties from what was read.
func (p *profiler) build(ctx context.Context, dxs []*DocExtraction, o *registry.Ontology) {
	p.dxs, p.split = dxs, nil
	p.observe(dxs)
	p.profileClasses(ctx, o)
	p.hierarchy(ctx)
	if p.pp.SplitSides {
		p.splitSides()
		p.observe(dxs)
	}
	p.properties(ctx, o)
}

// readAgain reads the documents with the draft ontology and adds what is new to the first reading. It returns how many
// facts and mentions that was.
func (p *profiler) readAgain(ctx context.Context, dxs []*DocExtraction, docIDs []string, o *registry.Ontology) (int,
	error) {
	draft := o.Copy()
	for _, it := range p.Ops(textutil.WithIDs(ctx, draftSeed), o) {
		_, err := draft.Apply(store.Normalize(it.op).(map[string]any), "agent")
		var oe *registry.OpError
		if err != nil && !errors.As(err, &oe) {
			return 0, err
		}
	}
	view, err := SchemaViewOf(ctx, draft, p.review, false, lexiconOf(dxs))
	if err != nil {
		return 0, err
	}
	prefetch(ctx, p.docs, p.backend, docIDs, view, false)
	added := 0
	for i, id := range docIDs {
		dx, err := ExtractDocument(ctx, p.docs, p.backend, id, view)
		if err != nil {
			return 0, err
		}
		added += dxs[i].add(dx) + p.link(dxs[i])
	}
	return added, nil
}

// link gives a thing its type where the draft has a class named like the fact. When "office" is a class, "office: Graz"
// says that Graz is an office, so the fact is a relation to it and no longer a text about its subject. It returns how
// many facts it changed.
func (p *profiler) link(dx *DocExtraction) int {
	n := 0
	for i, f := range dx.Facts {
		word, name := textutil.NormLabel(f.Predicate), f.target()
		if (f.HasObject && f.ObjectType != "") || p.t2c[word] == "" || !properName(name) {
			continue
		}
		if dtype, _ := knowledge.Normalize(name, f.Datatype); dtype != "string" {
			continue
		}
		c := *f
		c.Object, c.HasObject, c.ObjectType, c.Value, c.HasValue, c.Datatype = name, true, word, "", false, ""
		dx.Facts[i] = &c
		n++
	}
	return n
}

// properName tells whether a value reads as a name: it starts with a capital letter and says more than a word in
// capitals, which is a code.
func properName(v string) bool {
	r, _ := utf8.DecodeRuneInString(v)
	return unicode.IsUpper(r) && strings.ToUpper(v) != v
}

// readKey identifies a fact of a document whichever reading it comes from: two readings may quote it differently.
type readKey struct{ subject, pred, target, status string }

// readKeyOf is a fact's key.
func readKeyOf(f *RawFact) readKey {
	return readKey{textutil.EntityKey(f.Subject), knowledge.PredKey(f.Predicate), textutil.EntityKey(f.target()),
		f.Status}
}

// add takes over the facts and mentions of another reading of the same document that this one lacks, and the types it
// gives to mentions that had none. It returns how many there were.
func (dx *DocExtraction) add(o *DocExtraction) int {
	n := 0
	facts := map[readKey]bool{}
	for _, f := range dx.Facts {
		facts[readKeyOf(f)] = true
	}
	for _, f := range o.Facts {
		if !facts[readKeyOf(f)] {
			facts[readKeyOf(f)] = true
			dx.Facts = append(dx.Facts, f)
			n++
		}
	}
	at := map[[2]int]int{}
	for i, m := range dx.Mentions {
		at[[2]int{m.Start, m.End}] = i
	}
	for _, m := range o.Mentions {
		i, ok := at[[2]int{m.Start, m.End}]
		switch {
		case !ok:
			dx.Mentions = append(dx.Mentions, m)
			n++
		case dx.Mentions[i].TypeLabel == "" && m.TypeLabel != "":
			dx.Mentions[i].TypeLabel = m.TypeLabel
			n++
		}
	}
	return n
}
