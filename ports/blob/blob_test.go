// Tests of the blob stores that need no server and of scoped keys.

package blob

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// TestStores runs the same checks on the file store and on the one in memory.
func TestStores(t *testing.T) {
	for name, url := range map[string]string{"file": "file://" + t.TempDir(), "memory": "memory://"} {
		t.Run(name, func(t *testing.T) { checkStore(t, url) })
	}
}

// checkStore writes, reads, lists and deletes blobs, and tries a key that escapes the root.
func checkStore(t *testing.T, url string) {
	t.Helper()
	ctx := context.Background()
	st, err := Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	key, err := Key(scope.Default, "uploads/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Put(ctx, key, strings.NewReader("hello"), "text/plain"); err != nil {
		t.Fatal(err)
	}
	r, info, err := st.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r)
	_ = r.Close()
	if string(b) != "hello" || info.Size != 5 || info.ContentType != "text/plain" {
		t.Fatalf("got %q %+v", b, info)
	}
	list, err := st.List(ctx, "default/")
	if err != nil || len(list) != 1 || list[0].Key != key {
		t.Fatalf("list %+v %v", list, err)
	}
	if err := st.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Stat(ctx, key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted blob: %v", err)
	}
	if _, err := st.Put(ctx, "../escape", strings.NewReader("x"), ""); err == nil {
		t.Fatal("a key escaped the root")
	}
}

// TestKey checks that names cannot leave their scope's prefix.
func TestKey(t *testing.T) {
	for _, bad := range []string{"", "/abs", "a/../../b", "a//b", `a\b`} {
		if _, err := Key(scope.Default, bad); err == nil {
			t.Errorf("name %q accepted", bad)
		}
	}
	k, _ := Key(scope.Scope{Tenant: "t", Namespace: "n"}, "x/y.pdf")
	if k != "t/n/x/y.pdf" {
		t.Fatalf("key %q", k)
	}
}
