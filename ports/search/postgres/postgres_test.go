// The index in Postgres against a real one (ARGUS_TEST_DATABASE_URL): core's index contract, and what the contract does
// not say: languages, slips of the keyboard, long questions, narrow filters, vectors of two sizes and of many, and what
// happens to the tables of other versions.

package postgres

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/ports/porttest"
	"github.com/gstamatakis95/argus-knowledge-base/ports/search"
)

// here is the scope of the tests.
var here = search.Scope{Tenant: "a", Namespace: "n"}

// opened makes an index in a database of its own.
func opened(t *testing.T) (*Index, string) {
	t.Helper()
	dbtest.Server(t)
	url := dbtest.Database(t)
	return openAt(t, url), url
}

// openAt opens the index of a database.
func openAt(t *testing.T, url string) *Index {
	t.Helper()
	x, err := Open(t.Context(), url, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(x.Close)
	return x
}

// put writes documents or fails the test.
func put(t *testing.T, x *Index, kind string, docs ...search.Doc) {
	t.Helper()
	if err := x.Put(t.Context(), here, kind, docs); err != nil {
		t.Fatal(err)
	}
}

// find ranks or fails the test.
func find(t *testing.T, x *Index, q search.Query) search.Ranked {
	t.Helper()
	got, err := x.Rank(t.Context(), here, q)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// TestContract runs core's contract.
func TestContract(t *testing.T) {
	x, _ := opened(t)
	porttest.Search(t, x)
}

// TestWords checks that words of any alphabet are found, in either case, with or without their accents, not typed to
// the end, and with a slip. A word that documents have stands for itself.
func TestWords(t *testing.T) {
	x, _ := opened(t)
	for _, name := range []string{"Αθήνα", "Θεσσαλονίκη", "Γιώργος Παπαδόπουλος", "Café Zürich", "Москва", "Έδεσσα",
		"天気予報", "Globex", "Globes"} {
		put(t, x, "entities", search.Doc{"id": name, "name": name, "status": "active"})
	}
	for text, name := range map[string]string{"Αθήνα": "Αθήνα", "αθηνα": "Αθήνα", "ΑΘΗΝΑ": "Αθήνα",
		"θεσσαλ": "Θεσσαλονίκη", "Θεσσαλονίκι": "Θεσσαλονίκη", "γιωργος": "Γιώργος Παπαδόπουλος",
		"ΠΑΠΑΔΟΠΟΥΛΟΣ": "Γιώργος Παπαδόπουλος", "cafe": "Café Zürich", "ZÜRICH": "Café Zürich",
		"Cafe\u0301": "Café Zürich", "zurihc": "", "zurihch": "Café Zürich", "москва": "Москва", "εδεσσα": "Έδεσσα",
		"予報": "天気予報", "globex": "Globex", "rich": ""} {
		got := find(t, x, search.Query{Kind: "entities", Text: text, Size: 5}).Lists["lexical"]
		if name == "" && len(got) > 0 || name != "" && !slices.Equal(got, []string{name}) {
			t.Errorf("%s finds %v, want %q", text, got, name)
		}
	}
}

// TestOrder checks that a name counts more than running text, and words in a row more than the same words apart.
func TestOrder(t *testing.T) {
	x, _ := opened(t)
	put(t, x, "chunks", search.Doc{"id": "text", "title": "Notes", "text": "we spoke about the price list today"},
		search.Doc{"id": "title", "title": "Price list", "text": "every product with what it costs now"},
		search.Doc{"id": "apart", "title": "Notes", "text": "the list has no price for that one today"})
	got := find(t, x, search.Query{Kind: "chunks", Text: "price list", Size: 5}).Lists["lexical"]
	if !slices.Equal(got, []string{"title", "text", "apart"}) {
		t.Error(got)
	}
}

// TestLongQuestions asks with more and more words. One word is only in one text, which has to be found.
func TestLongQuestions(t *testing.T) {
	x, _ := opened(t)
	var docs []search.Doc
	var known []string
	for i := range 40 {
		var body []string
		for j := range 60 {
			body = append(body, fmt.Sprintf("word%c%c%c", 'a'+i%26, 'a'+j%26, 'a'+(i+j)%26))
		}
		docs = append(docs, search.Doc{"id": fmt.Sprint(i), "text": strings.Join(body, " ")})
		known = append(known, body...)
	}
	put(t, x, "chunks", append(docs, search.Doc{"id": "rare", "text": "quetzalcoatl"})...)
	han := make([]rune, 3000)
	for i := range han {
		han[i] = rune(0x4e00 + i)
	}
	for _, more := range []string{strings.Join(known[:29], " "), strings.Join(known, " "),
		strings.Repeat("and so on ", 600), string(han)} {
		got := find(t, x, search.Query{Kind: "chunks", Text: "quetzalcoatl " + more, Size: 50})
		if !slices.Contains(got.Lists["lexical"], "rare") {
			t.Errorf("%d letters: %v", len(more), got.Lists)
		}
	}
}

// TestNarrow checks that a filter that few documents pass still fills the lists: in a large namespace, and in a small
// one beside it.
func TestNarrow(t *testing.T) {
	x, _ := opened(t)
	all := func(n, every int) []search.Doc {
		docs := make([]search.Doc, n)
		for i := range docs {
			vec := make([]float32, 8)
			vec[0], vec[1+i%7] = 1, float32(i)/float32(n)
			docs[i] = search.Doc{"id": fmt.Sprint(i), "live": true, "text": "the same words " + fmt.Sprint(i),
				"property_id": fmt.Sprint(i % every), "vector": vec, "ends": []string{fmt.Sprint("e", i%every)}}
		}
		return docs
	}
	if err := x.Replace(t.Context(), here, "facts", all(20000, 2000)); err != nil {
		t.Fatal(err)
	}
	small := search.Scope{Tenant: "small", Namespace: "n"}
	if err := x.Put(t.Context(), small, "facts", all(30, 2)); err != nil {
		t.Fatal(err)
	}
	vec := []float32{1, 0, 0, 0, 0, 0, 0, 0}
	for what, c := range map[string]struct {
		in   search.Scope
		q    search.Query
		want int
	}{
		"filter":     {here, search.Query{Filters: map[string]any{"property_id": "7"}}, 10},
		"near":       {here, search.Query{Near: map[string]bool{"e7": true}}, 10},
		"small":      {small, search.Query{}, 20},
		"small half": {small, search.Query{Filters: map[string]any{"property_id": "1"}}, 15},
	} {
		c.q.Kind, c.q.Text, c.q.Vec, c.q.Size = "facts", "same words", vec, 20
		got, err := x.Rank(t.Context(), c.in, c.q)
		if err != nil || len(got.Lists["lexical"]) != c.want || len(got.Lists["vector"]) != c.want {
			t.Errorf("%s: %d by words, %d by vectors, want %d, %v", what, len(got.Lists["lexical"]),
				len(got.Lists["vector"]), c.want, err)
		}
	}
}

// TestVectorSizes checks that documents with vectors of other embedders share the tables, also where a vector is too
// long for the full index, or for any.
func TestVectorSizes(t *testing.T) {
	x, _ := opened(t)
	for _, n := range []int{3, 4, 3072, 4001} {
		vec := make([]float32, n)
		vec[0] = 1
		q := search.Query{Kind: "facts", Vec: vec, Size: 5, Vectors: true}
		if got := find(t, x, q); len(got.Lists["vector"]) != 0 {
			t.Fatalf("before any vector of size %d: %v", n, got.Lists)
		}
		id := fmt.Sprint(n)
		put(t, x, "facts", search.Doc{"id": id, "text": "t", "live": true, "vector": vec})
		got := find(t, x, q)
		if !slices.Equal(got.Lists["vector"], []string{id}) || len(got.Docs[id].Vector()) != n {
			t.Fatalf("size %d: %v", n, got.Lists)
		}
	}
}

// TestCounts checks that the counts of words are those of the live documents, whatever happened to them.
func TestCounts(t *testing.T) {
	x, _ := opened(t)
	doc := func(id, text string, live bool) search.Doc { return search.Doc{"id": id, "text": text, "live": live} }
	counts := func() map[string]int64 {
		out := map[string]int64{}
		if err := x.raw(t.Context(), here, func(ctx context.Context, tx pgx.Tx) error {
			rows, err := tx.Query(ctx, "SELECT word, n FROM words WHERE kind = 'facts'")
			if err != nil {
				return err
			}
			var w string
			var n int64
			_, err = pgx.ForEachRow(rows, []any{&w, &n}, func() error { out[w] = n; return nil })
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	put(t, x, "facts", doc("a", "red red car", true), doc("b", "red bus", true), doc("c", "red", false))
	put(t, x, "facts", doc("a", "blue car", true), doc("b", "red bus", true))
	want := map[string]int64{allDocs: 2, allWords: 4, "blue": 1, "car": 1, "red": 1, "bus": 1}
	if got := counts(); !maps.Equal(got, want) {
		t.Errorf("after a change %v, want %v", got, want)
	}
	put(t, x, "facts", doc("b", "red bus", false), doc("c", "red", true))
	if err := x.Remove(t.Context(), here, "facts", []string{"a", "nobody"}); err != nil {
		t.Fatal(err)
	}
	want = map[string]int64{allDocs: 1, allWords: 1, "red": 1}
	if got := counts(); !maps.Equal(got, want) {
		t.Errorf("after one is hidden and one is gone %v, want %v", got, want)
	}
	if err := x.Replace(t.Context(), here, "facts", []search.Doc{doc("d", "red bike", true)}); err != nil {
		t.Fatal(err)
	}
	want = map[string]int64{allDocs: 1, allWords: 2, "red": 1, "bike": 1}
	if got := counts(); !maps.Equal(got, want) {
		t.Errorf("after all are replaced %v, want %v", got, want)
	}
}

// TestFilterValues filters by values that mean something to Postgres, by very many, by none, and by a field that
// nothing is indexed by.
func TestFilterValues(t *testing.T) {
	x, _ := opened(t)
	odd := []string{`it's`, `back\slash`, `a' | 'b`, `two words & more:1`, "Ελλάδα", `!`}
	for _, v := range odd {
		put(t, x, "facts", search.Doc{"id": v, "text": "the same words", "live": true, "property_id": v,
			"ends": []string{v}})
	}
	for _, v := range odd {
		q := search.Query{Kind: "facts", Text: "same words", Size: 9, Filters: map[string]any{"property_id": v}}
		if got := find(t, x, q).Lists["lexical"]; !slices.Equal(got, []string{v}) {
			t.Errorf("%q finds %v", v, got)
		}
	}
	near := map[string]bool{odd[0]: true}
	for i := range 20000 {
		near[fmt.Sprint("e", i)] = true
	}
	got := find(t, x, search.Query{Kind: "facts", Text: "same", Size: 9, Near: near}).Lists["lexical"]
	if !slices.Equal(got, odd[:1]) {
		t.Errorf("near 20,000 things: %v", got)
	}
	none := search.Query{Kind: "facts", Text: "same", Size: 9, Filters: map[string]any{"doc_id": []string{}}}
	if got := find(t, x, none).Lists["lexical"]; len(got) != 0 {
		t.Errorf("no value finds %v", got)
	}
	none.Filters = map[string]any{"text": "x"}
	if _, err := x.Rank(t.Context(), here, none); err == nil {
		t.Error("a field without an index was a filter")
	}
}

// TestScore compares the ranking of Postgres with BM25 as it is written in books.
func TestScore(t *testing.T) {
	x, _ := opened(t)
	texts := map[string]string{"a": "red", "b": "red red red blue", "c": strings.Repeat("red ", 40) + "blue",
		"d": "blue blue green green green", "e": "green"}
	total := 0.0
	for id, text := range texts {
		put(t, x, "chunks", search.Doc{"id": id, "text": text})
		total += float64(len(strings.Fields(text)))
	}
	got := find(t, x, search.Query{Kind: "chunks", Text: "red", Size: 9})
	for _, id := range []string{"a", "b", "c"} {
		n, length := float64(strings.Count(texts[id], "red")), float64(len(strings.Fields(texts[id])))
		want := 2 * math.Log(1+(5-3+0.5)/(3+0.5)) * n * 2.2 / (n + 1.2*(0.25+0.75*length/(total/5)))
		if s := got.Scores["lexical"][id]; math.Abs(s-want) > 0.02*want {
			t.Errorf("%s scores %g, want %g", id, s, want)
		}
	}
}

// TestUnchanged checks that a document that is there as it is, is not written again, and that one that changed is.
func TestUnchanged(t *testing.T) {
	x, _ := opened(t)
	version := func(id string) (v string) {
		if err := x.raw(t.Context(), here, func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, "SELECT xmin::text FROM facts WHERE id = $1", id).Scan(&v)
		}); err != nil {
			t.Fatal(err)
		}
		return v
	}
	doc := func(id, text string) search.Doc { return search.Doc{"id": id, "text": text, "live": true} }
	put(t, x, "facts", doc("a", "one"), doc("b", "two"), doc("c", "three"))
	a, b := version("a"), version("b")
	if err := x.Replace(t.Context(), here, "facts", []search.Doc{doc("a", "one"), doc("b", "other")}); err != nil {
		t.Fatal(err)
	}
	if version("a") != a || version("b") == b {
		t.Error("a was written again, or b was not")
	}
	if n, err := x.Counts(t.Context(), here); err != nil || n["facts"] != 2 {
		t.Error(n, err)
	}
}

// TestVersions checks what a start finds: tables that are there stay, and so do those of the format before.
func TestVersions(t *testing.T) {
	x, url := opened(t)
	put(t, x, "facts", search.Doc{"id": "f", "text": "kept", "live": true})
	if _, err := x.db.Pool.Exec(t.Context(), "CREATE SCHEMA "+schemaOf("", search.Format-1)); err != nil {
		t.Fatal(err)
	}
	again := openAt(t, url)
	if got := find(t, again, search.Query{Kind: "facts", Text: "kept", Size: 5}); len(got.Docs) != 1 {
		t.Error("a second start lost the documents")
	}
	var before bool
	if err := again.db.Pool.QueryRow(t.Context(), "SELECT EXISTS (SELECT FROM pg_namespace WHERE nspname = $1)",
		schemaOf("", search.Format-1)).Scan(&before); err != nil || !before {
		t.Error("the format before is gone", err)
	}
}

// TestPlainUser opens the index as a user who may make schemas and nothing else. The extensions have to be there, and
// one in an older version is left to whoever made it.
func TestPlainUser(t *testing.T) {
	x, url := opened(t)
	run := func(sql string) {
		t.Helper()
		if _, err := x.db.Pool.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	run(`DO $$ BEGIN CREATE ROLE argus_search_test LOGIN PASSWORD 'argus'; EXCEPTION
		WHEN duplicate_object OR unique_violation THEN NULL; END $$`)
	run("DO $$ BEGIN EXECUTE format('GRANT CREATE ON DATABASE %I TO argus_search_test', current_database()); END $$")
	run("UPDATE pg_extension SET extversion = '0.8.0' WHERE extname = 'vector'")
	plain := strings.Replace(url, "argus:argus@", "argus_search_test:argus@", 1)
	y, err := Open(t.Context(), plain, "plain")
	if err != nil {
		t.Fatal(err)
	}
	put(t, y, "facts", search.Doc{"id": "f", "text": "red", "live": true, "vector": []float32{1, 0}})
	got := find(t, y, search.Query{Kind: "facts", Text: "red", Vec: []float32{1, 0}, Size: 5})
	if len(got.Lists["lexical"]) != 1 || len(got.Lists["vector"]) != 1 {
		t.Error(got.Lists)
	}
	y.Close()
	run("DROP EXTENSION vector CASCADE")
	if _, err = Open(t.Context(), plain, "other"); err == nil || !strings.Contains(err.Error(), "administrator") {
		t.Errorf("without the extension: %v", err)
	}
	run("DROP OWNED BY argus_search_test CASCADE")
}

// TestTogether starts several processes on an empty database, which then bring the first vectors at the same time.
func TestTogether(t *testing.T) {
	dbtest.Server(t)
	url, done := dbtest.Database(t), make(chan error)
	for i := range 6 {
		go func() {
			x, err := Open(context.WithoutCancel(t.Context()), url, "")
			if err == nil {
				s := search.Scope{Tenant: fmt.Sprint(i), Namespace: "n"}
				err = x.Put(context.WithoutCancel(t.Context()), s, "facts",
					[]search.Doc{{"id": "f", "text": "t", "live": true, "vector": []float32{1, 0}}})
				x.Close()
			}
			done <- err
		}()
	}
	for range 6 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

// TestAwayIsNoFaultOfArgus checks that a caller reads that search does not answer when Postgres is not there. The log
// gets the reason with the address.
func TestAwayIsNoFaultOfArgus(t *testing.T) {
	_, err := Open(t.Context(), "postgres://argus:argus@127.0.0.1:1/argus?sslmode=disable", "")
	if !errors.Is(err, fault.ErrUnavailable) || fault.Says(err) != isAway || err.Error() == isAway {
		t.Error(err)
	}
}

// TestACallerWhoStopsWaiting checks that a search ends with its context, and that the caller reads that as it is.
func TestACallerWhoStopsWaiting(t *testing.T) {
	x, _ := opened(t)
	put(t, x, "facts", search.Doc{"id": "f1", "text": "Acme uses the Summit plan"})
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	err := x.raw(ctx, here, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "SELECT pg_sleep(20)")
		return err
	})
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, fault.ErrUnavailable) {
		t.Error(err)
	}
	if _, err := x.Rank(ctx, here, search.Query{Kind: "facts", Text: "summit", Size: 5}); !errors.Is(err,
		context.DeadlineExceeded) || errors.Is(err, fault.ErrUnavailable) {
		t.Error(err)
	}
}
