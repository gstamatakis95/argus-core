// Helpers for tests of streams that break off.

package adaptertest

import (
	"errors"
	"testing"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// NoAnswer takes the events of a stream that breaks off and fails the test when one is a final answer.
func NoAnswer(t *testing.T) func(*gatewayv1.StreamEvent) error {
	t.Helper()
	return func(ev *gatewayv1.StreamEvent) error {
		if ev.GetDone() != nil {
			t.Errorf("a broken stream gave an answer: %v", ev.GetDone())
		}
		return nil
	}
}

// Used returns the usage on the error of a broken stream, nil when there is none.
func Used(err error) *gatewayv1.Usage {
	var broken *llmgateway.BrokenStream
	if !errors.As(err, &broken) {
		return nil
	}
	return broken.Usage
}
