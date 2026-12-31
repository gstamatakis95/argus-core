// The adapter against a real OpenSearch (ARGUS_TEST_OS_URL): core's index contract, and what the contract does not
// say: long questions, two vector sizes side by side and an index deleted under a running process.

package opensearch

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/ports/porttest"
	"github.com/gstamatakis95/argus-knowledge-base/ports/search"
)

// open makes an index with a prefix of its own and drops it when the test ends.
func open(t *testing.T) *Index {
	t.Helper()
	raw := os.Getenv("ARGUS_TEST_OS_URL")
	if raw == "" {
		t.Skip("ARGUS_TEST_OS_URL is not set")
	}
	x, err := Open(raw, Options{Prefix: "test-" + strings.ToLower(rand.Text()[:10])})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := x.Drop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return x
}

// TestContract runs core's contract.
func TestContract(t *testing.T) {
	porttest.Search(t, open(t))
}

// TestLanguages checks that words of any alphabet are found, with or without their accents and in either case.
// Fuzzy matching forgives one letter from the second on, so the names that need the folding are Γιώργος in capitals
// (two letters) and Έδεσσα (the first).
func TestLanguages(t *testing.T) {
	x, ctx, s := open(t), context.Background(), search.Scope{Tenant: "a", Namespace: "n"}
	var docs []search.Doc
	for _, name := range []string{"Αθήνα", "Θεσσαλονίκη", "Γιώργος Παπαδόπουλος", "Café Zürich", "Москва",
		"Έδεσσα"} {
		docs = append(docs, search.Doc{"id": name, "name": name, "status": "active"})
	}
	if err := x.Put(ctx, s, "entities", docs); err != nil {
		t.Fatal(err)
	}
	for text, name := range map[string]string{"Αθήνα": "Αθήνα", "αθηνα": "Αθήνα", "ΑΘΗΝΑ": "Αθήνα",
		"θεσσαλ": "Θεσσαλονίκη", "γιωργος": "Γιώργος Παπαδόπουλος", "ΠΑΠΑΔΟΠΟΥΛΟΣ": "Γιώργος Παπαδόπουλος",
		"cafe": "Café Zürich", "ZÜRICH": "Café Zürich", "Cafe\u0301": "Café Zürich", "москва": "Москва",
		"ΓΙΩΡΓΟΣ": "Γιώργος Παπαδόπουλος", "εδεσσα": "Έδεσσα"} {
		got, err := x.Rank(ctx, s, search.Query{Kind: "entities", Text: text, Size: 5})
		if err != nil || !slices.Equal(got.Lists["lexical"], []string{name}) {
			t.Errorf("%s finds %v %v, want %s", text, got.Lists["lexical"], err, name)
		}
	}
}

// TestLongQuestions asks with more and more words over texts where every word has many similar ones. One word is only
// in one text, which has to be found.
func TestLongQuestions(t *testing.T) {
	x, ctx, s := open(t), context.Background(), search.Scope{Tenant: "a", Namespace: "n"}
	var docs []search.Doc
	var known []string
	for i := range 40 {
		var body []string
		for j := range 60 {
			body = append(body, fmt.Sprintf("word%c%c%c", 'a'+i%26, 'a'+j%26, 'a'+(i+j)%26))
		}
		docs = append(docs, search.Doc{"id": fmt.Sprint(i), "text": strings.Join(body, " "), "status": "current"})
		known = append(known, body...)
	}
	docs = append(docs, search.Doc{"id": "rare", "text": "quetzalcoatl", "status": "current"})
	if err := x.Put(ctx, s, "chunks", docs); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"quetzalcoatl " + strings.Join(known[:29], " "), "quetzalcoatl " +
		strings.Join(known, " "), "quetzalcoatl " + strings.Repeat("and so on ", 600), "quetzalcoatl " + han(3000)} {
		got, err := x.Rank(ctx, s, search.Query{Kind: "chunks", Text: q, Size: 50})
		if err != nil || !slices.Contains(got.Lists["lexical"], "rare") {
			t.Errorf("%d letters: %v %v", len(q), got.Lists, err)
		}
	}
}

// han is a text of different Chinese signs, each of which is a word.
func han(n int) string {
	out := make([]rune, n)
	for i := range out {
		out[i] = rune(0x4e00 + i)
	}
	return string(out)
}

// TestTwoVectorSizes checks that tenants with different embedders share the indexes.
func TestTwoVectorSizes(t *testing.T) {
	x, ctx := open(t), context.Background()
	for i, s := range []search.Scope{{Tenant: "a", Namespace: "n"}, {Tenant: "b", Namespace: "n"}} {
		vec := make([]float32, 3+i)
		vec[0] = 1
		if got, err := x.Rank(ctx, s, search.Query{Kind: "facts", Vec: vec, Size: 5}); err != nil ||
			len(got.Lists["vector"]) != 0 {
			t.Fatalf("before any vector of that size: %v %v", got.Lists, err)
		}
		d := search.Doc{"id": "f", "text": "t", "live": true, "vector": vec}
		if err := x.Put(ctx, s, "facts", []search.Doc{d}); err != nil {
			t.Fatal(err)
		}
		got, err := x.Rank(ctx, s, search.Query{Kind: "facts", Vec: vec, Size: 5, Vectors: true})
		if err != nil || len(got.Lists["vector"]) != 1 || len(got.Docs["f"].Vector()) != 3+i {
			t.Fatalf("size %d: %v %v", 3+i, got, err)
		}
	}
}

// TestLostIndex checks that indexes deleted under a running process are made again, with their mapping.
func TestLostIndex(t *testing.T) {
	x, ctx, s := open(t), context.Background(), search.Scope{Tenant: "a", Namespace: "n"}
	if err := x.Keep(ctx, s, search.KnowledgeLayer, search.State{Cursor: "c"}); err != nil {
		t.Fatal(err)
	}
	other := &Index{c: x.c, prefix: x.prefix, format: x.format}
	if err := other.Drop(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := x.State(ctx, s, search.KnowledgeLayer); ok || err != nil {
		t.Fatalf("the state of a deleted index: %v %v", ok, err)
	}
	if err := x.Put(ctx, s, "facts", []search.Doc{{"id": "f", "text": "t", "live": true,
		"vector": []float32{1, 0}}}); err != nil {
		t.Fatal(err)
	}
	got, err := x.Rank(ctx, s, search.Query{Kind: "facts", Vec: []float32{1, 0}, Size: 5})
	if err != nil || len(got.Lists["vector"]) != 1 {
		t.Fatalf("after the loss: %v %v", got.Lists, err)
	}
}

// TestFormats checks that two versions with documents of their own format do not see each other's, and that the one
// after them takes the oldest away.
func TestFormats(t *testing.T) {
	x, ctx, s := open(t), context.Background(), search.Scope{Tenant: "a", Namespace: "n"}
	next := func(format int) *Index {
		out := &Index{c: x.c, prefix: x.prefix, format: format, fields: map[string]map[int]bool{}}
		t.Cleanup(func() { _ = out.Drop(context.Background()) })
		return out
	}
	kept := func(x *Index) bool {
		_, ok, err := x.State(ctx, s, search.KnowledgeLayer)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	second, third := next(x.format+1), next(x.format+2)
	for _, v := range []*Index{x, second, third} {
		if kept(v) {
			t.Fatalf("format %d finds documents before it wrote any", v.format)
		}
		if err := v.Keep(ctx, s, search.KnowledgeLayer, search.State{Cursor: "c"}); err != nil {
			t.Fatal(err)
		}
		if v == second && !kept(x) {
			t.Error("the format before is gone while its version may still run")
		}
	}
	if kept(x) || !kept(second) || !kept(third) {
		t.Error("a format keeps the one before it and no other")
	}
}

// TestURL checks the accepted spellings, and that the URL's prefix wins.
func TestURL(t *testing.T) {
	x, err := Open("opensearch+https://u:p@host:9200/?prefix=x", Options{Prefix: "y"})
	if err != nil || x.c.base != "https://host:9200" || x.prefix != "x" || x.c.user.Username() != "u" {
		t.Fatalf("%+v %v", x, err)
	}
	if x, err = Open("opensearch+http://host:9200", Options{Prefix: "y"}); err != nil || x.prefix != "y" {
		t.Fatalf("%+v %v", x, err)
	}
	for _, raw := range []string{"postgres://host", "opensearch+ftp://host", "opensearch+http://host?aws=x", "%"} {
		if _, err := Open(raw, Options{}); err == nil {
			t.Errorf("%s is accepted", raw)
		}
	}
}

// TestAwayIsNoFaultOfArgus: while the cluster is away or busy, a caller reads that search does not answer and may try
// again. The log gets the reason with the address.
func TestAwayIsNoFaultOfArgus(t *testing.T) {
	busy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer busy.Close()
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	for _, url := range []string{busy.URL, gone.URL} {
		x, err := Open("opensearch+"+url, Options{})
		if err != nil {
			t.Fatal(err)
		}
		_, err = x.Counts(t.Context(), search.Scope{Tenant: "a", Namespace: "b"})
		if !errors.Is(err, fault.ErrUnavailable) || fault.Says(err) != isAway || err.Error() == isAway {
			t.Errorf("%s: %v", url, err)
		}
	}
}

// TestSigner checks that every request passes the host's signer with the bytes it sends.
func TestSigner(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Header.Get("Signed") != string(b) {
			w.WriteHeader(http.StatusForbidden)
		}
		_, _ = w.Write([]byte("{}"))
	}))
	defer srv.Close()
	x, err := Open("opensearch+"+srv.URL, Options{Sign: func(_ context.Context, r *http.Request, body []byte) error {
		r.Header.Set("Signed", string(body))
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := x.Keep(t.Context(), search.Scope{Tenant: "a"}, search.KnowledgeLayer, search.State{}); err != nil {
		t.Fatal(err)
	}
}
