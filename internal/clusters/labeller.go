// Labels that a language model gives documents. A labeller first reads a sample and proposes labels, then sorts the
// documents a few at a time: each gets a label that is there already, a new one or none. The list of labels grows on
// the way. At the end the labels that say nearly the same are put together. A person says what to look at, such as
// the root cause. How it is done is a stage of internal/algo, so that another way can take its place.

package clusters

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

const (
	// LabelStep is the step of the LLM Gateway that gives documents their labels.
	LabelStep = "label_documents"
	// DraftStep is the step that proposes labels and puts them together at the end. It reads little and decides much.
	DraftStep = "draft_labels"

	mostLabelName = 60 // characters
	mostTidied    = 600
)

// wanted is what a person asked for.
type wanted struct {
	Criterion string // what to group by, empty for what the documents are about
	Groups    int    // about how many groups there should be, 0 for as many as fit
}

// tag is a label as a labeller is told about it.
type tag struct {
	Name  string `json:"name"`
	About string `json:"about"`
}

// choice is what a labeller says about a text: a label from the list, counted from 1, or a new one. Neither is none.
type choice struct {
	Label int
	New   tag
}

// bundle is some labels that belong together, with the name they have as one.
type bundle struct {
	tag
	Labels []int `json:"labels"`
}

// labelSizes are the numbers of a labeller.
type labelSizes struct {
	AtOnce     int     `json:"at_once"`    // texts of one call
	Sample     int     `json:"sample"`     // texts that the first labels are proposed from
	Chars      int     `json:"chars"`      // of a text
	Candidates int     `json:"candidates"` // labels shown for each text, once there are too many to show all
	Shown      int     `json:"shown"`      // labels that are all shown
	Same       float64 `json:"same"`       // how alike a new label is to one there is to be the same
	Workers    int     `json:"workers"`    // calls at the same time
}

// Check refuses numbers that make no sense or cost too much.
func (z labelSizes) Check() error {
	between := func(v, from, to int) bool { return v >= from && v <= to }
	switch {
	case !between(z.AtOnce, 1, 100):
		return errors.New("at_once must be between 1 and 100")
	case !between(z.Sample, 0, 500):
		return errors.New("sample must be between 0 and 500")
	case !between(z.Chars, 50, 20000):
		return errors.New("chars must be between 50 and 20000")
	case !between(z.Candidates, 1, 50) || !between(z.Shown, 1, 1000):
		return errors.New("candidates must be between 1 and 50, and shown between 1 and 1000")
	case !between(z.Workers, 1, 32):
		return errors.New("workers must be between 1 and 32")
	case z.Same < 0.5 || z.Same > 1:
		return errors.New("same must be between 0.5 and 1")
	}
	return nil
}

// labeller gives texts labels.
type labeller interface {
	// Sizes are the numbers it works with.
	Sizes() labelSizes
	// Draft proposes labels for texts like these.
	Draft(ctx context.Context, w wanted, texts []string) ([]tag, error)
	// Sort gives each text a label. A text that it says nothing about is not in the answer.
	Sort(ctx context.Context, w wanted, labels []tag, texts []string) (map[int]choice, error)
	// Tidy puts labels together that say nearly the same, or that are kinds of one thing.
	Tidy(ctx context.Context, w wanted, labels []tag, documents []int) ([]bundle, error)
	// Fold gives each small label the number of the closest one that stays. One that is close to none is not in the
	// answer.
	Fold(ctx context.Context, w wanted, labels, small []tag) (map[int]int, error)
}

// labellers are the algorithms that do it. All of them ask a language model.
var labellers = algo.NewStage[llmgateway.Generator, labeller]("cluster_labels", byAModel)

// init registers the algorithm.
func init() {
	algo.Register(labellers, byAModel, "A language model gives every text a label from a list that grows as it reads. "+
		"Runs only when somebody starts it.", labelSizes{AtOnce: 15, Sample: 60, Chars: 1200, Candidates: 5, Shown: 80,
		Same: 0.85, Workers: 8},
		func(g llmgateway.Generator, z labelSizes) (labeller, error) { return modelLabeller{z, g}, nil })
}

// modelLabeller has a language model do it.
type modelLabeller struct {
	labelSizes
	gen llmgateway.Generator
}

// Sizes are those of the settings.
func (m modelLabeller) Sizes() labelSizes { return m.labelSizes }

// asked is the wish as the model reads it.
func (w wanted) asked() string {
	if w.Criterion == "" {
		return "what each document is about"
	}
	return w.Criterion
}

// many is the wish for a number of groups as the model reads it.
func (w wanted) many() string {
	if w.Groups == 0 {
		return "as many as the documents need"
	}
	return "about " + strconv.Itoa(w.Groups)
}

// Draft makes one call.
func (m modelLabeller) Draft(ctx context.Context, w wanted, texts []string) ([]tag, error) {
	list, err := lines(shortened(texts, m.Chars))
	if err != nil {
		return nil, err
	}
	var out struct {
		Labels []tag `json:"labels"`
	}
	err = ask(ctx, m.gen, question{step: DraftStep, system: prompts.Text("clusters/draft_labels"),
		text:   prompts.Fill("clusters/draft_labels_message", "by", w.asked(), "many", w.many(), "documents", list),
		answer: map[string]any{"labels": listOf(map[string]any{"name": aText, "about": aText})}}, &out)
	return out.Labels, err
}

// numberedTag is a label with its number.
type numberedTag struct {
	Number    int `json:"number"`
	Documents int `json:"documents,omitempty"`
	tag
}

// Sort makes one call. The labels come before the documents, so that a provider can keep what stays the same.
func (m modelLabeller) Sort(ctx context.Context, w wanted, labels []tag, texts []string) (map[int]choice, error) {
	known := make([]numberedTag, len(labels))
	for i, l := range labels {
		known[i] = numberedTag{Number: i + 1, tag: l}
	}
	type doc struct {
		Number int    `json:"number"`
		Text   string `json:"text"`
	}
	docs := make([]doc, len(texts))
	for i, t := range texts {
		docs[i] = doc{i + 1, grouping.Short(t, m.Chars)}
	}
	one, err := lines(known)
	if err != nil {
		return nil, err
	}
	two, err := lines(docs)
	if err != nil {
		return nil, err
	}
	var out struct {
		Documents []struct {
			Number   int    `json:"number"`
			Label    int    `json:"label"`
			NewLabel string `json:"new_label"`
			About    string `json:"about"`
		} `json:"documents"`
	}
	err = ask(ctx, m.gen, question{step: LabelStep, system: prompts.Text("clusters/label_documents"),
		text: prompts.Fill("clusters/label_documents_message", "by", w.asked(), "many", w.many(), "labels", one,
			"documents", two),
		answer: map[string]any{"documents": listOf(map[string]any{"number": aNumber, "label": aNumber,
			"new_label": aText, "about": aText})}}, &out)
	if err != nil {
		return nil, err
	}
	good := map[int]choice{}
	for _, d := range out.Documents {
		if d.Number < 1 || d.Number > len(texts) || d.Label < 0 || d.Label > len(labels) {
			continue
		}
		v := choice{Label: d.Label}
		if d.Label == 0 {
			v.New = tag{d.NewLabel, d.About}.cut()
		}
		good[d.Number-1] = v
	}
	return good, nil
}

// Tidy makes one call.
func (m modelLabeller) Tidy(ctx context.Context, w wanted, labels []tag, documents []int) ([]bundle, error) {
	known := make([]numberedTag, len(labels))
	for i, l := range labels {
		known[i] = numberedTag{i + 1, documents[i], l}
	}
	list, err := lines(known)
	if err != nil {
		return nil, err
	}
	var out struct {
		Groups []bundle `json:"groups"`
	}
	err = ask(ctx, m.gen, question{step: DraftStep, system: prompts.Text("clusters/tidy_labels"),
		text: prompts.Fill("clusters/tidy_labels_message", "by", w.asked(), "many", w.many(), "labels", list),
		answer: map[string]any{"groups": listOf(map[string]any{"name": aText, "about": aText,
			"labels": numbers})}}, &out)
	return out.Groups, err
}

// Fold makes one call.
func (m modelLabeller) Fold(ctx context.Context, w wanted, labels, small []tag) (map[int]int, error) {
	var parts [2]string
	for n, list := range [][]tag{labels, small} {
		all := make([]numberedTag, len(list))
		for i, l := range list {
			all[i] = numberedTag{Number: i + 1, tag: l}
		}
		var err error
		if parts[n], err = lines(all); err != nil {
			return nil, err
		}
	}
	var out struct {
		Labels []struct {
			Number int `json:"number"`
			Under  int `json:"under"`
		} `json:"labels"`
	}
	err := ask(ctx, m.gen, question{step: DraftStep, system: prompts.Text("clusters/fold_labels"),
		text:   prompts.Fill("clusters/fold_labels_message", "by", w.asked(), "labels", parts[0], "small", parts[1]),
		answer: map[string]any{"labels": listOf(map[string]any{"number": aNumber, "under": aNumber})}}, &out)
	under := map[int]int{}
	for _, l := range out.Labels {
		if l.Number >= 1 && l.Number <= len(small) && l.Under >= 1 && l.Under <= len(labels) {
			under[l.Number-1] = l.Under
		}
	}
	return under, err
}

// cut brings a label to the size that is kept.
func (t tag) cut() tag {
	return tag{grouping.Short(strings.Join(strings.Fields(t.Name), " "), mostLabelName),
		grouping.Short(t.About, mostSummary)}
}

// key is a label as it is compared: without case and marks at its ends.
func (t tag) key() string { return strings.ToLower(strings.Trim(t.Name, " .,:;\"'“”")) }
