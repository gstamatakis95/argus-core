// Drafting a tree from the top down with a language model, after the idea of TaxoAdapt (arXiv 2506.10737): each
// document gets a topic of its own, the topics become the subjects of a level, and a subject that many documents are
// about is divided in the same way. The model reads a sample. The other documents are filed later like any new one,
// so the cost does not grow with their number.

package shape

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// TopDown has a model read a sample of the documents, level by level.
type TopDown struct {
	Sample int `json:"sample"` // the documents that the model reads
	Batch  int `json:"batch"`  // the documents of one call
	Chars  int `json:"chars"`  // of a document that the model reads
	Widest int `json:"widest"` // the most subjects under one
	Dense  int `json:"dense"`  // a subject with this many documents of the sample is divided, and so many need a place
	Least  int `json:"least"`  // the documents of the sample that a subject needs
	ask    Asker
}

// standardTopDown are the parameters when none are set.
var standardTopDown = TopDown{Sample: 400, Batch: 20, Chars: 600, Widest: 12, Dense: 40, Least: 3}

// Check refuses values that cannot work.
func (t TopDown) Check() error {
	return errors.Join(atLeast("sample", t.Sample, 10), atLeast("batch", t.Batch, 1), atLeast("chars", t.Chars, 100),
		atLeast("widest", t.Widest, 2), atLeast("dense", t.Dense, 4), atLeast("least", t.Least, 1))
}

// Build drafts the tree. Without a model, or when it answers nothing for the first level, the groups make it. When it
// stops answering later the levels there are stay.
func (t TopDown) Build(ctx context.Context, c *Corpus, p Plan) ([]*Node, error) {
	var failed error
	if t.ask != nil {
		root := &Node{Texts: spread(len(c.Texts), t.Sample)}
		failed = t.divide(ctx, c, p, root, nil)
		if len(root.Under) > 0 {
			return root.Under, failed
		}
	}
	if failed != nil && !errors.Is(failed, ErrModel) {
		return nil, failed
	}
	plain, err := standardGroups.Build(ctx, c, p)
	return plain, errors.Join(err, failed)
}

// spread picks up to most of n texts, evenly from the first to the last.
func spread(n, most int) []int {
	out := make([]int, min(n, most))
	for i := range out {
		out[i] = i * n / len(out)
	}
	return out
}

// divide gives a subject narrower ones, and those theirs. above are the names from the top down to it.
func (t TopDown) divide(ctx context.Context, c *Corpus, p Plan, n *Node, above []string) error {
	if len(above) >= p.Depth || len(above) > 0 && len(n.Texts) < t.Dense {
		return nil
	}
	open, err := t.topics(ctx, c, p, n.Texts, above)
	if err != nil {
		return err
	}
	open, err = t.cover(ctx, p, n, above, open)
	for err == nil && waiting(open) >= t.Dense && len(n.Under) < t.Widest {
		before := len(open)
		if open, err = t.cover(ctx, p, n, above, open); len(open) == before {
			break
		}
	}
	n.Under = slices.DeleteFunc(n.Under, func(u *Node) bool { return len(u.Texts) < t.Least })
	if len(n.Under) < 2 && len(above) > 0 {
		n.Under = nil
	}
	slices.SortStableFunc(n.Under, func(a, b *Node) int { return len(b.Texts) - len(a.Texts) })
	for _, u := range n.Under {
		if err != nil {
			return err
		}
		err = t.divide(ctx, c, p, u, append(slices.Clone(above), u.Label))
	}
	return err
}

// topic is what a few documents of the sample are about, in the words of the model.
type topic struct {
	label string
	texts []int
}

// waiting is how many documents some topics have.
func waiting(ts []topic) int {
	n := 0
	for _, x := range ts {
		n += len(x.texts)
	}
	return n
}

// topics has the model say what each of some texts is about, one level below a subject. The most frequent come first.
func (t TopDown) topics(ctx context.Context, c *Corpus, p Plan, of []int, above []string) ([]topic, error) {
	at := map[string]int{}
	var out []topic
	for some := range slices.Chunk(of, t.Batch) {
		docs := make([]map[string]any, len(some))
		for n, i := range some {
			docs[n] = map[string]any{"n": n, "title": c.Texts[i].Title, "text": short(c.Texts[i].Body, t.Chars)}
		}
		var got struct {
			Documents []struct {
				N     int    `json:"n"`
				Topic string `json:"topic"`
			} `json:"documents"`
		}
		err := t.ask.Ask(ctx, "taxonomies/topics", map[string]any{"taxonomy": p, "above": append([]string{}, above...),
			"topics_so_far": labelsOf(out, 40), "documents": docs},
			object(map[string]any{"documents": list(object(map[string]any{"n": num, "topic": text}))}), &got)
		if err != nil {
			return nil, err
		}
		read := map[int]bool{}
		for _, d := range got.Documents {
			label := clean(d.Topic)
			key := textutil.Fold(label)
			if d.N < 0 || d.N >= len(some) || read[d.N] || label == "" {
				continue
			}
			read[d.N] = true
			if _, there := at[key]; !there {
				at[key] = len(out)
				out = append(out, topic{label: label})
			}
			out[at[key]].texts = append(out[at[key]].texts, some[d.N])
		}
	}
	slices.SortStableFunc(out, func(a, b topic) int { return len(b.texts) - len(a.texts) })
	return out, nil
}

// labelsOf are the names of the topics that the most documents have.
func labelsOf(ts []topic, most int) []string {
	byCount := slices.SortedStableFunc(slices.Values(ts), func(a, b topic) int { return len(b.texts) - len(a.texts) })
	out := []string{}
	for _, x := range byCount[:min(most, len(byCount))] {
		out = append(out, x.label)
	}
	return out
}

// covering is a subject in the answer of the model, with the topics it covers.
type covering struct {
	Label      string   `json:"label"`
	Definition string   `json:"definition"`
	Others     []string `json:"other_names"`
	Topics     []int    `json:"topics"`
}

// cover has the model make subjects right under one from topics, or put topics under those there are. It returns the
// topics that have no place yet.
func (t TopDown) cover(ctx context.Context, p Plan, n *Node, above []string, open []topic) ([]topic, error) {
	if len(open) == 0 {
		return nil, nil
	}
	shown := make([]map[string]any, len(open))
	for i, x := range open {
		shown[i] = map[string]any{"n": i, "topic": x.label, "documents": len(x.texts)}
	}
	there := []map[string]string{}
	at := map[string]*Node{}
	for _, u := range n.Under {
		there = append(there, map[string]string{"label": u.Label, "definition": u.Definition})
		at[textutil.Fold(u.Label)] = u
	}
	var got struct {
		Subjects []covering `json:"subjects"`
	}
	err := t.ask.Ask(ctx, "taxonomies/divide", map[string]any{"taxonomy": p, "above": append([]string{}, above...),
		"subjects_so_far": there, "most": t.Widest, "topics": shown}, object(map[string]any{"subjects": list(object(
		map[string]any{"label": text, "definition": text, "other_names": list(text), "topics": list(num)}))}), &got)
	if err != nil {
		return open, err
	}
	used := map[int]bool{}
	for _, s := range got.Subjects {
		u := t.subject(n, at, s, above)
		if u == nil {
			continue
		}
		for _, k := range s.Topics {
			if k >= 0 && k < len(open) && !used[k] {
				used[k] = true
				u.Texts = append(u.Texts, open[k].texts...)
			}
		}
		slices.Sort(u.Texts)
	}
	var left []topic
	for i, x := range open {
		if !used[i] {
			left = append(left, x)
		}
	}
	return left, nil
}

// subject finds the subject of an answer under one, or adds it. It is nil for one without a name of its own, and when
// there are as many as there may be.
func (t TopDown) subject(n *Node, at map[string]*Node, s covering, above []string) *Node {
	label := clean(s.Label)
	key := textutil.Fold(label)
	if u := at[key]; u != nil {
		return u
	}
	same := func(up string) bool { return textutil.Fold(up) == key }
	if label == "" || len(n.Under) >= t.Widest || slices.ContainsFunc(above, same) {
		return nil
	}
	at[key] = &Node{Label: label, Definition: strings.TrimSpace(s.Definition), Others: s.Others}
	n.Under = append(n.Under, at[key])
	return at[key]
}
