// The language-neutral conformance cases (contracts/conformance/<domain>/cases.json), run against the REST API on a
// fresh database: ids become <id:N> by first appearance, timestamps <ts>, JSON compares as maps and every other body
// byte for byte. With ARGUS_UPDATE_CONTRACTS=1 the answers are recorded instead, review the diff.

package rest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	settingsv1 "github.com/gstamatakis95/argus-core/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-core/internal/core"
	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
)

var (
	idRe   = regexp.MustCompile(`\b[a-z]{3}_[0-9a-f]{16}\b`)
	tsRe   = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})?`)
	varRe  = regexp.MustCompile(`\{\{(\w+)\}\}`)
	dateRe = regexp.MustCompile(`mapping_date: "\d{4}-\d{2}-\d{2}"`)
)

// step is one recorded exchange.
type step struct {
	Name    string            `json:"name"`
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Query   map[string]string `json:"query,omitempty"`
	JSON    any               `json:"json,omitempty"`
	Capture map[string]string `json:"capture,omitempty"`
	Expect  map[string]any    `json:"expect"`
}

// normaliser numbers generated ids by first appearance.
type normaliser struct {
	ids map[string]string
}

// text normalises one string.
func (n *normaliser) text(s string) string {
	s = dateRe.ReplaceAllString(tsRe.ReplaceAllString(s, "<ts>"), `mapping_date: "<date>"`)
	return idRe.ReplaceAllStringFunc(s, func(id string) string {
		if v, ok := n.ids[id]; ok {
			return v
		}
		n.ids[id] = fmt.Sprintf("<id:%d>", len(n.ids)+1)
		return n.ids[id]
	})
}

// value normalises a decoded JSON value.
func (n *normaliser) value(v any) any {
	switch x := v.(type) {
	case string:
		return n.text(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = n.value(e)
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			out[n.text(k)] = n.value(e)
		}
		return out
	}
	return v
}

// fill replaces {{var}} with captured values.
func fill(v any, vars map[string]any) any {
	switch x := v.(type) {
	case string:
		return varRe.ReplaceAllStringFunc(x, func(m string) string { return fmt.Sprint(vars[m[2:len(m)-2]]) })
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = fill(e, vars)
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			out[k] = fill(e, vars)
		}
		return out
	}
	return v
}

// pick reads a dotted path.
func pick(v any, path string) any {
	for p := range strings.SplitSeq(path, ".") {
		switch x := v.(type) {
		case map[string]any:
			v = x[p]
		case []any:
			var i int
			_, _ = fmt.Sscan(p, &i)
			v = x[i]
		}
	}
	return v
}

// newServer opens every domain on a fresh database and serves the REST API.
func newServer(t *testing.T) *httptest.Server {
	t.Helper()
	_, srv := serve(t)
	return srv
}

// serve opens the domains on a fresh database, with settings for every namespace, and serves the REST API over them.
func serve(t *testing.T, st ...*settingsv1.Settings) (*core.Domains, *httptest.Server) {
	t.Helper()
	o := core.Options{URL: dbtest.Database(t)}
	for _, s := range st {
		o.Config.Settings.Settings = s
	}
	d, err := core.Open(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	api := New(d, Options{})
	d.Views = api.Tools()
	srv := httptest.NewServer(api)
	t.Cleanup(func() {
		srv.Close()
		d.Close()
	})
	return d, srv
}

// send runs one request.
func send(t *testing.T, base string, s step, vars map[string]any) (int, string, []byte) {
	t.Helper()
	u := base + fill(s.Path, vars).(string)
	if len(s.Query) > 0 {
		q := url.Values{}
		for k, v := range s.Query {
			q.Set(k, fill(v, vars).(string))
		}
		u += "?" + q.Encode()
	}
	var body io.Reader
	if s.JSON != nil {
		b, _ := json.Marshal(fill(s.JSON, vars))
		body = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(s.Method, u, body)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(res.Body)
	media := strings.TrimSpace(strings.Split(res.Header.Get("Content-Type"), ";")[0])
	return res.StatusCode, media, raw
}

// check compares one step's answer with its expectation.
func check(t *testing.T, s step, n *normaliser, code int, media string, raw []byte) {
	t.Helper()
	if want := int(s.Expect["status"].(float64)); code != want {
		t.Errorf("%s: status %d, want %d: %s", s.Name, code, want, truncate(string(raw)))
	}
	if want := s.Expect["media_type"]; media != want {
		t.Errorf("%s: media type %q, want %q", s.Name, media, want)
	}
	if want, ok := s.Expect["text"].(string); ok {
		got := n.text(string(raw))
		if got != want {
			t.Errorf("%s: text differs\n got  %s\n want %s", s.Name, truncate(got), truncate(want))
		}
		return
	}
	var body any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Errorf("%s: not JSON: %s", s.Name, truncate(string(raw)))
		return
	}
	if got := n.value(body); !reflect.DeepEqual(got, s.Expect["json"]) {
		gb, _ := json.Marshal(got)
		wb, _ := json.Marshal(s.Expect["json"])
		t.Errorf("%s: json differs\n got  %s\n want %s", s.Name, truncate(string(gb)), truncate(string(wb)))
	}
}

// truncate shortens a body for a failure message.
func truncate(s string) string {
	if len(s) > 1500 {
		return s[:1500] + "..."
	}
	return s
}

// TestConformance runs every domain's recorded cases against the REST API.
func TestConformance(t *testing.T) {
	dirs, err := filepath.Glob("../../contracts/conformance/*/cases.json")
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no cases: %v", err)
	}
	for _, path := range dirs {
		t.Run(filepath.Base(filepath.Dir(path)), func(t *testing.T) {
			doc := readCases(t, path)
			srv := newServer(t)
			n, vars := &normaliser{ids: map[string]string{}}, map[string]any{}
			for i, s := range doc.Steps {
				code, media, body := send(t, srv.URL, s, vars)
				var decoded any
				_ = json.Unmarshal(body, &decoded)
				for name, p := range s.Capture {
					vars[name] = pick(decoded, p)
				}
				if os.Getenv("ARGUS_UPDATE_CONTRACTS") == "1" {
					doc.Steps[i].Expect = n.answer(code, media, body)
					continue
				}
				check(t, s, n, code, media, body)
			}
			if os.Getenv("ARGUS_UPDATE_CONTRACTS") == "1" {
				doc.write(t, path)
			}
		})
	}
}

// caseFile is one domain's recorded cases.
type caseFile struct {
	Domain string `json:"domain"`
	About  string `json:"about"`
	Steps  []step `json:"steps"`
}

// readCases reads a domain's cases.
func readCases(t *testing.T, path string) *caseFile {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatal(err)
	}
	doc := &caseFile{}
	if err := json.Unmarshal(raw, doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// write records the cases.
func (c *caseFile) write(t *testing.T, path string) {
	t.Helper()
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(c); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Clean(path), b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// answer is a response as an expectation.
func (n *normaliser) answer(code int, media string, raw []byte) map[string]any {
	out := map[string]any{"status": code, "media_type": media}
	var body any
	if json.Unmarshal(raw, &body) != nil {
		out["text"] = n.text(string(raw))
		return out
	}
	out["json"] = n.value(body)
	return out
}
