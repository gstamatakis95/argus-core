// A reader of server-sent events, as the Anthropic and OpenAI-compatible streaming APIs send them.

package adapter

import (
	"bufio"
	"io"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// Event is one server-sent event.
type Event struct {
	Name string
	Data string
}

// ReadSSE calls fn for every event of a stream until it ends, fn returns an error or fn returns stop. A broken
// stream is a transient error.
func ReadSSE(r io.Reader, fn func(Event) (stop bool, err error)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	var ev Event
	var data []string
	for sc.Scan() {
		line := sc.Text()
		if line != "" {
			ev, data = sseLine(line, ev, data)
			continue
		}
		if len(data) == 0 {
			continue
		}
		ev.Data = strings.Join(data, "\n")
		stop, err := fn(ev)
		if err != nil || stop {
			return err
		}
		ev, data = Event{}, nil
	}
	if err := sc.Err(); err != nil {
		return &llmgateway.Transient{Err: err, Lost: true}
	}
	if len(data) > 0 {
		ev.Data = strings.Join(data, "\n")
		_, err := fn(ev)
		return err
	}
	return nil
}

// sseLine reads one non-empty line of an event.
func sseLine(line string, ev Event, data []string) (Event, []string) {
	field, value, _ := strings.Cut(line, ":")
	value = strings.TrimPrefix(value, " ")
	switch field {
	case "event":
		ev.Name = value
	case "data":
		data = append(data, value)
	}
	return ev, data
}
