// Package samples holds the sample datasets a person can load to look around, and loads them. A sample is a file with
// an ontology, a list of published documents with the facts written down for each, and a tour. Loading takes the
// documents in the order of their days, through the same steps as any other source and never with a model.
package samples

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"slices"
	"time"

	"go.yaml.in/yaml/v3"
)

//go:embed data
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
}

// Ontology is what a sample's facts are read against. Parents come before their children.
type Ontology struct {
	Classes    []Class     `yaml:"classes"`
	Relations  []Property  `yaml:"relations"`
	Attributes []Property  `yaml:"attributes"`
	Disjoint   [][2]string `yaml:"disjoint"`
}

// Fact is one thing that a document says. Says is the id of a property, What the thing or value it leads to, and Quote
// the words that say it. From and To are for a fact whose days the text gives. Any other holds from the day of the
// document.
type Fact struct {
	About string `yaml:"about"`
	Says  string `yaml:"says"`
	What  string `yaml:"what"`
	Quote string `yaml:"quote"`
	From  string `yaml:"from"`
	To    string `yaml:"to"`
}

// Source is one published document. Its id starts with the day it came out, and names the file its text is in. Seen is
// the day its text became what it is here, for one that the publisher changed later.
type Source struct {
	ID    string `yaml:"id"`
	Seen  string `yaml:"seen"`
	Title string `yaml:"title"`
	URL   string `yaml:"url"`
	Facts []Fact `yaml:"facts"`

	Text  string    `yaml:"-"`
	Day   time.Time `yaml:"-"`
	Known time.Time `yaml:"-"`
}

// Watches are the things that whoever loads the sample watches, and since when.
type Watches struct {
	Since string   `yaml:"since"`
	Names []string `yaml:"names"`

	Day time.Time `yaml:"-"`
}

// Target is a screen that a step opens, with what follows it in the address.
type Target struct {
	View  string            `yaml:"view" json:"view"`
	Query map[string]string `yaml:"query" json:"query,omitempty"`
}

// Step is one stop of the tour: a question to ask or a place to open. Part is the heading it is under, and Shows the
// features it shows, both as the guide to every feature calls them.
type Step struct {
	Part  string  `yaml:"part" json:"part"`
	Title string  `yaml:"title" json:"title"`
	Text  string  `yaml:"text" json:"text"`
	Ask   string  `yaml:"ask" json:"ask,omitempty"`
	Open  *Target `yaml:"open" json:"open,omitempty"`

	Shows []string `yaml:"shows" json:"-"`
}

// Sample is one dataset. Things are the names its documents use, by the class each is of. Elsewhere are the features
// that it cannot show, each with the reason.
type Sample struct {
	ID       string              `yaml:"id"`
	Title    string              `yaml:"title"`
	Summary  string              `yaml:"summary"`
	About    string              `yaml:"about"`
	Ontology Ontology            `yaml:"ontology"`
	Things   map[string][]string `yaml:"things"`
	Sources  []Source            `yaml:"sources"`
	Watches  Watches             `yaml:"watches"`
	Tour     []Step              `yaml:"tour"`
	Works    `yaml:",inline"`

	Elsewhere map[string]string `yaml:"elsewhere"`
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

// read reads one file and the texts of its sources, which are in the folder of the sample's id.
func read(name string) (*Sample, error) {
	b, err := files.ReadFile(name)
	if err != nil {
		return nil, err
	}
	s := &Sample{}
	d := yaml.NewDecoder(bytes.NewReader(b))
	d.KnownFields(true)
	if err := d.Decode(s); err != nil {
		return nil, err
	}
	for i := range s.Sources {
		if err := s.Sources[i].open(s.ID); err != nil {
			return nil, err
		}
	}
	if err := s.open(s.ID); err != nil {
		return nil, err
	}
	s.Watches.Day, err = time.Parse(time.DateOnly, s.Watches.Since)
	return s, err
}

// open reads the text of a source and its days.
func (x *Source) open(folder string) error {
	b, err := files.ReadFile("data/" + folder + "/" + x.ID + ".txt")
	if err != nil {
		return err
	}
	x.Text = string(b)
	if x.Day, err = time.Parse(time.DateOnly, x.ID[:min(len(x.ID), len(time.DateOnly))]); err != nil {
		return err
	}
	x.Known = x.Day
	if x.Seen != "" {
		x.Known, err = time.Parse(time.DateOnly, x.Seen)
	}
	return err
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
