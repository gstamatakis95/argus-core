// Tests of the text of a record: it is written, read back and quoted, whatever the fields hold.

package record

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestRoundTrip writes a nested record as text and reads the same fields back at their places.
func TestRoundTrip(t *testing.T) {
	raw := `{"id": 9007199254740993, "stack": "Traceback:\n  at a()\n  at b()", "host": {"name": "web-ä1", "up": true},
		"items": [{"n": 1.50}, {"n": 2}], "none": null, "empty": "", "tags": ["a: b", "c"], "a: b": "x",
		"note": "one two three four five six seven eight nine ten eleven twelve", "gone": [], "": "y"}`
	fields, err := Flatten(json.RawMessage(raw))
	if err != nil {
		t.Fatal(err)
	}
	body, parts, about := Layout(fields)
	if len(parts) != 3 || about.Fields != 11 || strings.Join(about.Prose, " ") != "stack note" {
		t.Fatalf("parts %v, about %v", parts, about)
	}
	back, ok := Of(map[string]any{Meta: about.Value()})
	if !ok || back.Fields != 11 {
		t.Fatalf("about %v", back)
	}
	got := map[string]string{}
	runes := []rune(body)
	for _, p := range Read(body, back) {
		got[p.Path] = p.Value
		if q := string(runes[p.Start:p.End]); !strings.HasSuffix(q, p.Value) || p.Text != (q == p.Value) {
			t.Errorf("%s is quoted as %q", p.Path, q)
		}
	}
	for path, want := range map[string]string{"id": "9007199254740993", "host.name": "web-ä1", "host.up": "true",
		"items[0].n": "1.50", "items[1].n": "2", "tags[0]": "a: b", "a:b": "x", "_": "y",
		"stack": "Traceback:\n  at a()\n  at b()"} {
		if got[path] != want {
			t.Errorf("%s is %q, not %q", path, got[path], want)
		}
	}
	if len(got) != len(fields) {
		t.Errorf("%d of %d fields came back", len(got), len(fields))
	}
}

// TestSays finds what a record is called, which it is and when it happened.
func TestSays(t *testing.T) {
	fields, err := Flatten(json.RawMessage(`{"event": {"created": 1766900000, "id": "E-1"}, "Subject": "Odd sign-in",
		"startTime": 1766900000123, "count": 1766900000, "meta": {"host": {"name": "deep"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if ID(fields) != "E-1" || Title(fields) != "Odd sign-in" || When(fields) != "2025-12-28T05:33:20Z" {
		t.Errorf("%q %q %q", ID(fields), Title(fields), When(fields))
	}
	body, _, _ := Layout(fields)
	if !strings.Contains(body, "startTime: 2025-12-28T05:33:20.123Z") ||
		!strings.Contains(body, "count: 1766900000\n") {
		t.Error(body)
	}
	if Title(nil)+ID(nil)+When(nil) != "" {
		t.Error("nothing says something")
	}
}

// TestPaths reads the parts of a path.
func TestPaths(t *testing.T) {
	if Key("a[2].b[10]") != "a[].b[]" || Last("a[2].b[10]") != "b" || Last("a.b[]") != "b" ||
		Parent("a[].b") != "a[]" ||
		Parent("a") != "" {
		t.Error("a path is read wrong")
	}
}

// TestRefused refuses what is no record that a person could use.
func TestRefused(t *testing.T) {
	deep := strings.Repeat(`{"a":`, 70) + "1" + strings.Repeat("}", 70)
	for _, raw := range []string{deep, `{"a": 1`, `{"a": }`} {
		if _, err := Flatten(json.RawMessage(raw)); err == nil {
			t.Errorf("%.20s is taken", raw)
		}
	}
	if _, ok := Of(map[string]any{}); ok {
		t.Error("a document without fields is a record")
	}
}

// TestWhenARecordHappened looks for the date of a record under names that nobody listed.
func TestWhenARecordHappened(t *testing.T) {
	for want, fields := range map[string][]Field{
		"2026-12-01": {{Path: "due_date", Value: "2027-01-01"}, {Path: "detectedAt", Value: "2026-12-01"}},
		"2026-12-02": {{Path: "detected_at", Value: "2026-12-01"}, {Path: "timestamp", Value: "2026-12-02"}},
		"":           {{Path: "expiry_date", Value: "2027-01-01"}, {Path: "uptime", Value: "33"}},
	} {
		if got := When(fields); got != want {
			t.Errorf("%v happened %q, want %q", fields, got, want)
		}
	}
}

// TestProseIsReadBackAsWritten writes a record with two long texts, the first of which holds a line like the heading
// of the second, and reads it back.
func TestProseIsReadBackAsWritten(t *testing.T) {
	fields, err := Flatten(json.RawMessage(
		`{"note":"line one\nline two\n\nverdict:\nharmless, close it","verdict":"malicious\nisolate the host"}`))
	if err != nil {
		t.Fatal(err)
	}
	body, _, about := Layout(fields)
	for _, f := range Read(body, about) {
		if f.Path == "verdict" && f.Value != "malicious\nisolate the host" {
			t.Errorf("verdict was read back as %q", f.Value)
		}
	}
}
