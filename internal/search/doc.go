// Projected documents and what both layers share to make them (ports/search, internal/kit/index), under the names this
// package uses.

package search

import (
	"strconv"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/search"
)

// Doc is one projected document (ports/search).
type Doc = port.Doc

// query is one ranking request against one kind (ports/search).
type query = port.Query

// ranked is what an index returns (ports/search).
type ranked = port.Ranked

// Index stores and ranks documents (ports/search).
type Index = port.Index

// When is a point or a period on each time axis (ports/search).
type When = port.When

// Embedder turns texts into unit vectors (internal/kit/index).
type Embedder = index.Embedder

// itoa formats an int.
func itoa(n int) string {
	return strconv.Itoa(n)
}

// Text writes a value of a row, and no value is an empty text.
func Text(v any) string {
	return index.Text(v)
}

// nullable maps the empty string to nil.
func nullable(s string) any {
	return index.Nullable(s)
}

// joinNonEmpty joins the non-empty strings.
func joinNonEmpty(xs []string, sep string) string {
	return index.Join(xs, sep)
}
