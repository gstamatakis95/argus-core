// The budget of a run whose calls overlap. A call is made only when it fits next to what was spent and to the calls
// under way, each counted as the dearest one seen. Until the first answer has a price, one call is made at a time.

package replay

import (
	"fmt"
	"sync"

	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// firstGuess is what a call is assumed to cost, in dollars, until one was answered.
const firstGuess = 0.02

// Budget is what a run may spend, in dollars.
type Budget struct {
	limit    float64
	mu       sync.Mutex
	settled  *sync.Cond
	spent    float64
	dearest  float64
	answered bool
	pending  int
}

// NewBudget makes a budget of so many dollars.
func NewBudget(limit float64) *Budget {
	b := &Budget{limit: limit, dearest: firstGuess}
	b.settled = sync.NewCond(&b.mu)
	return b
}

// Reserve refuses a call that could go over the budget. While others are under way it waits for them, since they may
// turn out cheaper. Every call that it lets through has to be settled.
func (b *Budget) Reserve() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for {
		fits := b.spent+float64(b.pending+1)*b.dearest <= b.limit
		if fits && (b.answered || b.pending == 0) {
			b.pending++
			return nil
		}
		if b.pending == 0 {
			return fmt.Errorf("%w: this run spent $%.2f of $%.2f and the answers are kept, so a run with a new "+
				"budget continues from here", port.ErrBudget, b.spent, b.limit)
		}
		b.settled.Wait()
	}
}

// Settle ends a call and adds what it cost. One that was not answered cost nothing.
func (b *Budget) Settle(cost float64, answered bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pending--
	b.settled.Broadcast()
	if !answered {
		return
	}
	if !b.answered {
		b.answered, b.dearest = true, 0
	}
	b.spent += cost
	b.dearest = max(b.dearest, cost)
}

// Spent is what the settled calls cost.
func (b *Budget) Spent() float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.spent
}
