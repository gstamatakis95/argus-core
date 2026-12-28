// Package locomo asks how well argus answers questions about long conversations when it does all the work itself. The
// chats of LoCoMo go in one by one in the order of their dates, argus builds its ontology and facts from them, and then
// it is asked every question once, with the settings that anybody gets. The next door suite "locomo" of the package
// public only searches.
package locomo

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/public"
	testsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// M is a JSON object.
type M = map[string]any

// Options are the choices of one run.
type Options struct {
	Config config.Config // the settings that argus runs with, its prompts and guidance included
	Setup  string        // the name of these settings, see SetupOf
	// Model gives a new view of the kept answers. In one view a request that comes again wants another answer, and in a
	// new one it gets the first again.
	Model func() port.Generator
	Again int // how many more times every question is asked, to see how much of a score is chance
	N     int // how many conversations, all when negative
	Way   Way
	Ask   *testsv1.AskOptions // how every question is asked, as the Ask screen does when nil
	Dir   string              // where the report goes, which quotes the data and so is never committed
	Log   func(string)
}

// Standard is the setup in which argus has the prompts it is shipped with and nobody told it anything about the data.
const Standard = "standard"

// SetupOf names the settings of a file, so that scores of different setups are not taken for each other: Standard, or
// the folder of the file when it brings prompts or guidance of its own.
func SetupOf(c config.Config, file string) string {
	if c.Prompts == "" && proto.Size(c.Settings.GetGuidance()) == 0 {
		return Standard
	}
	dir, err := filepath.Abs(filepath.Dir(file))
	if err != nil {
		return "own"
	}
	return filepath.Base(dir)
}

// Way is how a run loads and asks. The zero value loads session by session and asks for all that argus knows.
type Way struct {
	AtOnce bool // load all sessions, then learn from them together, which costs less and shows no growth
	After  int  // ask as argus knew it after so many sessions, 0 for all it knows
}

// ReadWay reads the setting of a run: nothing, at_once, or after_N.
func ReadWay(setting string) (Way, error) {
	switch setting {
	case "":
		return Way{}, nil
	case "at_once":
		return Way{AtOnce: true}, nil
	}
	s, ok := strings.CutPrefix(setting, "after_")
	n, err := strconv.Atoi(s)
	if !ok || err != nil || n < 1 {
		return Way{}, fmt.Errorf("the setting %q is neither at_once nor after_N, such as after_10", setting)
	}
	return Way{After: n}, nil
}

// Run loads conversations, asks their questions and writes the report. What it returns holds numbers only.
func Run(ctx context.Context, o Options) (M, error) {
	if o.Model == nil {
		return nil, errors.New("this suite needs a model: make bench-model S=locomo-answers")
	}
	talks, err := public.LoadLoCoMo(ctx, o.N)
	if err != nil {
		return nil, err
	}
	cs := make([]*conversation, len(talks))
	for i, t := range talks {
		if cs[i], err = conversationOf(t); err != nil {
			return nil, err
		}
	}
	return score(ctx, o, cs)
}

// score runs conversations at the same time, each in an argus of its own, and writes the report.
func score(ctx context.Context, o Options, cs []*conversation) (M, error) {
	parts, runs := make([]*part, len(cs)), make([]func() error, len(cs))
	for i, c := range cs {
		runs[i] = func() (err error) {
			if parts[i], err = o.one(ctx, c); err != nil {
				return fmt.Errorf("%s: %w", c.id, err)
			}
			return nil
		}
	}
	if err := pipeline.Parallel(runs...); err != nil {
		return nil, err
	}
	r := &report{setup: cmp.Or(o.Setup, Standard), after: o.Way.After, parts: parts}
	news, err := r.write(o.Dir)
	if err != nil {
		return nil, err
	}
	o.Log("the report is in " + o.Dir + ". " + news)
	return r.scores(), nil
}

// one loads a conversation and asks its questions.
func (o Options) one(ctx context.Context, c *conversation) (*part, error) {
	p, err := open(ctx, o)
	if err != nil {
		return nil, err
	}
	defer p.close()
	l := &loader{p: p, log: func(st step) {
		o.Log(fmt.Sprintf("%s: %s of %d sessions, %d classes, %d properties, %d entities, %d facts", c.id, st.Session,
			len(c.sessions), st.Classes, st.Properties, st.Entities, st.Facts))
	}}
	load := l.inTurn
	if o.Way.AtOnce {
		load = l.atOnce
	}
	if err := load(ctx, c.sessions); err != nil {
		return nil, err
	}
	qs, at, last := c.answerable(len(c.sessions)), time.Time{}, len(c.sessions)
	if n := o.Way.After; n > 0 && n < len(c.sessions) {
		qs, at, last = c.answerable(n), l.steps[n-1].knownAt, n
	}
	if len(qs) == 0 {
		return nil, fmt.Errorf("no question can be answered after %d sessions", o.Way.After)
	}
	o.Log(fmt.Sprintf("%s: asking %d questions", c.id, len(qs)))
	p.model.renew()
	out, how := &part{id: c.id, steps: l.steps}, askedOn(o.Ask, c.sessions[last-1].day)
	for i := range 1 + o.Again {
		as, err := l.ask(ctx, fmt.Sprintf("%s round %d", c.id, i+1), qs, at, how)
		if err != nil {
			return nil, err
		}
		for k := range as {
			as[k].Conversation, as[k].Again = c.id, i
		}
		out.rounds = append(out.rounds, as)
		if err := graded(as); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// askedOn has questions asked on the day of the last chat, unless the options name another, since "how long ago" would
// otherwise be counted from the day of the run.
func askedOn(how *testsv1.AskOptions, day string) *testsv1.AskOptions {
	out := &testsv1.AskOptions{}
	if how != nil {
		out = proto.CloneOf(how)
	}
	out.Today = cmp.Or(out.Today, day)
	return out
}
