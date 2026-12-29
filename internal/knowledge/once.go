// What the writing of one record reads only once: the ontology and the documents. Each step of a write asks for them
// again, and they stay the same while one record is written.

package knowledge

import (
	"context"
	"maps"
	"sync"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// onceKey is the key of what a context has read already in a scope.
type onceKey struct{ sc scope.Scope }

// once holds what was read since the write began.
type once struct {
	mu   sync.Mutex
	onto Ontology
	docs map[string]Document
}

// readingOnce is a context for one short write that reads the ontology and each document at most once. Do not share it
// between writes, because what changes in between is not seen.
func (k *Knowledge) readingOnce(ctx context.Context) context.Context {
	return context.WithValue(ctx, onceKey{k.st.Scope()}, &once{docs: map[string]Document{}})
}

// onceIn is what a context has read already in a scope, or nil when it reads each time.
func onceIn(ctx context.Context, sc scope.Scope) *once {
	o, _ := ctx.Value(onceKey{sc}).(*once)
	return o
}

// ontology returns the kept ontology, and reads it the first time.
func (o *once) ontology(ctx context.Context, read func(context.Context) (Ontology, error)) (Ontology, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.onto != nil {
		return o.onto, nil
	}
	got, err := read(ctx)
	if err == nil {
		o.onto = got
	}
	return got, err
}

// documents returns the kept documents and reads the others. One that is not there is asked for again.
func (o *once) documents(ctx context.Context, ids []string,
	read func(context.Context, []string) (map[string]Document, error)) (map[string]Document, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	out, rest := make(map[string]Document, len(ids)), []string{}
	for _, id := range ids {
		if d, ok := o.docs[id]; ok {
			out[id] = d
		} else {
			rest = append(rest, id)
		}
	}
	if len(rest) == 0 {
		return out, nil
	}
	more, err := read(ctx, rest)
	if err != nil {
		return nil, err
	}
	maps.Copy(o.docs, more)
	maps.Copy(out, more)
	return out, nil
}
