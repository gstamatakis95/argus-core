// Tests of contests: which contenders a command line names, and what the report says about them.

package main

import (
	"bytes"
	"context"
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
