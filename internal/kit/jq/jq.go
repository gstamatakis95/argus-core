// Package jq runs the part of the jq language that rules may use, and checks an expression before it is saved. The
// check knows what the input looks like, so a misspelt field, a comparison of a text with a number or a value that may
// be missing is found while somebody is still looking at it, and not on the day the rule should have fired.
//
// What is left out is what could run for long or read anything but its input: definitions, recursion, reduce, foreach,
// environment and file access. Every expression has a bound on the work it can ask for.
package jq

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/itchyny/gojq"
)

// maxLength is the longest expression accepted, in bytes.
const maxLength = 2000

// clock is the variable that `now` reads, so that running an expression again gives the same answer.
const clock = "$__now"

// Vars are the variables an expression may name, with what they hold.
type Vars map[string]*Type

// Expr is a checked expression, ready to run. It is safe for use by several goroutines.
type Expr struct {
	src  string
	out  *Type
	vars []string
	code *gojq.Code
	cost cost
}

// Source is the text of the expression.
func (e *Expr) Source() string {
	return e.src
}

// Type is what the expression gives.
func (e *Expr) Type() *Type {
	return e.out
}

// Unwrap returns the expression inside `${ }`, and false for a plain text.
func Unwrap(s string) (string, bool) {
	t := strings.TrimSpace(s)
	if !strings.HasPrefix(t, "${") || !strings.HasSuffix(t, "}") {
		return "", false
	}
	return strings.TrimSpace(t[2 : len(t)-1]), true
}

// Compile parses and checks an expression against the type of its input and of its variables.
func Compile(src string, in *Type, vars Vars) (*Expr, error) {
	if len(src) > maxLength {
		return nil, fmt.Errorf("an expression can be %d characters long at most", maxLength)
	}
	q, err := gojq.Parse(src)
	if err != nil {
		return nil, fmt.Errorf("this is not a valid jq expression: %w", err)
	}
	price, err := bounded(q)
	if err != nil {
		return nil, err
	}
	c := &checker{vars: vars}
	out, err := c.query(q, in)
	if err != nil {
		return nil, err
	}
	e := &Expr{src: src, out: out, vars: []string{clock}, cost: price}
	for name := range vars {
		e.vars = append(e.vars, name)
	}
	for _, put := range c.guards {
		put()
	}
	e.code, err = gojq.Compile(q, gojq.WithVariables(e.vars), gojq.WithEnvironLoader(func() []string { return nil }),
		gojq.WithFunction(meet, 1, 1, meeting), gojq.WithFunction(few, 0, 0, fewer))
	return e, err
}

// errNothing is returned when an expression gives no value, as `empty` or a select that finds nothing does.
var errNothing = errors.New("the expression gave no value")

// Run evaluates the expression on a JSON value. The time is what `now` gives.
func (e *Expr) Run(ctx context.Context, in any, vars map[string]any, now time.Time) (any, error) {
	vals := make([]any, len(e.vars))
	for i, name := range e.vars {
		vals[i] = vars[name]
	}
	vals[0] = float64(now.UnixMilli()) / 1000
	if err := e.affordable(in, vals); err != nil {
		return nil, err
	}
	for i, v := range vals {
		vals[i] = plain(v)
	}
	v, ok := e.code.RunWithContext(ctx, plain(in), vals...).Next()
	if !ok {
		return nil, errNothing
	}
	if err, bad := v.(error); bad {
		return nil, err
	}
	return v, Fits(v)
}

// True tells whether jq counts a value as true: everything but null and false.
func True(v any) bool {
	return v != nil && v != false
}

// plain turns the number and list types of Go into the ones the interpreter takes.
func plain(v any) any {
	switch x := v.(type) {
	case int64:
		return int(x)
	case int32:
		return int(x)
	case float32:
		return float64(x)
	case []string:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = s
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, y := range x {
			out[i] = plain(y)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, y := range x {
			out[k] = plain(y)
		}
		return out
	}
	return v
}
