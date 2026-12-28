// Live documents as a source. A section that argus wrote from facts and passages is good to start from, so Reflect
// reads the ones that fit the question first. It is no source of its own: every statement counts only when the answer
// may use everything the statement rests on, and a section that is out of date is left to its sources.

package ask

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

const (
	mostSections = 3    // how many sections one answer starts from
	sectionChars = 1600 // the most text of one of them
	halfOfWords  = 0.5  // how many words of a question that names nothing have to be in a section
)

// Documents lists the sections of the live documents of the context's scope that are about today and not out of date,
// or those that there were at a moment of knowledge.
type Documents interface {
	Sections(ctx context.Context, knownAt string) ([]WrittenSection, error)
}

// WrittenSection is a section of a live document.
type WrittenSection struct {
	ID    string // of the document and the section, with a slash between
	Name  string // of the document, with the section's title
	Lines []WrittenLine
	Own   bool // a person worded it
}

// WrittenLine is a statement with what it rests on.
type WrittenLine struct {
	Text  string
	Facts []string
	Other bool // it rests on something besides facts too
}

// written finds the sections that fit the question best.
func (r *run) written() ([]Citation, error) {
	if r.a.Docs == nil || r.wall() != "" {
		return nil, nil
	}
	all, err := r.a.Docs.Sections(r.ctx, r.tx)
	if err != nil {
		return nil, err
	}
	fit := map[string]float64{}
	all = slices.DeleteFunc(all, func(x WrittenSection) bool {
		fit[x.ID] = r.fits(x)
		return fit[x.ID] == 0
	})
	slices.SortStableFunc(all, func(a, b WrittenSection) int {
		return cmp.Or(cmp.Compare(fit[b.ID], fit[a.ID]), cmp.Compare(a.ID, b.ID))
	})
	var out []Citation
	for _, x := range all {
		c, err := r.usableLines(x)
		if err != nil {
			return nil, err
		}
		if c.Text != "" {
			out = append(out, c)
		}
		if len(out) == mostSections {
			break
		}
	}
	r.rd.note(Read{"step": "documents", "found": len(out)})
	return out, nil
}

// fits says how well a section fits the question, 0 for not at all. It has to speak of something the question names,
// or hold half of its words when it names nothing.
func (r *run) fits(x WrittenSection) float64 {
	text := x.Name
	for _, l := range x.Lines {
		text += " " + l.Text
	}
	named, folded := 0.0, " "+strings.Join(textutil.Words(text), " ")+" "
	for _, e := range r.u.Entities {
		if strings.Contains(folded, " "+strings.Join(textutil.Words(e.Name), " ")+" ") {
			named++
		}
	}
	have := map[string]bool{}
	for _, t := range key(text) {
		have[stem(t)] = true
	}
	n := 0
	for k := range r.kw {
		if have[k] {
			n++
		}
	}
	share := float64(n) / float64(max(len(r.kw), 1))
	if named == 0 && (len(r.u.Entities) > 0 || share < halfOfWords) {
		return 0
	}
	return named + share
}

// usableLines is a section as a source, with the statements that rest on nothing the options rule out.
func (r *run) usableLines(x WrittenSection) (Citation, error) {
	c := Citation{Kind: kindDocument, Role: "context", ID: x.ID, Reason: x.Name}
	var ids []string
	for _, l := range x.Lines {
		ids = append(ids, l.Facts...)
	}
	facts, may, err := r.allowed(ids)
	if err != nil {
		return c, err
	}
	narrow := !yes(r.req.Passages, true) || r.req.ReviewedOnly || r.req.MinConfidence > 0
	var text []string
	size := 0
	for _, l := range x.Lines {
		if narrow && (l.Other || len(l.Facts) == 0 && !x.Own) ||
			slices.ContainsFunc(l.Facts, func(id string) bool { return !may[id] }) {
			continue
		}
		if size += len(l.Text); size > sectionChars && len(text) > 0 {
			break
		}
		text = append(text, l.Text)
	}
	c.Text = strings.Join(text, " ")
	c.Evidence, c.EvidenceCount = quotesOf(facts)
	return c, nil
}
