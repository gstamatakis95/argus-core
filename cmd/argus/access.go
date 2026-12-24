// The access subcommand: the first access token of an installation where people sign in, and a way back in for an owner
// who lost theirs.

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
)

// accessInit prints a new access token for the owner of the default workspace, who gets a name the first time.
func accessInit(ctx context.Context, args []string, out io.Writer) error {
	s, err := parse("access", args, nil)
	if err != nil {
		return err
	}
	verb, name, _ := strings.Cut(strings.Join(s.words, " "), " ")
	if verb != "init" {
		return errors.New("usage: argus access [flags] init [name]")
	}
	d, err := s.open(ctx)
	if err != nil {
		return err
	}
	defer d.Close()
	token, err := d.Access.FirstOwner(ctx, name)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "%s\n\nThis is shown once. Send it as \"Authorization: Bearer <token>\".\n", token)
	return err
}
