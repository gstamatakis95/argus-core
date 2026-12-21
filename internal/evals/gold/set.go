// The gold set as JSON: the gold ontology, the KB, the competency questions and the tagged documents.

package gold

import (
	"encoding/json"
	"os"
)

// Fact is a KB fact, or a fact a piece of text states (with its status).
type Fact struct {
	S         string `json:"s"`
	P         string `json:"p"`
	O         string `json:"o,omitempty"`
	V         *Value `json:"v,omitempty"`
	Kind      string `json:"kind"`
	Status    string `json:"status,omitempty"`
	ValidFrom string `json:"valid_from,omitempty"`
	ValidTo   string `json:"valid_to,omitempty"`
}

// HasO tells a relation fact.
func (f *Fact) HasO() bool { return f.V == nil }

// Mention is a tagged span of a piece.
type Mention struct {
	Start  int    `json:"start"`
	End    int    `json:"end"`
	Entity string `json:"entity"`
	Kind   string `json:"kind"`
}

// Piece is one sentence, list item or table row, with what it mentions and states.
type Piece struct {
	Text          string         `json:"text"`
	Mentions      []Mention      `json:"mentions"`
	Facts         []Fact         `json:"facts"`
	Tbox          map[string]any `json:"tbox,omitempty"`
	Cells         []string       `json:"cells,omitempty"`
	Speaker       string         `json:"speaker,omitempty"`
	SpeakerEntity string         `json:"speaker_entity,omitempty"`
}

// Document is one generated source.
type Document struct {
	ID         string         `json:"id"`
	SourceType string         `json:"source_type"`
	Title      string         `json:"title"`
	Date       string         `json:"date"`
	Raw        map[string]any `json:"raw"`
	Pieces     []Piece        `json:"pieces"`
	Domain     string         `json:"domain"`
	Split      string         `json:"split"`
}

// Entity is a KB entity.
type Entity struct {
	ID   string `json:"id"`
	Cls  string `json:"cls"`
	Name string `json:"name"`
}

// OClass is a class of the gold ontology.
type OClass struct {
	ID         string   `json:"id"`
	Label      string   `json:"label"`
	Definition string   `json:"definition"`
	Aliases    []string `json:"aliases"`
	Parent     *string  `json:"parent"`
	HighStakes *bool    `json:"high_stakes"`
}

// ParentID is the parent's id, empty for a root.
func (c *OClass) ParentID() string {
	if c.Parent == nil {
		return ""
	}
	return *c.Parent
}

// ORelation is a relation of the gold ontology.
type ORelation struct {
	ID          string   `json:"id"`
	Label       string   `json:"label"`
	Definition  string   `json:"definition"`
	Domain      string   `json:"domain"`
	Range       string   `json:"range"`
	Cardinality string   `json:"cardinality"`
	Temporal    bool     `json:"temporal"`
	Aliases     []string `json:"aliases"`
}

// OAttribute is an attribute of the gold ontology.
type OAttribute struct {
	ID         string   `json:"id"`
	Label      string   `json:"label"`
	Definition string   `json:"definition"`
	Domain     string   `json:"domain"`
	Datatype   string   `json:"datatype"`
	Key        bool     `json:"key"`
	EnumValues []string `json:"enum_values"`
	Aliases    []string `json:"aliases"`
}

// Ontology is the gold ontology O*.
type Ontology struct {
	Classes    []*OClass     `json:"classes"`
	Relations  []*ORelation  `json:"relations"`
	Attributes []*OAttribute `json:"attributes"`
	Disjoint   [][2]string   `json:"disjoint"`
}

// Question is a competency question: a path from a subject, an optional bound variable and what to select.
type Question struct {
	Text    string      `json:"text"`
	S       string      `json:"s"`
	Path    [][2]string `json:"path"`
	Then    []string    `json:"then"`
	Bind    []string    `json:"bind"`
	BindLit []string    `json:"bindlit"`
	Cls     string      `json:"cls"`
	Select  string      `json:"select"`
}

// Set is a whole gold set.
type Set struct {
	GoldVersion string            `json:"gold_version"`
	Domain      string            `json:"domain"`
	Ontology    Ontology          `json:"ontology"`
	Entities    []*Entity         `json:"entities"`
	Facts       []*Fact           `json:"facts"`
	Questions   []json.RawMessage `json:"competency_questions"`
	Documents   []*Document       `json:"documents"`
}

// CompetencyQuestions decodes the questions.
func (s *Set) CompetencyQuestions() []Question {
	out := make([]Question, len(s.Questions))
	for i, q := range s.Questions {
		_ = json.Unmarshal(q, &out[i])
	}
	return out
}

// Load reads a gold set from a JSON file.
func Load(path string) (*Set, error) {
	b, err := os.ReadFile(path) // #nosec G304 -- a path the operator names
	if err != nil {
		return nil, err
	}
	var s Set
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	return &s, nil
}
