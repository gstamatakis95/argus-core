// The period a document speaks for. A source can say from when and until when what it tells holds, and it can cancel
// what an earlier source told: end it on a day, or take it back as if it had never been said. A store works this out
// from its sources and reports it, so the knowledge base never has to know which source cancels which.

package documents

import "cmp"

// Period is what is known of when a document holds. Times are written as bitemporal.Day writes them, and an empty one
// is open. The end is the first moment at which the document no longer holds.
type Period struct {
	From  string // stated by the source, the day it is about when empty
	To    string // stated by the source
	Ended string // the earliest day on which another source ends it
	Void  bool   // another source takes it back, so it never held
}

// Set tells whether anything is known of the period besides the day the document is about.
func (p Period) Set() bool {
	return p != Period{}
}

// Until is where the period ends, whoever ends it.
func (p Period) Until() string {
	return Earlier(p.To, p.Ended)
}

// Earlier is the earlier of two ends, where an empty one is open.
func Earlier(a, b string) string {
	if a == "" || (b != "" && b < a) {
		return b
	}
	return a
}

// Start is the first moment a document holds: what its period says, else the day it is about.
func (d Document) Start() string {
	return cmp.Or(d.Period.From, d.Date)
}

// Never tells whether a document is taken back, or was ended before it began.
func (d Document) Never() bool {
	return d.Period.Void || (d.Period.Ended != "" && d.Period.Ended <= d.Start())
}

// The keys of a document's Meta that say when it holds and what it cancels.
const (
	MetaDate    = "date"       // the day it is about
	MetaFrom    = "valid_from" // from when it holds
	MetaTo      = "valid_to"   // the first moment it no longer holds
	MetaCancels = "cancels"    // a list of what it cancels, each a source reference or an object with the keys below
	CancelRef   = "ref"        // the source reference of what is cancelled
	CancelFrom  = "from"       // the day it ends, by default the day on which the cancelling document starts
	CancelVoid  = "void"       // true when it is taken back as if it had never been said
)
