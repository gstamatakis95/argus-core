// JSON files. A transcript ({"turns": [...]}) and a page ({"storage": "<p>..."}) that another system exported are read
// as what they are. Every other object is a record: one document whose fields all stay together (kit/record). A list
// of objects, or one object after the other as in JSON Lines, is a document for each.

package parse

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
)

const (
	// mostRecords is how many records a file may have.
	mostRecords = 10_000
	noFields    = "This JSON has no records: a record is an object with named fields, like {\"host\": \"web-1\"}."
)

// jsonFiles are the extensions of JSON files.
var jsonFiles = []string{".json", ".jsonl", ".ndjson"}

// readJSON reads the documents of a JSON file.
func readJSON(l *limits, text, ref, st string) ([]RawDoc, error) {
	l.made(itemPart * jsonValues(text))
	objects, err := objectsIn(text)
	if err != nil {
		return nil, err
	}
	refs := map[string]bool{}
	out := make([]RawDoc, 0, len(objects))
	for i, raw := range objects {
		one, err := document(l, raw, ref, st)
		if err != nil && len(objects) > 1 {
			return nil, unreadable(fmt.Sprintf("Record %d: %s", i+1, err.Error()))
		}
		if err != nil {
			return nil, err
		}
		if len(objects) > 1 {
			one.SourceRef = ownRef(one, ref, i+1, refs)
		}
		out = append(out, one)
	}
	return out, nil
}

// ownRef gives a document of a file with several a reference of its own: the one that it has already, else that of the
// file with its id or its place. A second one with the same gets a number.
func ownRef(one RawDoc, file string, place int, taken map[string]bool) string {
	name := one.SourceRef
	if _, isRecord := record.Of(one.Meta); isRecord || name == file {
		name = file + "#" + cmp.Or(optStr(one.Meta["id"]), fmt.Sprint(place))
	}
	free := name
	for n := 2; taken[free]; n++ {
		free = fmt.Sprintf("%s (%d)", name, n)
	}
	taken[free] = true
	return free
}

// objectsIn finds the objects of a JSON text: the values that follow one another, and the items of a list. An object
// with nothing but one list of objects, such as {"alerts": [...]}, counts as that list.
func objectsIn(text string) ([]json.RawMessage, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	var out []json.RawMessage
	for {
		var v json.RawMessage
		err := dec.Decode(&v)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			rest := strings.TrimLeft(text[min(int(dec.InputOffset()), len(text)):], " \t\r\n")
			line := 1 + strings.Count(text[:len(text)-len(rest)], "\n")
			return nil, unreadable(fmt.Sprintf("This is not valid JSON (line %d: %s).", line, err.Error()))
		}
		out = append(out, unwrapped(v)...)
	}
	for _, v := range out {
		if !isObject(v) {
			return nil, unreadable(noFields)
		}
	}
	if len(out) == 0 {
		return nil, unreadable(noFields)
	}
	if len(out) > mostRecords {
		return nil, unreadable(fmt.Sprintf("This file has %d records, and at most %d are read from one file. Split it "+
			"and drop the pieces, or load it with argus load.", len(out), mostRecords))
	}
	return out, nil
}

// isObject tells whether a JSON value is an object.
func isObject(v json.RawMessage) bool {
	v = bytes.TrimSpace(v)
	return len(v) > 0 && v[0] == '{'
}

// unwrapped are the items of a list, else the value itself.
func unwrapped(v json.RawMessage) []json.RawMessage {
	var items []json.RawMessage
	if json.Unmarshal(v, &items) == nil {
		return items
	}
	var only map[string]json.RawMessage
	if json.Unmarshal(v, &only) != nil || len(only) != 1 {
		return []json.RawMessage{v}
	}
	for name, inner := range only {
		if name != "turns" && json.Unmarshal(inner, &items) == nil && len(items) > 0 && isObject(items[0]) {
			return items
		}
	}
	return []json.RawMessage{v}
}

// document reads one object as a transcript, a page or a record.
func document(l *limits, raw json.RawMessage, ref, st string) (RawDoc, error) {
	var d map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&d); err != nil {
		return RawDoc{}, unreadable("This is not valid JSON (" + err.Error() + ").")
	}
	page, isText := d["storage"].(string)
	isPage := d["source_type"] == "page" || isText && strings.Contains(page, "<")
	_, isTalk := d["turns"].([]any)
	if !isPage && !isTalk {
		return recordOf(l, string(raw), ref, "", titleOf(st), nil)
	}
	return exported(l, raw, isPage, loose.Show(d["id"]), ref, st)
}

// exported reads one object as the page or the transcript that another system wrote. id is its id with all digits.
func exported(l *limits, raw json.RawMessage, isPage bool, id, ref, st string) (RawDoc, error) {
	var d map[string]any
	if err := json.Unmarshal(raw, &d); err != nil {
		return RawDoc{}, unreadable("This is not valid JSON (" + err.Error() + ").")
	}
	if loose.Present(d["id"]) {
		ref = id
	}
	if !isPage {
		return transcriptJSON(l, d, ref), nil
	}
	body, ok := d["storage"]
	if !ok {
		body = optStr(d["body"])
	}
	meta := map[string]any{}
	for k, x := range d {
		if k != "storage" && k != "body" && k != "title" {
			meta[k] = x
		}
	}
	title, has := d["title"]
	if !has {
		title = st
	}
	return confluenceStorage(l, loose.Show(body), ref, optStr(title), meta), nil
}

// recordOf reads one object as a record from a source of some name.
func recordOf(l *limits, content, ref, title, from string, meta map[string]any) (RawDoc, error) {
	if !isObject(json.RawMessage(content)) {
		return RawDoc{}, unreadable(noFields)
	}
	fields, err := record.Flatten(json.RawMessage(content))
	if err != nil {
		return RawDoc{}, unreadable("This record cannot be read (" + err.Error() + ").")
	}
	if len(fields) == 0 {
		return RawDoc{}, unreadable("This record is empty.")
	}
	l.made(itemPart * len(fields))
	return asRecord(l, fields, ref, title, from, meta), nil
}

// Record is the document of a record with some fields, from a source of some name. A title, an id or a date that is
// given wins over what the fields say.
func Record(fields []record.Field, ref, title, from string, meta map[string]any) RawDoc {
	return asRecord(nil, fields, ref, title, from, meta)
}

// asRecord is Record inside the budgets of a file.
func asRecord(l *limits, fields []record.Field, ref, title, from string, meta map[string]any) RawDoc {
	body, parts, about := record.Layout(fields)
	l.wrote(len(body))
	out := map[string]any{}
	maps.Copy(out, meta)
	about.From = from
	id := record.ID(fields)
	for k, v := range map[string]string{"date": record.When(fields), "id": id} {
		if _, given := out[k]; !given && v != "" {
			out[k] = v
		}
	}
	out[record.Meta] = about.Value()
	raw := RawDoc{SourceType: "page", SourceRef: ref, Title: cmp.Or(title, record.Title(fields), id), Body: body,
		Meta: out}
	for _, p := range parts {
		raw.Segments = append(raw.Segments, partSegment(p))
	}
	return raw
}

// partSegment is a part of a record as a segment: the lines of the fields, or prose under its path.
func partSegment(p record.Part) Segment {
	if p.Prose == "" {
		return Segment{Start: p.Start, End: p.End, Kind: record.Kind, Meta: map[string]any{}}
	}
	return Segment{Start: p.Start, End: p.End, Kind: "section", Heading: p.Prose, Meta: map[string]any{}}
}
