// Parity tests of the ops against traces recorded from the first version (testdata/*, made by running ontology.py).
// The trace departs from the first version where that was wrong: a refused op leaves no change behind (from step
// 64), a merge keeps disjointness on both sides (step 74), and the name of a datatype is not an element that an op
// touches (step 45), and the inverse of a restore brings back what it replaced (step 80). Steps 64 to 82 were
// regenerated from the Go code, so for them the trace is no longer an independent oracle.

package registry

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
)

// golden reads a JSON file of testdata.
func golden(t *testing.T, name string, v any) {
	t.Helper()
	f, err := os.Open("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var r io.Reader = f
	if strings.HasSuffix(name, ".gz") {
		if r, err = gzip.NewReader(f); err != nil {
			t.Fatal(err)
		}
	}
	if err := json.NewDecoder(r).Decode(v); err != nil {
		t.Fatal(err)
	}
}

// roundJSON turns a value into plain JSON values for comparison.
func roundJSON(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// cloneOp deep-copies an op through JSON.
func cloneOp(op Op) Op {
	b, _ := json.Marshal(op)
	var out Op
	_ = json.Unmarshal(b, &out)
	return out
}

type traceStep struct {
	Op      Op       `json:"op"`
	Author  string   `json:"author"`
	Touched []string `json:"touched"`
	Bump    string   `json:"bump"`
	Inverse Op       `json:"inverse"`
	Undone  any      `json:"undone"`
	Diff    any      `json:"diff"`
	Error   string   `json:"error"`
	Code    string   `json:"code"`
	State   any      `json:"state"`
}

// TestOpsMatchTheRecordedTrace replays every recorded op: error or inverse, the state after, the undo and the diff.
func TestOpsMatchTheRecordedTrace(t *testing.T) {
	var steps []traceStep
	golden(t, "ops_trace.json.gz", &steps)
	o := New()
	for i, s := range steps {
		if got := Touched(s.Op); !reflect.DeepEqual(got, s.Touched) {
			t.Errorf("step %d touched %v, want %v", i, got, s.Touched)
		}
		if got := bumpLevel([]Op{s.Op}); got != s.Bump {
			t.Errorf("step %d bump %s, want %s", i, got, s.Bump)
		}
		if s.Error != "" {
			refusedStep(t, o, i, s)
		} else {
			appliedStep(t, o, i, s)
		}
		if got := roundJSON(t, o.ToDict()); !reflect.DeepEqual(got, s.State) {
			t.Fatalf("step %d %v state\n got %v\nwant %v", i, s.Op, got, s.State)
		}
	}
}

// refusedStep replays a recorded op that was refused, and compares the error.
func refusedStep(t *testing.T, o *Ontology, i int, s traceStep) {
	t.Helper()
	_, err := o.Apply(cloneOp(s.Op), s.Author)
	oe, ok := errors.AsType[*OpError](err)
	if !ok || !strings.HasPrefix(err.Error(), s.Error) || oe.Code != s.Code {
		t.Fatalf("step %d %v: err %v, want %s", i, s.Op, err, s.Error)
	}
}

// appliedStep replays a recorded op that worked, and compares its inverse, its undo and the diff.
func appliedStep(t *testing.T, o *Ontology, i int, s traceStep) {
	t.Helper()
	before := o.Copy()
	inv, err := o.Apply(cloneOp(s.Op), s.Author)
	if err != nil {
		t.Fatalf("step %d %v: %v", i, s.Op, err)
	}
	if got := roundJSON(t, inv); !reflect.DeepEqual(got, roundJSON(t, s.Inverse)) {
		t.Errorf("step %d inverse\n got %v\nwant %v", i, got, s.Inverse)
	}
	again := o.Copy()
	if _, err := again.Apply(cloneOp(inv), "seed"); err != nil {
		t.Fatal(err)
	}
	if got := roundJSON(t, again.ToDict()); !reflect.DeepEqual(got, s.Undone) {
		t.Errorf("step %d undo\n got %v\nwant %v", i, got, s.Undone)
	}
	if got := roundJSON(t, Diff(before, o).JSON()); !reflect.DeepEqual(got, s.Diff) {
		t.Errorf("step %d diff\n got %v\nwant %v", i, got, s.Diff)
	}
}
