// The serve subcommand: every domain over ARGUS_DATABASE_URL, wired to each other, their Connect handlers, the
// REST gateway with the workbench UI, and the worker that reads dropped files, all in one process.

package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-core/internal/gateway"
	"github.com/gstamatakis95/argus-core/internal/kit/config"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/server"
)

// serveFlags are the flags of serve and demo.
type serveFlags struct {
	addr   string
	static string
}

// parseServe reads the serve flags.
func parseServe(name string, args []string, extra func(*flag.FlagSet)) (*serveFlags, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	f := &serveFlags{}
	fs.StringVar(&f.addr, "addr", config.Get("ADDR", "127.0.0.1:8080"), "address to listen on (ARGUS_ADDR)")
	fs.StringVar(&f.static, "static", config.Get("STATIC_DIR", ""),
		"serve the workbench files from this folder instead of the embedded copy (ARGUS_STATIC_DIR)")
	if extra != nil {
		extra(fs)
	}
	return f, fs.Parse(args)
}

// serve runs every domain, the gateway and the worker on one address until ctx ends.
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
func openDomains(ctx context.Context) (*gateway.Domains, error) {
	u, err := databaseURL()
	if err != nil {
		return nil, err
	}
	return gateway.Open(ctx, gateway.Options{URL: u, SettingsTTL: config.Duration("SETTINGS_TTL", 5*time.Second)})
}

// options are the server options of this process.
func options(staticDir string) (server.Options, error) {
	u, err := databaseURL()
	if err != nil {
		return server.Options{}, err
	}
	o := server.Options{DatabaseURL: u, Version: version, Token: config.Get("API_TOKEN", ""), Evals: true}
	if staticDir != "" {
		o.Static = os.DirFS(staticDir)
	}
	return o, nil
}

// runServer serves the domains and runs the upload worker beside them.
func runServer(ctx context.Context, d *gateway.Domains, f *serveFlags) error {
	o, err := options(f.static)
	if err != nil {
		return err
	}
	srv := server.Of(d, o)
	go func() {
		if err := srv.Work(ctx); err != nil && !errors.Is(err, context.Canceled) {
			slog.Error("upload worker stopped", "err", err)
		}
	}()
	slog.Info("argus serving", "addr", f.addr, "version", version,
		"ui", "http://"+strings.TrimPrefix(f.addr, "http://"))
	err = srv.Serve(ctx, f.addr)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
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
