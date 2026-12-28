// Checks on settings before they are saved or used as overrides: numbers in range, names from known sets and
// model steps that exist. Fields left unset are never checked.

package settings

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"

	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// Steps lists every model step the settings can turn off, in order.
func Steps() []string {
	out := slices.Sorted(maps.Keys(llmgateway.Defaults))
	return slices.DeleteFunc(out, func(s string) bool { return s == "default" })
}

// Known values of the fields that take a name.
var (
	ReviewModes = []string{"incremental", "gated"}
	Backends    = []string{"heuristic", "model", "llm", "claude"}
	Resolutions = []string{"auto", "suggest", "off"}
	Contradicts = []string{"rules", "model", "off"}
	Summaries   = []string{"template", "model", "off"}
	ReadNew     = []string{"uploads", "all", "none"}
)

// Validate reports every problem with the set fields of st, joined, nil settings are valid.
func Validate(st *settingsv1.Settings) error {
	if st == nil {
		return nil
	}
	var errs []error
	errs = append(errs, validateLLM(st.GetLlm())...)
	errs = append(errs, validateSearch(st.GetSearch())...)
	errs = append(errs, validateRest(st)...)
	errs = append(errs, validateKnowledge(st.GetKnowledge())...)
	errs = append(errs, validateGuidance(st.GetGuidance())...)
	if err := choicesOf(st.GetAlgorithms()).Check(); err != nil {
		errs = append(errs, fmt.Errorf("algorithms: %w", err))
	}
	return errors.Join(errs...)
}

// validateKnowledge checks the modes of the knowledge passes.
func validateKnowledge(k *settingsv1.Knowledge) []error {
	if k == nil {
		return nil
	}
	var errs []error
	errs = append(errs, oneOf("knowledge.resolution", k.Resolution, Resolutions)...)
	errs = append(errs, oneOf("knowledge.contradiction", k.Contradiction, Contradicts)...)
	errs = append(errs, oneOf("knowledge.summaries", k.Summaries, Summaries)...)
	return errs
}

// oneOf checks a set name against its known values.
func oneOf(name string, v *string, known []string) []error {
	if v == nil || slices.Contains(known, *v) {
		return nil
	}
	return []error{fmt.Errorf("%s must be one of %v", name, known)}
}

// validateLLM checks the step names and the budget.
func validateLLM(l *settingsv1.LLM) []error {
	if l == nil {
		return nil
	}
	var errs []error
	known := Steps()
	for _, s := range append(slices.Clone(l.GetDisabledSteps()), l.GetEnabledSteps()...) {
		if s != "*" && !slices.Contains(known, s) {
			errs = append(errs, fmt.Errorf("llm: unknown step %q (known: %v)", s, known))
		}
	}
	for s := range l.GetModels().GetSteps() {
		if !slices.Contains(known, s) {
			errs = append(errs, fmt.Errorf("llm.models: unknown step %q", s))
		}
	}
	if b := l.GetBudgetUsd(); b < 0 || math.IsNaN(b) {
		errs = append(errs, errors.New("llm.budget_usd must not be negative"))
	}
	return errs
}

// validateSearch checks the search knobs.
func validateSearch(s *settingsv1.Search) []error {
	if s == nil {
		return nil
	}
	var errs []error
	errs = append(errs, share("search.vector_weight", s.VectorWeight)...)
	if s.Reranker != nil {
		if err := (algo.Choices{"reranker": {Name: s.GetReranker()}}).Check(); err != nil {
			errs = append(errs, fmt.Errorf("search.reranker: %w", err))
		}
	}
	errs = append(errs, inRange("search.max_hops", s.MaxHops, 0, 6)...)
	errs = append(errs, inRange("search.fan_out", s.FanOut, 1, 1000)...)
	errs = append(errs, inRange("search.limit", s.Limit, 1, 500)...)
	return errs
}

// validateRest checks extraction, review and uploads.
func validateRest(st *settingsv1.Settings) []error {
	var errs []error
	ex := st.GetExtraction()
	if ex == nil {
		ex = &settingsv1.Extraction{}
	}
	if ex.Backend != nil && !slices.Contains(Backends, ex.GetBackend()) {
		errs = append(errs, fmt.Errorf("extraction.backend must be one of %v", Backends))
	}
	if ask := st.GetAsk(); ask != nil {
		errs = append(errs, inRange("ask.passages", ask.Passages, 0, 100)...)
	}
	errs = append(errs, oneOf("extraction.read_new", ex.ReadNew, ReadNew)...)
	errs = append(errs, inRange("extraction.readings", ex.Readings, 1, 9)...)
	errs = append(errs, inRange("extraction.gleanings", ex.Gleanings, 0, 5)...)
	rv := st.GetReview()
	if rv == nil {
		rv = &settingsv1.Review{}
	}
	if rv.Mode != nil && !slices.Contains(ReviewModes, rv.GetMode()) {
		errs = append(errs, fmt.Errorf("review.mode must be one of %v", ReviewModes))
	}
	errs = append(errs, share("review.commit_threshold", rv.CommitThreshold)...)
	if up := st.GetUploads(); up != nil {
		errs = append(errs, inRange("uploads.max_mb", up.MaxMb, 1, 2048)...)
	}
	return errs
}

// inRange checks a set whole number against bounds.
func inRange(name string, v *int32, lo, hi int32) []error {
	if v == nil || (*v >= lo && *v <= hi) {
		return nil
	}
	return []error{fmt.Errorf("%s must be between %d and %d", name, lo, hi)}
}

// share checks a set number between 0 and 1. NaN is not one.
func share(name string, v *float64) []error {
	if v == nil || (*v >= 0 && *v <= 1) {
		return nil
	}
	return []error{fmt.Errorf("%s must be between 0 and 1", name)}
}
