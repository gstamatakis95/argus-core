// Tests of JSON files: one record, several in every form that exports have, and what is refused with a reason.

package parse

import (
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
)

// refsOf reads a file and returns the reference of each of its documents.
func refsOf(t *testing.T, name, text string) []string {
	t.Helper()
	docs, err := All(t.Context(), name, []byte(text), "upload:"+name)
	if err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	out := make([]string, len(docs))
	for i, d := range docs {
		out[i] = d.SourceRef
	}
	return out
}

// TestJSONFilesBecomeRecords reads every form in which exports hold their objects.
func TestJSONFilesBecomeRecords(t *testing.T) {
	const a, b = `{"id":"A-1","host":{"name":"web-1"}}`, `{"id":"A-2","host":{"name":"web-2"}}`
	many := "upload:x.json#A-1 upload:x.json#A-2"
	for text, want := range map[string]string{
		a:                                  "upload:x.json",
		a + "\n" + b:                       many,
		"[" + a + "," + b + "]":            many,
		`{"alerts":[` + a + "," + b + "]}": many,
		a + "\n" + a:                       "upload:x.json#A-1 upload:x.json#A-1 (2)",
		`[{"a":1},{"a":2}]`:                "upload:x.json#1 upload:x.json#2",
	} {
		if got := strings.Join(refsOf(t, "x.json", text), " "); got != want {
			t.Errorf("%s became %s, want %s", text, got, want)
		}
	}
	docs, err := All(t.Context(), "x.json", []byte(a), "x")
	if err != nil {
		t.Fatal(err)
	}
	about, ok := record.Of(docs[0].Meta)
	if !ok || !strings.Contains(docs[0].Body, "host.name: web-1") || about.Fields == 0 {
		t.Errorf("no record: %+v", docs[0])
	}
}

// TestJSONThatIsNoRecord keeps transcripts and pages what they are, and says why the rest is not read.
func TestJSONThatIsNoRecord(t *testing.T) {
	docs, err := All(t.Context(), "t.json", []byte(`{"id":"T1","turns":[{"speaker":"Ann","text":"Hello there"}]}`), "t")
	if err != nil || len(docs) != 1 || docs[0].SourceType != "transcript" {
		t.Errorf("a transcript became %+v, %v", docs, err)
	}
	for text, why := range map[string]string{`[1,2]`: "no records", `"words"`: "no records", `{"a":1`: "not valid JSON",
		"{\"a\":1}\n{\"a\":": "line 2", `{}`: "empty", `[]`: "no records"} {
		if _, err := All(t.Context(), "x.json", []byte(text), "x"); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: %v, want %q", text, err, why)
		}
	}
	if _, err := All(t.Context(), "x.jsonl", []byte(strings.Repeat("{\"a\":1}\n", mostRecords+1)), "x"); err == nil ||
		!strings.Contains(err.Error(), "10000 are read") {
		t.Errorf("a file with too many records: %v", err)
	}
}
