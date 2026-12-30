// Tests of what goes wrong on the way in: values no store can hold, a store that fails halfway, and changes that
// happen at the same time. An upload always ends with a reason, and a source is never half gone.

package ingest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"

	"connectrpc.com/connect"

	ingestv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ingest/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse/parsetest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/pg"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/blob"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// errDown is what the broken parts of these tests answer.
var errDown = errors.New("out of order")

// flaky is a blob store that fails while it is down.
type flaky struct {
	blob.Store
	down bool
}

// Put stores bytes unless the store is down.
func (f *flaky) Put(ctx context.Context, key string, r io.Reader, kind string) (blob.Info, error) {
	if f.down {
		return blob.Info{}, errDown
	}
	return f.Store.Put(ctx, key, r, kind)
}

// Get reads bytes unless the store is down.
func (f *flaky) Get(ctx context.Context, key string) (io.ReadCloser, blob.Info, error) {
	if f.down {
		return nil, blob.Info{}, errDown
	}
	return f.Store.Get(ctx, key)
}

// fullQueue is a queue that takes nothing in.
type fullQueue struct{ jobs.Store }

// Enqueue refuses every job.
func (fullQueue) Enqueue(context.Context, scope.Scope, jobs.Job) (int64, error) {
	return 0, errDown
}

// unerasing is a database that fails to erase words while it is on.
type unerasing struct {
	db.DB
	on bool
}

// InTx runs fn on a transaction that fails to erase words.
func (u *unerasing) InTx(ctx context.Context, s scope.Scope, fn func(ctx context.Context, tx db.Tx) error) error {
	return u.DB.InTx(ctx, s, func(ctx context.Context, tx db.Tx) error { return fn(ctx, unerasingTx{tx, u}) })
}

// unerasingTx is a transaction of an unerasing database.
type unerasingTx struct {
	db.Tx
	u *unerasing
}

// Set changes rows unless they would lose their words.
func (x unerasingTx) Set(ctx context.Context, t *db.Table, where expr.Expr, vals db.Row) (int, error) {
	if x.u.on && strings.Contains(fmt.Sprint(vals["data"]), "[purged]") {
		return 0, errDown
	}
	return x.Tx.Set(ctx, t, where, vals)
}

// TestADateThatIsNoDayIsLeftOut stores documents with dates that no calendar has, and good ones as they were written.
func TestADateThatIsNoDayIsLeftOut(t *testing.T) {
	e := open(t)
	cases := map[string]string{"March 3, 2024": "", "2024-13-45": "", "2024-13": "", "2023-02-29": "", "0000-01-01": "",
		"now": "", "9999-12-31T23:59:00-05:00": "", "2024-03-02": "2024-03-02", "2024-03": "2024-03-01",
		"2024-03-02T10:00:00Z": "2024-03-02T10:00:00.000000+00:00"}
	for given, want := range cases {
		meta := map[string]any{"date": given}
		id, err := e.g.Content(e.ctx, "Dana: Hello from "+given, "transcript_text", "ref "+given, "", meta)
		if err != nil {
			t.Fatalf("%s: %v", given, err)
		}
		v := must(e.g.st.VersionsOf(e.ctx, "documents", id))[0]
		if want == "" && store.Str(v, "valid_from")[:4] < "2026" || want != "" && v["valid_from"] != want {
			t.Errorf("%s: valid from %v, want %q", given, v["valid_from"], want)
		}
		kept := store.Map(must(e.g.st.Get(e.ctx, docTable, id)), "meta")["date"]
		day, _ := kept.(string)
		if (want == "") != (kept == nil) || !strings.HasPrefix(want, day[:min(10, len(day))]) || meta["date"] != given {
			t.Errorf("%s: the document says %v, the caller's metadata %v", given, kept, meta["date"])
		}
	}
}

// TestAnUploadFallsBackToADateThatIsOne drops files whose own date or file date is no day.
func TestAnUploadFallsBackToADateThatIsOne(t *testing.T) {
	e := open(t)
	today := store.Now()[:10]
	cases := []struct{ name, data, modified, date, source string }{
		{"a.txt", "hello world, some text", "2024-13-45", today, "upload"},
		{"b.json", `{"date":"3 March","turns":[{"speaker":"A","text":"hello"}]}`, "2024-03-05", "2024-03-05", "file"},
		{"c.json", `{"date":"2024-03","turns":[{"speaker":"A","text":"hello"}]}`, "", "2024-03-01", "document"},
	}
	for _, c := range cases {
		u := e.drop(t, Drop{Name: c.name, Data: []byte(c.data), Modified: c.modified})
		if u.Status != "done" {
			t.Fatalf("%s: %+v", c.name, u)
		}
		meta := store.Map(must(e.g.st.Get(e.ctx, docTable, basic.Deref(u.DocID))), "meta")
		if meta["date"] != c.date || meta["date_source"] != c.source {
			t.Errorf("%s: dated %v by the %v", c.name, meta["date"], meta["date_source"])
		}
	}
}

// TestNULCharactersAreNotStored stores a document that has them everywhere. The segments still point at their words.
func TestNULCharactersAreNotStored(t *testing.T) {
	e := open(t)
	raw := parse.RawDoc{SourceType: "page", SourceRef: "r\x00", Title: "T\x00\xff", Body: "\x00one\x00 two\xff",
		Meta: map[string]any{"a\x00": []any{"b\x00", map[string]any{"c": "d\x00"}, 1.0}},
		Segments: []parse.Segment{{Start: 1, End: 4, Kind: "section", Heading: "h\x00", Speaker: "s\x00"},
			{Start: 6, End: 10, Kind: "section"}}}
	d := must(e.g.Library().Get(e.ctx, scope.Default, must(e.g.Ingest(e.ctx, raw)), documents.At{}))
	if s := fmt.Sprintf("%q", fmt.Sprint(*d)); strings.Contains(s, `\x00`) || d.Title != "T\ufffd" {
		t.Errorf("stored %s", s)
	}
	var parts []string
	for _, s := range d.Segments {
		parts = append(parts, string([]rune(d.Body)[s.Start:s.End]))
	}
	if d.Body != "one two\ufffd" || !slices.Equal(parts, []string{"one", "two\ufffd"}) {
		t.Errorf("body %q, segments %q", d.Body, parts)
	}
	u := e.drop(t, Drop{Name: "n.json", By: "Geo\x00rge", Modified: "2024-01-01\x00",
		Data: []byte(`{"title":"a\u0000b","turns":[{"speaker":"A\u0000","text":"hel\u0000lo"}]}`)})
	if u.Status != "done" || basic.Deref(u.By) != "George" || basic.Deref(u.Title) != "ab" {
		t.Errorf("upload %+v", u)
	}
}

// TestAnUploadThatIsNotTakenInFails breaks the store of the bytes, then the queue.
func TestAnUploadThatIsNotTakenInFails(t *testing.T) {
	e := open(t)
	file := Drop{Name: "a.txt", Data: []byte(parsetest.Call)}
	good, queue := e.g.o.Blobs, e.g.o.Jobs
	e.g.o.Blobs = &flaky{Store: good, down: true}
	if _, err := e.g.Accept(e.ctx, file); !errors.Is(err, errDown) {
		t.Fatalf("got %v", err)
	}
	e.g.o.Blobs, e.g.o.Jobs = good, fullQueue{queue}
	if _, err := e.g.Accept(e.ctx, file); !errors.Is(err, errDown) {
		t.Fatalf("got %v", err)
	}
	list := must(e.g.Uploads(e.ctx, nil, 0)).Items
	check(t, all(len(list) == 2), "uploads %v", list)
	for _, u := range list {
		check(t, all(u.Status == "failed", basic.Deref(u.Error) == notTaken, u.FinishedAt != nil), "upload %+v", u)
	}
	if left := must(good.List(e.ctx, "")); len(left) != 0 {
		t.Errorf("bytes left behind: %v", left)
	}
}

// TestTheLastAttemptFailsTheUpload reads a file while its bytes cannot be reached. Its dead job can be revived.
func TestTheLastAttemptFailsTheUpload(t *testing.T) {
	e := open(t)
	e.w.Backoff = func(int) time.Duration { return 0 }
	bytes := &flaky{Store: e.g.o.Blobs}
	e.g.o.Blobs = bytes
	id := must(e.g.Accept(e.ctx, Drop{Name: "a.txt", Data: []byte(parsetest.Call)})).ID
	bytes.down = true
	must(e.w.RunOnce(e.ctx))
	if u := must(e.g.Upload(e.ctx, id)); u.Status != "running" || u.Error != nil {
		t.Fatalf("after one attempt %+v", u)
	}
	e.drain(t)
	u := must(e.g.Upload(e.ctx, id))
	check(t, all(u.Status == "failed", u.Stage == "failed", strings.Contains(basic.Deref(u.Error), "after 5 tries"),
		strings.Contains(basic.Deref(u.Error), errDown.Error())), "after the last attempt %+v", u)
	bytes.down = false
	if n := must(e.g.o.Jobs.Requeue(e.ctx, nil, JobKind)); n != 1 {
		t.Fatalf("%d jobs revived", n)
	}
	e.drain(t)
	u = must(e.g.Upload(e.ctx, id))
	check(t, all(u.Status == "done", u.Error == nil, u.DocID != nil), "revived %+v", u)
	if left := must(bytes.List(e.ctx, "")); len(left) != 0 {
		t.Errorf("bytes left behind: %v", left)
	}
}

// refusal is an error of a database with its SQLSTATE.
type refusal string

// Error names the state.
func (r refusal) Error() string { return "SQLSTATE " + string(r) }

// SQLState is the state.
func (r refusal) SQLState() string { return string(r) }

// TestWhatIsNotTriedAgain checks which errors of a store are final.
func TestWhatIsNotTriedAgain(t *testing.T) {
	for err, want := range map[error]bool{refusal("22021"): true, refusal("22007"): true, refusal("54000"): true,
		refusal("40001"): false, refusal("08006"): false, db.ErrDuplicate: false, errDown: false,
		fault.Invalid("no"): true} {
		if got := Permanent(fmt.Errorf("insert: %w", err)); got != want {
			t.Errorf("%v: %v", err, got)
		}
	}
	if Permanent(nil) {
		t.Error("no error is final")
	}
}

// TestAValueTheDatabaseRefusesFailsTheUpload makes the title too long for its column, which only a server can say.
func TestAValueTheDatabaseRefusesFailsTheUpload(t *testing.T) {
	dbtest.Server(t)
	e := open(t)
	pool := e.g.st.DB().(*pg.DB).Pool
	if _, err := pool.Exec(e.ctx, "ALTER TABLE documents ALTER title TYPE varchar(3)"); err != nil {
		t.Fatal(err)
	}
	u := e.drop(t, Drop{Name: "long name.txt", Data: []byte(parsetest.Call)})
	check(t, all(u.Status == "failed", strings.Contains(basic.Deref(u.Error), "could not be stored")), "upload %+v", u)
}

// TestAPurgeThatFailsCanBeAskedForAgain checks that a deletion without its purge does not happen.
func TestAPurgeThatFailsCanBeAskedForAgain(t *testing.T) {
	ctx := context.Background()
	d := &unerasing{DB: dbtest.Schema(t, Migrations()...)}
	g := must(Open(ctx, d, scope.Default, Options{}))
	id := must(g.Content(ctx, "Dana: Halcyon uses Audit Log.", "transcript_text", "c", "", nil))
	d.on = true
	if _, err := g.DeleteDocument(ctx, id, "", "", true); !errors.Is(err, errDown) {
		t.Fatalf("got %v", err)
	}
	if evs := must(g.events(ctx, 0, 10)); len(evs) != 1 {
		t.Fatalf("the feed tells of a purge that did not happen: %v", evs)
	}
	d.on = false
	out := must(g.DeleteDocument(ctx, id, "", "", true))
	if out.PurgedVersions == nil || *out.PurgedVersions == 0 {
		t.Fatalf("deletion %+v", out)
	}
}

// slowly runs a write in a transaction of its own that stays open until the returned function is called, which waits
// for the commit.
func slowly(t *testing.T, e *env, write func(ctx context.Context) error) (commit func()) {
	t.Helper()
	wrote, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- e.g.st.InTx(e.ctx, func(ctx context.Context) error {
			err := write(ctx)
			close(wrote)
			<-release
			return err
		})
	}()
	<-wrote
	return func() {
		close(release)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

// TestADeletionTakesARevisionUnderWayToo deletes a source while a new revision of it is being stored.
func TestADeletionTakesARevisionUnderWayToo(t *testing.T) {
	e := open(t)
	put := func(ctx context.Context, body string) (string, error) {
		return e.g.Ingest(ctx, parse.TranscriptText(body, "call", "", nil))
	}
	id := must(put(e.ctx, "Dana: One."))
	commit := slowly(t, e, func(ctx context.Context) error {
		_, err := put(ctx, "Dana: Two.")
		return err
	})
	gone := make(chan *Deletion, 1)
	go func() {
		out, err := e.g.DeleteDocument(e.ctx, id, "", "", false)
		if err != nil {
			t.Error(err)
		}
		gone <- out
	}()
	time.Sleep(100 * time.Millisecond)
	commit()
	if out := <-gone; out == nil || len(out.Documents) != 2 {
		t.Errorf("deletion %+v", out)
	}
	if n := must(e.g.st.Count(e.ctx, docTable, nil)); n != 0 {
		t.Errorf("%d revisions stay", n)
	}
}

// TestWatchSkipsNoSlowChange watches while a change that began first is committed last.
func TestWatchSkipsNoSlowChange(t *testing.T) {
	e := open(t)
	put := func(ctx context.Context, ref string) error {
		_, err := e.g.Ingest(ctx, parse.TranscriptText("Dana: "+ref, ref, "", nil))
		return err
	}
	ctx, cancel := context.WithTimeout(e.ctx, 20*time.Second)
	defer cancel()
	seen := make(chan string, 2)
	c := client(t, e)
	go func() {
		defer close(seen)
		w, err := c.Watch(ctx, connect.NewRequest(&ingestv1.WatchRequest{}))
		if err != nil {
			return
		}
		for range 2 {
			if !w.Receive() {
				return
			}
			seen <- w.Msg().GetDocument().GetSourceRef()
		}
	}()
	commit := slowly(t, e, func(ctx context.Context) error { return put(ctx, "slow") })
	fast := make(chan error, 1)
	go func() { fast <- put(e.ctx, "fast") }()
	time.Sleep(150 * time.Millisecond)
	commit()
	if err := <-fast; err != nil {
		t.Fatal(err)
	}
	if got := []string{<-seen, <-seen}; !slices.Equal(got, []string{"slow", "fast"}) {
		t.Errorf("watched %q", got)
	}
}

// TestWatchDoesNotHoldWritersUp keeps a write open while someone watches: another writer goes on, and the watcher gets
// every change in order once the slow one is there. In memory writers take turns anyway, so it needs Postgres.
func TestWatchDoesNotHoldWritersUp(t *testing.T) {
	dbtest.Server(t)
	e := open(t)
	put := func(ctx context.Context, ref string) error {
		_, err := e.g.Ingest(ctx, parse.TranscriptText("Dana: "+ref, ref, "", nil))
		return err
	}
	if err := put(e.ctx, "first"); err != nil {
		t.Fatal(err)
	}
	commit := slowly(t, e, func(ctx context.Context) error { return put(ctx, "slow") })
	ctx, cancel := context.WithTimeout(e.ctx, 30*time.Second)
	defer cancel()
	seen := make(chan string, 3)
	c := client(t, e)
	go func() {
		defer close(seen)
		w, err := c.Watch(ctx, connect.NewRequest(&ingestv1.WatchRequest{}))
		for err == nil && w.Receive() {
			seen <- w.Msg().GetDocument().GetSourceRef()
		}
	}()
	time.Sleep(100 * time.Millisecond)
	beside := make(chan error, 1)
	go func() { beside <- put(e.ctx, "beside") }()
	select {
	case err := <-beside:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Error("a writer waits for as long as the slow one takes")
	}
	if n := len(seen); n != 0 {
		t.Errorf("%d changes were read past a write under way", n)
	}
	commit()
	if got := []string{<-seen, <-seen, <-seen}; !slices.Equal(got, []string{"first", "slow", "beside"}) {
		t.Errorf("watched %q", got)
	}
}
