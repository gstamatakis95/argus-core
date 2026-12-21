// The errors the domain returns.

package extraction

import "errors"

// ErrNotFound is returned for a document or run that does not exist.
var ErrNotFound = errors.New("not found")

// ErrNoOntology is returned when population runs before any class was accepted.
var ErrNoOntology = errors.New("no accepted ontology version yet: accept a discovery change set first (cold start)")
