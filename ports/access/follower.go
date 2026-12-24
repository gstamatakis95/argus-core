// The port for a copy of the grants somewhere else, such as a service that decides about rights.

package access

import "context"

// Follower keeps a copy of every grant. It gets the changes of each grant in order, a failed one again later, and one
// that is out of date by then not at all. A change can arrive twice.
type Follower interface {
	// Put stores a grant as it is now and returns the follower's own id of it. Existing is the id it returned before,
	// or "".
	Put(ctx context.Context, tenant string, g Grant, existing string) (id string, err error)
	// Delete drops a grant by the follower's own id. One that is gone already is no error.
	Delete(ctx context.Context, id string) error
}
