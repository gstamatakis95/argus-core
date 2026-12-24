// The serve subcommand: every domain over one database, wired to each other, their Connect handlers, the
// REST API with the workbench UI, and the worker that reads dropped files, all in one process.

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-core/internal/core"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/server"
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
		slog.Warn("stopping while jobs still run, they are tried again later", "waited", wait.String())
	}
	return err
}

// runServer serves the domains and runs their worker beside them. It returns when both have stopped.
func runServer(ctx context.Context, d *core.Domains, s *setup) error {
	o, err := s.options(), error(nil)
	if o.Providers, err = server.Plugins(ctx, nil, s.SignIn.Plugins); err != nil {
		return err
	}
	srv := server.Of(d, o)
	slog.Info("argus serving", "addr", s.Addr, "version", version,
		"ui", "http://"+strings.TrimPrefix(s.Addr, "http://"))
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
