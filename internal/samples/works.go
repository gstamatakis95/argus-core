// What a sample holds besides its documents, so that no screen is empty: files that somebody dropped, a team at work,
// what an agent suggests, and whatever else people set up. Each is written in the words of the domain that takes it.

package samples

import (
	"bytes"
	"encoding/json"

	"go.yaml.in/yaml/v3"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	answertestsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	livedocsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/livedocs/v1"
	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	recordsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/records/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// asJSON is a value of a sample file that is read by its JSON names, such as a message of the API.
type asJSON[T any] struct{ raw []byte }

// UnmarshalYAML keeps the value. One that is not of the type is refused.
func (x *asJSON[T]) UnmarshalYAML(n *yaml.Node) error {
	var v any
	if err := n.Decode(&v); err != nil {
		return err
	}
	var err error
	if x.raw, err = json.Marshal(v); err != nil {
		return err
	}
	_, err = x.read()
	return err
}

// read reads the value.
func (x *asJSON[T]) read() (*T, error) {
	to := new(T)
	if m, ok := any(to).(proto.Message); ok {
		return to, protojson.Unmarshal(x.raw, m)
	}
	d := json.NewDecoder(bytes.NewReader(x.raw))
	d.DisallowUnknownFields()
	return to, d.Decode(to)
}

// New is a value of its own for whoever writes to it, nil when the sample has none.
func (x *asJSON[T]) New() *T {
	if x == nil || x.raw == nil {
		return nil
	}
	to, _ := x.read()
	return to
}

// Works is all of it.
type Works struct {
	Files       []File                          `yaml:"files"`
	Team        Team                            `yaml:"team"`
	Agents      Agents                          `yaml:"agents"`
	Guidance    asJSON[settingsv1.Guidance]     `yaml:"guidance"`
	Statements  []asJSON[reasonerv1.Statement]  `yaml:"statements"`
	Pages       []asJSON[livedocsv1.Definition] `yaml:"pages"`
	Taxonomy    Taxonomy                        `yaml:"taxonomy"`
	Pinned      Pinned                          `yaml:"pinned"`
	Automations []Automation                    `yaml:"automations"`
	Tests       Tests                           `yaml:"tests"`
	Standards   []Standard                      `yaml:"standards"`
}

// File is a file in the folder of the sample that is read as if somebody had dropped it. Kind says what its records
// are, for a file of records.
type File struct {
	Name string                  `yaml:"name"`
	URL  string                  `yaml:"url"`
	Kind *asJSON[recordsv1.Kind] `yaml:"kind"`

	Data []byte `yaml:"-"`
}

// On is what people do something about: a fact, a thing by its name, or a class by its id.
type On struct {
	About string `yaml:"about"`
	Says  string `yaml:"says"`
	What  string `yaml:"what"`
	Thing string `yaml:"thing"`
	Class string `yaml:"class"`
}

// Team is what made-up people have done with the sample.
type Team struct {
	People []struct {
		Name string `yaml:"name"`
		Role string `yaml:"role"`
	} `yaml:"people"`
	Owners  map[string]string `yaml:"owners"` // the person by the class
	Checked []struct {
		On `yaml:",inline"`
		By string `yaml:"by"`
	} `yaml:"checked"`
	Assigned []struct {
		On   On     `yaml:"on"`
		To   string `yaml:"to"`
		By   string `yaml:"by"`
		Note string `yaml:"note"`
	} `yaml:"assigned"`
	Talks    []Talk   `yaml:"talks"`
	Proposal Proposal `yaml:"proposal"`
	Joined   []Joined `yaml:"joined"`
	Views    []struct {
		Name  string         `yaml:"name"`
		View  string         `yaml:"view"`
		Query map[string]any `yaml:"query"`
		By    string         `yaml:"by"`
	} `yaml:"views"`
}

// Joined is a class that somebody merged into another one, both by their labels.
type Joined struct {
	From string `yaml:"from"`
	Into string `yaml:"into"`
	By   string `yaml:"by"`
	Why  string `yaml:"why"`
}

// Line is what somebody says in a discussion.
type Line struct {
	By   string `yaml:"by"`
	Says string `yaml:"says"`
}

// Talk is a discussion. Settled is who closed it, when somebody did.
type Talk struct {
	On      On     `yaml:"on"`
	Settled string `yaml:"settled"`
	Lines   []Line `yaml:"lines"`
}

// Proposal is a change to the ontology that people vote on.
type Proposal struct {
	Title string        `yaml:"title"`
	Why   string        `yaml:"why"`
	By    string        `yaml:"by"`
	Ops   []registry.Op `yaml:"ops"`
	Yes   []string      `yaml:"yes"`
	Lines []Line        `yaml:"lines"`
}

// Claim is what an agent has to say for itself. Source is the id of the document that has the quote.
type Claim struct {
	Agent  string `yaml:"agent"`
	Why    string `yaml:"why"`
	Quote  string `yaml:"quote"`
	Source string `yaml:"source"`
}

// Agents is what agents suggest, for a person to decide.
type Agents struct {
	Suggested []struct {
		Claim    `yaml:",inline"`
		Subject  string `yaml:"subject"`
		Property string `yaml:"property"`
		Object   string `yaml:"object"`
	} `yaml:"suggested"`
	Wrong []struct {
		Claim `yaml:",inline"`
		On    On     `yaml:"on"`
		Ended string `yaml:"ended"`
	} `yaml:"wrong"`
}

// Taxonomy is a tree of subjects, which is in a CSV file in the folder of the sample.
type Taxonomy struct {
	Name    string `yaml:"name"`
	Purpose string `yaml:"purpose"`
	Depth   int32  `yaml:"depth"`
	File    string `yaml:"file"`

	Tree string `yaml:"-"`
}

// Pinned is a cluster that is kept in the graph: the one that most documents with these words in their title are in.
type Pinned struct {
	Titled    string `yaml:"titled"`
	Name      string `yaml:"name"`
	LinkClass string `yaml:"link_class"`
}

// Automation is a rule on changes, a draft unless it is live.
type Automation struct {
	Live bool              `yaml:"live"`
	Rule asJSON[flow.Form] `yaml:"rule"`
}

// Tests are questions with what is right.
type Tests struct {
	Name        string                           `yaml:"name"`
	Description string                           `yaml:"description"`
	Questions   []asJSON[answertestsv1.Question] `yaml:"questions"`
}

// Standard says which term of a standard a class or property is the same as.
type Standard struct {
	Element string `yaml:"element"`
	Vocab   string `yaml:"vocab"`
	Term    string `yaml:"term"`
	By      string `yaml:"by"`
}

// open reads the files that the rest of the sample names, from its folder.
func (w *Works) open(folder string) error {
	for i := range w.Files {
		var err error
		if w.Files[i].Data, err = files.ReadFile("data/" + folder + "/" + w.Files[i].Name); err != nil {
			return err
		}
	}
	if w.Taxonomy.File == "" {
		return nil
	}
	b, err := files.ReadFile("data/" + folder + "/" + w.Taxonomy.File)
	w.Taxonomy.Tree = string(b)
	return err
}
