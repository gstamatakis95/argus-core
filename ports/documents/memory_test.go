// The in-memory stores, the full one and the one that does the least, against the contract.

package documents_test

import (
	"context"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents/documentstest"
)

// TestMemory runs the contract.
func TestMemory(t *testing.T) {
	for name, caps := range map[string]documents.Capabilities{
		"full":  {Revisions: true, Offsets: true, Feed: true},
		"least": {},
	} {
		t.Run(name, func(t *testing.T) {
			documentstest.Run(t, func(*testing.T) documentstest.Harness {
				m := documents.NewMemoryWith(caps)
				return documentstest.Harness{Store: m,
					Put: func(_ context.Context, s documents.Scope, ref, title, date, body string) (string, error) {
						return m.Put(s, documents.Input{SourceRef: ref, SourceType: "page", Title: title, Date: date,
							Body: body}), nil
					},
					Delete: func(_ context.Context, s documents.Scope, id string, purge bool) error {
						return m.Delete(s, id, purge)
					}}
			})
		})
	}
}
