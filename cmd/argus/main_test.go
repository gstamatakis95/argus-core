// Tests of the argus command line.

package main

import (
	"bytes"
	"context"
	"testing"
)

// TestCommands checks version, help and an unknown command.
func TestCommands(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), []string{"version"}, &out); err != nil || out.String() != "dev\n" {
		t.Fatalf("version: %q %v", out.String(), err)
	}
	out.Reset()
	if err := run(context.Background(), []string{"nope"}, &out); err == nil || !bytes.Contains(out.Bytes(),
		[]byte("commands:")) {
		t.Fatalf("unknown command: %v", err)
	}
}
