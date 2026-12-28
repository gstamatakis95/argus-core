// Trying a rule without sending anything, and asking why a rule did or did not start. Both look at changes that
// happened. Waits are skipped, reads of the graph are real, and every other call is only shown.

package rules

import (
	"context"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules/action"
)

const (
	// maxTried is how many past changes are looked at, and maxPlayed how many are played through.
	maxTried  = 200
	maxPlayed = 10
	// maxNaps is how many waits of one trial are skipped.
	maxNaps = 50
)

// Trial is what a rule would have done.
type Trial struct {
	Problems flow.Problems `json:"problems"`
	// Looked is how many changes were looked at, and Started how many of them start the rule.
	Looked  int      `json:"looked"`
	Started int      `json:"started"`
	Plays   []Play   `json:"plays"`
	Misses  []Missed `json:"misses"`
}

// Play is one change that starts the rule, played through.
type Play struct {
	At      time.Time      `json:"at"`
	Event   map[string]any `json:"event"`
	Outcome string         `json:"outcome"`
	Fault   *flow.Error    `json:"fault"`
	Steps   []flow.Entry   `json:"steps"`
}

// Missed is a change that does not start a rule, and why.
type Missed struct {
	At    time.Time      `json:"at"`
	Event map[string]any `json:"event"`
	Why   string         `json:"why"`
}

// ChangeOf makes the change of an event to match against.
func ChangeOf(e Event) flow.Change {
	subject, _ := e.Data["subject"].(map[string]any)
	kind, _ := e.Data["kind"].(string)
	property, _ := e.Data["property"].(string)
	c := flow.Change{Kind: kind, Property: property, At: e.At,
		Data: func(context.Context) (map[string]any, error) { return e.Data, nil }}
	list, _ := subject["classes"].([]any)
	for _, x := range list {
		if s, ok := x.(string); ok {
			c.Classes = append(c.Classes, s)
		}
	}
	return c
}

// Try plays a text on the last changes of the graph, or of one entity.
func (r *Rules) Try(ctx context.Context, src, entity string) (Trial, error) {
	out := Trial{Problems: flow.Problems{}, Plays: []Play{}, Misses: []Missed{}}
	w, as, err := r.world(ctx)
	if err != nil {
		return out, err
	}
	rule, problems := inspect(src, w)
	if out.Problems = problems; rule == nil {
		return out, nil
	}
	set, err := flow.NewSet(rule.Defs(rule.Name, 0))
	if err != nil {
		return out, err
	}
	g, err := r.graph(ctx)
	if err != nil {
		return out, err
	}
	past, err := g.Past(ctx, entity, maxTried)
	if err != nil {
		return out, err
	}
	out.Looked = len(past)
	for _, e := range past {
		starts, why, err := explain(ctx, set, e)
		if err != nil {
			return out, err
		}
		if !starts {
			if len(out.Misses) < maxPlayed {
				out.Misses = append(out.Misses, Missed{At: e.At, Event: e.Data, Why: why})
			}
			continue
		}
		if out.Started++; out.Started > maxPlayed {
			continue
		}
		p, err := play(r.in(ctx), rule, as, e)
		if err != nil {
			return out, err
		}
		out.Plays = append(out.Plays, p)
	}
	return out, nil
}

// explain tells whether one of the filters of a rule fits, else why the last one does not.
func explain(ctx context.Context, set *flow.Set, e Event) (bool, string, error) {
	reasons, err := set.Explain(ctx, ChangeOf(e))
	why := ""
	for _, x := range reasons {
		if x.Starts {
			return true, "", nil
		}
		why = x.Why
	}
	return false, why, err
}

// play runs a rule on one change with a clock that jumps over every wait.
func play(ctx context.Context, rule *flow.Rule, as []action.Action, e Event) (Play, error) {
	now := e.At
	j, h := &flow.MemJournal{}, &host{actions: as, dry: true}
	out := Play{At: e.At, Event: e.Data, Steps: []flow.Entry{}}
	for range maxNaps {
		res, err := flow.Run(ctx, rule, flow.Start{ID: "trial", At: e.At, Event: e.Data}, j, h,
			func() time.Time { return now })
		if err != nil {
			return out, err
		}
		out.Outcome, out.Fault = string(res.Outcome), res.Fault
		if res.Outcome != flow.Asleep {
			break
		}
		now = res.Until
	}
	es, err := j.Entries(ctx)
	out.Steps = append(out.Steps, es...)
	return out, err
}

// Reasons say for one change which rules it starts and which not.
type Reasons struct {
	At    time.Time      `json:"at"`
	Event map[string]any `json:"event"`
	Rules []Why          `json:"rules"`
}

// Why is what one rule makes of a change.
type Why struct {
	Rule   string `json:"rule"`
	Title  string `json:"title"`
	Starts bool   `json:"starts"`
	Why    string `json:"why"`
}

// Why goes through the last changes of an entity and says for every live rule whether it starts.
func (r *Rules) Why(ctx context.Context, entity string) ([]Reasons, error) {
	all, err := r.List(ctx)
	if err != nil {
		return nil, err
	}
	w, _, err := r.world(ctx)
	if err != nil {
		return nil, err
	}
	g, err := r.graph(ctx)
	if err != nil {
		return nil, err
	}
	past, err := g.Past(ctx, entity, 20)
	if err != nil {
		return nil, err
	}
	out := make([]Reasons, len(past))
	for i, e := range past {
		out[i] = Reasons{At: e.At, Event: e.Data, Rules: []Why{}}
	}
	for _, rule := range all {
		checked, _ := inspect(rule.Source, w)
		if rule.State != Live || checked == nil {
			continue
		}
		set, err := flow.NewSet(checked.Defs(rule.ID, rule.Version))
		if err != nil {
			return nil, err
		}
		for i, e := range past {
			starts, why, err := explain(ctx, set, e)
			if err != nil {
				return nil, err
			}
			out[i].Rules = append(out[i].Rules, Why{Rule: rule.ID, Title: rule.Title, Starts: starts, Why: why})
		}
	}
	return out, nil
}
