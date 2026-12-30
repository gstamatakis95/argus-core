// Projected documents and what both layers share to make them (ports/search, internal/kit/index), under the names this
// package uses.

package search

import (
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
