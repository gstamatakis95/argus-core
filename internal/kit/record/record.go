// Package record is how a record with many fields, such as one big JSON object, becomes the text of a document and is
// read back from it. Every field is a line "path: value", so each of them can be searched and quoted like any other
// text. A value that is prose, such as a description or a stack trace, follows after the lines under its path, because
// it is worth reading as text. The text of the document is the one truth: what is redacted there is redacted in the
// fields too, and any document store can hold it.
package record

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// Meta is the key of a document's metadata that says it is a record. It holds an About.
	Meta = "record"
	// Kind is the kind of the segment with the fields that have a line each.
	Kind = "fields"
	// MostFields is how many fields a record may have.
	MostFields = 20_000
	// mostDepth is how deep the objects and lists of a record may lie in each other.
	mostDepth = 64
	// proseWords is how many words make a value prose.
	proseWords = 12
	// mostTitle is how many characters a title has.
	mostTitle = 160
	// mark is what stands between the path and the value of a line.
	mark = ": "
)

// Field is one value of a record with the path to it, such as host.name or items[0].price. Text says that the value is
// prose however short it is.
type Field struct {
	Path  string
	Value string
	Text  bool
}

// prose tells whether a field is written as text of its own.
func (f Field) prose() bool { return f.Text || IsProse(f.Value) }

// Placed is a field with its place in the text of the document, in characters. For a line that is the whole line.
type Placed struct {
	Field
	Start, End int
}

// About is what the metadata of a document say of its record: how many fields it has, the paths of those that are prose
// in the order of the text, and what the source was called.
type About struct {
	Fields int
	Prose  []string
	From   string
}

// Value is the form metadata hold it in.
func (a About) Value() map[string]any {
	prose := make([]any, len(a.Prose))
	for i, p := range a.Prose {
		prose[i] = p
	}
	return map[string]any{"fields": a.Fields, "prose": prose, "from": a.From}
}

// Of reads what the metadata of a document say of its record. ok is false when it is not a record.
func Of(meta map[string]any) (a About, ok bool) {
	m, ok := meta[Meta].(map[string]any)
	if !ok {
		return a, false
	}
	switch n := m["fields"].(type) {
	case int:
		a.Fields = n
	case int64:
		a.Fields = int(n)
	case float64:
		a.Fields = int(n)
	}
	a.From, _ = m["from"].(string)
	prose, _ := m["prose"].([]any)
	for _, p := range prose {
		if s, ok := p.(string); ok {
			a.Prose = append(a.Prose, s)
		}
	}
	return a, true
}

var (
	index  = regexp.MustCompile(`\[\d+\]`)
	breaks = regexp.MustCompile(`[\s\p{Z}\x{85}]+`)
)

// Key is the path of a field without the places in lists, the same for every item: items[].price for items[2].price.
func Key(path string) string { return index.ReplaceAllString(path, "[]") }

// Last is the name a path ends in, without the marks of a list.
func Last(path string) string {
	path = strings.TrimRight(index.ReplaceAllString(path, ""), "[]")
	return path[strings.LastIndex(path, ".")+1:]
}

// Parent is the path of the object that a field lies in, empty at the top.
func Parent(path string) string {
	i := strings.LastIndex(path, ".")
	if i < 0 {
		return ""
	}
	return path[:i]
}

// IsProse tells whether a value reads like text rather than like the value of a field.
func IsProse(v string) bool {
	return strings.ContainsAny(strings.TrimSpace(v), "\n\r") || len(strings.Fields(v)) >= proseWords
}

// Flatten reads one JSON object as its fields, in their order. Values that say nothing (null, an empty text, an empty
// list) are left out.
func Flatten(raw json.RawMessage) ([]Field, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	f := &flat{dec: dec}
	if err := f.value("", 0); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return f.out, nil
}

// FromMap is Flatten for an object that was read before, with its fields in the order of the alphabet.
func FromMap(data map[string]any) ([]Field, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	return Flatten(raw)
}

// flat walks through a JSON value and collects its fields.
type flat struct {
	dec *json.Decoder
	out []Field
}

// value reads the next value, which has a path.
func (f *flat) value(path string, depth int) error {
	if depth > mostDepth {
		return fmt.Errorf("the fields lie more than %d levels deep", mostDepth)
	}
	t, err := f.dec.Token()
	if err != nil {
		return err
	}
	switch x := t.(type) {
	case json.Delim:
		if x == '{' {
			return f.object(path, depth)
		}
		return f.list(path, depth)
	case nil:
		return nil
	case string:
		return f.add(path, x)
	}
	return f.add(path, clock(path, fmt.Sprint(t)))
}

// object reads the members of an object up to its end.
func (f *flat) object(path string, depth int) error {
	for f.dec.More() {
		t, err := f.dec.Token()
		if err != nil {
			return err
		}
		name, _ := t.(string)
		name = clean(name)
		if path != "" {
			name = path + "." + name
		}
		if err := f.value(name, depth+1); err != nil {
			return err
		}
	}
	_, err := f.dec.Token()
	return err
}

// list reads the items of a list up to its end.
func (f *flat) list(path string, depth int) error {
	for i := 0; f.dec.More(); i++ {
		if err := f.value(path+"["+strconv.Itoa(i)+"]", depth+1); err != nil {
			return err
		}
	}
	_, err := f.dec.Token()
	return err
}

// clean is the name of a field as a path can hold it: on one line, and without what ends a path.
func clean(name string) string {
	name = strings.TrimSpace(breaks.ReplaceAllString(strings.ToValidUTF8(name, ""), " "))
	for strings.Contains(name, mark) {
		name = strings.ReplaceAll(name, mark, ":")
	}
	if name = strings.TrimRight(name, ":"); name == "" {
		return "_"
	}
	return name
}

// add notes a field that says something.
func (f *flat) add(path, v string) error {
	v = strings.ReplaceAll(strings.ToValidUTF8(v, ""), "\x00", "")
	if strings.TrimSpace(v) == "" {
		return nil
	}
	if len(f.out) == MostFields {
		return fmt.Errorf("it has more than %d fields", MostFields)
	}
	if path == "" {
		path = "value"
	}
	f.out = append(f.out, Field{Path: path, Value: v})
	return nil
}

// timely finds the names of fields that hold an instant.
var timely = regexp.MustCompile(`(?i)(^|[_\-@. ])(time|timestamp|date|datetime|ts|at|created|updated|modified|when)$|` +
	`[a-z](Time|Timestamp|Date|At|On)$`)

// clock writes the seconds or milliseconds since 1970 of a field that holds an instant as a date and time, which a
// person can read and a filter can compare. Every other number stays as it is.
func clock(path, v string) string {
	if !timely.MatchString(Last(path)) {
		return v
	}
	n, err := strconv.ParseFloat(v, 64)
	switch {
	case err != nil:
		return v
	case n >= 1e11 && n < 1e13:
		return time.UnixMilli(int64(n)).UTC().Format(time.RFC3339Nano)
	case n >= 1e8 && n < 1e10:
		return time.UnixMilli(int64(n * 1000)).UTC().Format(time.RFC3339Nano)
	}
	return v
}

// happened are the names of the fields that say when a record happened, the best one first.
var happened = []string{"@timestamp", "timestamp", "happened_at", "occurred_at", "event_time", "date", "datetime",
	"time", "created_at", "createdat", "created", "started_at", "updated_at", "updatedat", "modified"}

// called are the names of the fields that say what a record is called, the best one first.
var called = []string{"title", "name", "subject", "summary", "headline", "display_name"}

// known are the names of the fields that tell a record from others of its kind, the best one first.
var known = []string{"id", "_id", "uuid", "guid", "key", "number", "identifier", "event_id"}

// Named finds the first field at the top of a record, or one level below it, with one of some names.
func Named(fields []Field, names []string) (Field, bool) {
	for depth := range 2 {
		at := map[string]Field{}
		for _, f := range fields {
			name := strings.ToLower(f.Path)
			if depth == 1 {
				name = name[strings.Index(name, ".")+1:]
			}
			if _, ok := at[name]; !ok {
				at[name] = f
			}
		}
		for _, n := range names {
			if f, ok := at[n]; ok {
				return f, true
			}
		}
	}
	return Field{}, false
}

var (
	past   = regexp.MustCompile(`(_at|At|[Tt]ime|[Dd]ate|[Tt]imestamp)$`)
	coming = regexp.MustCompile(`(?i)due|expir|end|until|birth|deadline|next|valid|plan|schedul|renew`)
	day    = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}`)
)

// When is what a record says about when it happened, empty when it does not. Without a field of a usual name it is the
// first one that is named like a moment of the past and holds a date, such as detected_at.
func When(fields []Field) string {
	if f, ok := Named(fields, happened); ok {
		return f.Value
	}
	for _, f := range fields {
		name := Last(f.Path)
		if strings.Count(f.Path, ".") < 2 &&
			past.MatchString(name) && !coming.MatchString(name) && day.MatchString(f.Value) {
			return f.Value
		}
	}
	return ""
}

// Title is what a record is called, empty when it does not say.
func Title(fields []Field) string {
	f, _ := Named(fields, called)
	line, _, _ := strings.Cut(strings.TrimSpace(f.Value), "\n")
	if r := []rune(line); len(r) > mostTitle {
		return string(r[:mostTitle]) + "…"
	}
	return line
}

// ID is the id that a record gives itself, empty when it has none.
func ID(fields []Field) string {
	f, _ := Named(fields, known)
	return f.Value
}

// Part is a stretch of the text of a record, in characters: the lines of its fields, or one value that is prose with
// the path it has. Start is where the lines or the prose begin.
type Part struct {
	Start, End int
	Prose      string
}

// Layout writes fields as the text of a document. It returns the parts of the text and what the metadata have to say.
func Layout(fields []Field) (body string, parts []Part, about About) {
	var b strings.Builder
	n := 0
	write := func(s string) {
		b.WriteString(s)
		n += utf8.RuneCountInString(s)
	}
	about.Fields = len(fields)
	heads := map[string]bool{}
	for _, f := range fields {
		if f.prose() {
			heads[f.Path+":"] = true
		}
	}
	for _, f := range fields {
		if !f.prose() {
			if n > 0 {
				write("\n")
			}
			write(f.Path + mark + strings.TrimSpace(breaks.ReplaceAllString(f.Value, " ")))
		}
	}
	if n > 0 {
		parts = append(parts, Part{End: n})
	}
	for _, f := range fields {
		if !f.prose() {
			continue
		}
		if n > 0 {
			write("\n\n")
		}
		write(f.Path + ":\n")
		start := n
		write(apart(strings.Trim(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(f.Value), "\n"), heads))
		parts = append(parts, Part{Start: start, End: n, Prose: f.Path})
		about.Prose = append(about.Prose, f.Path)
	}
	return b.String(), parts, about
}

// apart is prose without a line that reads like the head of other prose of the record. Such a line gets a space in
// front, else what follows it would be read as that field.
func apart(v string, heads map[string]bool) string {
	lines := strings.Split(v, "\n")
	for i, l := range lines {
		if heads[l] && (i == 0 || lines[i-1] == "") {
			lines[i] = " " + l
		}
	}
	return strings.Join(lines, "\n")
}

// Read finds the fields in the text of a document again.
func Read(body string, about About) []Placed {
	var out []Placed
	lines, rest, at := body, "", 0
	if len(about.Prose) > 0 {
		lines, rest = cutProse(body, about.Prose[0])
	}
	for line := range strings.SplitSeq(lines, "\n") {
		n := utf8.RuneCountInString(line)
		if path, v, ok := strings.Cut(line, mark); ok {
			out = append(out, Placed{Field: Field{Path: path, Value: v}, Start: at, End: at + n})
		}
		at += n + 1
	}
	at = utf8.RuneCountInString(body[:len(body)-len(rest)])
	for i, path := range about.Prose {
		if rest == "" {
			break
		}
		v, more := rest, ""
		if i+1 < len(about.Prose) {
			v, more = cutProse(rest, about.Prose[i+1])
		}
		out = append(out, Placed{Field: Field{Path: path, Value: v, Text: true}, Start: at,
			End: at + utf8.RuneCountInString(v)})
		at += utf8.RuneCountInString(rest[:len(rest)-len(more)])
		rest = more
	}
	return out
}

// cutProse cuts a text where the prose of a path begins. Without it everything is before.
func cutProse(text, path string) (before, after string) {
	head := path + ":\n"
	if strings.HasPrefix(text, head) {
		return "", text[len(head):]
	}
	if before, after, ok := strings.Cut(text, "\n\n"+head); ok {
		return before, after
	}
	return text, ""
}
