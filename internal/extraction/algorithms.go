// The stages of extraction whose algorithms can be swapped: the reader that turns text into mentions and facts, the
// discovery that proposes the ontology from them, and the population that maps them to the ontology. The service and
// the benchmarks reach each one through its interface here, so another algorithm registers itself and is chosen by
// name (package algo).

package extraction

import (
	"context"

	"github.com/gstamatakis95/argus-core/internal/algo"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/ports/llmgateway"
)

// ReaderInput is what a reader is built from. Config holds what belongs to the run and not to the algorithm: the
// models the request chose, its budget and its id. Gen is nil when no model may be called.
type ReaderInput struct {
	Gen    llmgateway.Generator
	Config ModelConfig
}

// Readers are the algorithms that read text.
var Readers = algo.NewStage[ReaderInput, Backend]("reader", "heuristic")

// ReaderParams are the parameters of the model reader.
type ReaderParams struct {
	Gleanings int  `json:"gleanings"`
	Readings  int  `json:"readings"`
	Workers   int  `json:"workers"`
	ValidTime bool `json:"read_valid_time"`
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
type PopulationInput struct {
	Docs              Docs
	Registry          *registry.Store
	Knowledge         *knowledge.Knowledge
	Reader            Backend
	HoldLowConfidence bool
}

// Populations are the algorithms that map what was read to the ontology.
var Populations = algo.NewStage[PopulationInput, Populator]("population", "mapping")

// init registers the algorithms of this package.
func init() {
	algo.Register(Readers, "heuristic", "Reads with patterns and word lists. Calls no model.", struct{}{},
		func(ReaderInput, struct{}) (Backend, error) { return NewHeuristic(), nil })
	d := DefaultModelConfig()
	algo.Register(Readers, "model", "Reads with a language model, several times when readings is above 1.",
		ReaderParams{Gleanings: d.Gleanings, Readings: d.Views, Workers: d.Workers, ValidTime: d.ValidTime}, newReader)
	algo.Register(Discoveries, "evidence", "Proposes a class or property once enough documents support it. With "+
		"several readings the majority decides.", DefaultParams(),
		func(in DiscoveryInput, p Params) (Discoverer, error) {
			p.AutoApply = in.AutoApply
			return NewDiscovery(in.Docs, in.Registry, in.Review, in.Reader, p), nil
		})
	algo.Register(Populations, "mapping", "Maps each fact to the closest class and property, scores it and keeps it "+
		"as committed or pending.", DefaultPopParams(),
		func(in PopulationInput, p PopParams) (Populator, error) {
			p.HoldLowConfidence = in.HoldLowConfidence
			return NewPopulation(in.Docs, in.Registry, in.Knowledge, in.Reader, p), nil
		})
}

// newReader makes the model reader, or the heuristic one when no model may be called.
func newReader(in ReaderInput, p ReaderParams) (Backend, error) {
	if in.Gen == nil {
		return NewHeuristic(), nil
	}
	cfg := in.Config
	cfg.Gleanings, cfg.Views, cfg.Workers, cfg.ValidTime = p.Gleanings, p.Readings, p.Workers, p.ValidTime
	return NewModel(in.Gen, cfg), nil
}
