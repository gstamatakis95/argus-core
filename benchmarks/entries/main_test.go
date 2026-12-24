// The invented company from its entries to the answers, small enough for every test run.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"iter"
	"os"
	"path/filepath"
	"testing"

	"github.com/gstamatakis95/argus-core/benchmarks/entries/world"
	"github.com/gstamatakis95/argus-core/internal/core"
	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-core/internal/load"
	"github.com/gstamatakis95/argus-core/ports/entries"
)

// place opens an empty argus.
func place(t *testing.T) *core.Domains {
	t.Helper()
	d, err := open(t.Context(), dbtest.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	return d
}

// TestWindowsAndCancellations asks who owns a service now, on a day in the past and after a handover was taken back,
// with the entries in any order. These answers come from facts alone, so every one has to be right.
func TestWindowsAndCancellations(t *testing.T) {
	d, w := place(t), world.New(400, 3)
	got, err := fill(t.Context(), d, w, t.Logf)
	if err != nil || got.Refused > 0 || got.Reading.Left > 0 {
		t.Fatalf("%+v %v", got, err)
	}
	kinds, err := quiz(t.Context(), d, w.Questions, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"now", "then", "taken back", "people", "month"} {
		if k := kinds[kind]; k == nil || k.Right < k.Asked {
			t.Errorf("%s: %+v", kind, k)
		}
	}
}

// cut is a source that breaks off after some entries, and that can go on from the last one that was stored.
type cut struct {
	all    []entries.Entry
	after  int
	resume bool
}

// Name names it.
func (*cut) Name() string { return world.Source }

// Entries yields up to where the source breaks.
func (c *cut) Entries(_ context.Context, after string) iter.Seq2[entries.Entry, error] {
	return func(yield func(entries.Entry, error) bool) {
		on := after == ""
		for i, e := range c.all {
			if i == c.after {
				yield(entries.Entry{}, errors.New("the line went dead"))
				return
			}
			if on && !yield(e, nil) {
				return
			}
			on = on || e.ID == after
			c.resume = c.resume || on && after != ""
		}
	}
}

// TestLoadGoesOn loads in three goes: one that breaks off, one that reads a sample, and one that does the rest. Doing
// it once more changes nothing.
func TestLoadGoesOn(t *testing.T) {
	d, w := place(t), world.New(120, 5)
	src := &cut{all: w.Entries, after: 70}
	if _, err := load.Run(t.Context(), d, src, load.Options{StoreOnly: true}); err == nil {
		t.Fatal("the broken source went unnoticed")
	}
	src.after = len(w.Entries)
	if _, err := load.Run(t.Context(), d, src, load.Options{StoreOnly: true}); err != nil || !src.resume {
		t.Fatalf("%v, resumed %v", err, src.resume)
	}
	some, err := load.Run(t.Context(), d, invented(nil), load.Options{Sample: 20, Discover: 60})
	if err != nil || some.Reading.Read != 20 || some.Reading.LeftSecs <= 0 {
		t.Fatalf("%+v %v", some.Reading, err)
	}
	all, err := load.Run(t.Context(), d, invented(w.Entries), load.Options{})
	if err != nil || all.Reading.Left != 0 || all.Reading.Read != some.Reading.Left {
		t.Fatalf("%+v %v", all.Reading, err)
	}
	again, err := load.Run(t.Context(), d, invented(w.Entries), load.Options{Again: true})
	if err != nil || again.Entries != len(w.Entries) || again.Reading.Read != 0 {
		t.Fatalf("%+v %v", again, err)
	}
}

// TestWrite writes the entries and the questions, one a line.
func TestWrite(t *testing.T) {
	dir := t.TempDir()
	if err := run(t.Context(), flags{n: 60, seed: 1, write: dir}, os.Stdout); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "questions.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var q world.Question
	first, _, _ := bytes.Cut(b, []byte("\n"))
	if err := json.Unmarshal(first, &q); err != nil || q.Question == "" || bytes.Count(b, []byte("\n")) < 20 {
		t.Fatalf("%+v %v", q, err)
	}
}
