// The serve subcommand: every domain over one database, wired to each other, their Connect handlers, the
// REST API with the workbench UI, and the worker that reads dropped files, all in one process.

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/service"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
	"github.com/gstamatakis95/argus-knowledge-base/server"
)

// serve runs every domain, the REST API and the worker on one address until ctx ends.
func serve(ctx context.Context, args []string) error {
	s, err := parse("serve", args, serving)
	if err != nil {
		return err
	}
	d, err := s.open(ctx)
	if err != nil {
		return err
	}
	defer d.Close()
	return runServer(ctx, d, s)
}

// drain is how long the process waits for running jobs once it serves no more. With rpc.Drain before it, which open
// requests get, a stop takes at most 23 seconds. That leaves a margin in the 30 that Kubernetes gives a process.
const drain = 15 * time.Second

// beside runs serve with work next to it until ctx ends or one of them fails, and stops both. It returns once work has
// ended, or after wait, so that what they share can be closed.
func beside(ctx context.Context, wait time.Duration, serve, work func(ctx context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		err := work(ctx)
		if err != nil && ctx.Err() != nil && errors.Is(err, context.Canceled) {
			err = nil
		}
		done <- err
		if err != nil {
			cancel()
		}
	}()
	err := serve(ctx)
	cancel()
	late := time.NewTimer(wait)
	defer late.Stop()
	select {
	case failed := <-done:
		return errors.Join(err, failed)
	case <-late.C:
		slog.WarnContext(ctx, "stopping while jobs still run, they are tried again later", "waited", wait.String())
	}
	return err
}

// runServer serves the domains and runs their worker beside them. It returns when both have stopped.
func runServer(ctx context.Context, d *core.Domains, s *setup) error {
	o, err := s.options(), error(nil)
	if o.Providers, err = server.Plugins(ctx, nil, s.SignIn.Plugins); err != nil {
		return err
	}
	o.Passwords = !s.SignIn.Open && len(o.Providers) == 0
	srv := server.Of(d, o)
	if err := welcome(ctx, srv, o, s.Addr); err != nil {
		return err
	}
	if err := s.greet(ctx, d); err != nil {
		return err
	}
	telemetry.AddGaugeSource(func() { count(ctx, srv) })
	return beside(ctx, drain, func(ctx context.Context) error {
		if err := srv.Serve(ctx, s.Addr); !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}, func(ctx context.Context) error {
		if err := srv.Work(ctx); err != nil {
			return fmt.Errorf("the worker stopped: %w", err)
		}
		return nil
	})
}

// count reports what the knowledge base holds while the program runs.
func count(ctx context.Context, srv *server.Server) {
	if ctx.Err() != nil {
		return
	}
	if err := srv.Gauges(ctx); err != nil && ctx.Err() == nil {
		slog.ErrorContext(ctx, "could not count the knowledge base", "err", err)
	}
}

// welcome says in the log where Argus is and how to get in, and warns when that is too easy for an address that other
// machines reach.
func welcome(ctx context.Context, srv *server.Server, o server.Options, addr string) error {
	ui := "http://" + strings.TrimPrefix(addr, "http://")
	slog.InfoContext(ctx, "argus serving", "addr", addr, "version", version, "ui", ui)
	if !o.Passwords {
		if len(o.Providers) == 0 && o.Token == "" && !local(addr) {
			slog.WarnContext(ctx,
				"nobody signs in here (sign_in.open): whoever reaches this address may do everything", "ui", ui)
		}
		return nil
	}
	standard, err := srv.FirstAdmin(ctx)
	if err != nil || !standard {
		return err
	}
	slog.InfoContext(ctx, "sign in as admin with the password admin", "ui", ui)
	if !local(addr) {
		slog.WarnContext(ctx,
			"the password of admin is still admin: change it before anybody else can reach this address", "ui", ui)
	}
	return nil
}

// greet loads the sample beside an installation that nobody used yet, for whoever comes first. Someone who signs in
// with a provider gets it then, by their own name.
func (s *setup) greet(ctx context.Context, d *core.Domains) error {
	if s.NoSample || len(s.SignIn.Plugins) > 0 {
		return nil
	}
	first := "reviewer"
	if !s.SignIn.Open {
		first = service.StandardName
	}
	_, err := d.Welcome(ctx, scope.DefaultTenant, first)
	return err
}

// local tells whether only this machine reaches an address.
func local(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

// stdio serves the agent tools over MCP on standard input and output, in the scope that its flags name.
func stdio(ctx context.Context, args []string) error {
	var tenant, namespace string
	s, err := parse("mcp", args, func(fs *flag.FlagSet, _ *setup) {
		fs.StringVar(&tenant, "tenant", "", "the tenant to work in (default)")
		fs.StringVar(&namespace, "namespace", "", "the namespace to work in (default)")
	})
	if err != nil {
		return err
	}
	sc, err := scope.New(tenant, namespace)
	if err != nil {
		return err
	}
	d, err := s.open(ctx)
	if err != nil {
		return err
	}
	defer d.Close()
	return server.Of(d, s.options()).Stdio(ctx, sc)
}
