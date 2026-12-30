// Tests of the client for typed addresses: the private network is out of reach unless it is allowed.

package outbound

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

// TestInside checks which addresses are refused.
func TestInside(t *testing.T) {
	for a, want := range map[string]bool{"127.0.0.1": true, "10.1.2.3": true, "192.168.0.1": true,
		"169.254.169.254": true,
		"100.64.0.1":      true, "::1": true, "fd00::1": true, "::ffff:10.0.0.1": true,
		"64:ff9b::a00:1": true, "2002:a00:1::1": true, "2001:0:1::1": true, "0.0.0.0": true,
		"8.8.8.8": false, "2606:4700::1111": false} {
		if got := inside(netip.MustParseAddr(a)); got != want {
			t.Errorf("%s: %v", a, got)
		}
	}
}

// TestClient calls a server on this machine, first without and then with leave to do so.
func TestClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Redirect(w, &http.Request{}, "http://elsewhere", http.StatusFound)
	}))
	defer srv.Close()
	res, err := Client("test", time.Second, false).Get(srv.URL)
	if err == nil {
		_ = res.Body.Close()
	}
	if !errors.Is(err, ErrInside) || !NotSent(err) {
		t.Fatalf("%v", err)
	}
	res, err = Client("test", time.Second, true).Get(srv.URL)
	if err != nil || res.StatusCode != http.StatusFound {
		t.Fatalf("%v %v", res, err)
	}
	_ = res.Body.Close()
}

// TestLongAnswer stops reading an answer that does not end.
func TestLongAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, 5<<20))
	}))
	defer srv.Close()
	res, err := Client("test", 5*time.Second, true).Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if b, err := io.ReadAll(res.Body); err == nil {
		t.Errorf("read %d bytes", len(b))
	}
}

// TestCheckURL checks what people may type.
func TestCheckURL(t *testing.T) {
	for u, ok := range map[string]bool{"https://example.com/x": true, "http://example.com": false, "example.com": false,
		"https://a:b@example.com": false, "ftp://example.com": false} {
		if err := CheckURL(u, false); (err == nil) != ok {
			t.Errorf("%s: %v", u, err)
		}
	}
}
