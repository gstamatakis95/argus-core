// Tests that a search and a question at a viewed point in time do not know what came later.

package rest

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// viewing reads a path as it was known at a time, named in the header or in the query.
func (l client) viewing(path, tx string, header bool) string {
	l.t.Helper()
	u, err := url.Parse(l.srv.URL + path)
	if err != nil {
		l.t.Fatal(err)
	}
	h := http.Header{}
	if header {
		h.Set("x-tx-at", tx)
	} else {
		q := u.Query()
		q.Set("tx_at", tx)
		u.RawQuery = q.Encode()
	}
	res, err := http.DefaultClient.Do(&http.Request{Method: "GET", URL: u, Header: h})
	if err != nil {
		l.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != http.StatusOK {
		l.t.Fatalf("%s: %d %s %v", path, res.StatusCode, b, err)
	}
	return string(b)
}

// TestSearchAndAskAtAViewedTime adds an entity and looks for it, for its like and for an answer as of before.
func TestSearchAndAskAtAViewedTime(t *testing.T) {
	l, id := seats(t)
	l.state(201, id, "10", "2024-01-01", "")
	at := tick()
	l.entity("Acme Corp Later")
	now := tick()
	for _, path := range []string{"/search?q=Acme+Corp", "/search/similar/" + id} {
		for _, header := range []bool{false, true} {
			if got := l.viewing(path, at, header); strings.Contains(got, "Acme Corp Later") {
				t.Errorf("%s (header %v) knows what came later: %s", path, header, truncate(got))
			}
			if got := l.viewing(path, now, header); !strings.Contains(got, "Acme Corp Later") {
				t.Errorf("%s (header %v) misses what was there: %s", path, header, truncate(got))
			}
		}
	}
	q := "/ask?q=" + url.QueryEscape("How many seats does Acme Corp have?")
	l.want(strings.Contains(l.viewing(q, now, true), "**10**"), "asked with x-tx-at now")
	got := l.viewing(q, "2020-01-01", true)
	l.want(!strings.Contains(got, "**10**"), "asked with x-tx-at 2020: %s", truncate(got))
}
