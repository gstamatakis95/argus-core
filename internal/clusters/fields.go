// Facts from patterns. The documents of a pattern say the same thing with other values, so the pattern is read once and
// not every document: each place where they differ gets a name. From there on the documents are records with those
// fields, and the records domain takes them to the graph the way people set it (Fields). A model is asked once for a
// pattern at most, however many documents follow it or are yet to come.

package clusters

import (
	"cmp"
	"context"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/form"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

const (
	// FieldStep is the step of the LLM Gateway that names the fields of a pattern.
	FieldStep = "read_pattern"

	mostGaps    = 40  // read of one pattern, the ones with the most different values
	firstRead   = 200 // the documents that the fields are proposed from
	mostExample = 4000
	mostField   = 40 // characters of the name of a field
	mostKind    = 60 // characters of the name of a kind
)

// gap is a place where the documents of a pattern differ, as a reader is told about it.
type gap struct {
	Before string   `json:"before"`
	After  string   `json:"after"`
	Values []string `json:"values"`
}

// wording is a pattern as a reader is told about it.
type wording struct {
	Name    string
	Example string
	Gaps    []gap
	Classes []string // of the graph, with entities in the documents
}

// fieldReader names what stands in the gaps of a pattern, and may say where each field goes. It returns a field for
// each gap, in their order, one without a name for a gap that is not worth reading.
type fieldReader interface {
	Read(ctx context.Context, w wording) (name string, fields []Field, err error)
}

// readers are the algorithms that read a pattern.
var readers = algo.NewStage[llmgateway.Generator, fieldReader]("pattern_fields", "words")

// init registers the algorithms.
func init() {
	algo.Register(readers, "words", "Names each place where the documents of a pattern differ by the words around it "+
		"and by what the values look like. Needs no model.", struct{}{},
		func(llmgateway.Generator, struct{}) (fieldReader, error) { return nearWords{}, nil })
	algo.Register(readers, byAModel, "A language model reads one document of a pattern and the values in it, names "+
		"the fields, and says which are things and which are facts. One call for a pattern.", struct{}{},
		func(g llmgateway.Generator, _ struct{}) (fieldReader, error) { return modelReader{g}, nil })
}

// ReadPattern reads a pinned pattern and makes its documents records.
func (s *Service) ReadPattern(ctx context.Context, sc scope.Scope, m *pb.ReadPatternRequest, by *commonv1.Author) (
	*pb.Pin, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	r, err := pinNamed(ctx, st, m.PinId)
	if err != nil {
		return nil, err
	}
	was := store.Str(r, "record_kind")
	if kindIn(r) != pb.Kind_KIND_PATTERN {
		return nil, fault.Invalid("only a pattern can be read as fields. The documents of a topic have no " +
			"wording in common")
	}
	if was != "" && !m.Again {
		return nil, fault.Invalid("this pattern was read already")
	}
	how, _, err := choose(ctx, s, readers, FieldStep, m.UseModel)
	if err != nil {
		return nil, err
	}
	docs, err := s.membersOf(ctx, st, r)
	if err != nil {
		return nil, err
	}
	got, err := s.read(ctx, how, store.Str(r, "name"), docs)
	if err != nil {
		return nil, err
	}
	if was != "" {
		if err := s.Fields.Drop(ctx, sc, was); err != nil {
			return nil, err
		}
	}
	kind, err := s.Fields.Make(ctx, sc, got, docs[:min(len(docs), firstRead)], by)
	if err != nil {
		return nil, err
	}
	if err := disturb(ctx, st, m.PinId, store.Row{"record_kind": kind}); err != nil {
		return nil, err
	}
	r["record_kind"] = kind
	out, err := s.pinsOf(ctx, st, []store.Row{r})
	if err != nil {
		return nil, err
	}
	return out[0], s.follow(ctx, sc)
}

// membersOf are the documents of a pin, the central one first.
func (s *Service) membersOf(ctx context.Context, st *store.Store, pin store.Row) ([]string, error) {
	rows, err := st.Rows(ctx, members, store.Query{Where: belong(store.Str(pin, "id")), Cols: []string{"doc_id"},
		Order: []expr.Order{expr.Asc("doc_id")}})
	if err != nil {
		return nil, err
	}
	docs := make([]string, len(rows))
	for i, r := range rows {
		docs[i] = store.Str(r, "doc_id")
	}
	if i := slices.Index(docs, store.Str(pin, "central")); i > 0 {
		docs[0], docs[i] = docs[i], docs[0]
	}
	return docs, nil
}

// read sets some documents side by side, and names the places where they differ.
func (s *Service) read(ctx context.Context, how fieldReader, name string, docs []string) (Reading, error) {
	some := make([]string, 0, setSide)
	for i := range min(len(docs), setSide) {
		some = append(some, docs[i*len(docs)/min(len(docs), setSide)])
	}
	body, err := s.bodies(ctx, some)
	if err != nil {
		return Reading{}, err
	}
	var all []string
	for _, id := range some {
		d, ok := body[id]
		if _, is := record.Of(d.Meta); is {
			return Reading{}, fault.Invalid("these documents are records with fields already. Open Records to " +
				"choose which fields go to the graph")
		}
		if ok {
			all = append(all, d.Body)
		}
	}
	f, ds := form.Learn(all)
	if len(ds) == 0 {
		return Reading{}, fault.Invalid("the documents of this pattern do not differ, so there are no " +
			"fields to read")
	}
	f, ds = largest(f, ds)
	w := wording{Name: name, Example: grouping.Short(all[0], mostExample)}
	for _, d := range ds {
		g := gap{Before: d.Before, After: d.After}
		for _, v := range d.Values[:min(len(d.Values), mostValues)] {
			g.Values = append(g.Values, v.Text)
		}
		w.Gaps = append(w.Gaps, g)
	}
	classes, err := s.classes(ctx, some)
	if err != nil {
		return Reading{}, err
	}
	for _, c := range classes {
		w.Classes = append(w.Classes, c.Label)
	}
	called, fields, err := how.Read(ctx, w)
	if err != nil {
		return Reading{}, err
	}
	return readingOf(cmp.Or(called, kindName(name)), f, fields)
}

// largest keeps the gaps with the most different values when there are too many, in the order of the text.
func largest(f form.Form, ds []form.Difference) (form.Form, []form.Difference) {
	if len(ds) <= mostGaps {
		return f, ds
	}
	order := make([]int, len(ds))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(ds[b].Different, ds[a].Different) })
	order = order[:mostGaps]
	slices.Sort(order)
	out, kept := form.Form{Words: f.Words}, make([]form.Difference, 0, mostGaps)
	for _, i := range order {
		out.Gaps, kept = append(out.Gaps, f.Gaps[i]), append(kept, ds[i])
	}
	return out, kept
}

// readingOf puts the names into the form. No two fields have the same name, and gaps without one are left out.
func readingOf(name string, f form.Form, fields []Field) (Reading, error) {
	out := Reading{Name: grouping.Short(name, mostKind), Form: form.Form{Words: f.Words}}
	taken, now := map[string]bool{}, map[string]string{}
	for i, x := range fields[:min(len(fields), len(f.Gaps))] {
		if x.Name == "" {
			continue
		}
		said := fieldName(x.Name)
		x.Name = said
		for n := 2; taken[x.Name]; n++ {
			x.Name = said + "_" + strconv.Itoa(n)
		}
		taken[x.Name] = true
		if _, ok := now[said]; !ok {
			now[said] = x.Name
		}
		g := f.Gaps[i]
		g.Name = x.Name
		out.Form.Gaps = append(out.Form.Gaps, g)
		if x.Called != "" {
			out.Fields = append(out.Fields, x)
		}
	}
	for i, x := range out.Fields {
		if x.About != "" {
			out.Fields[i].About = now[fieldName(x.About)]
		}
	}
	if len(out.Form.Gaps) == 0 {
		return out, fault.Invalid("nothing in this pattern is worth reading as a field")
	}
	return out, nil
}

// fieldName is a name as fields have it: small letters, digits and underscores.
func fieldName(s string) string {
	parts := strings.FieldsFunc(textutil.Fold(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	name := strings.Join(parts, "_")
	if r := []rune(name); len(r) > mostField {
		name = strings.TrimRight(string(r[:mostField]), "_")
	}
	return cmp.Or(name, "value")
}

// nearWords names a gap after the word before or behind it, or after what its values look like.
type nearWords struct{}

// small are the words that say nothing about what follows them.
var small = strings.Fields("a an the for on in at by of with after before is are was were and or as to from into " +
	"than via it its has had have been be not no")

// Read names the gaps. The records domain proposes where they go.
func (nearWords) Read(_ context.Context, w wording) (string, []Field, error) {
	out := make([]Field, len(w.Gaps))
	for i, g := range w.Gaps {
		out[i].Name = g.name()
	}
	return "", out, nil
}

// name finds a name for one gap.
func (g gap) name() string {
	before, after := strings.Fields(textutil.Fold(g.Before)), strings.Fields(textutil.Fold(g.After))
	last, first, shape := "", "", g.shape()
	if len(before) > 0 {
		last = letters(before[len(before)-1])
	}
	if len(after) > 0 {
		first = letters(after[0])
	}
	way := last == "from" || last == "to"
	switch {
	case shape != "" && shape != "number":
		return shaped(last, shape, way)
	case telling(last):
		return last
	case shape == "number" && telling(first):
		return first
	case way:
		return last
	}
	for _, b := range slices.Backward(before) {
		if b = letters(b); telling(b) {
			return b
		}
	}
	return "value"
}

// shaped is the name for values that look like something of their own, such as from_ip.
func shaped(last, shape string, way bool) string {
	if way {
		return last + "_" + shape
	}
	return shape
}

// telling tells whether a word says something about what stands beside it.
func telling(word string) bool { return word != "" && !slices.Contains(small, word) }

// letters is the last run of letters of a word, such as user of "for:user=".
func letters(s string) string {
	parts := strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) })
	if len(parts) == 0 {
		return ""
	}
	return parts[len(parts)-1]
}

// shape is what all values look like, empty when they have nothing in common.
func (g gap) shape() string {
	for _, s := range []struct {
		name string
		is   func(string) bool
	}{
		{"ip", func(v string) bool { _, err := netip.ParseAddr(v); return err == nil }},
		{"number", func(v string) bool { return expr.IsNumber(strings.TrimSuffix(v, "%")) }},
		{"time", isTime},
		{"url", func(v string) bool { u, err := url.Parse(v); return err == nil && u.Scheme != "" && u.Host != "" }},
		{"email", func(v string) bool { return strings.Count(v, "@") == 1 && strings.Contains(v, ".") }},
		{"path", func(v string) bool { return strings.HasPrefix(v, "/") || strings.Contains(v, `:\`) }},
	} {
		full := slices.DeleteFunc(slices.Clone(g.Values), func(v string) bool { return v == "" })
		if len(full) > 0 && !slices.ContainsFunc(full, func(v string) bool { return !s.is(v) }) {
			return s.name
		}
	}
	return ""
}

// isTime tells whether a value is a date or a time of the day.
func isTime(v string) bool {
	if expr.IsDate(v) {
		return true
	}
	digits := 0
	for _, r := range v {
		switch {
		case unicode.IsDigit(r):
			digits++
		case !strings.ContainsRune(":-/.,+TZ ", r):
			return false
		}
	}
	return digits >= 4 && strings.ContainsAny(v, ":-/")
}

// kindName makes a name for one document of a pattern from that of the pattern: its words up to the first gap, without
// those that lead to it.
func kindName(name string) string {
	words := strings.Fields(strings.ReplaceAll(name, grouping.Gap, " "+grouping.Gap+" "))
	if at := slices.Index(words, grouping.Gap); at >= 0 {
		words = words[:at]
		if len(words) > 2 {
			words = words[:len(words)-1]
		}
		for len(words) > 1 && slices.Contains(small, textutil.Fold(words[len(words)-1])) {
			words = words[:len(words)-1]
		}
	}
	out := strings.Trim(strings.Join(words[:min(len(words), 6)], " "), ",;:.-()[]\"' ")
	if utf8.RuneCountInString(out) < 3 {
		return "Message"
	}
	r, n := utf8.DecodeRuneInString(out)
	return string(unicode.ToUpper(r)) + out[n:]
}

// modelReader has a language model read a pattern.
type modelReader struct{ gen llmgateway.Generator }

// saidField is what the model says about a gap.
type saidField struct {
	Number int    `json:"number"`
	Name   string `json:"name"`
	Goes   string `json:"goes"`
	Called string `json:"called"`
	About  int    `json:"about"`
}

// Read makes one call.
func (m modelReader) Read(ctx context.Context, w wording) (string, []Field, error) {
	type numberedGap struct {
		Number int `json:"number"`
		gap
	}
	gaps := make([]numberedGap, len(w.Gaps))
	for i, g := range w.Gaps {
		gaps[i] = numberedGap{i + 1, g}
	}
	list, err := lines(gaps)
	if err != nil {
		return "", nil, err
	}
	var out struct {
		Name   string      `json:"name"`
		Fields []saidField `json:"fields"`
	}
	err = ask(ctx, m.gen, question{step: FieldStep, system: prompts.Text("clusters/read_pattern"),
		text: prompts.Fill("clusters/read_pattern_message", "pattern", w.Name, "example", w.Example, "gaps", list,
			"classes", cmp.Or(strings.Join(w.Classes, ", "), "none yet")),
		answer: map[string]any{"name": aText, "fields": listOf(map[string]any{"number": aNumber, "name": aText,
			"goes": oneOf("thing", "fact", "nothing"), "called": aText, "about": aNumber})}}, &out)
	if err != nil {
		return "", nil, err
	}
	fields := fieldsOf(out.Fields, len(gaps))
	if !slices.ContainsFunc(fields, func(f Field) bool { return f.Name != "" }) {
		return "", nil, fmt.Errorf("the model named no field")
	}
	return strings.TrimSpace(out.Name), fields, nil
}

// fieldsOf reads what a model says about the gaps. A fact about something that is no thing is about the document.
func fieldsOf(list []saidField, gaps int) []Field {
	out := make([]Field, gaps)
	by := map[int]saidField{}
	for _, f := range list {
		if f.Number >= 1 && f.Number <= gaps && strings.TrimSpace(f.Name) != "" {
			by[f.Number] = f
		}
	}
	for n, f := range by {
		x := Field{Name: f.Name, Thing: f.Goes == "thing"}
		if f.Goes == "thing" || f.Goes == "fact" {
			plain := strings.ReplaceAll(fieldName(f.Name), "_", " ")
			x.Called = grouping.Short(cmp.Or(strings.TrimSpace(f.Called), plain), mostTitle)
		}
		if about := by[f.About]; f.Goes == "fact" && f.About != n && about.Goes == "thing" {
			x.About = about.Name
		}
		out[n-1] = x
	}
	return out
}
