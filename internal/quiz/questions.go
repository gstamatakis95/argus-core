// Package quiz asks a list of questions with known answers and scores what comes back: by the names an answer must
// have, by its words, by the sources it cites, and by a model that judges it. It runs the same questions with several
// settings side by side, so that a change can be told from chance, and it says how far the judge can be trusted. It is
// the loop in which Argus is made better at a body of documents.
package quiz

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"slices"
	"strings"
)

// Question is one question. Expected is the answer in a sentence, Items the names, numbers or dates that a right answer
// has, each as one text or as spellings divided by "|", and Wrong the ones that it must not have, such as a value that
// was cancelled. A question without Expected and Items has no answer on record, and saying so is right.
type Question struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind,omitempty"` // your own word for what sort of question it is
	Question string   `json:"question"`
	Expected string   `json:"expected,omitempty"`
	Items    []string `json:"items,omitempty"`
	Wrong    []string `json:"wrong,omitempty"`
	Sources  []string `json:"sources,omitempty"` // references of the documents that hold the answer
	Today    string   `json:"today,omitempty"`   // the day it is asked on, the current one when empty
	Verdict  string   `json:"verdict,omitempty"` // see Answer.Judge: a person's verdict on the answer in Answered
	Answered string   `json:"answered,omitempty"`
}

// Open tells whether there is no answer on record.
func (q Question) Open() bool { return q.Expected == "" && len(q.Items) == 0 }

// Read reads questions from lines of JSON.
func Read(r io.Reader) ([]Question, error) {
	var out []Question
	seen := map[string]bool{}
	in := bufio.NewReader(r)
	for n := 1; ; n++ {
		line, err := in.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if line = bytes.TrimSpace(line); len(line) > 0 {
			q := Question{ID: fmt.Sprintf("q%d", n)}
			if err := json.Unmarshal(line, &q); err != nil {
				return nil, fmt.Errorf("line %d: %w", n, err)
			}
			if strings.TrimSpace(q.Question) == "" || seen[q.ID] {
				return nil, fmt.Errorf("line %d has no question, or an id that came before", n)
			}
			seen[q.ID] = true
			out = append(out, q)
		}
		if err != nil {
			return out, nil
		}
	}
}

// The splits. Work on Dev and look at Holdout seldom, so that what helps is not only what fits the questions seen.
const (
	Dev     = "dev"
	Holdout = "holdout"
	All     = "all"
)

// Split picks the questions of a split. A third is held out, by id, so a question stays where it is as others come.
func Split(qs []Question, name string) ([]Question, error) {
	switch name {
	case All:
		return qs, nil
	case Dev, Holdout:
		return slices.DeleteFunc(slices.Clone(qs), func(q Question) bool {
			h := fnv.New32a()
			_, _ = h.Write([]byte(q.ID))
			return (h.Sum32()>>8%3 == 0) != (name == Holdout)
		}), nil
	}
	return nil, fmt.Errorf("the split is %s, %s or %s, not %q", Dev, Holdout, All, name)
}
