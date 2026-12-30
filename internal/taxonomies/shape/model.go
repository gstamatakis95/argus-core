// The algorithms that ask a language model. Each starts from what the one without a model found, sends the model a
// small part at a time, since models lose sight of long lists, and checks what comes back. What the model leaves out
// or gets wrong falls back to what the words say, and so does everything when no model may be asked or it does not
// answer.

package shape

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// labelLong is the longest name of a subject, in characters.
const labelLong = 80

// text, list and object are JSON schemas.
var (
	text = map[string]any{"type": "string"}
	yes  = map[string]any{"type": "boolean"}
	num  = map[string]any{"type": "integer"}
)

// list is the schema of a list.
func list(of map[string]any) map[string]any { return map[string]any{"type": "array", "items": of} }

// object is the schema of an object that has all of its fields.
func object(fields map[string]any) map[string]any {
	names := make([]any, 0, len(fields))
	for f := range fields {
		names = append(names, f)
	}
	slices.SortFunc(names, func(a, b any) int { return strings.Compare(a.(string), b.(string)) })
	return map[string]any{"type": "object", "additionalProperties": false, "required": names, "properties": fields}
}

// bundle is a group of texts as a model sees it.
type bundle struct {
	N         int      `json:"n"`
	Documents int      `json:"documents"`
	Words     []string `json:"words"`
	Examples  []string `json:"examples"`
}

// bundleOf describes some texts by their words and by the beginnings of a few.
func (c *Corpus) bundleOf(n int, of []int, examples int) bundle {
	b := bundle{N: n, Documents: len(of), Words: c.profile(of).Top(12)}
	for i := range min(examples, len(of)) {
		t := c.Texts[of[i*len(of)/min(examples, len(of))]]
		b.Examples = append(b.Examples, short(t.Title+": "+t.Body, 240))
	}
	return b
}

// short puts a text on one line and cuts it.
func short(s string, most int) string {
	r := []rune(strings.Join(strings.Fields(s[:min(len(s), 8*most)]), " "))
	return strings.ToValidUTF8(string(r[:min(len(r), most)]), "")
}

// clean is a name as a tree takes it, empty when it is none.
func clean(label string) string {
	return strings.Trim(short(label, labelLong), " .,;:\"'")
}

// Arrange has a model make a tree of the groups.
type Arrange struct {
	Groups
	Examples int `json:"examples"` // the documents of a group that the model sees the beginning of
	ask      Asker
}

// Check refuses values that cannot work.
func (a Arrange) Check() error {
	return errors.Join(a.Groups.Check(), atLeast("examples", a.Examples, 1))
}

// atOnce is how many groups a model arranges in one call. The next call gets the subjects there are so far.
const atOnce = 40

// drafted is a subject in the answer of the model.
type drafted struct {
	Label      string   `json:"label"`
	Parent     string   `json:"parent"`
	Definition string   `json:"definition"`
	Others     []string `json:"other_names"`
	Groups     []int    `json:"groups"`
}

// Build drafts the tree. A group that the model leaves out has nothing in common that a person would look for, so it is
// no subject. Its documents are filed like new ones, and those that fit nowhere wait for a subject of their own.
func (a Arrange) Build(ctx context.Context, c *Corpus, p Plan) ([]*Node, error) {
	plain, err := a.Groups.Build(ctx, c, p)
	if err != nil || a.ask == nil || len(plain) == 0 {
		return plain, err
	}
	d := &draft{at: map[string]*Node{}, level: map[string]int{}, depth: p.Depth}
	fine := finest(plain)
	for from := 0; from < len(fine); from += atOnce {
		part := fine[from:min(len(fine), from+atOnce)]
		bs := make([]bundle, len(part))
		for i, n := range part {
			bs[i] = c.bundleOf(from+i, n.Texts, a.Examples)
		}
		var got struct {
			Subjects []drafted `json:"subjects"`
		}
		err := a.ask.Ask(ctx, "taxonomies/arrange", map[string]any{"taxonomy": p, "subjects_so_far": d.outline(),
			"groups": bs}, object(map[string]any{"subjects": list(object(map[string]any{"label": text, "parent": text,
			"definition": text, "other_names": list(text), "groups": list(num)}))}), &got)
		if err != nil {
			return plain, err
		}
		d.take(got.Subjects, fine, from, from+len(part))
	}
	for _, n := range d.top {
		n.gather()
	}
	if top := prune(d.top); len(top) > 0 {
		return top, nil
	}
	return plain, nil
}

// finest are the subjects of a draft that have none under them.
func finest(ns []*Node) []*Node {
	var out []*Node
	for _, n := range ns {
		if len(n.Under) == 0 {
			out = append(out, n)
			continue
		}
		out = append(out, finest(n.Under)...)
	}
	return out
}

// draft is a tree in the making.
type draft struct {
	top   []*Node
	at    map[string]*Node // by the folded label
	level map[string]int
	order []string
	used  map[int]bool
	depth int
}

// outline are the subjects there are, as the model gets them.
func (d *draft) outline() []map[string]string {
	out := []map[string]string{}
	for _, k := range d.order {
		out = append(out, map[string]string{"label": d.at[k].Label, "definition": d.at[k].Definition})
	}
	return out
}

// take adds the subjects of an answer. A parent that is not there or too deep puts the subject at the top, and a group
// counts once.
func (d *draft) take(got []drafted, fine []*Node, from, to int) {
	if d.used == nil {
		d.used = map[int]bool{}
	}
	for _, s := range parentsFirst(got) {
		label := clean(s.Label)
		key := textutil.Fold(label)
		if label == "" {
			continue
		}
		n := d.at[key]
		if n == nil {
			n = &Node{Label: label, Definition: strings.TrimSpace(s.Definition), Others: s.Others}
			up := textutil.Fold(clean(s.Parent))
			if parent := d.at[up]; parent != nil && d.level[up] < d.depth {
				parent.Under = append(parent.Under, n)
				d.level[key] = d.level[up] + 1
			} else {
				d.top = append(d.top, n)
				d.level[key] = 1
			}
			d.at[key] = n
			d.order = append(d.order, key)
		}
		for _, g := range s.Groups {
			if g >= from && g < to && !d.used[g] {
				d.used[g] = true
				n.Texts = append(n.Texts, fine[g].Texts...)
			}
		}
	}
}

// parentsFirst orders subjects so that a parent comes before those under it. Those in a circle come last.
func parentsFirst(got []drafted) []drafted {
	named := map[string]bool{}
	for _, s := range got {
		named[textutil.Fold(clean(s.Label))] = true
	}
	var out []drafted
	left := slices.Clone(got)
	for len(left) > 0 {
		n := len(left)
		left = slices.DeleteFunc(left, func(s drafted) bool {
			if named[textutil.Fold(clean(s.Parent))] {
				return false
			}
			out = append(out, s)
			return true
		})
		for _, s := range out {
			delete(named, textutil.Fold(clean(s.Label)))
		}
		if len(left) == n {
			return append(out, left...)
		}
	}
	return out
}

// gather adds the texts of the subjects under one to it.
func (n *Node) gather() {
	for _, u := range n.Under {
		u.gather()
		n.Texts = append(n.Texts, u.Texts...)
	}
	slices.Sort(n.Texts)
	n.Texts = slices.Compact(n.Texts)
}

// prune takes out the subjects without a text.
func prune(ns []*Node) []*Node {
	out := slices.DeleteFunc(ns, func(n *Node) bool { return len(n.Texts) == 0 })
	for _, n := range out {
		n.Under = prune(n.Under)
	}
	return out
}

// ModelNames has a model write the names.
type ModelNames struct {
	Examples int `json:"examples"` // the documents of a subject that the model sees the beginning of
	Batch    int `json:"batch"`    // the subjects of one call
	ask      Asker
}

// Check refuses values that cannot work.
func (m ModelNames) Check() error {
	return errors.Join(atLeast("examples", m.Examples, 1), atLeast("batch", m.Batch, 1))
}

// Name names every subject that has no name. The words name what the model does not.
func (m ModelNames) Name(ctx context.Context, c *Corpus, p Plan, top []*Node) error {
	var failed error
	if m.ask != nil {
		failed = m.level(ctx, c, p, top, nil)
	}
	return errors.Join(standardNames.Name(ctx, c, p, top), failed)
}

// level has the subjects under one named. above are the names above them.
func (m ModelNames) level(ctx context.Context, c *Corpus, p Plan, nodes []*Node, above []string) error {
	var open []*Node
	var beside []string
	for _, n := range nodes {
		if n.Label == "" {
			open = append(open, n)
		} else {
			beside = append(beside, n.Label)
		}
	}
	for some := range slices.Chunk(open, m.Batch) {
		if err := m.batch(ctx, c, p, some, above, beside); err != nil {
			return err
		}
		for _, n := range some {
			if n.Label != "" {
				beside = append(beside, n.Label)
			}
		}
	}
	for _, n := range nodes {
		if err := m.level(ctx, c, p, n.Under, append(slices.Clone(above), n.Label)); err != nil {
			return err
		}
	}
	return nil
}

// batch has a few subjects named that are beside each other.
func (m ModelNames) batch(ctx context.Context, c *Corpus, p Plan, some []*Node, above, beside []string) error {
	bs := make([]bundle, len(some))
	for i, n := range some {
		bs[i] = c.bundleOf(i, n.Texts, m.Examples)
	}
	var got struct {
		Names []struct {
			N          int      `json:"n"`
			Label      string   `json:"label"`
			Definition string   `json:"definition"`
			Others     []string `json:"other_names"`
		} `json:"names"`
	}
	err := m.ask.Ask(ctx, "taxonomies/name", map[string]any{"taxonomy": p, "above": append([]string{}, above...),
		"beside": append([]string{}, beside...), "subjects": bs}, object(map[string]any{"names": list(object(
		map[string]any{"n": num, "label": text, "definition": text, "other_names": list(text)}))}), &got)
	if err != nil {
		return err
	}
	taken := map[string]bool{}
	for _, b := range append(slices.Clone(beside), above...) {
		taken[textutil.Fold(b)] = true
	}
	for _, g := range got.Names {
		label := clean(g.Label)
		if g.N < 0 || g.N >= len(some) || some[g.N].Label != "" || label == "" || taken[textutil.Fold(label)] {
			continue
		}
		taken[textutil.Fold(label)] = true
		some[g.N].Label, some[g.N].Definition, some[g.N].Others = label, strings.TrimSpace(g.Definition), g.Others
	}
	return nil
}

// ModelFiling files by words, and has a model file what they could not place.
type ModelFiling struct {
	WordFiling
	Batch int `json:"batch"` // the documents of one call
	Chars int `json:"chars"` // of a document that the model reads
	ask   Asker
}

// Check refuses values that cannot work.
func (m ModelFiling) Check() error {
	return errors.Join(m.WordFiling.Check(), atLeast("batch", m.Batch, 1), atLeast("chars", m.Chars, 100))
}

// File files texts.
func (m ModelFiling) File(ctx context.Context, t *Tree, ts []Text) ([][]Place, error) {
	out, err := m.WordFiling.File(ctx, t, ts)
	if err != nil || m.ask == nil || len(t.Subjects) == 0 {
		return out, err
	}
	var open []int
	for i := range ts {
		if len(out[i]) == 0 && strings.TrimSpace(ts[i].Body) != "" {
			open = append(open, i)
		}
	}
	for some := range slices.Chunk(open, m.Batch) {
		if err := m.batch(ctx, t, ts, some, out); err != nil {
			return out, err
		}
	}
	return out, nil
}

// batch has a few texts filed.
func (m ModelFiling) batch(ctx context.Context, t *Tree, ts []Text, some []int, out [][]Place) error {
	docs := make([]map[string]any, len(some))
	for n, i := range some {
		docs[n] = map[string]any{"n": n, "title": ts[i].Title, "text": short(ts[i].Body, m.Chars)}
	}
	var got struct {
		Documents []struct {
			N        int    `json:"n"`
			Subjects []int  `json:"subjects"`
			Quote    string `json:"quote"`
		} `json:"documents"`
	}
	shown := t.near(ts, some)
	err := m.ask.Ask(ctx, "taxonomies/file", map[string]any{"taxonomy": t.Plan, "subjects": t.shown(shown),
		"documents": docs}, object(map[string]any{"documents": list(object(map[string]any{"n": num,
		"subjects": list(num), "quote": text}))}), &got)
	if err != nil {
		return err
	}
	for _, d := range got.Documents {
		if d.N < 0 || d.N >= len(some) || len(out[some[d.N]]) > 0 {
			continue
		}
		i := some[d.N]
		for _, s := range slices.Compact(slices.Sorted(slices.Values(d.Subjects))) {
			if !slices.Contains(shown, s) || len(out[i]) == m.Most {
				continue
			}
			p := Place{Subject: t.Subjects[s].ID, Score: 1, ByModel: true}
			if at := strings.Index(ts[i].Body, d.Quote); at >= 0 && strings.TrimSpace(d.Quote) != "" {
				p.cut(ts[i].Body, at, at+len(d.Quote))
			} else {
				p.quote(t, ts[i].Body)
			}
			out[i] = append(out[i], p)
		}
	}
	return nil
}

// near are the places of the subjects that a model chooses from for some texts: those at the top, and the ones whose
// words are the closest.
func (t *Tree) near(ts []Text, some []int) []int {
	in := map[int]bool{}
	for _, i := range t.under[""] {
		in[i] = true
	}
	for _, i := range some {
		scores := t.Scores(BagOf(ts[i]))
		order := make([]int, len(scores))
		for k := range order {
			order[k] = k
		}
		slices.SortStableFunc(order, func(a, b int) int {
			switch {
			case scores[a] > scores[b]:
				return -1
			case scores[a] < scores[b]:
				return 1
			}
			return 0
		})
		for _, k := range order[:min(len(order), max(8, 80/len(some)))] {
			in[k] = true
		}
	}
	out := make([]int, 0, len(in))
	for i := range in {
		out = append(out, i)
	}
	slices.Sort(out)
	return out
}

// shown are subjects as a model reads them, with their place as the number.
func (t *Tree) shown(at []int) []map[string]any {
	out := make([]map[string]any, len(at))
	for i, k := range at {
		out[i] = map[string]any{"n": k, "subject": strings.Join(t.Path(t.Subjects[k].ID), " > "),
			"definition": t.Subjects[k].Definition}
	}
	return out
}

// Judged has a model judge what the counts found.
type Judged struct {
	Counts
}

// Look finds ideas and drops those that the model speaks against.
func (j Judged) Look(ctx context.Context, f *Findings) ([]Idea, error) {
	ideas, err := j.Counts.Look(ctx, f)
	if err != nil || j.tools.Ask == nil || len(ideas) == 0 {
		return ideas, err
	}
	const most = 20
	var out []Idea
	for some := range slices.Chunk(ideas, most) {
		kept, err := j.judge(ctx, f, some)
		if err != nil {
			return ideas, err
		}
		out = append(out, kept...)
	}
	return out, nil
}

// judge has a few ideas judged.
func (j Judged) judge(ctx context.Context, f *Findings, ideas []Idea) ([]Idea, error) {
	asked := make([]map[string]any, len(ideas))
	for i, x := range ideas {
		examples, err := f.examples(ctx, x)
		if err != nil {
			return nil, err
		}
		asked[i] = map[string]any{"n": i, "change": x.Title, "found": x.Reason, "where": f.where(x),
			"examples": examples}
	}
	var got struct {
		Verdicts []struct {
			N      int    `json:"n"`
			Good   bool   `json:"good"`
			Reason string `json:"reason"`
		} `json:"verdicts"`
	}
	err := j.tools.Ask.Ask(ctx, "taxonomies/judge", map[string]any{"taxonomy": f.Tree.Plan, "changes": asked},
		object(map[string]any{"verdicts": list(object(map[string]any{"n": num, "good": yes, "reason": text}))}), &got)
	if err != nil {
		return nil, err
	}
	bad := map[int]bool{}
	for _, v := range got.Verdicts {
		if v.N < 0 || v.N >= len(ideas) {
			continue
		}
		bad[v.N] = !v.Good
		if r := strings.TrimSpace(v.Reason); r != "" {
			ideas[v.N].Reason, ideas[v.N].ByModel = ideas[v.N].Reason+" "+r, true
		}
	}
	var out []Idea
	for i, x := range ideas {
		if !bad[i] {
			out = append(out, x)
		}
	}
	return out, nil
}

// where says where in the tree an idea is.
func (f *Findings) where(x Idea) []string {
	var out []string
	for _, id := range []string{x.Parent, x.Subject, x.Into} {
		if id != "" {
			out = append(out, strings.Join(f.Tree.Path(id), " > "))
		}
	}
	return out
}

// examples are the beginnings of a few documents that an idea is about.
func (f *Findings) examples(ctx context.Context, x Idea) ([]string, error) {
	var ids []string
	for _, n := range x.New {
		ids = append(ids, basic.Spread(n.Docs, 3)...)
	}
	for _, id := range []string{x.Subject, x.Into} {
		ids = append(ids, basic.Spread(f.below(id), 3)...)
	}
	if len(ids) == 0 {
		return []string{}, nil
	}
	ts, err := f.Read(ctx, ids[:min(len(ids), 12)])
	if err != nil {
		return nil, err
	}
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = short(t.Title+": "+t.Body, 200)
	}
	return out, nil
}

// Move is a step of a change to the tree. Which fields it takes depends on what it does.
type Move struct {
	Op         string   `json:"op"` // add, edit, move, merge or remove
	Subject    string   `json:"subject"`
	Label      string   `json:"label"`
	Parent     string   `json:"parent"`
	Into       string   `json:"into"`
	Definition string   `json:"definition"`
	Others     []string `json:"other_names"`
}

// Proposal is some changes that belong together.
type Proposal struct {
	Title  string `json:"title"`
	Reason string `json:"reason"`
	Moves  []Move `json:"steps"`
}

// mostShown is how many subjects a model reads when it looks at a tree.
const mostShown = 150

// Consult has a model look at a tree, or at a subject with those under it. With a request it says how to do what the
// request asks for, and without one it says what is wrong. The ids in the answer are those of the tree.
func Consult(ctx context.Context, ask Asker, f *Findings, request string) ([]Proposal, error) {
	ids := f.Tree.Below(f.Within)
	if f.Within == "" {
		ids = ids[1:]
	}
	if len(ids) > mostShown {
		return nil,
			fmt.Errorf("%w: %d subjects are more than the %d that a model reads at once, choose one subject to "+
				"look under", ErrTooMany, len(ids), mostShown)
	}
	rows, at := make([]map[string]any, len(ids)), map[string]string{"": ""}
	for i, id := range ids {
		at["s"+strconv.Itoa(i+1)] = id
	}
	number := map[string]string{}
	for n, id := range at {
		number[id] = n
	}
	for i, id := range ids {
		s, _ := f.Tree.Get(id)
		rows[i] = map[string]any{"id": number[id], "parent": number[s.Parent], "label": s.Label,
			"definition": s.Definition, "documents": len(f.below(id)), "words": s.Words.Top(8)}
	}
	in := map[string]any{"taxonomy": f.Tree.Plan, "subjects": rows, "documents_that_fit_nowhere": len(f.Unfiled)}
	prompt := "taxonomies/check"
	if request != "" {
		in["request"], prompt = request, "taxonomies/change"
	}
	op := map[string]any{"type": "string", "enum": []any{"add", "edit", "move", "merge", "remove"}}
	var got struct {
		Changes []Proposal `json:"changes"`
	}
	err := ask.Ask(ctx, prompt, in, object(map[string]any{"changes": list(object(map[string]any{"title": text,
		"reason": text, "steps": list(object(map[string]any{"op": op, "subject": text, "label": text, "parent": text,
			"into": text, "definition": text, "other_names": list(text)}))}))}), &got)
	if err != nil {
		return nil, err
	}
	var out []Proposal
	for _, p := range got.Changes {
		if translated(p.Moves, at) && len(p.Moves) > 0 {
			out = append(out, p)
		}
	}
	return out, nil
}

// ErrTooMany is returned for a tree that is too large for a model to read.
var ErrTooMany = errors.New("too large")

// translated puts the ids of the tree in the place of the numbers the model saw. It is false when one is not there.
func translated(ms []Move, at map[string]string) bool {
	for i := range ms {
		m := &ms[i]
		for _, id := range []*string{&m.Subject, &m.Parent, &m.Into} {
			if strings.HasPrefix(*id, "new:") {
				continue
			}
			real, ok := at[*id]
			if !ok {
				return false
			}
			*id = real
		}
	}
	return true
}

// BetterNames has a model name the subjects of a tree that are given without a name. Those it does not name stay so.
func BetterNames(ctx context.Context, ask Asker, c *Corpus, p Plan, above []string, top []*Node) error {
	return ModelNames{Examples: 5, Batch: 12, ask: ask}.level(ctx, c, p, top, above)
}
