// The access subcommand: a way back in for whoever can open the database. It sets a password that was lost, or makes an
// access token for the owner of an installation where people sign in with a provider.

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/service"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
)

// errAccess is how the subcommand is used.
var errAccess = errors.New("usage: argus access [flags] password [username password] | init [name]")

// accessFor runs the verb of the subcommand.
func accessFor(ctx context.Context, args []string, out io.Writer) error {
	s, err := parse("access", args, nil)
	if err != nil {
		return err
	}
	if len(s.words) == 0 {
		return errAccess
	}
	verb, rest := s.words[0], s.words[1:]
	do := map[string]func(context.Context, *core.Domains, []string, io.Writer) error{
		"init": accessInit, "password": accessPassword}[verb]
	if do == nil {
		return errAccess
	}
	s.SearchURL = config.MemorySearch
	d, err := s.open(ctx)
	if err != nil {
		return err
	}
	defer d.Close()
	return do(ctx, d, rest, out)
}

// accessInit prints a new access token for the owner of the default workspace, who gets a name the first time.
func accessInit(ctx context.Context, d *core.Domains, words []string, out io.Writer) error {
	token, err := d.Access.FirstOwner(ctx, strings.Join(words, " "))
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "%s\n\nThis is shown once. Send it as \"Authorization: Bearer <token>\".\n", token)
	return err
}

// accessPassword sets the password of a username, and signs them out everywhere.
func accessPassword(ctx context.Context, d *core.Domains, words []string, out io.Writer) error {
	if len(words) == 0 {
		words = []string{service.StandardName, service.StandardPassword}
	}
	if len(words) != 2 {
		return errAccess
	}
	if err := d.Access.ResetPassword(ctx, words[0], words[1]); err != nil {
		return err
	}
	_, err := fmt.Fprintf(out, "%s signs in with the new password from now on.\n", words[0])
	return err
}
