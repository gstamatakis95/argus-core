// Package rules is the service that keeps the rules on graph changes and runs them. People write a rule as an Open
// Workflow file, try it on changes that happened, and publish it. The graph matches every change against the published
// rules while it saves the change. The service takes the matches, makes a run of each and takes the run from step to
// step. What a rule does goes through package action.
package rules

import (
	"cmp"
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/outbound"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules/action"
	"github.com/gstamatakis95/argus-knowledge-base/ports/secrets"
)

// The states of a rule. A deleted rule is kept, since its runs and its history name it.
const (
	Draft   = "draft"
	Live    = "live"
	Paused  = "paused"
	Deleted = "deleted"
)

// Options are the parts the service works with.
type Options struct {
	Graphs Graphs
	Jobs   jobs.Store
	// Actions makes the source of actions, given the connections of the service.
	Actions func(cs action.Connections) action.Source
	// Secrets keeps the secrets of connections. The vault in the database when nil.
	Secrets secrets.Store
	// SecretsKey seals what the vault in the database keeps, 32 bytes in base64.
	SecretsKey string
	// PrivateHosts lets connections lead into the private network.
	PrivateHosts bool
	// PerHour is how many runs one rule may start within an hour, 500 when zero.
	PerHour int
	// Client reaches the servers people connect. One that refuses the private network when nil.
	Client *http.Client
	// Now is the clock.
	Now func() time.Time
}

// Rules is the service, bound to a scope.
type Rules struct {
	st      *store.Store
	o       Options
	actions action.Source
	perHour int
	keep    time.Duration
	// behind holds the scopes whose graph could not be given the current set of rules.
	behind *sync.Map
}

// Open opens the service over its schema, which is migrated already.
func Open(ctx context.Context, d db.DB, s scope.Scope, o Options) (*Rules, error) {
	st, err := store.Open(ctx, d, s, Tables()...)
	if err != nil {
		return nil, err
	}
	if o.Secrets == nil {
		if o.Secrets, err = NewVault(st, o.SecretsKey); err != nil {
			return nil, err
		}
	}
	if o.Client == nil {
		o.Client = Client(o.PrivateHosts)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	r := &Rules{st: st, o: o, behind: &sync.Map{}, perHour: cmp.Or(o.PerHour, 500),
		keep: 90 * 24 * time.Hour}
	r.actions = o.Actions(connections{r})
	return r, nil
}

// Client is the client for the addresses people connect. private lets it into the private network.
func Client(private bool) *http.Client {
	return outbound.Client("automation", 60*time.Second, private)
}

// For returns the service of another scope.
func (r *Rules) For(ctx context.Context, s scope.Scope) (*Rules, error) {
	st, err := r.st.For(ctx, s)
	if err != nil {
		return nil, err
	}
	c := *r
	c.st = st
	return &c, nil
}

// in binds the scope of the service to a context, for what the service calls.
func (r *Rules) in(ctx context.Context) context.Context {
	return scope.With(ctx, r.st.Scope())
}

// graph is the graph of the scope.
func (r *Rules) graph(ctx context.Context) (Graph, error) {
	return r.o.Graphs(ctx, r.st.Scope())
}

// Rule is a rule as people see it.
type Rule struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
	State   string `json:"state"`
	// Note says why the rule is paused, when it was not a person who did it.
	Note      string    `json:"note"`
	Version   int       `json:"version"`
	Source    string    `json:"source"`
	Draft     string    `json:"draft"`
	Changed   bool      `json:"changed"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy string    `json:"created_by"`
	UpdatedAt time.Time `json:"updated_at"`
	UpdatedBy string    `json:"updated_by"`
	// Problems are what is wrong with the newest text of the rule as the ontology and the connections are now.
	Problems flow.Problems `json:"problems"`
	// Shape is what the rule waits for and does, for a list.
	Shape Shape `json:"shape"`
	// Asks and Failed count the runs that wait for a person or failed.
	Asks   int `json:"asks"`
	Failed int `json:"failed"`
	Runs   int `json:"runs"`
	// Held counts the runs that wait for the rule to be published again.
	Held int `json:"held"`

	since time.Time
}

// Shape says in short what a rule waits for and what it does.
type Shape struct {
	On    []flow.Def `json:"on"`
	Tools []string   `json:"tools"`
}

// ruleOf reads a row.
func ruleOf(row store.Row) Rule {
	return Rule{ID: store.Str(row, "id"), Title: store.Str(row, "title"), Summary: store.Str(row, "summary"),
		State: store.Str(row, "state"), Note: store.Str(row, "note"), Version: int(store.Int(row, "version")),
		Source: store.Str(row, "source"), Draft: store.Str(row, "draft"), Changed: row["draft"] != nil,
		CreatedAt: timeOf(row, "created_at"), CreatedBy: store.Str(row, "created_by"),
		UpdatedAt: timeOf(row, "updated_at"), UpdatedBy: store.Str(row, "updated_by"),
		since: timeOf(row, "live_since")}
}

// newest is the text a person last wrote.
func (r Rule) newest() string {
	if r.Changed {
		return r.Draft
	}
	return r.Source
}

// world is what rules are checked against now.
func (r *Rules) world(ctx context.Context) (flow.World, []action.Action, error) {
	g, err := r.graph(ctx)
	if err != nil {
		return flow.World{}, nil, err
	}
	v, err := g.Vocabulary(ctx)
	if err != nil {
		return flow.World{}, nil, err
	}
	as, err := r.actions.Actions(r.in(ctx), v)
	if err != nil {
		return flow.World{}, nil, err
	}
	w := flow.World{Vocabulary: v, Tools: make([]flow.Tool, len(as))}
	for i, a := range as {
		w.Tools[i] = a.Tool
	}
	return w, as, nil
}

// look checks the newest text of a rule and fills in what it says.
func look(rule *Rule, w flow.World) {
	checked, problems := inspect(rule.newest(), w)
	rule.Problems = problems
	if checked != nil {
		rule.Shape = Shape{On: checked.Defs(rule.ID, rule.Version), Tools: checked.Tools()}
	}
}

// inspect checks a text. The problems are never nil, so that they are written as a list.
func inspect(src string, w flow.World) (*flow.Rule, flow.Problems) {
	rule, err := flow.Check(src, w)
	if err == nil {
		return rule, flow.Problems{}
	}
	if ps, ok := err.(flow.Problems); ok { //nolint:errorlint // Check returns its problems as they are
		return nil, ps
	}
	return nil, flow.Problems{{Line: 1, Message: err.Error()}}
}

// List lists the rules by name.
func (r *Rules) List(ctx context.Context) ([]Rule, error) {
	r.catchUp(ctx)
	rows, err := r.st.Rows(ctx, rulesTable, store.Query{Where: expr.Ne("state", Deleted),
		Order: []expr.Order{expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	w, _, err := r.world(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Rule, len(rows))
	for i, row := range rows {
		out[i] = ruleOf(row)
		look(&out[i], w)
	}
	return out, r.tally(ctx, nil, out)
}

// tally counts the runs of some rules by state.
func (r *Rules) tally(ctx context.Context, where expr.Expr, rules []Rule) error {
	counts, err := r.st.GroupBy(ctx, runsTable, where, "rule_id", "state")
	if err != nil {
		return err
	}
	of := map[any]map[any]int{}
	for _, c := range counts {
		id := c.Keys[0]
		if of[id] == nil {
			of[id] = map[any]int{}
		}
		of[id][c.Keys[1]] += int(c.N)
		of[id][""] += int(c.N)
	}
	for i := range rules {
		n := of[rules[i].ID]
		rules[i].Runs, rules[i].Asks, rules[i].Failed, rules[i].Held = n[""], n[RunAsks], n[RunFailed], n[RunHeld]
	}
	return nil
}

// row reads the row of a rule that was not deleted.
func (r *Rules) row(ctx context.Context, id string) (Rule, error) {
	row, err := r.st.Get(ctx, rulesTable, id)
	if err != nil {
		return Rule{}, err
	}
	if row == nil || store.Str(row, "state") == Deleted {
		return Rule{}, fault.NotFound("there is no rule %s", id)
	}
	return ruleOf(row), nil
}

// Get reads a rule.
func (r *Rules) Get(ctx context.Context, id string) (Rule, error) {
	rule, err := r.row(ctx, id)
	if err != nil {
		return Rule{}, err
	}
	w, _, err := r.world(ctx)
	if err != nil {
		return Rule{}, err
	}
	look(&rule, w)
	one := []Rule{rule}
	err = r.tally(ctx, expr.Eq("rule_id", id), one)
	return one[0], err
}

// Version is a published version of a rule.
type Version struct {
	Version int       `json:"version"`
	Source  string    `json:"source"`
	At      time.Time `json:"at"`
	By      string    `json:"by"`
}

// Entry is one line of the history: what a person, or the service itself, did.
type Entry struct {
	Kind   string    `json:"kind"`
	By     string    `json:"by"`
	At     time.Time `json:"at"`
	Detail string    `json:"detail"`
}

// History gives the versions of a rule and what was done with it, the newest first.
func (r *Rules) History(ctx context.Context, id string) ([]Version, []Entry, error) {
	if _, err := r.row(ctx, id); err != nil {
		return nil, nil, err
	}
	rows, err := r.st.Rows(ctx, versionsTable, store.Query{Where: expr.Eq("rule_id", id),
		Order: []expr.Order{expr.Desc("version")}})
	if err != nil {
		return nil, nil, err
	}
	vs := make([]Version, len(rows))
	for i, x := range rows {
		vs[i] = Version{Version: int(store.Int(x, "version")), Source: store.Str(x, "source"),
			At: timeOf(x, "published_at"), By: store.Str(x, "published_by")}
	}
	es, err := r.entries(ctx, "rule:"+id)
	return vs, es, err
}

// entries reads the history of a rule or a connection.
func (r *Rules) entries(ctx context.Context, subject string) ([]Entry, error) {
	rows, err := r.st.Rows(ctx, eventsTable, store.Query{Where: expr.Eq("subject", subject), Limit: 500,
		Order: []expr.Order{expr.Desc("at"), expr.Desc("id")}})
	if err != nil {
		return nil, err
	}
	out := make([]Entry, len(rows))
	for i, x := range rows {
		out[i] = Entry{Kind: store.Str(x, "kind"), By: store.Str(x, "author"), At: timeOf(x, "at"),
			Detail: store.Str(x, "detail")}
	}
	return out, nil
}

// note writes a line of the history.
func (r *Rules) note(ctx context.Context, subject, kind, by, detail string) error {
	_, err := r.st.Insert(ctx, eventsTable, store.Row{"subject": subject, "kind": kind, "author": by,
		"at": store.Now(), "detail": detail})
	return err
}

// ActionInfo is an action as the form and the list of actions show it.
type ActionInfo struct {
	Name       string  `json:"name"`
	Title      string  `json:"title"`
	About      string  `json:"about"`
	Repeatable bool    `json:"repeatable"`
	Reads      bool    `json:"reads"`
	Input      []Field `json:"input"`
}

// Field is one argument of an action.
type Field struct {
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Required bool     `json:"required"`
	Words    []string `json:"words"`
}

// Catalog lists what rules of the scope can wait for and do.
type Catalog struct {
	Actions    []ActionInfo    `json:"actions"`
	Classes    []string        `json:"classes"`
	Properties []flow.Property `json:"properties"`
	Kinds      []string        `json:"kinds"`
	Examples   []Example       `json:"examples"`
}

// Catalog lists the actions, the words of the ontology, the kinds of change and the examples.
func (r *Rules) Catalog(ctx context.Context) (Catalog, error) {
	w, as, err := r.world(ctx)
	if err != nil {
		return Catalog{}, err
	}
	out := Catalog{Actions: make([]ActionInfo, len(as)), Classes: w.Vocabulary.Classes(),
		Properties: w.Vocabulary.Properties(), Kinds: flow.Kinds, Examples: examples()}
	for i, a := range as {
		x := ActionInfo{Name: a.Name, Title: a.Title, About: a.About, Repeatable: a.Repeatable, Reads: a.Reads,
			Input: []Field{}}
		for name, t := range a.Input.Fields {
			words := slices.Clone(t.Words)
			if words == nil {
				words = []string{}
			}
			x.Input = append(x.Input, Field{Name: name, Kind: t.Kind.String(), Required: !t.Maybe && t.Kind != 0,
				Words: words})
		}
		slices.SortFunc(x.Input, func(a, b Field) int { return strings.Compare(a.Name, b.Name) })
		out.Actions[i] = x
	}
	return out, nil
}

// catchUp gives the graph the rules when that failed before, and takes matches that were left behind, as after a
// crash. A failure is logged, the matches stay.
func (r *Rules) catchUp(ctx context.Context) {
	if _, behind := r.behind.Load(r.st.Scope()); behind {
		if err := r.Sync(ctx); err != nil {
			slog.WarnContext(ctx, "giving the graph its rules", "error", err)
		}
	}
	if _, err := r.Follow(ctx); err != nil {
		slog.WarnContext(ctx, "taking the matches of rules", "error", err)
	}
}
