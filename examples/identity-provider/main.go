// Command identity-provider is an example of an identity provider of your own, in one type with two methods. It is for
// an Argus behind a proxy that signs people in, such as oauth2-proxy or the one of a cloud, and passes on who they are
// in headers. It runs Argus with the provider built in, or serves the provider as a plug-in for an Argus that runs
// already.
package main

import (
	"cmp"
	"context"
	"crypto/subtle"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/ports/identity"
	"github.com/gstamatakis95/argus-knowledge-base/server"
)

// proxy knows people by the headers of a proxy in front of Argus. The proxy proves that it is the one with a secret
// that it adds to every request, because anybody who reaches Argus another way can send the other headers too.
type proxy struct{ secret string }

// Name is what logins are kept under.
func (p proxy) Name() string { return "proxy" }

// Identify reads who the proxy says it is.
func (p proxy) Identify(_ context.Context, h http.Header) (identity.Login, error) {
	user, secret := h.Get("X-Forwarded-User"), h.Get("X-Proxy-Secret")
	if user == "" && secret == "" {
		return identity.Login{}, identity.ErrNotMine
	}
	if subtle.ConstantTimeCompare([]byte(secret), []byte(p.secret)) != 1 {
		return identity.Login{}, fmt.Errorf("%w: this did not come through the proxy", identity.ErrRefused)
	}
	if user == "" {
		return identity.Login{}, identity.ErrNotMine
	}
	email := h.Get("X-Forwarded-Email")
	return identity.Login{Subject: user, Email: email, EmailVerified: email != "",
		Name: cmp.Or(h.Get("X-Forwarded-Preferred-Username"), user), Groups: groups(h)}, nil
}

// groups are those the proxy names, or nil when it does not say.
func groups(h http.Header) []string {
	if len(h.Values("X-Forwarded-Groups")) == 0 {
		return nil
	}
	return strings.FieldsFunc(h.Get("X-Forwarded-Groups"), func(r rune) bool { return r == ',' || r == ' ' })
}

// main runs what the flags ask for until it is told to stop.
func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "address to serve on")
	plugin := flag.Bool("plugin", false, "serve only the provider, for the sign_in.plugins of another argus")
	secret := flag.String("secret-file", "", "file with what the proxy sends as X-Proxy-Secret")
	owner := flag.String("owner", "", "e-mail address of the first owner")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *addr, *owner, *secret, *plugin); err != nil {
		slog.Error("stopped", "err", err)
		stop()
		os.Exit(1)
	}
}

// run serves Argus with the provider, or only the provider.
func run(ctx context.Context, addr, owner, file string, plugin bool) error {
	secret, err := server.Credential(file, "-secret-file")
	if err != nil {
		return err
	}
	if secret == "" {
		return errors.New("name a file with -secret-file, which holds what the proxy sends as X-Proxy-Secret")
	}
	p := proxy{secret: secret}
	if plugin {
		return servePlugin(ctx, addr, p)
	}
	s, err := server.Open(ctx, server.Options{DatabaseURL: cmp.Or(os.Getenv("ARGUS_DATABASE_URL"), "memory://"),
		Providers: []identity.Provider{p},
		Config:    server.Config{SignIn: server.SignIn{Owners: []string{owner}}}})
	if err != nil {
		return err
	}
	defer s.Close()
	slog.InfoContext(ctx, "argus serving", "addr", addr)
	return s.Serve(ctx, addr)
}

// servePlugin serves the provider by itself.
func servePlugin(ctx context.Context, addr string, p identity.Provider) error {
	mux := http.NewServeMux()
	mux.Handle(identity.Handler(p))
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	context.AfterFunc(ctx, func() { _ = srv.Close() })
	slog.InfoContext(ctx, "identity plug-in serving", "addr", addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
