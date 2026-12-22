// Projected documents and what both layers share to make them (ports/search, internal/kit/index), under the names this
// package uses.

package search

import (
	"regexp"
	"strconv"

	"github.com/gstamatakis95/argus-core/internal/kit/index"
	port "github.com/gstamatakis95/argus-core/ports/search"
)

// Doc is one projected document (ports/search).
type Doc = port.Doc

// Query is one ranking request against one kind (ports/search).
type Query = port.Query

// Ranked is what an index returns (ports/search).
type Ranked = port.Ranked

// Index stores and ranks documents (ports/search).
type Index = port.Index

// When is a point or a period on each time axis (ports/search).
type When = port.When

// Embedder turns texts into unit vectors (internal/kit/index).
type Embedder = index.Embedder

// wordRe finds the words of a question.
var wordRe = regexp.MustCompile(`[a-z0-9]+`)

// itoa formats an int.
func itoa(n int) string {
	return strconv.Itoa(n)
}

// PyStr writes a value the way Python's str() does for the JSON values a row holds, and nil is empty.
func PyStr(v any) string {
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
