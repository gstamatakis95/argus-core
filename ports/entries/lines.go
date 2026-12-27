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

// Lines reads entries from lines of JSON. It cannot resume, so every load reads them from the start.
type Lines struct {
	name string
	r    io.Reader
	jq   *gojq.Code
}

var _ Source = Lines{}

// NewLines reads lines from r. mapping is a jq expression that makes an entry out of a line, empty for lines that are
// entries already. When it gives several values each is an entry, and when it gives none the line is passed over.
func NewLines(name string, r io.Reader, mapping string) (Lines, error) {
	out := Lines{name: name, r: r}
	if mapping == "" {
		return out, nil
	}
	q, err := gojq.Parse(mapping)
	if err != nil {
		return out, fmt.Errorf("the mapping is no jq expression: %w", err)
	}
	if out.jq, err = gojq.Compile(q); err != nil {
		return out, fmt.Errorf("the mapping: %w", err)
	}
	return out, nil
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
	bad := func(e Entry, err error) bool {
		if e.ID == "" {
			e.ID = fmt.Sprintf("line %d", n)
		}
		return yield(e, err)
	}
	if l.jq == nil {
		var e Entry
		if err := json.Unmarshal(line, &e); err != nil {
			return bad(e, err)
		}
		return yield(e, nil)
	}
	in, err := decode(line)
	if err != nil {
		return bad(Entry{}, err)
	}
	for it := l.jq.RunWithContext(ctx, in); ; {
		v, ok := it.Next()
		if !ok {
			return true
		}
		if err, failed := v.(error); failed {
			return bad(Entry{}, err)
		}
		var e Entry
		raw, err := json.Marshal(v)
		if err == nil {
			err = json.Unmarshal(raw, &e)
		}
		if err != nil {
			if !bad(e, err) {
				return false
			}
			continue
		}
		if !yield(e, nil) {
			return false
		}
	}
}

// decode reads the one value of a line. Its numbers keep all of their digits, since a long id is no float.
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
