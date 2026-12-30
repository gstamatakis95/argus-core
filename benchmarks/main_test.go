// Tests of contests: which contenders a command line names, and what the report says about them.

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestContenders sets one choice against the standard algorithms, keeps several as they are, and refuses what does not
// exist, what no suite runs and what costs money without being asked for.
func TestContenders(t *testing.T) {
	for _, c := range []struct {
		args, want string
	}{
		{"--algo resolution=:suggest=0.5", "standard | resolution=:suggest=0.5"},
		{"--algo dedupe=near --algo standard", "dedupe=near | standard"},
		{"--algo reader=model --model", "standard | reader=model"},
		{"--algo reader=model", "error"},
		{"--algo taxonomy_names=model --model", "standard | taxonomy_names=model"},
		{"--algo taxonomy_names=model", "error"},
		{"--algo contradiction=model --model", "error"},
		{"--algo resolution=:nope=1", "error"},
		{"--algo standard --save", "error"},
	} {
		o, _, err := parse(strings.Fields(c.args), io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		cs, err := o.contenders()
		var got []string
		for _, x := range cs {
			got = append(got, label(x))
		}
		if s := strings.Join(got, " | "); s != c.want && (err == nil || c.want != "error") {
			t.Errorf("%s: %q %v, want %q", c.args, s, err, c.want)
		}
	}
}

// TestContest runs a suite with a much stricter merge rule, which must find fewer duplicates.
func TestContest(t *testing.T) {
	dir := t.TempDir()
	var b bytes.Buffer
	err := command(context.Background(), []string{"knowledge", "--out", dir, "--algo",
		"resolution=:merge_name=0.99,merge_context=0.99,suggest=0.99"}, &b, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	out := b.String()
	if !strings.Contains(out, "1  standard\n2  resolution=") || !strings.Contains(out, "worse") ||
		strings.Contains(out, "0 of ") {
		t.Fatal(out)
	}
	if _, err := os.Stat(filepath.Join(dir, "algo-2", "knowledge.json")); err != nil {
		t.Fatal(err)
	}
	rs, err := readHistory(dir, 5)
	if err != nil || len(rs) != 2 || rs[0].Algorithms != standard {
		t.Fatalf("%v %v", rs, err)
	}
}

// Tests of the runner's own parts: the command line, the comparison with a baseline, and the report.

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
		names(&options{quick: true}): "saas insurance knowledge references clusters taxonomies records " +
			"search alignment agents",
		names(&options{model: true}): "saas insurance temporal dates agents",
		names(&options{}, "public"): "subjects labels dialogre redocred text2kg sgd llms4ol scope picks " +
			"locomo",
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
		if _, ok := compare(got, base); ok != c.ok || got[0].Change+" "+got[1].Change != c.words || !got[1].KnownFail {
			t.Errorf("%v: ok %v, %+v", c, ok, got)
		}
	}
	if _, ok := compare([]score{{Name: "new", Op: ">=", Threshold: 1}}, nil); ok {
		t.Error("a failing gate without a baseline passed")
	}
}

// gate is a gate of a plain result, with a value or nil.
func gate(name, kind string, value, passed any) M {
	return M{"gate": name, "kind": kind, "value": value, "op": ">=", "threshold": 0.9, "passed": passed}
}

// TestAGateThatIsNotMeasuredFails loses the value of a gate, a whole gate and every gate of a suite that the baseline
// has, and lets pass what the baseline could not measure either and what a quick run leaves out on purpose.
func TestAGateThatIsNotMeasuredFails(t *testing.T) {
	base := M{"gates": []any{gate("hard one", "hard", 0.99, true), gate("soft one", "floor", 0.5, false)}}
	skipped := gate("hard one", "hard", nil, nil)
	skipped["left_out"] = true
	for _, c := range []struct {
		name       string
		got, base  M
		ok         bool
		pass, says string
	}{
		{"the same", base, base, true, "1 of 2", "known failure s: soft one: 0.5, baseline 0.5, needs >= 0.9"},
		{"a hard gate without a value", M{"gates": []any{gate("hard one", "hard", nil, nil), gate("soft one", "floor",
			0.5, false)}}, base, false, "0 of 2", "FAIL worse s: hard one: no value, baseline 0.99, needs >= 0.9"},
		{"a known failure without a value", M{"gates": []any{gate("hard one", "hard", 0.99, true), gate("soft one",
			"floor", nil, false)}}, base, false, "1 of 2", "FAIL worse s: soft one: no value, baseline 0.5"},
		{"a gate that is gone", M{"gates": []any{gate("soft one", "floor", 0.5, false)}}, base, false, "0 of 2",
			"FAIL worse s: hard one: no value, baseline 0.99"},
		{"no scores at all", M{"gates": []any{}}, base, false, "0 of 2", "FAIL worse s: hard one: no value"},
		{"a headline number that is gone", M{"headline": M{"f1": nil}}, M{"headline": M{"f1": 0.5}}, false, "0 of 1",
			"FAIL worse s: f1: no value, baseline 0.5"},
		{"never measured", M{"gates": []any{gate("soft one", "floor", nil, false)}}, M{"gates": []any{gate("soft one",
			"floor", nil, false)}}, true, "0 of 1", "known failure s: soft one: no value"},
		{"measured for the first time", M{"gates": []any{gate("soft one", "floor", 0.95, true)}},
			M{"gates": []any{gate("soft one", "floor", nil, false)}}, true, "1 of 1", "better s: soft one: 0.95"},
		{"left out by a quick run", M{"gates": []any{skipped, gate("soft one", "floor", 0.5, false)}}, base, true,
			"0 of 1", "not measured by a quick run s: hard one"},
	} {
		x := &outcome{Suite: "s"}
		x.Scores, x.OK = compare(scoresOf(c.got), scoresOf(c.base))
		var b bytes.Buffer
		x.printScores(&b, false)
		if pass, _ := x.tally(); x.OK != c.ok || pass != c.pass || !strings.Contains(b.String(), c.says) {
			t.Errorf("%s: ok %v, %s\n%s", c.name, x.OK, pass, b.String())
		}
	}
}

// TestOtherScores fails a model that reads few statements and gets those right, and a rise of unusable answers.
func TestOtherScores(t *testing.T) {
	dates := func(scored, unusable float64) M {
		return M{"failure_count": unusable, "results": []any{M{"set": "plain", "statements": 100.0, "scored": scored,
			"readers": M{"model": M{"accuracy": 1.0}}}}}
	}
	for _, c := range []struct {
		scored, unusable, before float64
		ok                       bool
	}{{90, 0, 0, true}, {1, 0, 0, false}, {90, 1, 0, false}, {90, 2, 2, true}, {90, 3, 2, false}} {
		got, ok := compare(scoresOf(dates(c.scored, c.unusable)), scoresOf(dates(90, c.before)))
		if ok != c.ok {
			t.Errorf("%+v: ok %v, %+v", c, ok, got)
		}
	}
}

// TestABrokenBaselineIsAnError compares with nothing when there is no committed result, and refuses one it cannot read.
func TestABrokenBaselineIsAnError(t *testing.T) {
	dir := t.TempDir()
	if _, had, err := committed(filepath.Join(dir, "none.json")); had || err != nil {
		t.Fatalf("a missing file: %v %v", had, err)
	}
	s := &suite{name: "s", baseline: fixed("b.json"), run: func(context.Context, *job) (M, error) {
		return M{"headline": M{"f1": 0.5}}, nil
	}}
	for text, ok := range map[string]bool{`{"headline": {"f1": 0.5}}`: true, `{"headline": {"f1": 0.9}}`: false,
		"<<<<<<< HEAD\n{}": false} {
		if err := os.WriteFile(filepath.Join(dir, "b.json"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		x := runOne(context.Background(), &options{results: dir}, s, nil, nil, io.Discard)
		if x.OK != ok || (x.Error != "") != strings.HasPrefix(text, "<") {
			t.Errorf("%s: %+v", text, x)
		}
	}
}

// TestASuiteWithoutABaselineStillHasToMeasure fails a suite that found nothing or measured nothing when there is no
// committed result to compare with.
func TestASuiteWithoutABaselineStillHasToMeasure(t *testing.T) {
	dates := func(accuracy float64) M {
		return M{"results": []any{M{"set": "plain", "statements": 10.0, "scored": 9.0,
			"readers": M{"model": M{"accuracy": accuracy}}}}}
	}
	for _, c := range []struct {
		name       string
		res        M
		ok, broken bool
	}{
		{"a headline", M{"headline": M{"f1": 0.4, "subject_hallucination": 0.0}}, true, false},
		{"a headline of zero", M{"headline": M{"f1": 0.0, "docs": 9}}, false, false},
		{"an accuracy", dates(0.5), true, false},
		{"an accuracy of zero", dates(0), false, false},
		{"no scores", M{"predictions": M{}}, false, true},
		{"empty gates", M{"gates": []any{}}, false, true},
	} {
		s := &suite{name: "s", baseline: fixed("none.json"), run: func(context.Context, *job) (M, error) {
			return c.res, nil
		}}
		x := runOne(context.Background(), &options{results: t.TempDir()}, s, nil, nil, io.Discard)
		if x.OK != c.ok || (x.Error != "") != c.broken {
			t.Errorf("%s: %+v", c.name, x)
		}
	}
}

// TestAModelRunSaysWhatItCost prints the spend of a run that asked a model, and none for the rules.
func TestAModelRunSaysWhatItCost(t *testing.T) {
	for _, model := range []bool{true, false} {
		r := &record{Reader: (&options{model: model}).reader(), OK: true, CostUSD: 1.5, Replayed: 3}
		var b bytes.Buffer
		r.print(&b, false)
		if strings.Contains(b.String(), "$1.50 spent, 3 answers from disk") != model {
			t.Errorf("model %v: %s", model, b.String())
		}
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

// TestAskOptions reads the ways to ask that --ask takes, and refuses a name that no option has.
func TestAskOptions(t *testing.T) {
	for in, want := range map[string]string{"": "ANSWER_MODE_UNSPECIFIED", "reflect": "ANSWER_MODE_REFLECT",
		`{"mode": "ANSWER_MODE_REFLECT", "limits": {"tokens": 9}}`: "ANSWER_MODE_REFLECT"} {
		if o, err := askOptions(in); err != nil || o.GetMode().String() != want {
			t.Errorf("%q gave %v (%v)", in, o, err)
		}
	}
	if _, err := askOptions(`{"depth": 3}`); err == nil {
		t.Error("an option that does not exist was taken")
	}
	a, b := &options{ask: "reflect"}, &options{}
	if locomoFile(a) == locomoFile(b) {
		t.Error("two ways to ask share one committed result")
	}
	c := &options{set: []string{"settings.guidance.about.text=chats"}}
	if locomoFile(c) == locomoFile(b) {
		t.Error("two setups share one committed result")
	}
}
