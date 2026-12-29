// The stages of extraction whose algorithms can be swapped: the reader that turns text into mentions and facts, the
// discovery that proposes the ontology from them, and the population that maps them to the ontology. The service and
// the benchmarks reach each one through its interface here, so another algorithm registers itself and is chosen by
// name (package algo).

package extraction

import (
	"context"
	"errors"

	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// readerInput is what a reader is built from. Config holds what belongs to the run and not to the algorithm: the
// models the request chose, its budget and its id. Gen is nil when no model may be called.
type readerInput struct {
	Gen    llmgateway.Generator
	Config modelConfig
}

// readers are the algorithms that read text.
var readers = algo.NewStage[readerInput, Backend]("reader", "heuristic")

// readerParams are the parameters of the model reader.
type readerParams struct {
	Gleanings int  `json:"gleanings"`
	Readings  int  `json:"readings"`
	Workers   int  `json:"workers"`
	ValidTime bool `json:"read_valid_time"`
	Examples  int  `json:"examples"`
	Relations int  `json:"relations"`
	Questions bool `json:"questions"`
	TreeBlock int  `json:"tree_block"`
}

// Check refuses numbers that the reader cannot work with.
func (p readerParams) Check() error {
	if p.Examples < 0 || p.Relations < 0 || p.TreeBlock < 0 {
		return errors.New("examples, relations and tree_block must not be negative")
	}
	if p.TreeBlock > 0 && p.TreeBlock < 5 {
		return errors.New("tree_block must be 0 or at least 5")
	}
	return nil
}

// Discoverer proposes changes to the ontology from documents. Run records them as a change set.
type Discoverer interface {
	Run(ctx context.Context, docIDs []string, runID, author string) (*Result, error)
}

// DiscoveryInput is what a discovery is built from. With AutoApply the change set is applied at once, else it waits
// for a person.
type DiscoveryInput struct {
	Docs      Docs
	Registry  *registry.Store
	Review    knowledge.Review
	Reader    Backend
	AutoApply bool
}

// Discoveries are the algorithms that find the ontology.
var Discoveries = algo.NewStage[DiscoveryInput, Discoverer]("discovery", "evidence")

// Populator reads documents into facts on the ontology. Unmapped is what the last run had no place for.
type Populator interface {
	Run(ctx context.Context, docIDs []string, runID string) (map[string]any, error)
	Unmapped() []store.Row
}

// PopulationInput is what a population is built from. With HoldLowConfidence unsure facts wait for a person.
// Solved are the examples for the reader in place of those that people confirmed here.
type PopulationInput struct {
	Docs              Docs
	Registry          *registry.Store
	Knowledge         *knowledge.Knowledge
	Reader            Backend
	HoldLowConfidence bool
	Solved            []Solved
}

// Populations are the algorithms that map what was read to the ontology.
var Populations = algo.NewStage[PopulationInput, Populator]("population", "mapping")

// init registers the algorithms of this package.
func init() {
	algo.Register(readers, "heuristic", "Reads with patterns and word lists. Calls no model.", struct{}{},
		func(readerInput, struct{}) (Backend, error) { return NewHeuristic(), nil })
	d := defaultModelConfig()
	algo.Register(readers, "model", "Reads with a language model, several times when readings is above 1.",
		readerParams{Gleanings: d.Gleanings, Readings: d.Views, Workers: d.Workers, ValidTime: d.ValidTime}, newReader)
	algo.Register(Discoveries, "evidence", "Proposes a class or property once enough documents support it. With "+
		"several readings the majority decides.", DefaultParams(),
		func(in DiscoveryInput, p Params) (Discoverer, error) {
			p.AutoApply = in.AutoApply
			return newDiscovery(in.Docs, in.Registry, in.Review, in.Reader, p), nil
		}, algo.Label{Title: "Standard"})
	algo.Register(Discoveries, "profile", "Groups words by the relations they take part in, then reads again with "+
		"the draft ontology to catch what was missed.", DefaultProfileParams(),
		func(in DiscoveryInput, p ProfileParams) (Discoverer, error) { return newProfiler(in, p), nil },
		algo.Label{Title: "Profile", Experimental: true})
	algo.Register(Populations, "mapping", "Maps each fact to the closest class and property, scores it and keeps it "+
		"as committed or pending.", DefaultPopParams(),
		func(in PopulationInput, p PopParams) (Populator, error) {
			p.HoldLowConfidence = in.HoldLowConfidence
			pp := newPopulation(in.Docs, in.Registry, in.Knowledge, in.Reader, p)
			pp.solved = in.Solved
			return pp, nil
		})
}

// newReader makes the model reader, or the heuristic one when no model may be called.
func newReader(in readerInput, p readerParams) (Backend, error) {
	if in.Gen == nil {
		return NewHeuristic(), nil
	}
	cfg := in.Config
	cfg.Gleanings, cfg.Views, cfg.Workers, cfg.ValidTime = p.Gleanings, p.Readings, p.Workers, p.ValidTime
	cfg.Examples, cfg.Relations, cfg.Questions, cfg.TreeBlock = p.Examples, p.Relations, p.Questions, p.TreeBlock
	return newModel(in.Gen, cfg), nil
}
