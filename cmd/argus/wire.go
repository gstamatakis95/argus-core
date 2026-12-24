// The serve subcommand: every domain over ARGUS_DATABASE_URL, wired to each other, their Connect handlers, the
// REST API with the workbench UI, and the worker that reads dropped files, all in one process.

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-core/docs"
	"github.com/gstamatakis95/argus-core/internal/core"
	"github.com/gstamatakis95/argus-core/internal/kit/config"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/server"
)

// serveFlags are the flags of serve and demo.
type serveFlags struct {
	addr   string
	static string
	signIn words
	owners words
	trust  words
	public string
}

// words is a flag that can be given more than once.
type words []string

// String is what the flag holds.
func (w *words) String() string { return strings.Join(*w, " ") }

// Set adds a value.
func (w *words) Set(v string) error {
	*w = append(*w, v)
	return nil
}

// parseServe reads the serve flags.
func parseServe(name string, args []string, extra func(*flag.FlagSet)) (*serveFlags, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	f := &serveFlags{}
	fs.StringVar(&f.addr, "addr", config.Get("ADDR", "127.0.0.1:8080"), "address to listen on (ARGUS_ADDR)")
	fs.StringVar(&f.static, "static", config.Get("STATIC_DIR", ""),
		"serve the workbench files from this folder instead of the embedded copy (ARGUS_STATIC_DIR)")
	fs.Var(&f.signIn, "sign-in", "address of an identity provider that signs people in (can be repeated)")
	fs.Var(&f.owners, "owner",
		"who owns the first workspace once they sign in: an e-mail address, @example.org or * (can be repeated)")
	fs.Var(&f.trust, "trust-email",
		"name of a provider whose checked addresses say who somebody is that Argus knows already (can be repeated)")
	fs.StringVar(&f.public, "public-url", "", "where people open Argus, behind a proxy that changes the host")
	if extra != nil {
		extra(fs)
	}
	return f, fs.Parse(args)
}

// serve runs every domain, the REST API and the worker on one address until ctx ends.
func serve(ctx context.Context, args []string) error {
	f, err := parseServe("serve", args, nil)
	if err != nil {
		return err
	}
	d, err := openDomains(ctx)
	if err != nil {
		return err
	}
	defer d.Close()
	return runServer(ctx, d, f)
}

// openDomains opens every domain over ARGUS_DATABASE_URL.
func openDomains(ctx context.Context) (*core.Domains, error) {
	u, err := databaseURL()
	if err != nil {
		return nil, err
	}
	return core.Open(ctx, core.Options{URL: u, SettingsTTL: config.Duration("SETTINGS_TTL", 5*time.Second)})
}

// options are the server options of this process.
func options(staticDir string) (server.Options, error) {
	u, err := databaseURL()
	if err != nil {
		return server.Options{}, err
	}
	o := server.Options{DatabaseURL: u, Version: version, Token: config.Get("API_TOKEN", ""),
		Guides: []server.Guides{{Repository: "argus-core", Files: docs.Files}}}
	if staticDir != "" {
		o.Static = os.DirFS(staticDir)
	}
	return o, nil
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
func runServer(ctx context.Context, d *core.Domains, f *serveFlags) error {
	o, err := options(f.static)
	if err != nil {
		return err
	}
	if o.Providers, err = server.Plugins(ctx, nil, f.signIn); err != nil {
		return err
	}
	o.Owners, o.TrustEmail, o.PublicURL = f.owners, f.trust, f.public
	srv := server.Of(d, o)
	slog.Info("argus serving", "addr", f.addr, "version", version,
		"ui", "http://"+strings.TrimPrefix(f.addr, "http://"))
	return beside(ctx, drain, func(ctx context.Context) error {
		if err := srv.Serve(ctx, f.addr); !errors.Is(err, http.ErrServerClosed) {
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

// stdio serves the agent tools over MCP on standard input and output, in the scope ARGUS_TENANT and
// ARGUS_NAMESPACE name.
func stdio(ctx context.Context) error {
	sc, err := scope.FromEnv()
	if err != nil {
		return err
	}
	o, err := options("")
	if err != nil {
		return err
	}
	d, err := openDomains(ctx)
	if err != nil {
		return err
	}
	defer d.Close()
	return server.Of(d, o).Stdio(ctx, sc)
}
