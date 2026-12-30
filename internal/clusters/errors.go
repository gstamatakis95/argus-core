// The errors of the domain, which the handler maps to Connect codes.

package clusters

import (
	"errors"
	"fmt"

	"connectrpc.com/connect"
)

var (
	// errNotFound is returned for something that does not exist.
	errNotFound = errors.New("not found")
	// ErrInvalid is returned for a request that cannot be done as asked.
	ErrInvalid = errors.New("invalid")
	// errDenied is returned for a call that spends what the caller has no right to spend.
	errDenied = errors.New("denied")
	// errModel is returned when the language model that somebody asked for does not answer.
	errModel = errors.New("no answer")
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

// Refused is a refusal of the graph, whose message a person can read.
func Refused(msg string) error { return refuse(ErrInvalid, "%s", msg) }

// coded gives an error its RPC code.
func coded(err error) error {
	for kind, code := range map[error]connect.Code{errNotFound: connect.CodeNotFound,
		ErrInvalid: connect.CodeInvalidArgument, errDenied: connect.CodePermissionDenied,
		errModel: connect.CodeUnavailable} {
		if errors.Is(err, kind) {
			return connect.NewError(code, err)
		}
	}
	return err
}
