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
	return c.each(func(s listed, _ string, spec Spec) error { return s.check(spec) })
}

// CheckAlone is Check for choices that no other settings layer completes. Parameters without an algorithm's name must
// fit the one that then runs: the one older names for the stage, or else the standard one.
func (c Choices) CheckAlone(older map[string]string) error {
	return c.each(func(s listed, stage string, spec Spec) error { return s.checkAlone(spec, older[stage]) })
}

// each runs a check on every stage's spec and joins the errors, with one for every stage that does not exist.
func (c Choices) each(check func(s listed, stage string, spec Spec) error) error {
	var errs []error
	for _, stage := range slices.Sorted(maps.Keys(c)) {
		catalogueMu.RLock()
		s, ok := catalogue[stage]
		catalogueMu.RUnlock()
		if !ok {
			errs = append(errs, fmt.Errorf("unknown stage %q (known: %s)", stage, strings.Join(Stages(), ", ")))
			continue
		}
		errs = append(errs, check(s, stage, c[stage]))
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

// wordOf writes a parameter value so that valueOf reads the same back. Text that would read as something else, or that
// holds a separator, is put in quotes.
func wordOf(v any) string {
	if s, ok := v.(string); ok && valueOf(s) == any(s) && !strings.ContainsAny(s, `,:="`) && strings.TrimSpace(s) == s {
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
// A value in JSON quotes is text whatever it holds, as in word="a,b".
func Parse(text string) (Choices, error) {
	out := Choices{}
	stages := Stages()
	last := ""
	for _, part := range parts(text) {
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
		for k := range out[last].Params {
			if strings.EqualFold(k, key) {
				return nil, fmt.Errorf("algorithms: parameter %s of %s is set twice", key, last)
			}
		}
		out[last].Params[key] = valueOf(val)
	}
	return out, out.Check()
}

// parts splits choices at the commas, apart from those inside a value written as JSON text, a list or an object.
func parts(text string) []string {
	var out []string
	from := 0
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case '=':
			i += jsonLen(text[i+1:])
		case ',':
			out = append(out, text[from:i])
			from = i + 1
		}
	}
	return append(out, text[from:])
}

// jsonLen is the length of the JSON text, list or object that s starts with, 0 when it starts with none.
func jsonLen(s string) int {
	if s == "" || !strings.ContainsRune(`"[{`, rune(s[0])) {
		return 0
	}
	d := json.NewDecoder(strings.NewReader(s))
	var v any
	if d.Decode(&v) != nil {
		return 0
	}
	return int(d.InputOffset())
}

// valueOf reads a parameter value: a number, true, false, text in quotes or else the text itself.
func valueOf(s string) any {
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil || v == nil {
		return s
	}
	return v
}
