// One call for everybody who asks the same thing at the same time.

package replay

import "sync"

// Once runs a function once for all who ask for the same key while it runs. The zero value is ready.
type Once[T any] struct {
	mu    sync.Mutex
	under map[string]func() (T, error)
}

// Do runs fn, or waits for the run of the same key that is under way, and returns what came of it.
func (o *Once[T]) Do(key string, fn func() (T, error)) (T, error) {
	o.mu.Lock()
	run, ok := o.under[key]
	if !ok {
		run = sync.OnceValues(func() (T, error) {
			defer o.forget(key)
			return fn()
		})
		if o.under == nil {
			o.under = map[string]func() (T, error){}
		}
		o.under[key] = run
	}
	o.mu.Unlock()
	return run()
}

// forget lets the next who asks run the function again.
func (o *Once[T]) forget(key string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.under, key)
}
