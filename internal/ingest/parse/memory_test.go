// Tests of the budget for a process with little memory, and of the turn that files with much in them take.

package parse

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestASmallBudgetRefusesSooner reads a page that the full budget takes with a smaller one.
func TestASmallBudgetRefusesSooner(t *testing.T) {
	page := []byte("<html><body>" + strings.Repeat("<p>a</p>", 200_000) + "</body></html>")
	if _, err := Bytes(context.Background(), "a.html", page, ""); err != nil {
		t.Fatalf("with the full budget: %v", err)
	}
	t.Setenv("ARGUS_READ_MEMORY_MB", "64")
	if _, err := Bytes(context.Background(), "a.html", page, ""); err == nil || err.Error() != tooParts {
		t.Fatalf("with 64 MB: %v, want %q", err, tooParts)
	}
	if len(heavy) != 0 {
		t.Fatal("the refused file kept its turn")
	}
}

// TestLargeFilesTakeTurns holds the turn: a file with much in it waits for it, and a small one does not.
func TestLargeFilesTakeTurns(t *testing.T) {
	page := func(n int) []byte { return []byte(strings.Repeat("<p>a</p>", n)) }
	heavy <- struct{}{}
	defer func() { <-heavy }()
	if _, err := Bytes(context.Background(), "a.html", page(100), ""); err != nil {
		t.Fatalf("a small file: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := Bytes(ctx, "a.html", page(800_000), ""); err == nil || ctx.Err() == nil {
		t.Fatalf("a large file did not wait: %v", err)
	}
}
