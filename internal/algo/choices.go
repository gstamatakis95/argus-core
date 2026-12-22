// Choices: which algorithm each stage runs and with which parameters, their text form and their checks.

package algo

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Spec names an algorithm and sets some of its parameters. An empty name is the stage's standard algorithm, and
// parameters left out keep their defaults.
type Spec struct {
	Name   string         `json:"name,omitempty"`
	Params map[string]any `json:"params,omitempty"`
}

// Choices is a spec per stage. Stages left out run their standard algorithm.
type Choices map[string]Spec

// Check reports every stage, algorithm and parameter in the choices that does not exist, joined.
func (c Choices) Check() error {
	var errs []error
	for _, stage := range slices.Sorted(maps.Keys(c)) {
		catalogueMu.RLock()
		s, ok := catalogue[stage]
		catalogueMu.RUnlock()
		if !ok {
			errs = append(errs, fmt.Errorf("unknown stage %q (known: %s)", stage, strings.Join(Stages(), ", ")))
			continue
		}
		errs = append(errs, s.check(c[stage]))
	}
	return errors.Join(errs...)
}

// String is the text form Parse reads, sorted, so equal choices have equal text.
func (c Choices) String() string {
	var out []string
	for _, stage := range slices.Sorted(maps.Keys(c)) {
		spec := c[stage]
		var params []string
		for _, k := range slices.Sorted(maps.Keys(spec.Params)) {
			params = append(params, k+"="+wordOf(spec.Params[k]))
		}
		text := stage + "=" + spec.Name
		if len(params) > 0 {
			text += ":" + strings.Join(params, ",")
		}
		out = append(out, text)
	}
	return strings.Join(out, ",")
}

// wordOf writes a parameter value.
func wordOf(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// Parse reads choices such as "reader=heuristic,resolution=weighted:merge_name=0.9,suggest=0.5" and checks them. The
// parameters follow the algorithm after a colon, and "resolution=:merge_name=0.9" sets one on the standard algorithm.
func Parse(text string) (Choices, error) {
	out := Choices{}
	stages := Stages()
	last := ""
	for part := range strings.SplitSeq(text, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		key, val, ok := strings.Cut(part, "=")
		if !ok {
			return nil, fmt.Errorf("algorithms: %q is not stage=algorithm or parameter=value", part)
		}
		if slices.Contains(stages, key) {
			if _, twice := out[key]; twice {
				return nil, fmt.Errorf("algorithms: stage %s is set twice", key)
			}
			last = key
			name, param, more := strings.Cut(val, ":")
			out[key] = Spec{Name: name, Params: map[string]any{}}
			if !more {
				continue
			}
			if key, val, ok = strings.Cut(param, "="); !ok {
				return nil, fmt.Errorf("algorithms: %q is not parameter=value", param)
			}
		}
		if last == "" {
			return nil, fmt.Errorf("algorithms: unknown stage %q (known: %s)", key, strings.Join(stages, ", "))
		}
		out[last].Params[key] = valueOf(val)
	}
	return out, out.Check()
}

// valueOf reads a parameter value: a number, true, false or else the text itself.
func valueOf(s string) any {
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil || v == nil {
		return s
	}
	return v
}
