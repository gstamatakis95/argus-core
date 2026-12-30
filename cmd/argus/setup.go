// What every command starts from: its flags, argus.yaml and the secrets of the environment, read once.

package main

import (
	"cmp"
	"context"
	"flag"
	"os"

	"github.com/gstamatakis95/argus-knowledge-base/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry/otlp"
	"github.com/gstamatakis95/argus-knowledge-base/server"
)

// setup is what one run works with.
type setup struct {
	config.Config
	config.Secrets
	words  []string
	static string
}

// parse reads the flags of a command, then the file and the environment, and switches telemetry on.
func parse(name string, args []string, extra func(*flag.FlagSet, *setup)) (*setup, error) {
	fs, s := flag.NewFlagSet(name, flag.ContinueOnError), &setup{}
	file := fs.String("config", "", "read this file instead of "+config.File)
	var set []string
	fs.Func("set", "set one value of the file, as path=value (repeatable)", func(v string) error {
		set = append(set, v)
		return nil
	})
	if extra != nil {
		extra(fs, s)
	}
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	s.words = fs.Args()
	addr := s.Addr
	var err error
	if s.Config, s.Secrets, err = config.Load(*file, set); err != nil {
		return nil, err
	}
	if s.DatabaseURL == "" {
		return nil, db.ErrNoURL
	}
	s.Addr = cmp.Or(addr, s.Addr, "127.0.0.1:8080")
	otlp.Register(otlp.Options{Version: version, URL: s.OTLP.URL, Headers: s.OTLP.Headers,
		SkipLog: s.OTLP.SkipLog})
	telemetry.Configure(s.Telemetry)
	return s, nil
}

// serving declares the flags of the commands that serve.
func serving(fs *flag.FlagSet, s *setup) {
	fs.StringVar(&s.Addr, "addr", "", "address to listen on (127.0.0.1:8080)")
	fs.StringVar(&s.static, "static", "", "serve the workbench files from this folder instead of the embedded copy")
}

// open opens every domain.
func (s *setup) open(ctx context.Context) (*core.Domains, error) {
	return core.Open(ctx, core.Options{URL: s.DatabaseURL, Version: version, Config: s.Config})
}

// options are the server options.
func (s *setup) options() server.Options {
	o := server.Options{DatabaseURL: s.DatabaseURL, Config: s.Config, Version: version, Token: s.APIToken,
		Guides: []server.Guides{{Repository: "argus-knowledge-base", Files: docs.Files}}}
	if s.static != "" {
		o.Static = os.DirFS(s.static)
	}
	return o
}
