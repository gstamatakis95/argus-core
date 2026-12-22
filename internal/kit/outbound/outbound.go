// Package outbound makes the HTTP client for addresses that people type in. It refuses addresses inside the network
// the process runs in, so nobody reaches an internal service through it. The check is on the address a name resolves
// to, right before connecting, so a name that changes its answer does not get around it.
package outbound

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"syscall"
	"time"
)

// ErrInside is returned for an address inside the network of the process.
var ErrInside = errors.New("this address is inside the private network")

// shared is the address range that carriers and clouds use inside their networks (RFC 6598).
var shared = netip.MustParsePrefix("100.64.0.0/10")

// inside tells whether an address is not one of the public internet.
func inside(a netip.Addr) bool {
	a = a.Unmap()
	return !a.IsGlobalUnicast() || a.IsPrivate() || shared.Contains(a)
}

// guard refuses to connect to an address inside the network.
func guard(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	if inside(ap.Addr()) {
		return fmt.Errorf("%w: %s", ErrInside, ap.Addr())
	}
	return nil
}

// Client makes a client that waits up to timeout for a whole answer and follows no redirects. With private it also
// reaches addresses inside the network.
func Client(timeout time.Duration, private bool) *http.Client {
	d := &net.Dialer{Timeout: 10 * time.Second}
	if !private {
		d.Control = guard
	}
	t := &http.Transport{DialContext: d.DialContext, TLSHandshakeTimeout: 10 * time.Second, MaxIdleConns: 20,
		IdleConnTimeout: 30 * time.Second, ForceAttemptHTTP2: true}
	if private {
		t.Proxy = http.ProxyFromEnvironment
	}
	return &http.Client{Timeout: timeout, Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

// CheckURL tells why an address cannot be used. Without private it has to be https.
func CheckURL(raw string, private bool) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http":
		return errors.New("write the whole address, such as https://example.com/path")
	case u.User != nil:
		return errors.New("the address must not hold a password, give it as the secret")
	case u.Scheme == "http" && !private:
		return errors.New("the address must start with https://")
	}
	return nil
}

// NotSent tells whether a request failed before anything was sent.
func NotSent(err error) bool {
	var op *net.OpError
	return errors.Is(err, ErrInside) || errors.As(err, &op) && op.Op == "dial"
}
