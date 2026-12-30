// The process side: one HTTP server, speaking HTTP/1.1 and cleartext HTTP/2, that mounts every domain's handler,
// a health check and anything else (the REST gateway, the static UI) on one mux.

package rpc

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"time"

	"connectrpc.com/connect"

	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Mount builds a domain's handler with the shared interceptor. Pass the generated NewXxxServiceHandler.
type Mount func(opts ...connect.HandlerOption) (string, http.Handler)

// Server serves every mounted domain on one address.
type Server struct {
	Mux         *http.ServeMux
	Interceptor *Interceptor
}

// NewServer builds a server whose calls are checked by auth (Local when nil).
func NewServer(auth Authenticator) *Server {
	s := &Server{Mux: http.NewServeMux(), Interceptor: newInterceptor(auth)}
	s.Mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok\n"))
	})
	return s
}

// Authorize makes every call ask a before its handler runs (core allows all calls until this is set).
func (s *Server) Authorize(a access.Authorizer) {
	s.Interceptor.Authz = a
}

// MaxMessage is the largest message a call may send, 32 MB. A handler that takes whole files sets its own limit over
// it, with connect.WithReadMaxBytes after the options it is given.
const MaxMessage = 32 << 20

// Mount adds domain handlers to the mux.
func (s *Server) Mount(mounts ...Mount) {
	for _, m := range mounts {
		path, h := m(connect.WithInterceptors(s.Interceptor), connect.WithReadMaxBytes(MaxMessage),
			connect.WithRecover(broken))
		s.Mux.Handle(path, h)
	}
}

// broken answers a call whose handler panicked. What went wrong is in the log, not in the answer.
func broken(ctx context.Context, spec connect.Spec, _ http.Header, what any) error {
	slog.ErrorContext(ctx, "a call panicked", "call", spec.Procedure, "panic", what, "stack", string(debug.Stack()))
	return connect.NewError(connect.CodeInternal, errors.New("something went wrong here, see the log of the server"))
}

// Drain is how long open requests may take to end once a server stops.
const Drain = 8 * time.Second

// Serve listens on addr until ctx ends, then waits up to Drain for open requests.
func (s *Server) Serve(ctx context.Context, addr string) error {
	return ListenAndServe(ctx, addr, s.Mux)
}

// ServeListener serves on an open listener until ctx ends.
func (s *Server) ServeListener(ctx context.Context, ln net.Listener) error {
	return serveOn(ctx, ln, s.Mux)
}

// ListenAndServe serves any handler on addr, over HTTP/1.1 and cleartext HTTP/2, until ctx ends.
func ListenAndServe(ctx context.Context, addr string, h http.Handler) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return serveOn(ctx, ln, h)
}

// serveOn serves h on ln until ctx ends, then waits up to Drain for open requests.
func serveOn(ctx context.Context, ln net.Listener, h http.Handler) error {
	p := new(http.Protocols)
	p.SetHTTP1(true)
	p.SetUnencryptedHTTP2(true)
	srv := &http.Server{Handler: h, Protocols: p, ReadHeaderTimeout: 10 * time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	shut, cancel := context.WithTimeout(context.WithoutCancel(ctx), Drain)
	defer cancel()
	err := srv.Shutdown(shut)
	if e := <-done; !errors.Is(e, http.ErrServerClosed) && err == nil {
		err = e
	}
	return err
}

// HTTPClient returns a client that speaks cleartext HTTP/2 to other argus processes, as gRPC needs. It follows no
// redirect, so that what is asked goes to the address that was given and to no other.
func HTTPClient() *http.Client {
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	return telemetry.Client("argus", &http.Client{Transport: &http.Transport{Protocols: p},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }})
}

// ClientOptions are the options every domain client is built with: the scope travels as headers and gRPC is used
// on the wire.
func ClientOptions() []connect.ClientOption {
	return []connect.ClientOption{connect.WithGRPC(), connect.WithInterceptors(newInterceptor(nil))}
}
