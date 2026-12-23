// Package samples holds the sample datasets a person can load to look around, and loads them. A sample is a file with
// an ontology, sources spread over a year, what people decided about them and a tour. Loading reads the sources in the
// order of their days, through the same steps as any other source, with rules only and never a model.
package samples

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

//go:embed data/*.yaml
var files embed.FS

// Class is one class of a sample's ontology.
type Class struct {
	ID         string   `yaml:"id"`
	Label      string   `yaml:"label"`
	Parent     string   `yaml:"parent"`
	Definition string   `yaml:"definition"`
	Aliases    []string `yaml:"aliases"`
}

// Property is one relation or attribute of a sample's ontology. A relation has a range, an attribute a datatype.
type Property struct {
	ID          string   `yaml:"id"`
	Label       string   `yaml:"label"`
	Domain      string   `yaml:"domain"`
	Range       string   `yaml:"range"`
	Datatype    string   `yaml:"datatype"`
	Cardinality string   `yaml:"cardinality"`
	Definition  string   `yaml:"definition"`
	Aliases     []string `yaml:"aliases"`
	Values      []string `yaml:"values"`
}

// Ontology is what a sample's facts are read against. Parents come before their children.
type Ontology struct {
	Classes    []Class     `yaml:"classes"`
	Relations  []Property  `yaml:"relations"`
	Attributes []Property  `yaml:"attributes"`
	Disjoint   [][2]string `yaml:"disjoint"`
}

// Member is one of the invented team.
type Member struct {
	Name string `yaml:"name"`
	Role string `yaml:"role"`
}

// Source is one call or page. Day counts from the day of loading.
type Source struct {
	ID    string `yaml:"id"`
	Day   int    `yaml:"day"`
	Title string `yaml:"title"`
	Text  string `yaml:"text"`
}

// Decision is what a person did about what was read: correct, accept, merge or comment.
type Decision struct {
	Day      int    `yaml:"day"`
	By       string `yaml:"by"`
	Do       string `yaml:"do"`
	About    string `yaml:"about"`
	Property string `yaml:"property"`
	Value    string `yaml:"value"`
	Other    string `yaml:"other"`
	Why      string `yaml:"why"`
	Text     string `yaml:"text"`
}

// Target is a screen that a step opens, with what follows it in the address.
type Target struct {
	View  string            `yaml:"view" json:"view"`
	Query map[string]string `yaml:"query" json:"query,omitempty"`
}

// File is a file that a step adds as a source.
type File struct {
	Name string `yaml:"name" json:"name"`
	Text string `yaml:"text" json:"text"`
}

// Step is one stop of the tour: a question to ask, a place to open or a file to add.
type Step struct {
	Title string  `yaml:"title" json:"title"`
	Text  string  `yaml:"text" json:"text"`
	Ask   string  `yaml:"ask" json:"ask,omitempty"`
	Open  *Target `yaml:"open" json:"open,omitempty"`
	File  *File   `yaml:"file" json:"file,omitempty"`
}

// Sample is one dataset.
type Sample struct {
	ID        string     `yaml:"id"`
	Title     string     `yaml:"title"`
	Summary   string     `yaml:"summary"`
	About     string     `yaml:"about"`
	Ontology  Ontology   `yaml:"ontology"`
	Team      []Member   `yaml:"team"`
	Sources   []Source   `yaml:"sources"`
	Decisions []Decision `yaml:"decisions"`
	Watches   []string   `yaml:"watches"`
	Tour      []Step     `yaml:"tour"`
}

// catalogue is every sample by id, read once when the process starts.
var catalogue = readAll()

// readAll reads the embedded files. They are part of the binary, so one that cannot be read is a mistake in the code.
func readAll() []*Sample {
	names, err := fs.Glob(files, "data/*.yaml")
	if err != nil {
		panic(err)
	}
	var out []*Sample
	for _, name := range names {
		s, err := read(name)
		if err != nil {
			panic(fmt.Errorf("sample %s: %w", name, err))
		}
		out = append(out, s)
	}
	return out
}

// read reads one file.
func read(name string) (*Sample, error) {
	b, err := files.ReadFile(name)
	if err != nil {
		return nil, err
	}
	s := &Sample{}
	d := yaml.NewDecoder(bytes.NewReader(b))
	d.KnownFields(true)
	return s, d.Decode(s)
}

// All lists the samples.
func All() []*Sample {
	return slices.Clone(catalogue)
}

// Find finds a sample, nil when there is none of that id.
func Find(id string) *Sample {
	i := slices.IndexFunc(catalogue, func(s *Sample) bool { return s.ID == id })
	if i < 0 {
		return nil
	}
	return catalogue[i]
}

// dayRe finds the days in a text: {-120} is a day and {month-120} the month it is in.
var dayRe = regexp.MustCompile(`\{(month)?(-?\d+)\}`)

// written writes the days of a text as a call would, counted from today.
func written(text string, today time.Time) string {
	return dayRe.ReplaceAllStringFunc(text, func(m string) string {
		g := dayRe.FindStringSubmatch(m)
		n, _ := strconv.Atoi(g[2])
		layout := "2 January 2006"
		if g[1] != "" {
			layout = "January 2006"
		}
		return today.AddDate(0, 0, n).Format(layout)
	})
}

// TourOn is the tour with its days counted from the day the sample was loaded.
func (s *Sample) TourOn(today time.Time) []Step {
	out := slices.Clone(s.Tour)
	for i, st := range out {
		out[i].Text, out[i].Ask = written(st.Text, today), written(st.Ask, today)
		if st.File != nil {
			out[i].File = &File{Name: st.File.Name, Text: written(st.File.Text, today)}
		}
	}
	return out
}

// spokenRe is one turn of a call, "Name (role): words".
var spokenRe = regexp.MustCompile(`^(\pL[^(:]*) \((internal|customer)\): (.+)$`)

// turns reads the turns of a call, none when the text is a page.
func turns(text string) []any {
	var out []any
	for line := range strings.Lines(text) {
		g := spokenRe.FindStringSubmatch(strings.TrimSpace(line))
		if g == nil {
			return nil
		}
		out = append(out, map[string]any{"speaker": g[1], "role": g[2], "text": g[3]})
	}
	return out
}
