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
	"slices"
	"syscall"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// ErrInside is returned for an address inside the network of the process.
var ErrInside = errors.New("this address is inside the private network")

// ranges are refused besides the private ones: what carriers and clouds use inside their networks (RFC 6598), and the
// IPv6 addresses that stand for an IPv4 address (NAT64, 6to4 and Teredo), which could be a private one.
var ranges = []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("2001::/32")}

// maxAnswer is how much of an answer is read before it counts as an error.
const maxAnswer = 4 << 20

// limited stops reading an answer that does not end.
type limited struct{ next http.RoundTripper }

// RoundTrip sends the request and limits the answer.
func (l limited) RoundTrip(q *http.Request) (*http.Response, error) {
	res, err := l.next.RoundTrip(q)
	if err == nil {
		res.Body = http.MaxBytesReader(nil, res.Body, maxAnswer)
	}
	return res, err
}

// inside tells whether an address is not one of the public internet.
func inside(a netip.Addr) bool {
	a = a.Unmap()
	return !a.IsGlobalUnicast() || a.IsPrivate() ||
		slices.ContainsFunc(ranges, func(p netip.Prefix) bool { return p.Contains(a) })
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
// reaches addresses inside the network. peer names the other side in the telemetry, a fixed word.
func Client(peer string, timeout time.Duration, private bool) *http.Client {
	d := &net.Dialer{Timeout: 10 * time.Second}
	if !private {
		d.Control = guard
	}
	t := &http.Transport{DialContext: d.DialContext, TLSHandshakeTimeout: 10 * time.Second, MaxIdleConns: 20,
		IdleConnTimeout: 30 * time.Second, ForceAttemptHTTP2: true}
	if private {
		t.Proxy = http.ProxyFromEnvironment
	}
	stay := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return telemetry.Client(peer, &http.Client{Timeout: timeout, Transport: limited{t}, CheckRedirect: stay})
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
