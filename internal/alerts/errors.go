// The errors of the alerts domain, which the handler maps to Connect codes (404, 400 and 403 in the REST routes).

package alerts

import (
	"errors"
	"fmt"
)

var (
	// ErrNotFound is returned for a watch, alert or target that does not exist, or is someone else's.
	ErrNotFound = errors.New("not found")
	// ErrInvalid is returned for a request that cannot be done as asked.
	ErrInvalid = errors.New("invalid")
	// ErrForbidden is returned when the caller may not do what they ask.
	ErrForbidden = errors.New("forbidden")
)

// notFound wraps ErrNotFound with what was looked for.
func notFound(id string) error {
	return fmt.Errorf("%w: %s", ErrNotFound, id)
}

// invalid wraps ErrInvalid with a message.
func invalid(format string, a ...any) error {
	return &domainErr{kind: ErrInvalid, msg: fmt.Sprintf(format, a...)}
}

// forbidden wraps ErrForbidden with a message.
func forbidden(msg string) error {
	return &domainErr{kind: ErrForbidden, msg: msg}
}

// domainErr is an error whose message is the one shown, of a kind.
type domainErr struct {
	kind error
	msg  string
}

// Error is the message.
func (e *domainErr) Error() string {
	return e.msg
}

// Unwrap is the kind.
func (e *domainErr) Unwrap() error {
	return e.kind
}
