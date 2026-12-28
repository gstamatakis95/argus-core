// One door for files people hand over: the extension decides the reader, and every reader returns the same
// kind of RawDoc.

package parse

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
)

// kinds maps a file extension to what a person would call the file, in the order the readers are listed.
var kinds = []struct{ Suffix, Name string }{
	{".pdf", "PDF"}, {".docx", "Word document"}, {".pptx", "Slides"}, {".xlsx", "Spreadsheet"},
	{".xlsm", "Spreadsheet"}, {".csv", "Spreadsheet"}, {".tsv", "Spreadsheet"}, {".md", "Markdown"},
	{".markdown", "Markdown"}, {".txt", "Text file"}, {".text", "Text file"}, {".html", "Web page"},
	{".htm", "Web page"}, {".xhtml", "Web page"}, {".vtt", "Call transcript"}, {".srt", "Call transcript"},
	{".json", "JSON export"},
}

// Supported lists the extensions the readers know, without their dots.
func Supported() []string {
	out := make([]string, len(kinds))
	for i, k := range kinds {
		out[i] = k.Suffix[1:]
	}
	return out
}

// KindOf names the kind of a file by its extension, "" when no reader knows it.
func KindOf(name string) string {
	suf := strings.ToLower(suffix(name))
	for _, k := range kinds {
		if k.Suffix == suf {
			return k.Name
		}
	}
	return ""
}

// baseName is the last component of a path.
func baseName(name string) string {
	parts := strings.Split(strings.TrimRight(name, "/"), "/")
	return parts[len(parts)-1]
}

// suffix is a file name's extension with its dot.
func suffix(name string) string {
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
	return strings.TrimSuffix(n, suffix(n))
}

// cp1252 holds the characters of Windows-1252 bytes 0x80 to 0x9f. Zero marks a byte the code page leaves out.
var cp1252 = [32]rune{0x20ac, 0, 0x201a, 0x0192, 0x201e, 0x2026, 0x2020, 0x2021, 0x02c6, 0x2030, 0x0160, 0x2039,
	0x0152, 0, 0x017d, 0, 0, 0x2018, 0x2019, 0x201c, 0x201d, 0x2022, 0x2013, 0x2014, 0x02dc, 0x2122, 0x0161, 0x203a,
	0x0153, 0, 0x017e, 0x0178}

// Decode reads text bytes: UTF-16 with a byte-order mark, else UTF-8 (a BOM dropped), else Windows-1252, else
// Latin-1. NUL characters are left out: they are no text, a database refuses them, and UTF-16 without a byte-order mark
// reads as text again without them.
func Decode(data []byte) string {
	return strings.ReplaceAll(decode(data), "\x00", "")
}

// decode is Decode with the NUL characters.
func decode(data []byte) string {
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

// titleOf makes a title of a file's name without its extension.
func titleOf(st string) string {
	return strip(titleSep.ReplaceAllString(st, " "))
}

// Bytes reads one file. name decides the format, ref is the stable id of the source (default: the file name). A file
// that is damaged, or that costs more time or memory than any real one, is refused with an Unreadable error. Only when
// ctx ends is that error returned instead.
func Bytes(ctx context.Context, name string, data []byte, ref string) (RawDoc, error) {
	suf, st := strings.ToLower(suffix(name)), stem(name)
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
	raw, err := guarded(ctx, func(l *limits) (RawDoc, error) { return read(l, suf, st, data, ref) })
	if err != nil {
		return RawDoc{}, err
	}
	if strip(raw.Body) == "" {
		return RawDoc{}, unreadable("No text could be read from this file.")
	}
	if raw.Title == "" || raw.Title == raw.SourceRef {
		raw.Title = cmp.Or(titleOf(st), raw.SourceRef)
	}
	meta := map[string]any{}
	maps.Copy(meta, raw.Meta)
	meta["format"] = suf[1:]
	raw.Meta = meta
	return raw, nil
}

// formats are the formats Content reads. text is plain text or Markdown.
var formats = []string{"text", "transcript_json", "vtt", "srt", "transcript_text", "confluence_storage"}

// Content reads text in one of the Formats, inside the same budgets as Bytes.
func Content(ctx context.Context, content, format, ref, title string, meta map[string]any) (RawDoc, error) {
	return guarded(ctx, func(l *limits) (RawDoc, error) {
		switch format {
		case "text":
			return textDoc(l, content, ref, title, meta), nil
		case "transcript_json":
			return transcriptJSONText(l, content, ref)
		case "vtt", "srt":
			return vttsrt(l, content, ref, title, meta), nil
		case "transcript_text":
			return transcriptText(l, content, ref, title, meta), nil
		case "confluence_storage":
			return confluenceStorage(l, content, ref, title, meta), nil
		}
		return RawDoc{}, unreadable("unknown format '" + format + "' (" + strings.Join(formats, ", ") + ")")
	})
}

// read dispatches to the reader of an extension.
func read(l *limits, suf, st string, data []byte, ref string) (RawDoc, error) {
	switch suf {
	case ".pdf":
		return readPDF(l, data, ref, "")
	case ".docx":
		return readDOCX(l, data, ref, "")
	case ".pptx":
		return readPPTX(l, data, ref, "")
	case ".xlsx", ".xlsm":
		return readXLSX(l, data, ref, titleOf(st))
	}
	text := Decode(data)
	switch suf {
	case ".json":
		return jsonExport(l, text, ref, st)
	case ".csv", ".tsv":
		return readCSV(l, text, ref, titleOf(st))
	case ".vtt", ".srt":
		return vttsrt(l, text, ref, st, nil), nil
	case ".html", ".htm", ".xhtml":
		return readHTML(l, text, ref, "")
	}
	return textDoc(l, text, ref, "", map[string]any{}), nil
}

// jsonExport reads a transcript ({"turns": [...]}) or a page ({"storage": "..."}) exported as JSON.
func jsonExport(l *limits, text, ref, st string) (RawDoc, error) {
	l.made(itemPart * jsonValues(text))
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		return RawDoc{}, unreadable("This is not valid JSON (" + err.Error() + ").")
	}
	d, ok := v.(map[string]any)
	notExport := unreadable(`This JSON is not a transcript ({"turns": [...]}) or a page ({"storage": "..."}).`)
	if !ok {
		return RawDoc{}, notExport
	}
	if id := d["id"]; loose.Present(id) {
		ref = loose.Show(id)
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
		return confluenceStorage(l, loose.Show(body), ref, optStr(title), meta), nil
	}
	if _, ok := d["turns"].([]any); ok {
		return transcriptJSON(l, d, ref), nil
	}
	return RawDoc{}, notExport
}
