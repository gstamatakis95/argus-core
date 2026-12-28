// Which adapter a database URL names.

package store

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
)

// Schema is the database schema that holds the access domain.
const Schema = "access"

// Opener opens the store of the database a URL names.
type Opener func(ctx context.Context, url string) (Store, error)

var (
	openersMu sync.RWMutex
	openers   = map[string]Opener{}
)

// Register makes an adapter answer a URL scheme. Adapters call it when they are imported.
func Register(scheme string, o Opener) {
	openersMu.Lock()
	defer openersMu.Unlock()
	openers[scheme] = o
}

// Open opens the store with the adapter the URL's scheme names, and brings it to the current layout.
func Open(ctx context.Context, url string) (Store, error) {
	if url == "" {
		return nil, db.ErrNoURL
	}
	scheme, _, _ := strings.Cut(url, ":")
	openersMu.RLock()
	o := openers[scheme]
	openersMu.RUnlock()
	if o == nil {
		return nil, fmt.Errorf("no access store for %s://", scheme)
	}
	st, err := o(ctx, url)
	if err != nil {
		return nil, err
	}
	if err := st.Migrate(ctx); err != nil {
		st.Close()
		return nil, err
	}
	return st, nil
}
