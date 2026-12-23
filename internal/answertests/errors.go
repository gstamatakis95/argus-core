// The errors of the domain, which the handler maps to Connect codes.

package answertests

import (
	"errors"
	"fmt"

	"connectrpc.com/connect"
)

var (
	// errNotFound is returned for something that does not exist, or that the caller may not know of.
	errNotFound = errors.New("not found")
	// ErrInvalid is returned for a request that cannot be done as asked.
	ErrInvalid = errors.New("invalid")
	// errForbidden is returned when the caller may not test a namespace.
	errForbidden = errors.New("forbidden")
)

// refused is an error of a kind whose message a person can read.
type refused struct {
	kind error
	msg  string
}

// Error is the message.
func (r *refused) Error() string { return r.msg }

// Unwrap is the kind.
func (r *refused) Unwrap() error { return r.kind }

// refuse makes a refusal.
func refuse(kind error, format string, args ...any) error {
	return &refused{kind, fmt.Sprintf(format, args...)}
}

// coded gives an error its RPC code.
func coded(err error) error {
	for kind, code := range map[error]connect.Code{errNotFound: connect.CodeNotFound,
		ErrInvalid: connect.CodeInvalidArgument, errForbidden: connect.CodePermissionDenied} {
		if errors.Is(err, kind) {
			return connect.NewError(code, err)
		}
	}
	return err
}
