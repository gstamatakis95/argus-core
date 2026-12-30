// The invented company from its entries to the answers, small enough for every test run.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/entries/world"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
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
	all    []documents.Entry
	after  int
	resume bool
}

// Name names it.
func (*cut) Name() string { return world.Source }

// Entries yields up to where the source breaks.
func (c *cut) Entries(_ context.Context, after string) iter.Seq2[documents.Entry, error] {
	return func(yield func(documents.Entry, error) bool) {
		on := after == ""
		for i, e := range c.all {
			if i == c.after {
				yield(documents.Entry{}, errors.New("the line went dead"))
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
	if _, err := core.LoadEntries(t.Context(), d, src, core.LoadOptions{StoreOnly: true}); err == nil {
		t.Fatal("the broken source went unnoticed")
	}
	src.after = len(w.Entries)
	if _, err := core.LoadEntries(t.Context(), d, src, core.LoadOptions{StoreOnly: true}); err != nil || !src.resume {
		t.Fatalf("%v, resumed %v", err, src.resume)
	}
	some, err := core.LoadEntries(t.Context(), d, invented(nil), core.LoadOptions{Sample: 20, Discover: 60})
	if err != nil || some.Reading.Read != 20 || some.Reading.LeftSecs <= 0 {
		t.Fatalf("%+v %v", some.Reading, err)
	}
	all, err := core.LoadEntries(t.Context(), d, invented(w.Entries), core.LoadOptions{})
	if err != nil || all.Reading.Left != 0 || all.Reading.Read != some.Reading.Left {
		t.Fatalf("%+v %v", all.Reading, err)
	}
	again, err := core.LoadEntries(t.Context(), d, invented(w.Entries), core.LoadOptions{Again: true})
	if err != nil || again.Entries != len(w.Entries) || again.Reading.Read != 0 {
		t.Fatalf("%+v %v", again, err)
	}
}

// till charges a dollar for each call and refuses a run that has spent its cap, as the budget of the gateway does.
type till struct {
	llmgateway.Generator
	mu    sync.Mutex
	runs  map[string]float64
	total float64
}

// Generate answers while there is money left.
func (s *till) Generate(ctx context.Context, r *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	s.mu.Lock()
	id, limit := r.GetContext().GetRunId(), r.GetContext().GetBudgetUsd()
	if s.runs[id]+1 > limit {
		s.mu.Unlock()
		return nil, fmt.Errorf("%w: spent %v of %v", llmgateway.ErrBudget, s.runs[id], limit)
	}
	s.runs[id]++
	s.total++
	s.mu.Unlock()
	out, err := s.Generator.Generate(ctx, r)
	if err == nil {
		out.Usage = &gatewayv1.Usage{InputTokens: 1000, CostUsd: 1}
	}
	return out, err
}

// TestTheBudgetIsForTheWholeLoad loads more than its budget pays for, with and without an ontology to begin with. It
// stops there and reports what every run used, also the one that failed.
func TestTheBudgetIsForTheWholeLoad(t *testing.T) {
	for _, ready := range []bool{true, false} {
		d, w := place(t), world.New(1500, 3)
		if ready {
			_, err := registry.NewStore(d.RegStore).Change(t.Context(), world.Schema(), "human", "x", "")
			if err != nil {
				t.Fatal(err)
			}
		}
		s := &till{Generator: d.Extraction.Gen, runs: map[string]float64{}}
		d.Extraction.Gen = s
		got, err := core.LoadEntries(t.Context(), d, invented(w.Entries), core.LoadOptions{BudgetUSD: 400, Log: t.Logf})
		if err == nil || !strings.Contains(err.Error(), llmgateway.ErrBudget.Error()) {
			t.Errorf("the load ended with %v", err)
		}
		if s.total > 400 || s.total < 390 {
			t.Errorf("a load with a budget of $400 spent $%.0f", s.total)
		}
		if r := got.Reading; ready && (r.CostUSD != s.total || r.Calls != int(s.total)) {
			t.Errorf("%d calls for $%.0f were reported, %.0f were made", r.Calls, r.CostUSD, s.total)
		}
	}
}

// TestServicesThatDifferInASign checks that C++ and C# are two services with an owner each.
func TestServicesThatDifferInASign(t *testing.T) {
	d := place(t)
	if _, err := registry.NewStore(d.RegStore).Change(t.Context(), world.Schema(), "human", "x", ""); err != nil {
		t.Fatal(err)
	}
	src := invented{{ID: "1", Text: "C++ is owned by Ann Lee from 1 May 2025 on.", HappenedAt: "2025-05-01"},
		{ID: "2", Text: "C# is owned by Bob Ray from 1 June 2025 on.", HappenedAt: "2025-06-01"}}
	if _, err := core.LoadEntries(t.Context(), d, src, core.LoadOptions{}); err != nil {
		t.Fatal(err)
	}
	k, err := d.Knowledge.For(t.Context(), scope.Default)
	if err != nil {
		t.Fatal(err)
	}
	services, err := k.Store().Rows(t.Context(), knowledge.Entities, store.Query{Where: expr.Eq("class_id", "service")})
	if err != nil || len(services) != 2 {
		t.Errorf("services %v %v", services, err)
	}
	facts, err := k.Store().Rows(t.Context(), knowledge.Assertions, store.Query{Where: expr.Eq("status", "committed")})
	if err != nil || len(facts) != 2 {
		t.Errorf("facts %v %v", facts, err)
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
