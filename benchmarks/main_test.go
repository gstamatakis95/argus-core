// Tests of the runner's own parts: the command line, the comparison with a baseline, and the report.

package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCommandLine takes flags and suites in any order, picks groups, and refuses unknown names.
func TestCommandLine(t *testing.T) {
	o, words, err := parse([]string{"saas", "--quick", "knowledge", "--note", "x"}, io.Discard)
	if err != nil || !o.quick || o.note != "x" || strings.Join(words, " ") != "saas knowledge" {
		t.Fatalf("%+v %v %v", o, words, err)
	}
	names := func(o *options, words ...string) string {
		picked, err := pickSuites(words, o)
		if err != nil {
			return "error"
		}
		var out []string
		for _, s := range picked {
			out = append(out, s.name)
		}
		return strings.Join(out, " ")
	}
	for got, want := range map[string]string{
		names(&options{quick: true}):           "saas insurance knowledge alignment",
		names(&options{model: true}):           "saas insurance temporal dates",
		names(&options{}, "public"):            "dialogre redocred text2kg sgd llms4ol",
		names(&options{quick: true}, "review"): "review",
		names(&options{}, "nope"):              "error",
		names(&options{model: true}, "review"): "error",
	} {
		if got != want {
			t.Errorf("picked %q, want %q", got, want)
		}
	}
}

// TestCompare fails on a new failure and on a drop, and lets a failure the baseline has pass as known.
func TestCompare(t *testing.T) {
	base := []score{
		{Name: "f1", Value: 0.8, Op: ">=", Passed: true},
		{Name: "ece", Value: 0.1, Op: "<=", Threshold: 0.05},
	}
	for _, c := range []struct {
		f1, ece float64
		ok      bool
		words   string
	}{{0.8, 0.1, true, " "}, {0.795, 0.09, true, "worse better"}, {0.78, 0.1, false, "worse "},
		{0.9, 0.12, false, "better worse"}} {
		got := []score{
			{Name: "f1", Value: c.f1, Op: ">=", Passed: true},
			{Name: "ece", Value: c.ece, Op: "<=", Threshold: 0.05},
		}
		if ok := compare(got, base); ok != c.ok || got[0].Change+" "+got[1].Change != c.words || !got[1].KnownFail {
			t.Errorf("%v: ok %v, %+v", c, ok, got)
		}
	}
	if compare([]score{{Name: "new", Op: ">=", Threshold: 1}}, nil) {
		t.Error("a failing gate without a baseline passed")
	}
}

// TestReportAndHistory prints what moved and reads the run back.
func TestReportAndHistory(t *testing.T) {
	was := 0.7
	r := &record{Reader: "heuristic", OK: true, Note: "try", Suites: []*outcome{{Suite: "saas", OK: true, Baseline: "b",
		raw: M{"a": 1.0}, Scores: []score{{Name: "f1", Value: 0.75, Baseline: &was, Passed: true, Change: "better"},
			{Name: "p", Value: 1, Passed: true}}}}}
	var b bytes.Buffer
	r.print(&b, false)
	if !strings.Contains(b.String(), "better saas: f1: 0.75, baseline 0.7") || strings.Contains(b.String(), " p:") {
		t.Fatal(b.String())
	}
	dir := t.TempDir()
	for range 2 {
		if err := errors.Join(r.keep(dir), r.log(dir)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "saas.json")); err != nil {
		t.Fatal(err)
	}
	rs, err := readHistory(dir, 5)
	if err != nil || len(rs) != 2 {
		t.Fatalf("%d runs, %v", len(rs), err)
	}
	b.Reset()
	printHistory(&b, rs)
	if !strings.Contains(b.String(), "saas 2 of 2 (1 better, 0 worse)") || !strings.Contains(b.String(), "try") {
		t.Fatal(b.String())
	}
}

// TestBaselinesExist finds a committed result for every offline suite.
func TestBaselinesExist(t *testing.T) {
	for _, s := range suites {
		if s.public {
			continue
		}
		if _, err := os.Stat(filepath.Join("results", s.baseline(&options{split: "test", model: s.only}))); err != nil {
			t.Error(err)
		}
	}
}
