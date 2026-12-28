// Package mem is the in-memory adapter of kit/db: a database with no server, for tests, benchmarks and trying Argus
// out. The URL memory:// names one database per process and memory://name another, so several schemas opened with
// one URL belong together as they do in Postgres. Nothing is written to disk.
//
// A transaction takes the database's write lock at its first write and holds it until it ends, so transactions
// that write run one after another and a reader never sees half of one. A transaction that fails is undone.
package mem

import (
	"context"
	"io/fs"
	"strings"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// server is one in-memory database: the schemas opened under one URL.
type server struct {
	mu      sync.RWMutex
	schemas sync.Map
}

var servers sync.Map

// init answers the memory:// scheme.
func init() {
	db.Register("memory", func(_ context.Context, url, schema string) (db.DB, error) { return Open(url, schema), nil })
}

// Open opens a schema of the database a memory:// URL names.
func Open(url, schema string) *DB {
	name := strings.TrimPrefix(strings.TrimPrefix(url, "memory:"), "//")
	name, _, _ = strings.Cut(name, "?")
	s, _ := servers.LoadOrStore(name, &server{})
	srv := s.(*server)
	d, _ := srv.schemas.LoadOrStore(schema, &DB{srv: srv, name: schema, tables: map[string]*table{}})
	return d.(*DB)
}

// DB is one schema.
type DB struct {
	srv    *server
	name   string
	tabMu  sync.RWMutex
	tables map[string]*table
}

var _ db.DB = (*DB)(nil)

// Engine is memory.
func (d *DB) Engine() string {
	return "memory"
}

// Schema names the schema.
func (d *DB) Schema() string {
	return d.name
}

// Migrate does nothing: a table exists as soon as it is written, as its db.Table describes it.
func (d *DB) Migrate(context.Context, ...fs.FS) error {
	return nil
}

// Ping always succeeds.
func (d *DB) Ping(context.Context) error {
	return nil
}

// Close does nothing: the rows stay until Drop or the end of the process.
func (d *DB) Close() {}

// Drop forgets the schema.
func (d *DB) Drop(context.Context) error {
	d.srv.schemas.Delete(d.name)
	return nil
}

// Explain describes a query in words, since there is no statement behind it.
func (d *DB) Explain(s scope.Scope, t *db.Table, q db.Query) string {
	return explain(s, t, q)
}

// table returns a table's rows in a scope, creating it when it is new.
func (d *DB) table(s scope.Scope, t *db.Table) *table {
	key := t.Name + "\x00" + s.Key()
	if t.Global {
		key = t.Name
	}
	d.tabMu.RLock()
	got := d.tables[key]
	d.tabMu.RUnlock()
	if got != nil {
		return got
	}
	d.tabMu.Lock()
	defer d.tabMu.Unlock()
	if d.tables[key] == nil {
		d.tables[key] = newTable(t)
	}
	return d.tables[key]
}

// session is what the transactions nested in one context share: the write lock of their database, counted by the
// transactions that wrote, so that a transaction of one schema inside another's never waits for it.
type session struct {
	mu      sync.Mutex
	holders int
}

// acquire takes the write lock for one more writing transaction.
func (x *session) acquire(s *server) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.holders == 0 {
		s.mu.Lock()
	}
	x.holders++
}

// acquireWithin is acquire for a transaction that gives up after a wait, and says whether it has the lock. It queues
// for the lock like any other, so it gets its turn, and hands it back when the turn comes too late.
func (x *session) acquireWithin(s *server, wait time.Duration) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.holders == 0 {
		turn, late := make(chan struct{}), make(chan struct{})
		go func() {
			s.mu.Lock()
			select {
			case turn <- struct{}{}:
			case <-late:
				s.mu.Unlock()
			}
		}()
		limit := time.NewTimer(wait)
		defer limit.Stop()
		select {
		case <-turn:
		case <-limit.C:
			close(late)
			return false
		}
	}
	x.holders++
	return true
}

// release gives it back when the last writing transaction ends.
func (x *session) release(s *server) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.holders--
	if x.holders == 0 {
		s.mu.Unlock()
	}
}

type sessionKey struct{ s *server }
type txKey struct{ d *DB }

// InTx runs fn in a transaction confined to a scope.
func (d *DB) InTx(ctx context.Context, s scope.Scope, fn func(ctx context.Context, tx db.Tx) error) (err error) {
	if x, ok := ctx.Value(txKey{d}).(*tx); ok {
		if x.scope != s {
			return db.ErrOtherScope
		}
		return fn(ctx, x)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ses, ok := ctx.Value(sessionKey{d.srv}).(*session)
	if !ok {
		ses = &session{}
		ctx = context.WithValue(ctx, sessionKey{d.srv}, ses)
	}
	x := &tx{d: d, scope: s, ses: ses}
	done := false
	defer func() { x.end(done) }()
	if err := fn(context.WithValue(ctx, txKey{d}, x), x); err != nil {
		return err
	}
	if x.broken != nil {
		return x.broken
	}
	done = true
	return nil
}
