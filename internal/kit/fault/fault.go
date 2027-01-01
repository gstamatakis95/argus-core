// Package fault holds what the domains answer when they do not do what they were asked: an error of a kind, whose
// message a person can read. The kind decides the code of an RPC (kit/rpc), the status of a route for files (rest) and
// whether an agent reads the message (kit/tool), so that no domain has to translate its errors.
package fault

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
)

// The kinds, for errors.Is.
var (
	// ErrNotFound is the kind of what does not exist, or that the caller may not know of.
	ErrNotFound = errors.New("not found")
	// ErrInvalid is the kind of a request that cannot be done as asked.
	ErrInvalid = errors.New("invalid")
	// ErrForbidden is the kind of what the caller has no right to.
	ErrForbidden = errors.New("forbidden")
	// ErrConflict is the kind of what cannot be done as things stand now.
	ErrConflict = errors.New("conflict")
	// ErrTooLarge is the kind of what takes more room or work than is allowed.
	ErrTooLarge = errors.New("too large")
	// ErrUnavailable is the kind of what does not answer at the moment.
	ErrUnavailable = errors.New("unavailable")
	// ErrTimeout is the kind of what was stopped because its time was over.
	ErrTimeout = errors.New("timed out")
)

// kinds are the kinds, in the order in which an error that has several is read.
var kinds = []error{ErrNotFound, ErrInvalid, ErrForbidden, ErrConflict, ErrTooLarge, ErrTimeout,
	ErrUnavailable}

// refusal is a message of a kind.
type refusal struct {
	kind  error
	msg   string
	cause error
}

// Error is the message.
func (r *refusal) Error() string { return r.msg }

// Unwrap is the kind, and the error it was made of.
func (r *refusal) Unwrap() []error {
	if r.cause == nil {
		return []error{r.kind}
	}
	return []error{r.kind, r.cause}
}

// Refused tells the telemetry that nothing broke, but for what did not answer or not in time (telemetry.OutcomeOf).
func (r *refusal) Refused() bool {
	return !errors.Is(r.kind, ErrUnavailable) && !errors.Is(r.kind, ErrTimeout)
}

// Of makes a refusal of a kind that a package adds to those here, an error of one of them itself.
func Of(kind error, format string, args ...any) error {
	return &refusal{kind: kind, msg: fmt.Sprintf(format, args...)}
}

// Missing says that there is nothing with an id.
func Missing(id string) error {
	return &refusal{kind: ErrNotFound, msg: "not found: " + basic.Quote(id)}
}

// NotFound says in words what does not exist.
func NotFound(format string, args ...any) error { return Of(ErrNotFound, format, args...) }

// Invalid says why a request cannot be done as asked.
func Invalid(format string, args ...any) error { return Of(ErrInvalid, format, args...) }

// Forbidden says what the caller has no right to.
func Forbidden(format string, args ...any) error { return Of(ErrForbidden, format, args...) }

// Conflict says what stands in the way.
func Conflict(format string, args ...any) error { return Of(ErrConflict, format, args...) }

// TooLarge says what is over which limit.
func TooLarge(format string, args ...any) error { return Of(ErrTooLarge, format, args...) }

// Unavailable says what does not answer.
func Unavailable(format string, args ...any) error { return Of(ErrUnavailable, format, args...) }

// Within gives work a time limit, none when it is 0. InTime then says in words that the time was over. Work inside of
// work that has a limit stops at whichever comes first.
func Within(ctx context.Context, limit time.Duration, what string) (context.Context, context.CancelFunc) {
	if limit <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeoutCause(ctx, limit, Of(ErrTimeout, "%s was stopped, because it took longer than %s. "+
		"Give it more time, or ask for less", what, basic.Spell(limit)))
}

// InTime is the error of work under a limit of Within: that the time was over when that is what stopped it, whatever
// the part that was cut off made of it, else the error itself.
func InTime(ctx context.Context, err error) error {
	kind := KindOf(err)
	if err != nil && (kind == nil || errors.Is(kind, ErrUnavailable)) && Late(ctx) {
		return context.Cause(ctx)
	}
	return err
}

// Late tells whether the time that Within gave is over.
func Late(ctx context.Context) bool { return errors.Is(context.Cause(ctx), ErrTimeout) }

// away is a service that does not answer. The log gets all of the error, and a caller only the words, since the rest
// names addresses.
type away struct {
	words string
	cause error
}

// Error is the words and the reason.
func (a *away) Error() string { return a.words + ": " + a.cause.Error() }

// Unwrap is the kind and the reason.
func (a *away) Unwrap() []error { return []error{ErrUnavailable, a.cause} }

// Away says in words what does not answer, for a caller, and why, for the log.
func Away(cause error, words string) error { return &away{words: words, cause: cause} }

// Says is the message of a refusal for a caller.
func Says(err error) string {
	if a, ok := errors.AsType[*away](err); ok {
		return a.words
	}
	return err.Error()
}

// As gives an error a kind and keeps its message. One that has a kind already, or that ends a call, stays as it is.
func As(kind, err error) error {
	if err == nil || KindOf(err) != nil || errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return &refusal{kind: kind, msg: err.Error(), cause: err}
}

// KindOf is the kind of an error, nil for one that is no refusal.
func KindOf(err error) error {
	for _, k := range kinds {
		if errors.Is(err, k) {
			return k
		}
	}
	return nil
}
