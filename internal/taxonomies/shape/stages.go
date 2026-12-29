// The four steps of a taxonomy that can be swapped, and what they are built from. The standard algorithm of each needs
// no model. The one called "model" does what the standard one does and then has a language model improve on it, and it
// does the standard one alone where no model may be asked.

package shape

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
)

// Asker asks a language model. prompt names a text of the prompts folder, in is the data the model gets, shape is the
// JSON schema of the answer, and out takes it.
type Asker interface {
	Ask(ctx context.Context, prompt string, in any, shape map[string]any, out any) error
}

// Tools is what an algorithm is built from. Ask is nil when no model may be asked.
type Tools struct {
	Group Grouper
	Ask   Asker
}

// Plan is what people want of a tree.
type Plan struct {
	Name    string `json:"name"`
	Purpose string `json:"purpose"`
	Depth   int    `json:"levels"`
}

// Node is a subject of a draft. Texts are the places in the corpus of all texts about it, those of the subjects under
// it included.
type Node struct {
	Label      string
	Definition string
	Others     []string
	Texts      []int
	Under      []*Node
}

// Builder drafts a tree from texts, in any way: from the documents up, from the top down, or from a list it knows. It
// names a subject or leaves the name empty for the Namer, and a subject may be without texts. Tidy brings what it
// returns into shape.
type Builder interface {
	Build(ctx context.Context, c *Corpus, p Plan) ([]*Node, error)
}

// Namer names the subjects of a draft that have no name yet.
type Namer interface {
	Name(ctx context.Context, c *Corpus, p Plan, top []*Node) error
}

// Place is a subject that a text is filed under.
type Place struct {
	Subject    string
	Score      float64
	Start, End int    // the part of the body that says so, in characters
	Quote      string // what it says
	ByModel    bool
}

// Filer files texts under the subjects of a tree, and answers with the places of each. A text with no place fits none
// of them. A place without a quote gets the sentence whose words speak for the subject the most. A filer that goes by
// words leaves out those of Subject.Without. What people decided about a document is put in its place after that.
type Filer interface {
	File(ctx context.Context, t *Tree, ts []Text) ([][]Place, error)
}

// Flat is a Filer that compares a text with subjects anywhere in the tree. After a change to the tree every document is
// filed again then. For the others it is enough to file those that were beside the subject that changed.
type Flat interface {
	Filer
	Flat() bool
}

// Learner is a Filer that learns from documents that are filed already, such as a classifier. Until it has learned the
// standard algorithm files. It learns again when the tree is another one, when there are twice the documents, and when
// people decided about more of them, and every document is filed again after that.
type Learner interface {
	Filer
	// Learn returns what it learned, as JSON that is kept and never holds the texts themselves.
	Learn(ctx context.Context, t *Tree, from Lessons) (json.RawMessage, error)
	// Recall takes what Learn returned. File is called after that.
	Recall(learned json.RawMessage) error
}

// Lessons are documents with their subjects. Sure are those that people put there, and Filed all of them, by the id of
// the subject they are right under.
type Lessons struct {
	Sure  map[string][]string
	Filed map[string][]string
	Read  func(ctx context.Context, ids []string) ([]Text, error)
}

// Keeper finds what to change in a tree. Whether argus makes a change or suggests it is not up to the Keeper, and an
// idea that was turned down is left out without it.
type Keeper interface {
	Look(ctx context.Context, f *Findings) ([]Idea, error)
}

// The stages.
var (
	Builders = algo.NewStage[Tools, Builder]("taxonomy_build", "groups")
	Namers   = algo.NewStage[Tools, Namer]("taxonomy_names", "words")
	Filers   = algo.NewStage[Tools, Filer]("taxonomy_filing", "words")
	Keepers  = algo.NewStage[Tools, Keeper]("taxonomy_upkeep", "counts")
)

// init registers the algorithms.
func init() {
	algo.Register(Builders, "groups", "Groups documents that are alike, then groups again inside each group. Calls no "+
		"language model.", standardGroups, func(_ Tools, g Groups) (Builder, error) { return g, nil },
		algo.Label{Title: "Groups"})
	algo.Register(Builders, "model", "Has a language model arrange the groups into a tree for the purpose of the "+
		"taxonomy.", Arrange{Groups: standardGroups, Examples: 5}, func(t Tools, a Arrange) (Builder, error) {
		a.ask = t.Ask
		return a, nil
	}, algo.Label{Title: "Language model", Experimental: true})
	algo.Register(Builders, "topdown", "Has a language model read a sample of the documents and divide them from the "+
		"top down, level by level.", standardTopDown, func(t Tools, d TopDown) (Builder, error) {
		d.ask = t.Ask
		return d, nil
	}, algo.Label{Title: "Language model, from the top down", Experimental: true})
	algo.Register(Namers, "words", "Names a subject by the words that tell it from its neighbours. Calls no model.",
		standardNames, func(_ Tools, n WordNames) (Namer, error) { return n, nil }, algo.Label{Title: "Words"})
	algo.Register(Namers, "model", "Has a language model write a short name, a definition and other names.",
		ModelNames{Examples: 5, Batch: 12}, func(t Tools, n ModelNames) (Namer, error) {
			n.ask = t.Ask
			return n, nil
		}, algo.Label{Title: "Language model", Experimental: true})
	algo.Register(Filers, "words", "Goes down the tree to the subjects whose words a document has. Calls no model.",
		standardFiling, func(_ Tools, w WordFiling) (Filer, error) { return w, nil }, algo.Label{Title: "Words"})
	algo.Register(Filers, "model", "Files by words, and has a language model file what the words could not place.",
		ModelFiling{WordFiling: standardFiling, Batch: 10, Chars: 1500}, func(t Tools, m ModelFiling) (Filer, error) {
			m.ask = t.Ask
			return m, nil
		}, algo.Label{Title: "Words, then a language model", Experimental: true})
	algo.Register(Keepers, "counts", "Finds subjects that hold too much, too little or the same as another one, and "+
		"documents that fit nowhere. Calls no model.", standardCounts,
		func(t Tools, c Counts) (Keeper, error) {
			c.tools = t
			return c, nil
		}, algo.Label{Title: "Counts"})
	algo.Register(Keepers, "model", "Has a language model judge what the counts found, and say why.",
		Judged{Counts: standardCounts}, func(t Tools, j Judged) (Keeper, error) {
			j.tools = t
			return j, nil
		}, algo.Label{Title: "Counts, then a language model", Experimental: true})
}

// atLeast refuses a parameter that is too small.
func atLeast(name string, v, least int) error {
	if v < least {
		return fmt.Errorf("%s must be at least %d", name, least)
	}
	return nil
}

// share refuses a parameter that is no share.
func share(name string, v float64) error {
	if v < 0 || v > 1 {
		return fmt.Errorf("%s must be from 0 to 1", name)
	}
	return nil
}

// ErrModel marks an error of a language model. What an algorithm returned beside it is good, found without the model.
var ErrModel = errors.New("the language model did not answer")
