// One door for files people hand over: the extension decides the reader, and every reader returns the same
// kind of RawDoc.

package parse

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Kinds maps a file extension to what a person would call the file, in the order the readers are listed.
var Kinds = []struct{ Suffix, Name string }{
	{".pdf", "PDF"}, {".docx", "Word document"}, {".pptx", "Slides"}, {".md", "Markdown"},
	{".markdown", "Markdown"}, {".txt", "Text file"}, {".text", "Text file"}, {".html", "Web page"},
	{".htm", "Web page"}, {".xhtml", "Web page"}, {".vtt", "Call transcript"}, {".srt", "Call transcript"},
	{".json", "JSON export"},
}

// Supported lists the extensions the readers know, without their dots.
func Supported() []string {
	out := make([]string, len(Kinds))
	for i, k := range Kinds {
		out[i] = k.Suffix[1:]
	}
	return out
}

// KindOf names the kind of a file by its extension, "" when no reader knows it.
func KindOf(name string) string {
	suf := strings.ToLower(Suffix(name))
	for _, k := range Kinds {
		if k.Suffix == suf {
			return k.Name
		}
	}
	return ""
}

// baseName is the last component of a path, as Python's PurePath(name).name.
func baseName(name string) string {
	parts := strings.Split(strings.TrimRight(name, "/"), "/")
	return parts[len(parts)-1]
}

// Suffix is a file name's extension with its dot, as Python's PurePath(name).suffix.
func Suffix(name string) string {
	n := baseName(name)
	i := strings.LastIndex(n, ".")
	if i > 0 && i < len(n)-1 {
		return n[i:]
	}
	return ""
}

// stem is a file name without its extension.
func stem(name string) string {
	n := baseName(name)
	return strings.TrimSuffix(n, Suffix(n))
}

// cp1252 holds the characters of Windows-1252 bytes 0x80 to 0x9f; zero marks a byte the code page leaves out.
var cp1252 = [32]rune{0x20ac, 0, 0x201a, 0x0192, 0x201e, 0x2026, 0x2020, 0x2021, 0x02c6, 0x2030, 0x0160, 0x2039,
	0x0152, 0, 0x017d, 0, 0, 0x2018, 0x2019, 0x201c, 0x201d, 0x2022, 0x2013, 0x2014, 0x02dc, 0x2122, 0x0161, 0x203a,
	0x0153, 0, 0x017e, 0x0178}

// Decode reads text bytes: UTF-16 with a byte-order mark, else UTF-8 (a BOM dropped), else Windows-1252, else
// Latin-1.
func Decode(data []byte) string {
	if len(data) >= 2 && (data[0] == 0xff && data[1] == 0xfe || data[0] == 0xfe && data[1] == 0xff) {
		big := data[0] == 0xfe
		u := make([]uint16, 0, len(data)/2)
		for i := 2; i+1 < len(data); i += 2 {
			if big {
				u = append(u, uint16(data[i])<<8|uint16(data[i+1]))
			} else {
				u = append(u, uint16(data[i+1])<<8|uint16(data[i]))
			}
		}
		return string(utf16.Decode(u))
	}
	if utf8.Valid(data) {
		return strings.TrimPrefix(string(data), "\ufeff")
	}
	out := make([]rune, len(data))
	for i, b := range data {
		out[i] = rune(b)
		if b >= 0x80 && b < 0xa0 {
			if cp1252[b-0x80] == 0 {
				return latin1(data)
			}
			out[i] = cp1252[b-0x80]
		}
	}
	return string(out)
}

// latin1 reads bytes as ISO-8859-1.
func latin1(data []byte) string {
	out := make([]rune, len(data))
	for i, b := range data {
		out[i] = rune(b)
	}
	return string(out)
}

var titleSep = regexp.MustCompile(`[_\-]+`)

// Bytes reads one file. name decides the format; ref is the stable id of the source (default: the file name).
func Bytes(name string, data []byte, ref string) (RawDoc, error) {
	suf, st := strings.ToLower(Suffix(name)), stem(name)
	if ref == "" {
		ref = baseName(name)
	}
	if KindOf(name) == "" {
		what := suf
		if what == "" {
			what = "Files without an extension"
		}
		return RawDoc{}, unreadable(what + " is not a kind of file the reader knows. It reads " +
			strings.Join(Supported(), ", ") + ".")
	}
	if len(data) == 0 {
		return RawDoc{}, unreadable("This file is empty.")
	}
	raw, err := read(suf, st, data, ref)
	if err != nil {
		return RawDoc{}, err
	}
	if strip(raw.Body) == "" {
		return RawDoc{}, unreadable("No text could be read from this file.")
	}
	if raw.Title == "" || raw.Title == raw.SourceRef {
		raw.Title = firstOf(strip(titleSep.ReplaceAllString(st, " ")), raw.SourceRef)
	}
	meta := map[string]any{}
	for k, v := range raw.Meta {
		meta[k] = v
	}
	meta["format"] = suf[1:]
	raw.Meta = meta
	return raw, nil
}

// read dispatches to the reader of an extension.
func read(suf, st string, data []byte, ref string) (RawDoc, error) {
	switch suf {
	case ".pdf":
		return PDF(data, ref, "")
	case ".docx":
		return DOCX(data, ref, "")
	case ".pptx":
		return PPTX(data, ref, "")
	}
	text := Decode(data)
	switch suf {
	case ".json":
		return jsonExport(text, ref, st)
	case ".vtt", ".srt":
		return VTTSRT(text, ref, st, nil), nil
	case ".html", ".htm", ".xhtml":
		return HTML(text, ref, "")
	}
	return textDoc(text, ref, "", map[string]any{}), nil
}

// jsonExport reads a transcript ({"turns": [...]}) or a page ({"storage": "..."}) exported as JSON.
func jsonExport(text, ref, st string) (RawDoc, error) {
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		return RawDoc{}, unreadable("This is not valid JSON (" + err.Error() + ").")
	}
	d, ok := v.(map[string]any)
	notExport := unreadable(`This JSON is not a transcript ({"turns": [...]}) or a page ({"storage": "..."}).`)
	if !ok {
		return RawDoc{}, notExport
	}
	if id := d["id"]; Truthy(id) {
		ref = pyStr(id)
	}
	_, hasStorage := d["storage"]
	if d["source_type"] == "page" || hasStorage {
		body, ok := d["storage"]
		if !ok {
			body = d["body"]
			if _, has := d["body"]; !has {
				body = ""
			}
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
		return ConfluenceStorage(pyStr(body), ref, optStr(title), meta), nil
	}
	if _, ok := d["turns"].([]any); ok {
		return TranscriptJSON(d, ref), nil
	}
	return RawDoc{}, notExport
}
