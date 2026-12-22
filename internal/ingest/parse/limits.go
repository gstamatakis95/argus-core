// What reading one file may cost. A small file can describe an enormous one, so every reader spends from a budget:
// time, text produced and things made. A reader that runs out stops at once with a reason for the person who dropped
// the file. The budgets are far above what real files need.

package parse

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

const (
	// MaxTime is the longest one file may take to read.
	MaxTime = 2 * time.Minute
	// maxText is how many bytes of text the reader may produce, counted at every step that copies text.
	maxText = 256 << 20
	// maxParts is the budget for the things made of one file, each of which counts for about the memory it takes.
	// What bounds how many there can be is mostly the size of the file, so this is far above large real ones.
	maxParts = 20_000_000
	// textPart is what a text of a web page counts for. Pages have one in every gap between two elements.
	textPart = 1
	// nodePart is what an element of a web page counts for, and a run of text in a PDF.
	nodePart = 2
	// itemPart is what an element of an Office file, a line, a turn or a JSON value counts for, and an element of a
	// web page that lies too deep to be one of a page that somebody made.
	itemPart = 5
	// segmentPart is what a segment counts for.
	segmentPart = 20
	// tickEvery is how many steps pass between two looks at the clock.
	tickEvery = 4096
)

// The reasons a file over a budget is refused for.
const (
	tooLong  = "This file took too long to read. It may be damaged. Split it or save it again and drop it again."
	tooMuch  = "This file unpacks to more than the reader accepts."
	tooOdd   = "This file has an unexpected structure and was not read."
	tooParts = "This file has more parts than the reader accepts. Split it and drop the pieces."
)

// limits is what is left of the budgets of one file. A nil one never ends.
type limits struct {
	ctx   context.Context
	steps int
	text  int
	parts int
}

// stop is the panic that ends a reader whose budget is spent. guarded turns it into an error.
type stop struct {
	err error
}

// refuse ends the reading with a reason.
func refuse(msg string) {
	panic(stop{unreadable(msg)})
}

// passStop lets a stop through a recover that is meant for the faults of a file.
func passStop(r any) {
	if s, ok := r.(stop); ok {
		panic(s)
	}
}

// tick counts n steps of work and ends the reading when its time is up.
func (l *limits) tick(n int) {
	if l == nil {
		return
	}
	if l.steps += n; l.steps < tickEvery {
		return
	}
	l.steps = 0
	if err := l.ctx.Err(); err != nil {
		panic(stop{err})
	}
}

// wrote counts n bytes of text produced.
func (l *limits) wrote(n int) {
	if l == nil {
		return
	}
	if l.text += n; l.text > maxText {
		refuse(tooMuch)
	}
	l.tick(1 + n/64)
}

// made counts n things made.
func (l *limits) made(n int) {
	if l == nil {
		return
	}
	if l.parts += n; l.parts > maxParts {
		refuse(tooParts)
	}
	l.tick(n)
}

// again runs a step that makes what was made before once more, in place of it, so that it is not counted twice.
func (l *limits) again(step func()) {
	if l == nil {
		step()
		return
	}
	was := l.parts
	l.parts = 0
	step()
	l.parts = was
}

// guarded runs a reader inside its budgets. A reader that fails in a way nobody foresaw refuses the file too. When the
// caller's own context ended, its error is returned, because then the file is not to blame.
func guarded(ctx context.Context, fn func(l *limits) (RawDoc, error)) (raw RawDoc, err error) {
	own, cancel := context.WithTimeout(ctx, MaxTime)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			raw, err = RawDoc{}, reasonOf(ctx, r)
		}
	}()
	return fn(&limits{ctx: own})
}

// reasonOf is the error behind a panic of a reader.
func reasonOf(ctx context.Context, r any) error {
	s, ok := r.(stop)
	switch {
	case !ok:
		slog.Warn("a reader failed on a file", "err", r)
		return unreadable(tooOdd)
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(s.err, context.DeadlineExceeded):
		return unreadable(tooLong)
	}
	return s.err
}
