// Package gold is the synthetic known-answer gold set of evals/gold.py and evals/domains.py: a KB sampled from a
// hand-written seed ontology, transcripts and Confluence-style pages that mention a known subset of it with every
// mention tagged, and the split into train, test and holdout. A seed gives the same set, byte for byte in its
// JSON, as the Python generator.
package gold

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strconv"
)

// domainsJSON is evals/domains.py as data (FIRST, LAST and DOMAINS).
//
//go:embed domains.json
var domainsJSON []byte

// NameSpec says how a class's instances are named.
type NameSpec struct {
	Kind   string   `json:"kind"`
	A      []string `json:"a"`
	B      []string `json:"b"`
	Prefix string   `json:"prefix"`
	Items  []string `json:"items"`
}

// ClassSpec is one class of a seed ontology.
type ClassSpec struct {
	ID         string    `json:"id"`
	Label      string    `json:"label"`
	Definition string    `json:"definition"`
	Aliases    []string  `json:"aliases"`
	Parent     string    `json:"parent"`
	Names      *NameSpec `json:"names"`
	N          int       `json:"n"`
	HighStakes bool      `json:"high_stakes"`
	Postfix    bool      `json:"postfix"`
}

// PropSpec is a relation or an attribute with its phrasings.
type PropSpec struct {
	ID         string            `json:"id"`
	Label      string            `json:"label"`
	Domain     string            `json:"domain"`
	Range      string            `json:"range"`
	Datatype   string            `json:"datatype"`
	Card       string            `json:"card"`
	Temporal   bool              `json:"temporal"`
	Key        bool              `json:"key"`
	Definition string            `json:"definition"`
	PerSubject [2]int            `json:"per_subject"`
	Gen        []json.RawMessage `json:"gen"`
	Header     string            `json:"header"`
	T          []string          `json:"t"`
	Neg        []string          `json:"neg"`
	Hyp        []string          `json:"hyp"`
	Req        []string          `json:"req"`
}

// templates are the phrasings for a statement status.
func (p *PropSpec) templates(status string) []string {
	switch status {
	case "negated":
		return p.Neg
	case "hypothetical":
		return p.Hyp
	case "requested":
		return p.Req
	}
	return p.T
}

// gen decodes the value generator: its kind, two integer bounds and the enum values.
func (p *PropSpec) gen() (kind string, lo, hi int, enum []string) {
	_ = json.Unmarshal(p.Gen[0], &kind)
	if kind == "enum" {
		_ = json.Unmarshal(p.Gen[1], &enum)
		return kind, 0, 0, enum
	}
	if len(p.Gen) > 1 {
		_ = json.Unmarshal(p.Gen[1], &lo)
	}
	if len(p.Gen) > 2 {
		_ = json.Unmarshal(p.Gen[2], &hi)
	}
	return kind, lo, hi, nil
}

// CallSpec says who a call is about and who takes part.
type CallSpec struct {
	Focus        string `json:"focus"`
	Customer     string `json:"customer"`
	CustomerLink string `json:"customer_link"`
	Agent        string `json:"agent"`
}

// TableSpec is a reference table page.
type TableSpec struct {
	Title string   `json:"title"`
	Cls   string   `json:"cls"`
	Cols  []string `json:"cols"`
}

// Domain is one seed ontology.
type Domain struct {
	Name       string            `json:"name"`
	Classes    []*ClassSpec      `json:"classes"`
	Relations  []*PropSpec       `json:"relations"`
	Attributes []*PropSpec       `json:"attributes"`
	Disjoint   [][2]string       `json:"disjoint"`
	Call       CallSpec          `json:"call"`
	Tables     []TableSpec       `json:"tables"`
	Questions  []json.RawMessage `json:"competency_questions"`
}

// seeds is the decoded domains file.
type seeds struct {
	First   []string  `json:"first"`
	Last    []string  `json:"last"`
	Domains []*Domain `json:"domains"`
}

// loadSeeds decodes the embedded domains.
func loadSeeds() *seeds {
	var s seeds
	if err := json.Unmarshal(domainsJSON, &s); err != nil {
		panic(err)
	}
	return &s
}

// Domains lists the seed domains by name, in the Python order.
func Domains() []string {
	var out []string
	for _, d := range loadSeeds().Domains {
		out = append(out, d.Name)
	}
	return out
}

// Value is an attribute value: an integer or a string, as Python keeps it.
type Value struct {
	S     string
	IsInt bool
	I     int
}

// IntValue makes an integer value.
func IntValue(i int) Value { return Value{IsInt: true, I: i, S: strconv.Itoa(i)} }

// StrValue makes a string value.
func StrValue(s string) Value { return Value{S: s} }

// String is str(v).
func (v Value) String() string { return v.S }

// MarshalJSON writes a number or a string.
func (v Value) MarshalJSON() ([]byte, error) {
	if v.IsInt {
		return []byte(strconv.Itoa(v.I)), nil
	}
	return json.Marshal(v.S)
}

// UnmarshalJSON reads a number or a string.
func (v *Value) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		v.IsInt = false
		return json.Unmarshal(b, &v.S)
	}
	i, err := strconv.Atoi(string(b))
	if err != nil {
		return fmt.Errorf("gold value %s: %w", b, err)
	}
	*v = IntValue(i)
	return nil
}
