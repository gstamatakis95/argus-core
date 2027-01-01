// Tests of the kinds: they survive wrapping, the first one an error got stays, and what ends a call is no refusal.

package fault

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// TestKinds makes one refusal of each kind.
func TestKinds(t *testing.T) {
	for _, c := range []struct {
		err, kind error
		msg       string
	}{
		{Missing("ent_1"), ErrNotFound, "not found: 'ent_1'"},
		{NotFound("no %s", "tree"), ErrNotFound, "no tree"},
		{Invalid("%d is odd", 3), ErrInvalid, "3 is odd"},
		{Forbidden("not yours"), ErrForbidden, "not yours"},
		{Conflict("taken"), ErrConflict, "taken"},
		{TooLarge("over 1 MB"), ErrTooLarge, "over 1 MB"},
		{Unavailable("no answer"), ErrUnavailable, "no answer"},
	} {
		if !errors.Is(KindOf(fmt.Errorf("while asking: %w", c.err)), c.kind) || c.err.Error() != c.msg {
			t.Errorf("%v is %v", c.err, KindOf(c.err))
		}
	}
}

// TestAs gives kinds to errors that have none.
func TestAs(t *testing.T) {
	plain := errors.New("odd")
	got := As(ErrInvalid, plain)
	if !errors.Is(KindOf(got), ErrInvalid) || !errors.Is(got, plain) || got.Error() != "odd" {
		t.Errorf("%v", got)
	}
	if got := As(ErrInvalid, Missing("x")); !errors.Is(KindOf(got), ErrNotFound) {
		t.Errorf("the kind changed: %v", got)
	}
	for _, err := range []error{nil, context.Canceled, context.DeadlineExceeded} {
		if got := As(ErrInvalid, err); !errors.Is(got, err) || KindOf(got) != nil {
			t.Errorf("%v became %v", err, got)
		}
	}
	if KindOf(plain) != nil {
		t.Error("a plain error has a kind")
	}
}

// TestRefusalsAreNoFailures checks how telemetry counts errors.
func TestRefusalsAreNoFailures(t *testing.T) {
	for want, err := range map[string]error{"refused": fmt.Errorf("x: %w", Missing("a")), "ok": nil,
		"failed": Of(ErrTimeout, "no answer in time"), "stopped": context.Canceled} {
		if got := telemetry.OutcomeOf(err); got != want {
			t.Errorf("%v is %s, want %s", err, got, want)
		}
	}
}

// TestInTime tells an end of the time from any other error, also when the limit is of the work around it.
func TestInTime(t *testing.T) {
	outer, stop := Within(t.Context(), time.Millisecond, "The question")
	defer stop()
	ctx, stopInner := Within(outer, time.Hour, "The search")
	defer stopInner()
	bad, odd := Invalid("no such day"), errors.New("odd")
	if Late(ctx) || !errors.Is(InTime(ctx, odd), odd) {
		t.Error("late before its time")
	}
	<-ctx.Done()
	for _, err := range []error{ctx.Err(), odd, Away(ctx.Err(), "nobody there")} {
		got := InTime(ctx, err)
		if !errors.Is(got, ErrTimeout) || Says(got) != "The question was stopped, because it took longer than "+
			"1 milliseconds. Give it more time, or ask for less" {
			t.Errorf("%v became %v", err, got)
		}
	}
	if !errors.Is(InTime(ctx, bad), ErrInvalid) || InTime(ctx, nil) != nil {
		t.Error("a refusal or no error became the end of the time")
	}
	free, leave := Within(t.Context(), 0, "x")
	leave()
	if Late(free) || !errors.Is(InTime(free, free.Err()), context.Canceled) {
		t.Error("a caller who left counts as late")
	}
}
