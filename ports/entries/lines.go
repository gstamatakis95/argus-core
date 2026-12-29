// Entries as lines of JSON, one entry a line, which any language can print. A jq expression can turn records of another
// shape into entries.

package entries

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"

	"github.com/itchyny/gojq"
)

// Mapping makes entries out of one JSON value, whatever its shape.
type Mapping struct{ jq *gojq.Code }

// NewMapping reads a jq expression that makes an entry out of a value. Without one the value has to be an entry
// already. When it gives several values each is an entry, and when it gives none the value is passed over.
func NewMapping(expression string) (Mapping, error) {
	if expression == "" {
		return Mapping{}, nil
	}
	q, err := gojq.Parse(expression)
	if err != nil {
		return Mapping{}, fmt.Errorf("the mapping is no jq expression: %w", err)
	}
	jq, err := gojq.Compile(q)
	if err != nil {
		return Mapping{}, fmt.Errorf("the mapping: %w", err)
	}
	return Mapping{jq: jq}, nil
}

// Entries yields the entries of a value. An error is about the entry it comes with, which may have no ID.
func (m Mapping) Entries(ctx context.Context, value []byte) iter.Seq2[Entry, error] {
	return func(yield func(Entry, error) bool) {
		if m.jq == nil {
			var e Entry
			err := json.Unmarshal(value, &e)
			yield(e, err)
			return
		}
		in, err := decode(value)
		if err != nil {
			yield(Entry{}, err)
			return
		}
		for it := m.jq.RunWithContext(ctx, in); ; {
			v, ok := it.Next()
			if !ok {
				return
			}
			if err, failed := v.(error); failed {
				yield(Entry{}, err)
				return
			}
			if !yield(entryOf(v)) {
				return
			}
		}
	}
}

// entryOf reads what a mapping gave as an entry.
func entryOf(v any) (Entry, error) {
	var e Entry
	raw, err := json.Marshal(v)
	if err == nil {
		err = json.Unmarshal(raw, &e)
	}
	return e, err
}

// Lines reads entries from lines of JSON. It cannot resume, so every load reads them from the start.
type Lines struct {
	name string
	r    io.Reader
	of   Mapping
}

var _ Source = Lines{}

// NewLines reads lines from r, each with a mapping (NewMapping).
func NewLines(name string, r io.Reader, mapping string) (Lines, error) {
	of, err := NewMapping(mapping)
	return Lines{name: name, r: r, of: of}, err
}

// Name names the source.
func (l Lines) Name() string { return l.name }

// Entries yields the entries of every line.
func (l Lines) Entries(ctx context.Context, _ string) iter.Seq2[Entry, error] {
	return func(yield func(Entry, error) bool) {
		r := bufio.NewReaderSize(l.r, 1<<20)
		for n := 1; ; n++ {
			line, err := r.ReadBytes('\n')
			if line = bytes.TrimSpace(line); len(line) > 0 && !l.line(ctx, n, line, yield) {
				return
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					yield(Entry{}, err)
				}
				return
			}
		}
	}
}

// line yields the entries of one line, false when no more are wanted.
func (l Lines) line(ctx context.Context, n int, line []byte, yield func(Entry, error) bool) bool {
	for e, err := range l.of.Entries(ctx, line) {
		if err != nil && e.ID == "" {
			e.ID = fmt.Sprintf("line %d", n)
		}
		if !yield(e, err) {
			return false
		}
	}
	return true
}

// decode reads the one value of a text. Its numbers keep all of their digits, since a long id is no float.
func decode(line []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(line))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("there is something behind the value")
	}
	return v, nil
}
