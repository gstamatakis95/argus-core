// Package rules is the service that keeps the rules on graph changes and runs them. People write a rule, try it on
// changes that happened, and publish it. The graph matches every change against the published
// rules while it saves the change. The service takes the matches, makes a run of each and takes the run from step to
// step. What a rule does goes through Action.
package rules

import (
	"cmp"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	rulesv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/rules/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/rules/v1/rulesv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/outbound"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/secrets"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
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
	Actions func(cs Connections) Source
	// Secrets keeps the secrets of connections. The vault in the database when nil.
	Secrets secrets.Store
	// KeyFile holds the key that seals what the vault in the database keeps. Without one the key ends with the process.
	KeyFile string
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
	actions Source
	perHour int
	keep    time.Duration
	// behind holds the scopes whose graph could not be given the current set of rules.
	behind *sync.Map
}

// Secrets is where the secrets of connections are, which holds the keys of model providers too.
func (r *Rules) Secrets() secrets.Store { return r.o.Secrets }

// Open opens the service over its schema, which is migrated already.
func Open(ctx context.Context, d db.DB, s scope.Scope, o Options) (*Rules, error) {
	st, err := store.Open(ctx, d, s, Tables()...)
	if err != nil {
		return nil, err
	}
	if o.Secrets == nil {
		o.Secrets = NewVault(st, o.KeyFile)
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
	Note    string `json:"note"`
	Version int    `json:"version"`
	// Form is the rule that is live, or was before it was paused. Draft is what is not published yet.
	Form  *flow.Rule `json:"form"`
	Draft *flow.Rule `json:"draft"`
	// Unread is the newest text of a rule that version 0.3.0 kept and that cannot be carried over.
	Unread    string    `json:"unread"`
	Changed   bool      `json:"changed"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy string    `json:"created_by"`
	UpdatedAt time.Time `json:"updated_at"`
	UpdatedBy string    `json:"updated_by"`
	// Problems are what is wrong with the newest form of the rule as the ontology and the connections are now.
	Problems flow.Problems `json:"problems"`
	// Asks and Failed count the runs that wait for a person or failed.
	Asks   int `json:"asks"`
	Failed int `json:"failed"`
	Runs   int `json:"runs"`
	// Held counts the runs that wait for the rule to be published again.
	Held int `json:"held"`

	since time.Time
	text  string
}

// ruleOf reads a row.
func ruleOf(row store.Row) Rule {
	out := Rule{ID: store.Str(row, "id"), Title: store.Str(row, "title"), Summary: store.Str(row, "summary"),
		State: store.Str(row, "state"), Note: store.Str(row, "note"), Version: int(store.Int(row, "version")),
		Changed: row["draft"] != nil, CreatedAt: timeOf(row, "created_at"), CreatedBy: store.Str(row, "created_by"),
		UpdatedAt: timeOf(row, "updated_at"), UpdatedBy: store.Str(row, "updated_by"),
		since: timeOf(row, "live_since"), text: store.Str(row, "source")}
	out.Form, out.Unread = formOf(out.text)
	if out.Changed {
		out.text = store.Str(row, "draft")
		out.Draft, out.Unread = formOf(out.text)
	}
	return out
}

// formOf reads a kept text as a form, or else gives it back unread.
func formOf(text string) (*flow.Rule, string) {
	form, err := flow.Read(text)
	if text == "" || err != nil {
		return nil, text
	}
	return &form, ""
}

// world is what rules are checked against now.
func (r *Rules) world(ctx context.Context) (flow.World, []Action, error) {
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

// look checks the newest form of a rule.
func look(rule *Rule, w flow.World) {
	_, rule.Problems = inspect(rule.text, w)
}

// inspect reads and checks a kept text. The problems are never nil, so that they are written as a list.
func inspect(text string, w flow.World) (flow.Rule, flow.Problems) {
	rule, err := flow.Read(text)
	if err != nil {
		return rule, flow.Problems{{Path: "/name", Message: err.Error()}}
	}
	return rule, flow.Check(rule, w)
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
	Version int        `json:"version"`
	Form    *flow.Rule `json:"form"`
	Unread  string     `json:"unread"`
	At      time.Time  `json:"at"`
	By      string     `json:"by"`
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
		vs[i] = Version{Version: int(store.Int(x, "version")), At: timeOf(x, "published_at"),
			By: store.Str(x, "published_by")}
		vs[i].Form, vs[i].Unread = formOf(store.Str(x, "source"))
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
	Examples   []flow.Rule     `json:"examples"`
}

// Catalog lists the actions, the words of the ontology, the kinds of change and the examples.
func (r *Rules) Catalog(ctx context.Context) (Catalog, error) {
	w, as, err := r.world(ctx)
	if err != nil {
		return Catalog{}, err
	}
	out := Catalog{Actions: make([]ActionInfo, len(as)), Classes: w.Vocabulary.Classes(),
		Properties: w.Vocabulary.Properties(), Kinds: flow.Kinds, Examples: examples}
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

// Connections: the places outside that an administrator lets the rules of a namespace reach. A rule can only name a
// connection, never an address of its own. The secret of a connection goes into the secret store and is not shown
// again.

// Connection is a connection as people see it.
type Connection struct {
	Endpoint
	Secret bool      `json:"secret"`
	At     time.Time `json:"at"`
	By     string    `json:"by"`
	// UsedBy lists the live rules that use it.
	UsedBy []string `json:"used_by"`
}

// ConnectionIn is a connection to save. An empty URL keeps the one there is. A nil Secret
// does too, and an empty one takes it away. Tools names
// the tools of an MCP server that rules may call, and whether each may be repeated.
type ConnectionIn struct {
	Name   string          `json:"name"`
	Kind   string          `json:"kind"`
	URL    string          `json:"url"`
	Secret *string         `json:"secret"`
	Tools  map[string]bool `json:"tools"`
}

// connectionName is what the name of a connection looks like.
var connectionName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,38}[a-z0-9])?$`)

// connections gives actions the connections of the scope of their context.
type connections struct {
	r *Rules
}

var _ Connections = connections{}

// Connections lists the connections.
func (c connections) Connections(ctx context.Context) ([]Endpoint, error) {
	s, _ := scope.From(ctx)
	r, err := c.r.For(ctx, s)
	if err != nil {
		return nil, err
	}
	all, err := r.connections(ctx)
	out := make([]Endpoint, len(all))
	for i, x := range all {
		out[i] = x.Endpoint
	}
	return out, err
}

// Secret reads the secret of a connection.
func (c connections) Secret(ctx context.Context, name string) (string, error) {
	s, _ := scope.From(ctx)
	v, err := c.r.o.Secrets.Get(ctx, s, name)
	if errors.Is(err, secrets.ErrNone) {
		return "", nil
	}
	return v, err
}

// connections reads the rows.
func (r *Rules) connections(ctx context.Context) ([]Connection, error) {
	rows, err := r.st.Rows(ctx, connectionsTable, store.Query{Order: []expr.Order{expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	out := make([]Connection, len(rows))
	for i, row := range rows {
		secret, _ := row["secret"].(bool)
		out[i] = Connection{Endpoint: Endpoint{Name: store.Str(row, "id"), Kind: store.Str(row, "kind"),
			URL: store.Str(row, "url"), Tools: []RemoteTool{}}, Secret: secret, At: timeOf(row, "updated_at"),
			By: store.Str(row, "updated_by"), UsedBy: []string{}}
		if err := into(row, "tools", &out[i].Tools); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Connections lists the connections and the live rules that use each.
func (r *Rules) Connections(ctx context.Context) ([]Connection, error) {
	out, err := r.connections(ctx)
	if err != nil {
		return nil, err
	}
	for i, c := range out {
		used, err := r.usedBy(ctx, c)
		if err != nil {
			return nil, err
		}
		out[i].UsedBy = append(out[i].UsedBy, used...)
	}
	for i := range out {
		out[i].URL = shown(out[i])
	}
	return out, nil
}

// shown is the address of a connection as people see it. Whoever knows the address of a web hook can often use it, so
// only its host is shown.
func shown(c Connection) string {
	u, err := url.Parse(c.URL)
	if c.Kind != WebhookKind || err != nil || strings.Trim(u.Path, "/")+u.RawQuery == "" {
		return c.URL
	}
	return u.Scheme + "://" + u.Host + "/…"
}

// usedBy lists the live rules that use a connection. A web hook is named in an argument.
func (r *Rules) usedBy(ctx context.Context, c Connection) ([]string, error) {
	return r.uses(ctx, func(s flow.Step) bool {
		switch c.Kind {
		case MCPKind:
			return strings.HasPrefix(s.Tool, flow.RemoteTool(c.URL, ""))
		case SlackKind:
			return s.Tool == "slack-post"
		}
		return s.Tool == "webhook" && s.With["to"] == c.Name
	})
}

// find reads one connection.
func (r *Rules) find(ctx context.Context, name string) (Connection, bool, error) {
	all, err := r.connections(ctx)
	i := slices.IndexFunc(all, func(c Connection) bool { return c.Name == name })
	if err != nil || i < 0 {
		return Connection{}, false, err
	}
	return all[i], true, nil
}

// Offer asks an MCP server for its tools before it is connected. A nil secret uses the one that is kept for the name.
func (r *Rules) Offer(ctx context.Context, in ConnectionIn) ([]RemoteTool, error) {
	if err := outbound.CheckURL(in.URL, r.o.PrivateHosts); err != nil {
		return nil, fault.Invalid("%s", err.Error())
	}
	token := ""
	if in.Secret != nil {
		token = *in.Secret
	} else if in.Name != "" {
		had, ok, err := r.find(ctx, in.Name)
		if err != nil {
			return nil, err
		}
		if ok && had.URL == in.URL {
			if token, err = (connections{r}).Secret(r.in(ctx), in.Name); err != nil {
				return nil, err
			}
		}
	}
	out, err := ListTools(ctx, r.o.Client, in.URL, token)
	if err != nil {
		return nil, fault.Invalid("%s", err.Error())
	}
	return out, nil
}

// Connect saves a connection.
func (r *Rules) Connect(ctx context.Context, by string, in ConnectionIn) (Connection, error) {
	had, there, err := r.find(ctx, in.Name)
	if err != nil {
		return Connection{}, err
	}
	if in.URL == "" {
		in.URL = had.URL
	}
	if err := r.checkConnection(ctx, in, had, there); err != nil {
		return Connection{}, err
	}
	tools := []RemoteTool{}
	if in.Kind == MCPKind {
		if tools, err = r.picked(ctx, in); err != nil {
			return Connection{}, err
		}
	}
	secret, err := r.keepSecret(ctx, in, had)
	if err != nil {
		return Connection{}, err
	}
	err = r.st.InTx(ctx, func(ctx context.Context) error {
		if err := put(ctx, r.st, connectionsTable, in.Name, store.Row{"kind": in.Kind, "url": in.URL, "tools": tools,
			"secret": secret, "updated_at": store.Now(), "updated_by": by}); err != nil {
			return err
		}
		return r.note(ctx, "connection:"+in.Name, "connected", by,
			shown(Connection{Endpoint: Endpoint{Kind: in.Kind, URL: in.URL}}))
	})
	if err != nil {
		return Connection{}, err
	}
	if err := r.Sync(ctx); err != nil {
		return Connection{}, err
	}
	c, _, err := r.find(ctx, in.Name)
	c.URL = shown(c)
	return c, err
}

// keepSecret stores or deletes the secret of a connection that is saved, and tells whether it has one. The secret there
// is stays, unless the address changes.
func (r *Rules) keepSecret(ctx context.Context, in ConnectionIn, had Connection) (bool, error) {
	switch {
	case in.Secret == nil && (!had.Secret || in.URL == had.URL):
		return had.Secret, nil
	case in.Secret != nil && *in.Secret != "":
		return true, r.o.Secrets.Put(ctx, r.st.Scope(), in.Name, *in.Secret)
	}
	return false, r.o.Secrets.Delete(ctx, r.st.Scope(), in.Name)
}

// checkConnection refuses what cannot be a connection.
func (r *Rules) checkConnection(ctx context.Context, in ConnectionIn, had Connection, there bool) error {
	switch {
	case !connectionName.MatchString(in.Name):
		return fault.Invalid("the name is made of small letters, digits and dashes, 40 at most")
	case there && had.Kind != in.Kind:
		return fault.Conflict("%s is connected as %s already, choose another name", in.Name, had.Kind)
	case in.Kind == SlackKind:
		return r.checkSlack(ctx, in, there)
	case in.Kind != WebhookKind && in.Kind != MCPKind:
		return fault.Invalid("the kind is slack, webhook or mcp")
	}
	if err := outbound.CheckURL(in.URL, r.o.PrivateHosts); err != nil {
		return fault.Invalid("%s", err.Error())
	}
	return nil
}

// checkSlack allows one Slack app per namespace, with a bot token.
func (r *Rules) checkSlack(ctx context.Context, in ConnectionIn, there bool) error {
	if in.URL != "" {
		return fault.Invalid("Slack needs no address")
	}
	if !there && (in.Secret == nil || !strings.HasPrefix(*in.Secret, "xoxb-")) {
		return fault.Invalid("give the bot token of the Slack app, it starts with xoxb-")
	}
	all, err := r.connections(ctx)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(all, func(c Connection) bool { return c.Kind == SlackKind && c.Name != in.Name }) {
		return fault.Conflict("a Slack app is connected already")
	}
	return nil
}

// picked reads the chosen tools from the server, with their input and output.
func (r *Rules) picked(ctx context.Context, in ConnectionIn) ([]RemoteTool, error) {
	offered, err := r.Offer(ctx, in)
	if err != nil {
		return nil, err
	}
	out := []RemoteTool{}
	for _, t := range offered {
		if twice, ok := in.Tools[t.Name]; ok {
			t.Repeatable = twice
			out = append(out, t)
		}
	}
	if len(out) != len(in.Tools) || len(out) == 0 {
		return nil, fault.Invalid("choose at least one tool, and only tools that the server offers")
	}
	return out, nil
}

// Disconnect takes a connection away, unless a live rule uses it.
func (r *Rules) Disconnect(ctx context.Context, by, name string) error {
	c, ok, err := r.find(ctx, name)
	if err != nil {
		return err
	}
	if !ok {
		return fault.NotFound("there is no connection %s", name)
	}
	used, err := r.usedBy(ctx, c)
	if err != nil {
		return err
	}
	if len(used) > 0 {
		return fault.Conflict("%s is used by %s", name, strings.Join(used, ", "))
	}
	if err := r.o.Secrets.Delete(ctx, r.st.Scope(), name); err != nil {
		return err
	}
	return r.st.InTx(ctx, func(ctx context.Context) error {
		if _, err := r.st.Delete(ctx, connectionsTable, expr.Eq("id", name)); err != nil {
			return err
		}
		return r.note(ctx, "connection:"+name, "disconnected", by, "")
	})
}

// Writing rules. A rule is saved as a draft with whatever is still wrong with it, and published once nothing is.
// Publishing keeps the version for good and gives the graph the whole new set of rules.

// maxStart is how many runs publishing may start for what already holds.
const maxStart = 500

// itself is the author of what the service does without a person.
const itself = "argus"

// change runs a change of the rules alone, so that two people do not publish different sets at once.
func (r *Rules) change(ctx context.Context, fn func(ctx context.Context) error) error {
	return r.st.Exclusive(ctx, "rules", fn)
}

// unseen refuses to change a rule that somebody else changed after a person last looked at it. The zero time looks
// away.
func unseen(rule Rule, seen time.Time) error {
	if seen.IsZero() || rule.UpdatedAt.Equal(seen.Truncate(time.Microsecond)) {
		return nil
	}
	return fault.Conflict("%s changed this rule in the meantime, load it again", rule.UpdatedBy)
}

// Save keeps the draft of a rule. Without an id it makes a new rule, named as the form says. Seen is when the rule was
// last changed as far as the person knows.
func (r *Rules) Save(ctx context.Context, by, id string, form flow.Rule, seen time.Time) (Rule, error) {
	if err := form.Named(); err != nil {
		return Rule{}, fault.Invalid("%s", err.Error())
	}
	if id != "" && form.Name != id {
		return Rule{}, fault.Invalid("the name of a saved rule stays %s, make a new rule for another name", id)
	}
	if err := r.change(ctx, func(ctx context.Context) error { return r.save(ctx, by, id, form, seen) }); err != nil {
		return Rule{}, err
	}
	return r.Get(ctx, form.Name)
}

// save writes the draft.
func (r *Rules) save(ctx context.Context, by, id string, form flow.Rule, seen time.Time) error {
	row, err := r.st.Get(ctx, rulesTable, form.Name)
	if err != nil {
		return err
	}
	there := row != nil && store.Str(row, "state") != Deleted
	switch {
	case id == "" && there:
		return fault.Conflict("there is a rule %s already, choose another name", form.Name)
	case id != "" && !there:
		return fault.NotFound("there is no rule %s", id)
	}
	if there {
		if err := unseen(ruleOf(row), seen); err != nil {
			return err
		}
	}
	now := store.Now()
	vals := store.Row{"title": cmp.Or(form.Title, form.Name), "summary": form.Summary, "draft": form.Text(),
		"updated_at": now, "updated_by": by}
	if there && store.Str(row, "source") == form.Text() {
		vals["draft"] = nil
	}
	kind := "saved"
	if !there {
		kind = "created"
		vals["state"], vals["note"], vals["source"] = Draft, "", ""
		vals["created_at"], vals["created_by"] = now, by
		if row == nil {
			vals["version"] = 0
		}
	}
	if err := put(ctx, r.st, rulesTable, form.Name, vals); err != nil {
		return err
	}
	return r.note(ctx, "rule:"+form.Name, kind, by, "")
}

// set changes a rule.
func (r *Rules) set(ctx context.Context, id, by string, vals store.Row) error {
	vals["updated_at"], vals["updated_by"] = store.Now(), by
	_, err := r.st.Update(ctx, rulesTable, expr.Eq("id", id), "", vals)
	return err
}

// Publishing says how a rule is published. With Now it also starts for what the graph holds already. With Drop the
// runs that were held while it was paused end, else they go on. Seen is when the rule was last changed as far as the
// person knows.
type Publishing struct {
	Now  bool
	Drop bool
	Seen time.Time
}

// Publish makes the draft of a rule live, and says how many runs Now gave. The rule is live here before the graph
// matches against it, so there is never a match of a rule that nobody knows.
func (r *Rules) Publish(ctx context.Context, by, id string, o Publishing) (Rule, int, error) {
	r.catchUp(ctx)
	w, _, err := r.world(ctx)
	if err != nil {
		return Rule{}, 0, err
	}
	g, err := r.graph(ctx)
	if err != nil {
		return Rule{}, 0, err
	}
	var def flow.Def
	err = r.change(ctx, func(ctx context.Context) error {
		var err error
		def, err = r.goLive(ctx, g, w, by, id, o)
		return err
	})
	if err != nil {
		return Rule{}, 0, err
	}
	if err := r.hand(ctx, w); err != nil {
		return Rule{}, 0, err
	}
	if err := r.release(ctx, id, o.Drop); err != nil {
		return Rule{}, 0, err
	}
	started := 0
	if o.Now {
		if started, err = g.StartNow(ctx, def, 2*maxStart); err != nil {
			return Rule{}, 0, fmt.Errorf("the rule is live, but it did not start for what holds: %w", err)
		}
	}
	r.catchUp(ctx)
	if _, err := r.st.Update(ctx, rulesTable, expr.Eq("id", id), "", store.Row{"live_since": store.Now()}); err != nil {
		return Rule{}, 0, err
	}
	rule, err := r.Get(ctx, id)
	return rule, started, err
}

// goLive writes that the newest text of a rule is live, and gives what the rule waits for.
func (r *Rules) goLive(ctx context.Context, g Graph, w flow.World, by, id string, o Publishing) (flow.Def, error) {
	rule, err := r.row(ctx, id)
	if err != nil {
		return flow.Def{}, err
	}
	if err := unseen(rule, o.Seen); err != nil {
		return flow.Def{}, err
	}
	checked, problems := inspect(rule.text, w)
	if len(problems) > 0 {
		return flow.Def{}, fault.Invalid("%s", problems.Error())
	}
	if o.Now {
		n, err := g.WouldStart(ctx, checked.Def(rule.Version))
		if err != nil {
			return flow.Def{}, err
		}
		if n > maxStart {
			return flow.Def{}, fault.Invalid("the rule would start for %d things that are already in the graph, "+
				"the most is %d", n, maxStart)
		}
	}
	if rule.Changed || rule.Version == 0 {
		rule.Version++
		if _, err := r.st.Insert(ctx, versionsTable, store.Row{"id": versionID(id, rule.Version), "rule_id": id,
			"version": rule.Version, "source": checked.Text(), "published_at": store.Now(),
			"published_by": by}); err != nil {
			return flow.Def{}, err
		}
	}
	if err := r.set(ctx, id, by, store.Row{"state": Live, "note": "", "version": rule.Version,
		"source": checked.Text(), "draft": nil}); err != nil {
		return flow.Def{}, err
	}
	return checked.Def(rule.Version), r.note(ctx, "rule:"+id, "published", by,
		fmt.Sprintf("version %d", rule.Version))
}

// hand gives the graph every live rule. When that fails the scope is remembered, and catchUp does it.
func (r *Rules) hand(ctx context.Context, w flow.World) error {
	err := r.change(ctx, func(ctx context.Context) error { return r.publishSet(ctx, w) })
	if err != nil {
		r.behind.Store(r.st.Scope(), true)
		return err
	}
	r.behind.Delete(r.st.Scope())
	return nil
}

// versionID names a version.
func versionID(rule string, version int) string {
	return fmt.Sprintf("%s@%d", rule, version)
}

// publishSet gives the graph every live rule. One that does not fit the ontology or the connections any more is
// paused, so it cannot hold up the others.
func (r *Rules) publishSet(ctx context.Context, w flow.World) error {
	rows, err := r.st.Rows(ctx, rulesTable, store.Query{Where: expr.Eq("state", Live),
		Order: []expr.Order{expr.Asc("id")}})
	if err != nil {
		return err
	}
	defs := []flow.Def{}
	for _, row := range rows {
		rule := ruleOf(row)
		checked, problems := inspect(store.Str(row, "source"), w)
		if len(problems) > 0 {
			if err := r.stop(ctx, rule.ID, itself, "It no longer fits: "+problems.Error()); err != nil {
				return err
			}
			continue
		}
		defs = append(defs, checked.Def(rule.Version))
	}
	g, err := r.graph(ctx)
	if err != nil {
		return err
	}
	return g.Publish(ctx, defs)
}

// stop writes that a rule is paused, and holds its runs.
func (r *Rules) stop(ctx context.Context, id, by, why string) error {
	if err := r.set(ctx, id, by, store.Row{"state": Paused, "note": why}); err != nil {
		return err
	}
	if _, err := r.st.Update(ctx, runsTable, expr.And(expr.Eq("rule_id", id), expr.Eq("state", RunWaiting)), "",
		store.Row{"state": RunHeld, "updated_at": store.Now()}); err != nil {
		return err
	}
	return r.note(ctx, "rule:"+id, "paused", by, why)
}

// Sync gives the graph the live rules again. It repairs a set that could not be published, and pauses rules that no
// longer fit the ontology.
func (r *Rules) Sync(ctx context.Context) error {
	w, _, err := r.world(ctx)
	if err != nil {
		return err
	}
	return r.hand(ctx, w)
}

// Pause stops a rule. Its open runs stay where they are until it is published again.
func (r *Rules) Pause(ctx context.Context, by, id, why string) (Rule, error) {
	return r.leave(ctx, id, func(ctx context.Context, rule Rule) error {
		if rule.State != Live {
			return fault.Conflict("the rule is not live")
		}
		return r.stop(ctx, id, by, why)
	})
}

// Delete takes a rule away. Its open runs end, and its history stays.
func (r *Rules) Delete(ctx context.Context, by, id string) error {
	_, err := r.leave(ctx, id, func(ctx context.Context, _ Rule) error {
		if err := r.set(ctx, id, by, store.Row{"state": Deleted, "note": "", "draft": nil}); err != nil {
			return err
		}
		if _, err := r.st.Update(ctx, runsTable, expr.And(expr.Eq("rule_id", id), expr.In("state", open...)), "",
			store.Row{"state": RunStopped, "updated_at": store.Now()}); err != nil {
			return err
		}
		return r.note(ctx, "rule:"+id, "deleted", by, "")
	})
	return err
}

// leave changes a rule so that it is not live any more, and publishes the rest.
func (r *Rules) leave(ctx context.Context, id string, fn func(ctx context.Context, rule Rule) error) (Rule, error) {
	w, _, err := r.world(ctx)
	if err != nil {
		return Rule{}, err
	}
	var rule Rule
	err = r.change(ctx, func(ctx context.Context) error {
		var err error
		if rule, err = r.row(ctx, id); err != nil {
			return err
		}
		return fn(ctx, rule)
	})
	if err != nil {
		return Rule{}, err
	}
	if err := r.hand(ctx, w); err != nil {
		return Rule{}, err
	}
	if rule, err = r.row(ctx, id); err == nil {
		look(&rule, w)
	}
	if rule.ID == "" {
		return rule, nil
	}
	return rule, err
}

// Restore makes an earlier version the draft of a rule.
func (r *Rules) Restore(ctx context.Context, by, id string, version int) (Rule, error) {
	row, err := r.st.Get(ctx, versionsTable, versionID(id, version))
	if err != nil {
		return Rule{}, err
	}
	if row == nil {
		return Rule{}, fault.NotFound("rule %s has no version %d", id, version)
	}
	form, err := flow.Read(store.Str(row, "source"))
	if err != nil {
		return Rule{}, fault.Invalid("%s", err.Error())
	}
	return r.Save(ctx, by, id, form, time.Time{})
}

// uses lists the live rules that have such a step.
func (r *Rules) uses(ctx context.Context, such func(flow.Step) bool) ([]string, error) {
	rows, err := r.st.Rows(ctx, rulesTable, store.Query{Where: expr.Eq("state", Live)})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, row := range rows {
		if rule, err := flow.Read(store.Str(row, "source")); err == nil && slices.ContainsFunc(rule.Steps, such) {
			out = append(out, store.Str(row, "id"))
		}
	}
	return out, nil
}

// Resume publishes the live rules again, takes the matches that were left and ends the waiting of runs whose job is
// dead, when the scope has rules at all. A process calls it when it starts to work.
func (r *Rules) Resume(ctx context.Context) error {
	n, err := r.st.Count(ctx, rulesTable, expr.Ne("state", Draft))
	if err != nil || n == 0 {
		return err
	}
	if err := r.Sync(ctx); err != nil {
		return err
	}
	if err := r.revive(ctx); err != nil {
		return err
	}
	_, err = r.Follow(ctx)
	return err
}

// Check says what is wrong with a rule. Nothing is kept.
func (r *Rules) Check(ctx context.Context, rule flow.Rule) (flow.Problems, error) {
	w, _, err := r.world(ctx)
	if err != nil {
		return nil, err
	}
	return flow.Check(rule, w), nil
}

// Erasing a namespace: its rules, their runs and its connections, with the secrets that are kept elsewhere.

// Erase deletes everything the service holds in its scope, history included.
func (r *Rules) Erase(ctx context.Context) error {
	all, err := r.connections(ctx)
	if err != nil {
		return err
	}
	for _, c := range all {
		if !c.Secret {
			continue
		}
		if err := r.o.Secrets.Delete(ctx, r.st.Scope(), c.Name); err != nil {
			return err
		}
	}
	return r.st.Clear(ctx)
}

// examples are the rules to start a new one from.
var examples = func() (out []flow.Rule) {
	if err := json.Unmarshal(exampleFile, &out); err != nil {
		panic(err)
	}
	return out
}()

//go:embed examples.json
var exampleFile []byte

// The argus.rules.v1.RulesService handler. The messages have the fields of the types of this package under the same
// names, so each is carried over as JSON.

// The access actions of RulesService. Looking needs the right to read the ontology. Everything that changes a rule, a
// run needs a right of its own, since a rule can send what the graph knows to places outside. Which places those are is
// a setting, and connections hold keys, so they need the right to manage settings.

// Calls are the procedures that the domain serves, each with the right it takes.
func (r *Rules) Calls() []rpc.Mount {
	keep, manage, read := access.RulesManage, access.SettingsManage, access.OntologyRead
	return []rpc.Mount{
		rpc.Call(rulesv1connect.RulesServiceListRulesProcedure, read,
			rpc.Into[rulesv1.ListRulesResponse](rpc.On(r.For,
				func(r *Rules, ctx context.Context, _ *rulesv1.ListRulesRequest) (any, error) {
					all, err := r.List(ctx)
					return fields{"rules": all}, err
				}))),
		rpc.Call(rulesv1connect.RulesServiceGetRuleProcedure, read,
			rpc.Into[rulesv1.Rule](rpc.On(r.For,
				func(r *Rules, ctx context.Context, m *rulesv1.GetRuleRequest) (any, error) {
					return r.Get(ctx, m.GetId())
				}))),
		rpc.Call(rulesv1connect.RulesServiceGetHistoryProcedure, read,
			rpc.Into[rulesv1.GetHistoryResponse](rpc.On(r.For,
				func(r *Rules, ctx context.Context, m *rulesv1.GetHistoryRequest) (any, error) {
					vs, es, err := r.History(ctx, m.GetId())
					return fields{"versions": vs, "entries": es}, err
				}))),
		rpc.Call(rulesv1connect.RulesServiceWhyProcedure, read,
			rpc.Into[rulesv1.WhyResponse](rpc.On(r.For,
				func(r *Rules, ctx context.Context, m *rulesv1.WhyRequest) (any, error) {
					out, err := r.Why(ctx, m.GetEntity())
					return fields{"changes": out}, err
				}))),
		rpc.Call(rulesv1connect.RulesServiceGetCatalogProcedure, read,
			rpc.Into[rulesv1.Catalog](rpc.On(r.For,
				func(r *Rules, ctx context.Context, _ *rulesv1.GetCatalogRequest) (any, error) {
					return r.Catalog(ctx)
				}))),
		rpc.Call(rulesv1connect.RulesServiceListRunsProcedure, read,
			rpc.Into[rulesv1.ListRunsResponse](rpc.On(r.For,
				func(r *Rules, ctx context.Context, m *rulesv1.ListRunsRequest) (any, error) {
					runs, err := r.Runs(ctx, RunFilter{Rule: m.GetRule(), State: m.GetState(), Before: m.GetBefore(),
						Limit: int(m.GetLimit())})
					return fields{"runs": runs}, err
				}))),
		rpc.Call(rulesv1connect.RulesServiceGetRunProcedure, read,
			rpc.Into[rulesv1.GetRunResponse](rpc.On(r.For,
				func(r *Rules, ctx context.Context, m *rulesv1.GetRunRequest) (any, error) {
					run, steps, err := r.Run(ctx, m.GetId())
					return fields{"run": run, "steps": steps}, err
				}))),
		rpc.Call(rulesv1connect.RulesServiceListConnectionsProcedure, read,
			rpc.Into[rulesv1.ListConnectionsResponse](rpc.On(r.For,
				func(r *Rules, ctx context.Context, _ *rulesv1.ListConnectionsRequest) (any, error) {
					all, err := r.Connections(ctx)
					return fields{"connections": all}, err
				}))),
		rpc.Call(rulesv1connect.RulesServiceCheckRuleProcedure, keep,
			rpc.Into[rulesv1.CheckRuleResponse](rpc.On(r.For,
				func(r *Rules, ctx context.Context, m *rulesv1.CheckRuleRequest) (any, error) {
					form, err := formIn(m.GetForm())
					if err != nil {
						return nil, err
					}
					problems, err := r.Check(ctx, form)
					return fields{"problems": problems}, err
				}))),
		rpc.Call(rulesv1connect.RulesServiceTryRuleProcedure, keep,
			rpc.Into[rulesv1.TryRuleResponse](rpc.On(r.For,
				func(r *Rules, ctx context.Context, m *rulesv1.TryRuleRequest) (any, error) {
					form, err := formIn(m.GetForm())
					if err != nil {
						return nil, err
					}
					return r.Try(ctx, form, m.GetEntity())
				}))),
		rpc.Call(rulesv1connect.RulesServiceSaveRuleProcedure, keep,
			rpc.Into[rulesv1.Rule](rpc.On(r.For,
				func(r *Rules, ctx context.Context, m *rulesv1.SaveRuleRequest) (any, error) {
					form, err := formIn(m.GetForm())
					if err != nil {
						return nil, err
					}
					return r.Save(ctx, who(ctx), m.GetId(), form, seenAt(m.GetSeen()))
				}))),
		rpc.Call(rulesv1connect.RulesServicePublishRuleProcedure, keep,
			rpc.Into[rulesv1.PublishRuleResponse](rpc.On(r.For,
				func(r *Rules, ctx context.Context, m *rulesv1.PublishRuleRequest) (any, error) {
					rule, n, err := r.Publish(ctx, who(ctx), m.GetId(), Publishing{Now: m.GetNow(), Drop: m.GetDrop(),
						Seen: seenAt(m.GetSeen())})
					return fields{"rule": rule, "started": n}, err
				}))),
		rpc.Call(rulesv1connect.RulesServicePauseRuleProcedure, keep,
			rpc.Into[rulesv1.Rule](rpc.On(r.For,
				func(r *Rules, ctx context.Context, m *rulesv1.PauseRuleRequest) (any, error) {
					return r.Pause(ctx, who(ctx), m.GetId(), m.GetWhy())
				}))),
		rpc.Call(rulesv1connect.RulesServiceDeleteRuleProcedure, keep,
			rpc.Into[rulesv1.DeleteRuleResponse](rpc.On(r.For,
				func(r *Rules, ctx context.Context, m *rulesv1.DeleteRuleRequest) (any, error) {
					return fields{"removed": m.GetId()}, r.Delete(ctx, who(ctx), m.GetId())
				}))),
		rpc.Call(rulesv1connect.RulesServiceRestoreRuleProcedure, keep,
			rpc.Into[rulesv1.Rule](rpc.On(r.For,
				func(r *Rules, ctx context.Context, m *rulesv1.RestoreRuleRequest) (any, error) {
					return r.Restore(ctx, who(ctx), m.GetId(), int(m.GetVersion()))
				}))),
		rpc.Call(rulesv1connect.RulesServiceAnswerRunProcedure, keep,
			rpc.Into[rulesv1.GetRunResponse](rpc.On(r.For,
				func(r *Rules, ctx context.Context, m *rulesv1.AnswerRunRequest) (any, error) {
					run, steps, err := r.Answer(ctx, who(ctx), m.GetId(), m.GetAnswer())
					return fields{"run": run, "steps": steps}, err
				}))),
		rpc.Call(rulesv1connect.RulesServiceOfferToolsProcedure, manage,
			rpc.Into[rulesv1.OfferToolsResponse](rpc.On(r.For,
				func(r *Rules, ctx context.Context, m *rulesv1.PutConnectionRequest) (any, error) {
					tools, err := r.Offer(ctx, connectionIn(m))
					return fields{"tools": tools}, err
				}))),
		rpc.Call(rulesv1connect.RulesServicePutConnectionProcedure, manage,
			rpc.Into[rulesv1.Connection](rpc.On(r.For,
				func(r *Rules, ctx context.Context, m *rulesv1.PutConnectionRequest) (any, error) {
					return r.Connect(ctx, who(ctx), connectionIn(m))
				}))),
		rpc.Call(rulesv1connect.RulesServiceDeleteConnectionProcedure, manage,
			rpc.Into[rulesv1.DeleteConnectionResponse](rpc.On(r.For,
				func(r *Rules, ctx context.Context, m *rulesv1.DeleteConnectionRequest) (any, error) {
					return fields{"removed": m.GetName()}, r.Disconnect(ctx, who(ctx), m.GetName())
				}))),
	}
}

// who is the caller, by the name they go by.
func who(ctx context.Context) string {
	p, _ := access.PrincipalOf(ctx)
	return cmp.Or(rpc.NameOf(ctx), p.Subject, "reviewer")
}

// fields is a message under the names of its fields.
type fields map[string]any

// seenAt reads when a person last saw a rule change, the zero time when they do not say.
func seenAt(t *timestamppb.Timestamp) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.AsTime()
}

// formIn reads the form of a request.
func formIn(m *rulesv1.Form) (flow.Rule, error) {
	var out flow.Rule
	b, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(m)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(b, &out)
}

// connectionIn reads a connection to save.
func connectionIn(m *rulesv1.PutConnectionRequest) ConnectionIn {
	return ConnectionIn{Name: m.GetName(), Kind: m.GetKind(), URL: m.GetUrl(), Secret: m.Secret, Tools: m.GetTools()}
}

// What automations report to telemetry.

// actionName is the name of an action for a metric. The tool of a connected server has a name somebody else chose, with
// an address in it, so all of those are reported as one.
func actionName(tool string) string {
	if strings.HasPrefix(tool, "mcp ") {
		return "connected-tool"
	}
	return tool
}

// acted reports a call that a run made.
func acted(ctx context.Context, tool string, start time.Time, err error) {
	tags := map[string]string{"action": actionName(tool), "outcome": "ok"}
	if err != nil {
		tags["outcome"] = "failed"
	}
	telemetry.Count("argus.rules.actions", 1, tags)
	telemetry.Timed(ctx, "argus.rules.action.latency", start, tags)
}

// came reports runs that came to a state. One that goes on by itself has no outcome yet.
func came(state string, runs int) {
	if runs == 0 || state == "" || state == RunWaiting {
		return
	}
	telemetry.Count("argus.rules.runs", float64(runs), map[string]string{"outcome": state})
}

// The borders of the rules service. It reaches the graph only through Graph, and whatever it does goes through
// rules.Source. Neither side knows how rules are kept or run.

// Graph is the graph of one scope as the rules service sees it. Package rulestest holds the contract an
// implementation must meet.
type Graph interface {
	Facts
	// Vocabulary gives the classes and properties rules can name.
	Vocabulary(ctx context.Context) (flow.Vocabulary, error)
	// Publish makes these the rules that every later change is matched against, in the save that makes the change.
	Publish(ctx context.Context, defs []flow.Def) error
	// Matches lists the matches that were not taken yet, the oldest first. A match is there if and only if its change
	// was saved.
	Matches(ctx context.Context, limit int) ([]Match, error)
	// Take forgets a match.
	Take(ctx context.Context, id string) error
	// Stands tells whether a change is still how things are.
	Stands(ctx context.Context, change json.RawMessage) (bool, error)
	// Past lists the last changes, of one entity or of the whole graph, the newest first.
	Past(ctx context.Context, entity string, limit int) ([]Event, error)
	// WouldStart counts what already holds and fits a rule.
	WouldStart(ctx context.Context, def flow.Def) (int, error)
	// StartNow matches what already holds against a rule, and fails when that gives more than limit matches.
	StartNow(ctx context.Context, def flow.Def, limit int) (int, error)
}

// Match is a rule that a change started. Change is only read by the graph again. Data is what the rule sees.
type Match struct {
	ID      string
	Rule    string
	Version int
	Change  json.RawMessage
	Data    map[string]any
	Due     time.Time
	// Holds is set for a match of what held already when the rule was published.
	Holds bool
}

// Event is a change that happened.
type Event struct {
	At   time.Time
	Data map[string]any
}

// Graphs gives the graph of a scope.
type Graphs func(ctx context.Context, s scope.Scope) (Graph, error)

// Runs: one per match. A run is kept as the change it started from and what each of its steps did, so it can go on
// from there on any machine, and a person can see what it did.

// JobKind is the kind of the jobs that take runs on.
const JobKind = "rules.run"

// The states of a run. A held run belongs to a paused rule and goes on when the rule is published again. A stale run
// ended because its change is not true any more.
const (
	RunWaiting  = "waiting"
	RunHeld     = "held"
	RunAsks     = "asks"
	RunFailed   = "failed"
	RunFinished = "finished"
	RunStale    = "stale"
	RunStopped  = "stopped"
)

// open are the states of runs that are not over.
var open = []string{RunWaiting, RunHeld, RunAsks}

// jobTries is how often a job is tried again when the service itself fails, as when a database is away.
const jobTries = 25

// Run is a run as people see it.
type Run struct {
	ID      string         `json:"id"`
	Rule    string         `json:"rule"`
	Version int            `json:"version"`
	State   string         `json:"state"`
	About   string         `json:"about"`
	Event   map[string]any `json:"event"`
	// Step is the step a run asks about, failed at or waits in.
	Step      string      `json:"step"`
	Fault     *flow.Error `json:"fault"`
	Due       time.Time   `json:"due"`
	CreatedAt time.Time   `json:"created_at"`
	UpdatedAt time.Time   `json:"updated_at"`

	turn   int64
	tries  int64
	begins time.Time
	change json.RawMessage
}

// runOf reads a row.
func runOf(row store.Row) (Run, error) {
	out := Run{ID: store.Str(row, "id"), Rule: store.Str(row, "rule_id"), Version: int(store.Int(row, "rule_version")),
		State: store.Str(row, "state"), About: store.Str(row, "about"), Step: store.Str(row, "step"),
		Due: timeOf(row, "due"), CreatedAt: timeOf(row, "created_at"), UpdatedAt: timeOf(row, "updated_at"),
		turn: store.Int(row, "turn"), tries: store.Int(row, "tries"), begins: timeOf(row, "begins")}
	var err error
	if row["change"] != nil {
		out.change, err = json.Marshal(row["change"])
	}
	return out, errors.Join(err, into(row, "event", &out.Event), into(row, "fault", &out.Fault))
}

// RunFilter picks runs.
type RunFilter struct {
	Rule   string
	State  string
	Before string
	Limit  int
}

// Runs lists runs, the newest first. Before is the id of the last run of the page before.
func (r *Rules) Runs(ctx context.Context, f RunFilter) ([]Run, error) {
	r.catchUp(ctx)
	var parts []expr.Expr
	if f.Rule != "" {
		parts = append(parts, expr.Eq("rule_id", f.Rule))
	}
	if f.State != "" {
		parts = append(parts, expr.Eq("state", f.State))
	}
	if f.Before != "" {
		row, err := r.st.Get(ctx, runsTable, f.Before)
		if err != nil || row == nil {
			return []Run{}, err
		}
		at := store.Str(row, "created_at")
		parts = append(parts, expr.Or(expr.Lt("created_at", at),
			expr.And(expr.Eq("created_at", at), expr.Lt("id", f.Before))))
	}
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}
	rows, err := r.st.Rows(ctx, runsTable, store.Query{Where: expr.And(parts...), Limit: f.Limit,
		Order: []expr.Order{expr.Desc("created_at"), expr.Desc("id")}})
	if err != nil {
		return nil, err
	}
	out := make([]Run, len(rows))
	for i, row := range rows {
		if out[i], err = runOf(row); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Run reads a run with what its steps did.
func (r *Rules) Run(ctx context.Context, id string) (Run, []flow.Entry, error) {
	row, err := r.st.Get(ctx, runsTable, id)
	if err != nil {
		return Run{}, nil, err
	}
	if row == nil {
		return Run{}, nil, fault.NotFound("there is no run %s", id)
	}
	run, err := runOf(row)
	if err != nil {
		return Run{}, nil, err
	}
	es, err := journal{st: r.st, run: id}.Entries(ctx)
	return run, es, err
}

// journal keeps the entries of a run in the database.
type journal struct {
	st  *store.Store
	run string
}

var _ flow.Journal = journal{}

// Entries lists the entries in the order they were first written.
func (j journal) Entries(ctx context.Context) ([]flow.Entry, error) {
	rows, err := j.st.Rows(ctx, stepsTable, store.Query{Where: expr.Eq("run_id", j.run),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	out := make([]flow.Entry, len(rows))
	for i, row := range rows {
		if err := into(row, "entry", &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// id names an entry.
func (j journal) id(key string) string {
	return j.run + key
}

// Put writes an entry over the one with the same key.
func (j journal) Put(ctx context.Context, e flow.Entry) error {
	n, err := j.st.Update(ctx, stepsTable, expr.Eq("id", j.id(e.Key)), "", store.Row{"entry": e})
	if err != nil || n > 0 {
		return err
	}
	_, err = j.st.Insert(ctx, stepsTable, store.Row{"id": j.id(e.Key), "run_id": j.run, "entry": e,
		"created_at": store.Now()})
	return err
}

// Drop forgets an entry.
func (j journal) Drop(ctx context.Context, key string) error {
	_, err := j.st.Delete(ctx, stepsTable, expr.Eq("id", j.id(key)))
	return err
}

// Follow takes the matches of the scope and makes a run of each. It can stop anywhere and be called at the same time
// from several places: a run is named after its match, and its job has a key, so neither is made twice.
func (r *Rules) Follow(ctx context.Context) (_ int, err error) {
	ctx, done := telemetry.Work(ctx, "rules", "match")
	defer func() { done(err) }()
	g, err := r.graph(ctx)
	if err != nil {
		return 0, err
	}
	total := 0
	for {
		ms, err := g.Matches(ctx, 100)
		if err != nil || len(ms) == 0 {
			return total, err
		}
		for _, m := range ms {
			if err := r.begin(ctx, m); err != nil {
				return total, err
			}
			if err := g.Take(ctx, m.ID); err != nil {
				return total, err
			}
			total++
		}
	}
}

// begin makes the run of a match. The run of a paused rule is held, and that of a deleted one is not made.
func (r *Rules) begin(ctx context.Context, m Match) error {
	id := "run_" + m.ID
	row, err := r.st.Get(ctx, runsTable, id)
	if err != nil {
		return err
	}
	if row != nil {
		if store.Str(row, "state") != RunWaiting {
			return nil
		}
		return r.enqueue(ctx, id, 1, m.Due)
	}
	rule, err := r.row(ctx, m.Rule)
	if errors.Is(err, fault.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	state := RunWaiting
	if rule.State != Live {
		state = RunHeld
	} else if calm, err := r.calm(ctx, rule, m); err != nil {
		return err
	} else if !calm {
		state = RunHeld
	}
	if err := r.insertRun(ctx, id, state, m); err != nil {
		return err
	}
	switch state {
	case RunWaiting:
		return r.enqueue(ctx, id, 1, m.Due)
	case RunHeld:
		return r.recheck(ctx, m.Rule)
	}
	return nil
}

// recheck releases what was just held when the rule went live in the meantime.
func (r *Rules) recheck(ctx context.Context, rule string) error {
	now, err := r.row(ctx, rule)
	if errors.Is(err, fault.ErrNotFound) || err == nil && now.State != Live {
		return nil
	}
	if err != nil {
		return err
	}
	return r.release(ctx, rule, false)
}

// atFilter is where a run of version 0.3.0 stopped when the condition of its rule could not be worked out. It has
// nothing that could run again.
const atFilter = "/schedule/on"

// insertRun writes a new run. Its clock begins when its change is due. When somebody else took the match at the same
// moment, the run is there already.
func (r *Rules) insertRun(ctx context.Context, id, state string, m Match) error {
	subject, _ := m.Data["subject"].(map[string]any)
	about, _ := subject["name"].(string)
	now := store.Now()
	row := store.Row{"id": id, "rule_id": m.Rule, "rule_version": m.Version, "state": state, "about": about,
		"change": m.Change, "event": m.Data, "turn": 1, "tries": 0, "step": "", "fault": nil,
		"due":    bitemporal.Micros(m.Due),
		"begins": max(now, bitemporal.Micros(m.Due)), "created_at": now, "updated_at": now}
	_, err := r.st.Insert(ctx, runsTable, row)
	if err == nil {
		came(state, 1)
		return nil
	}
	if there, again := r.st.Get(ctx, runsTable, id); again == nil && there != nil {
		return nil
	}
	return err
}

// calm tells whether a rule may start another run. One that starts more than Options.PerHour in an hour is
// paused, since something is wrong with it, or with what is being loaded. What held already when a person published the
// rule does not count, and publishing it again starts a new count.
func (r *Rules) calm(ctx context.Context, rule Rule, m Match) (bool, error) {
	if m.Holds {
		return true, nil
	}
	since := r.o.Now().Add(-time.Hour)
	if rule.since.After(since) {
		since = rule.since
	}
	n, err := r.st.Count(ctx, runsTable, expr.And(expr.Eq("rule_id", rule.ID),
		expr.Ge("created_at", bitemporal.Micros(since))))
	if err != nil || n < r.perHour {
		return err == nil, err
	}
	slog.WarnContext(ctx, "a rule was paused, it started too often", "rule", rule.ID, "runs", n)
	return false, r.halt(ctx, rule.ID, fmt.Sprintf("It started %d times within an hour. Its runs are held.", n))
}

// halt pauses a rule that is live, on the service's own account.
func (r *Rules) halt(ctx context.Context, id, why string) error {
	_, err := r.Pause(ctx, itself, id, why)
	if errors.Is(err, fault.ErrConflict) || errors.Is(err, fault.ErrNotFound) {
		return nil
	}
	return err
}

// ticket is what the job of a run carries. The turn counts how often the run was taken on, so a job that comes late
// changes nothing.
type ticket struct {
	Run  string `json:"run"`
	Turn int64  `json:"turn"`
}

// jobKey is the key of the one job that takes a run on at a turn.
func jobKey(run string, turn int64) string {
	return fmt.Sprintf("%s:%d", run, turn)
}

// enqueue makes the job that takes a run on at a time.
func (r *Rules) enqueue(ctx context.Context, run string, turn int64, at time.Time) error {
	b, err := json.Marshal(ticket{Run: run, Turn: turn})
	if err != nil {
		return err
	}
	return jobs.Once(ctx, r.o.Jobs, r.st.Scope(), jobs.Job{Kind: JobKind, Payload: b, RunAfter: at,
		DedupeKey: jobKey(run, turn), MaxAttempts: jobTries})
}

// giveUp marks a run failed whose job will not be tried again, so that a person can let it go on. The step stays empty,
// since nothing that the run did is to be done again.
func (r *Rules) giveUp(ctx context.Context, run Run, why string) error {
	return r.end(ctx, run, store.Row{"state": RunFailed, "step": "", "fault": flow.Fault("runtime",
		http.StatusInternalServerError, "The run could not go on, however often it was tried", why)})
}

// revive looks after the runs that should have gone on by now and whose job is dead, as when the database was away for
// as long as a job is tried.
func (r *Rules) revive(ctx context.Context) error {
	rows, err := r.st.Rows(ctx, runsTable, store.Query{Where: expr.And(expr.Eq("state", RunWaiting),
		expr.Lt("due", bitemporal.Micros(r.o.Now())))})
	if err != nil {
		return err
	}
	for _, row := range rows {
		run, err := runOf(row)
		if err != nil {
			return err
		}
		id, err := r.o.Jobs.Find(ctx, r.st.Scope(), JobKind, jobKey(run.ID, run.turn))
		if errors.Is(err, jobs.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		j, err := r.o.Jobs.Get(ctx, r.st.Scope().Tenant, id)
		if err != nil {
			return err
		}
		if j.State != jobs.Dead {
			continue
		}
		if err := r.giveUp(ctx, run, j.LastError); err != nil {
			return err
		}
	}
	return nil
}

// next makes the job of the next turn and then moves the run on. When the second step is missed, the job of this turn
// comes back and does the same again.
func (r *Rules) next(ctx context.Context, run Run, at time.Time, vals store.Row) (bool, error) {
	return r.to(ctx, run, run.turn+1, at, vals)
}

// to makes the job of a later turn and moves the run there.
func (r *Rules) to(ctx context.Context, run Run, turn int64, at time.Time, vals store.Row) (bool, error) {
	if err := r.enqueue(ctx, run.ID, turn, at); err != nil {
		return false, err
	}
	vals["turn"], vals["due"], vals["state"] = turn, bitemporal.Micros(at), RunWaiting
	return r.moved(ctx, run, vals)
}

// moved changes a run that is still as it was read, and tells whether it was. So a person who stops a run wins over
// the turn that is on its way.
func (r *Rules) moved(ctx context.Context, run Run, vals store.Row) (bool, error) {
	vals["updated_at"] = store.Now()
	n, err := r.st.Update(ctx, runsTable, expr.And(expr.Eq("id", run.ID), expr.Eq("turn", run.turn),
		expr.Eq("state", run.State)), "", vals)
	if err == nil {
		came(store.Str(vals, "state"), n)
	}
	return n > 0, err
}

// released is how many turns release moves a run on.
const released = 2

// release lets the held runs of a rule go on, or ends them. It skips a turn, since the job of the next one may be made
// already when the rule was paused in the middle of a turn.
func (r *Rules) release(ctx context.Context, rule string, drop bool) error {
	where := expr.And(expr.Eq("rule_id", rule), expr.Eq("state", RunHeld))
	if drop {
		n, err := r.st.Update(ctx, runsTable, where, "", store.Row{"state": RunStopped, "updated_at": store.Now()})
		if err == nil {
			came(RunStopped, n)
		}
		return err
	}
	rows, err := r.st.Rows(ctx, runsTable, store.Query{Where: where, Order: []expr.Order{expr.Asc("created_at")}})
	if err != nil {
		return err
	}
	for _, row := range rows {
		run, err := runOf(row)
		if err != nil {
			return err
		}
		at := r.o.Now()
		if run.Due.After(at) {
			at = run.Due
		}
		if _, err := r.to(ctx, run, run.turn+released, at, store.Row{"tries": 0}); err != nil {
			return err
		}
	}
	return nil
}

// The answers to a run that asks whether a call was carried out, and to one that failed.
const (
	AnswerSent  = "sent"
	AnswerAgain = "again"
	AnswerStop  = "stop"
)

// Answer goes on with a run that asks or failed: the call it stopped at was carried out, or it is to be made again, or
// the run is over.
func (r *Rules) Answer(ctx context.Context, by, id, answer string) (Run, []flow.Entry, error) {
	run, es, err := r.Run(ctx, id)
	if err != nil {
		return Run{}, nil, err
	}
	if err := r.answer(ctx, run, es, answer); err != nil {
		return Run{}, nil, err
	}
	if err := r.note(ctx, "rule:"+run.Rule, "answered", by, id+": "+answer); err != nil {
		return Run{}, nil, err
	}
	return r.Run(ctx, id)
}

// repeatable tells whether the call that a run stopped at can be made again.
func (r Run) repeatable() bool {
	return (r.State == RunAsks || r.State == RunFailed) && r.change != nil && r.Step != atFilter
}

// answer carries an answer out.
func (r *Rules) answer(ctx context.Context, run Run, es []flow.Entry, answer string) error {
	j := journal{st: r.st, run: run.ID}
	at := slices.IndexFunc(es, func(e flow.Entry) bool { return e.Key == run.Step })
	var ok bool
	var err error
	switch {
	case answer == AnswerStop && slices.Contains(open, run.State):
		ok, err = r.moved(ctx, run, store.Row{"state": RunStopped})
	case answer == AnswerSent && run.State == RunAsks && at >= 0:
		e := es[at]
		e.Status, e.Fault = flow.Done, nil
		ok, err = r.after(ctx, run, j.Put(ctx, e))
	case answer == AnswerAgain && run.repeatable():
		ok, err = r.after(ctx, run, j.Drop(ctx, run.Step))
	case answer == AnswerAgain && run.State == RunFailed:
		return fault.Conflict("the condition of this run could not be worked out, there is nothing to run again")
	default:
		return fault.Conflict("a run that is %s cannot be answered with %s", run.State, answer)
	}
	if err == nil && !ok {
		return fault.Conflict("the run went on in the meantime, look at it again")
	}
	return err
}

// after moves a run on once its journal says what a person answered, unless that could not be written.
func (r *Rules) after(ctx context.Context, run Run, wrote error) (bool, error) {
	if wrote != nil {
		return false, wrote
	}
	return r.next(ctx, run, r.o.Now(), store.Row{"step": "", "fault": nil, "tries": 0})
}

// trim deletes the runs of a rule that ended long ago.
func (r *Rules) trim(ctx context.Context, rule string) error {
	rows, err := r.st.Rows(ctx, runsTable, store.Query{Cols: []string{"id"}, Limit: 200, Where: expr.And(
		expr.Eq("rule_id", rule), expr.Lt("updated_at", bitemporal.Micros(r.o.Now().Add(-r.keep))),
		expr.In("state", RunFinished, RunStale, RunStopped, RunFailed))})
	if err != nil || len(rows) == 0 {
		return err
	}
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = store.Str(row, "id")
	}
	if _, err := r.st.Delete(ctx, stepsTable, expr.In("run_id", ids...)); err != nil {
		return err
	}
	_, err = r.st.Delete(ctx, runsTable, expr.In("id", ids...))
	return err
}

// The tables of the rules service. A published version is never changed, and every action of a person is an event, so
// the history is complete without the version log.

// Schema is the database schema of the rules service.
const Schema = "rules"

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrations returns what makes the tables of the schema.
func Migrations() []fs.FS {
	return store.Migrations(migrationFiles, Tables()...)
}

var (
	rulesTable = &store.Table{Name: "rules", Unversioned: true, Columns: store.Cols("id", store.Text,
		"title", store.Text, "summary", store.Text, "state", store.Text, "note", store.Text, "version", store.Integer,
		"source", store.Text, "draft", store.Text, "created_at", store.Stamp, "created_by", store.Text,
		"updated_at", store.Stamp, "updated_by", store.Text, "live_since", store.Stamp)}
	versionsTable = &store.Table{Name: "rule_versions", Unversioned: true, Columns: store.Cols("id", store.Text,
		"rule_id", store.Text, "version", store.Integer, "source", store.Text, "published_at", store.Stamp,
		"published_by", store.Text)}
	eventsTable = &store.Table{Name: "rule_events", Unversioned: true, IDPrefix: "rev", Columns: store.Cols(
		"id", store.Text, "subject", store.Text, "kind", store.Text, "author", store.Text, "at", store.Stamp,
		"detail", store.Text)}
	runsTable = &store.Table{Name: "rule_runs", Unversioned: true, Columns: store.Cols("id", store.Text,
		"rule_id", store.Text, "rule_version", store.Integer, "state", store.Text, "about", store.Text,
		"change", store.JSON, "event", store.JSON, "turn", store.Integer, "tries", store.Integer, "step", store.Text,
		"fault", store.JSON, "due", store.Stamp, "begins", store.Stamp, "created_at", store.Stamp,
		"updated_at", store.Stamp)}
	stepsTable = &store.Table{Name: "rule_steps", Unversioned: true, Columns: store.Cols("id", store.Text,
		"run_id", store.Text, "entry", store.JSON, "created_at", store.Stamp)}
	connectionsTable = &store.Table{Name: "rule_connections", Unversioned: true, Columns: store.Cols("id", store.Text,
		"kind", store.Text, "url", store.Text, "tools", store.JSON, "secret", store.Boolean, "updated_at", store.Stamp,
		"updated_by", store.Text)}
	secretsTable = &store.Table{Name: "rule_secrets", Unversioned: true, Columns: store.Cols("id", store.Text,
		"sealed", store.Text)}
)

// Tables lists the tables.
func Tables() []*store.Table {
	return []*store.Table{rulesTable, versionsTable, eventsTable, runsTable, stepsTable, connectionsTable, secretsTable}
}

// timeOf reads a time of a row.
func timeOf(r store.Row, col string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, store.Str(r, col))
	return t.UTC()
}

// into reads a JSON column into v.
func into(r store.Row, col string, v any) error {
	if r[col] == nil {
		return nil
	}
	b, err := json.Marshal(r[col])
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// Trying a rule without sending anything, and asking why a rule did or did not start. Both look at changes that
// happened. Waits are skipped, reads of the graph are real, and every other call is only shown.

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
	c := flow.Change{Kind: kind, Property: property,
		Data: func(context.Context) (map[string]any, error) { return e.Data, nil }}
	list, _ := subject["classes"].([]any)
	for _, x := range list {
		if s, ok := x.(string); ok {
			c.Classes = append(c.Classes, s)
		}
	}
	return c
}

// Try plays a rule on the last changes of the graph, or of one entity.
func (r *Rules) Try(ctx context.Context, rule flow.Rule, entity string) (Trial, error) {
	out := Trial{Problems: flow.Problems{}, Plays: []Play{}, Misses: []Missed{}}
	w, as, err := r.world(ctx)
	if err != nil {
		return out, err
	}
	if out.Problems = flow.Check(rule, w); len(out.Problems) > 0 {
		return out, nil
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
		why, err := rule.Misfit(ctx, ChangeOf(e))
		if err != nil {
			return out, err
		}
		if why != "" {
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

// play runs a rule on one change with a clock that jumps over every wait.
func play(ctx context.Context, rule flow.Rule, as []Action, e Event) (Play, error) {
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
		if rule.State != Live || rule.Form == nil {
			continue
		}
		for i, e := range past {
			why, err := rule.Form.Misfit(ctx, ChangeOf(e))
			if err != nil {
				return nil, err
			}
			out[i].Rules = append(out[i].Rules, Why{Rule: rule.ID, Title: rule.Title, Starts: why == "", Why: why})
		}
	}
	return out, nil
}

// The vault keeps the secrets of connections in the database, sealed with a key that is not there (AES-256-GCM). The
// scope and the name are sealed in, so a secret moved to another row does not open.

// The key is a file of 32 bytes in base64. The vault writes it when the first secret is kept, and marks the database
// with it. So a process that lost the file, or one on another machine, says so and does not seal with a key of its own.

// Vault is a secrets.Store in the database of the rules service.
type Vault struct {
	st   *store.Store
	file string

	mu   sync.Mutex
	aead cipher.AEAD
}

var _ secrets.Store = (*Vault)(nil)

// markName is the row that says which key the database is sealed with, in the first workspace. No secret has this
// name, because those of people have no space in it.
const markName = "the key"

// NewVault makes a vault with the key in a file. Without a file the key ends with the process, as for a database in
// memory.
func NewVault(st *store.Store, file string) *Vault { return &Vault{st: st, file: file} }

// Usable says what is wrong with the key. One that is not there yet is fine, since the vault makes it.
func (v *Vault) Usable() error {
	if _, err := v.key(); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// key opens the key in the file, once.
func (v *Vault) key() (cipher.AEAD, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.aead != nil {
		return v.aead, nil
	}
	if v.file == "" {
		return nil, fs.ErrNotExist
	}
	b, err := os.ReadFile(v.file)
	if err != nil {
		return nil, fmt.Errorf("the key that seals secrets cannot be read: %w", err)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(raw) != 32 {
		return nil, fmt.Errorf("%s has to hold 32 bytes in base64, as Argus writes it", v.file)
	}
	v.aead, err = sealer(raw)
	return v.aead, err
}

// sealer seals with a key.
func sealer(raw []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(raw)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// create writes a new key, for the user of the process alone, unless another process was faster. The file appears with
// all of its text.
func (v *Vault) create() error {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	if v.file == "" {
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.aead != nil {
			return nil
		}
		var err error
		v.aead, err = sealer(raw)
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(v.file), ".argus-key-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.WriteString(base64.StdEncoding.EncodeToString(raw) + "\n")
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Link(f.Name(), v.file); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

// ready gives the key to seal with, after it made sure that the rest of the database is sealed with the same one.
func (v *Vault) ready(ctx context.Context, s scope.Scope) (cipher.AEAD, error) {
	first, err := v.st.For(ctx, scope.Default)
	if err != nil {
		return nil, err
	}
	mark, err := first.Get(ctx, secretsTable, markName)
	if err != nil {
		return nil, err
	}
	aead, err := v.key()
	if errors.Is(err, fs.ErrNotExist) {
		if aead, err = v.start(ctx, s, mark != nil); err != nil {
			return nil, err
		}
	}
	if err != nil {
		return nil, err
	}
	if mark == nil {
		sealed, err := seal(aead, scope.Default, markName, markName)
		if err != nil {
			return nil, err
		}
		_, taken := first.Insert(ctx, secretsTable, store.Row{"id": markName, "sealed": sealed})
		if mark, err = first.Get(ctx, secretsTable, markName); err != nil || mark == nil {
			return nil, cmp.Or(err, taken)
		}
	}
	if _, err := unseal(aead, mark, scope.Default, markName); err != nil {
		return nil, fmt.Errorf("the secrets in this database were sealed with another key than the one in %s. "+
			"Put the right file there", v.file)
	}
	return aead, nil
}

// start makes the first key, but not where secrets are that only a lost one opens.
func (v *Vault) start(ctx context.Context, s scope.Scope, marked bool) (cipher.AEAD, error) {
	st, err := v.st.For(ctx, s)
	if err != nil {
		return nil, err
	}
	n, err := st.Count(ctx, secretsTable, nil)
	if err != nil {
		return nil, err
	}
	if marked || n > 0 {
		return nil, fmt.Errorf("the key for the secrets in this database is missing. Put its file back at %s", v.file)
	}
	if err := v.create(); err != nil {
		return nil, fmt.Errorf("the key that seals secrets cannot be written, so name a file that can be with "+
			"secrets_key_file in argus.yaml: %w", err)
	}
	return v.key()
}

// bound is what a secret is sealed together with.
func bound(s scope.Scope, name string) []byte {
	return []byte(strings.Join([]string{s.Tenant, s.Namespace, name}, "\x1f"))
}

// Put seals and keeps a secret.
func (v *Vault) Put(ctx context.Context, s scope.Scope, name, value string) error {
	aead, err := v.ready(ctx, s)
	if err != nil {
		return fault.Invalid("%s", err.Error())
	}
	st, err := v.st.For(ctx, s)
	if err != nil {
		return err
	}
	sealed, err := seal(aead, s, name, value)
	if err != nil {
		return err
	}
	return put(ctx, st, secretsTable, name, store.Row{"sealed": sealed})
}

// seal is the text that is stored for a value.
func seal(aead cipher.AEAD, s scope.Scope, name, value string) (string, error) {
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(aead.Seal(nonce, nonce, []byte(value), bound(s, name))), nil
}

// Get opens a secret.
func (v *Vault) Get(ctx context.Context, s scope.Scope, name string) (string, error) {
	st, err := v.st.For(ctx, s)
	if err != nil {
		return "", err
	}
	r, err := st.Get(ctx, secretsTable, name)
	if err != nil {
		return "", err
	}
	if r == nil {
		return "", secrets.ErrNone
	}
	aead, err := v.key()
	if err != nil {
		return "", err
	}
	return unseal(aead, r, s, name)
}

// unseal reads what is sealed in a row.
func unseal(aead cipher.AEAD, r store.Row, s scope.Scope, name string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(store.Str(r, "sealed"))
	if err != nil || len(raw) < aead.NonceSize() {
		return "", errors.New("the secret cannot be read")
	}
	n := aead.NonceSize()
	plain, err := aead.Open(nil, raw[:n], raw[n:], bound(s, name))
	if err != nil {
		return "", errors.New("the secret was sealed with another key, enter it again")
	}
	return string(plain), nil
}

// Delete forgets a secret.
func (v *Vault) Delete(ctx context.Context, s scope.Scope, name string) error {
	st, err := v.st.For(ctx, s)
	if err != nil {
		return err
	}
	_, err = st.Delete(ctx, secretsTable, expr.Eq("id", name))
	return err
}

// put writes a row over the one with the same id.
func put(ctx context.Context, st *store.Store, t *store.Table, id string, r store.Row) error {
	n, err := st.Update(ctx, t, expr.Eq("id", id), "", r)
	if err != nil || n > 0 {
		return err
	}
	r["id"] = id
	_, err = st.Insert(ctx, t, r)
	return err
}

// Taking a run on. The job of a run asks first whether the change still stands, then goes through the steps until the
// run ends or waits. A run that waits has no job running, only one that starts at its time.

const (
	// maxLater is how often a call that did not go through is made again before the run fails.
	maxLater = 8
	// firstLater is the first wait, which doubles each time up to an hour.
	firstLater = 30 * time.Second
)

// host makes the calls of a run.
type host struct {
	actions []Action
	// dry is set for a trial: what does more than read is not carried out.
	dry bool
	// misfit is set once a call had arguments its action does not take.
	misfit error
	// ready tells right before a call why it must not be made any more. A trial has none.
	ready func(ctx context.Context) error
}

// Why a call is not made any more: a person stopped the run, or the rule was paused.
var (
	errOver = errors.New("the run was stopped")
	errHeld = errors.New("the rule was paused")
)

var _ flow.Host = (*host)(nil)

// find returns an action by name.
func (h *host) find(name string) (Action, bool) {
	i := slices.IndexFunc(h.actions, func(a Action) bool { return a.Name == name })
	if i < 0 {
		return Action{}, false
	}
	return h.actions[i], true
}

// Ready asks whether the run may still act.
func (h *host) Ready(ctx context.Context) error {
	if h.ready == nil {
		return nil
	}
	return h.ready(ctx)
}

// Tool finds what the run has to know of an action.
func (h *host) Tool(name string) flow.Tool {
	if a, ok := h.find(name); ok {
		return a.Tool
	}
	return flow.Tool{Name: name, Input: flow.AnyType}
}

// Call carries an action out. The real arguments are checked right before, so nothing is sent that does not fit.
func (h *host) Call(ctx context.Context, q flow.Request) (any, error) {
	a, ok := h.find(q.Tool)
	if !ok {
		h.misfit = errors.New(q.Tool + " is not connected any more")
		return nil, flow.Fault("configuration", http.StatusNotFound, "There is no such action", q.Tool)
	}
	if err := flow.Fits(a.Input, q.With); err != nil {
		h.misfit = err
		return nil, flow.Fault("validation", http.StatusBadRequest, "The arguments do not fit, nothing was sent",
			err.Error())
	}
	if h.dry && !a.Reads {
		return flow.Sample(a.Output(nil)), nil
	}
	if h.dry {
		return a.Do(ctx, q)
	}
	start := time.Now()
	out, err := a.Do(ctx, q)
	acted(ctx, q.Tool, start, err)
	return out, err
}

// Handle is the handler of the jobs of runs. While the settings of the scope cannot be read a run does not go on, since
// its steps would do without the models the namespace wants. The job is tried again. So is a job that release queued
// when it comes before release moved the held run. Dropped, it could not be made again, since its key is used. When the
// last try fails, so does the run.
func (r *Rules) Handle(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	var t ticket
	if err := json.Unmarshal(j.Payload, &t); err != nil {
		return nil, jobs.Fatal(err)
	}
	b, err := r.For(ctx, j.Scope)
	if err != nil {
		return nil, err
	}
	run, err := b.arrived(ctx, t)
	if err != nil || run.ID == "" {
		return nil, err
	}
	err = b.take(ctx, run, t.Turn)
	if err != nil && j.Attempts >= max(1, j.MaxAttempts) && t.Turn == run.turn {
		err = errors.Join(err, b.giveUp(ctx, run, err.Error()))
	}
	return nil, err
}

// take does one turn of a run, when it is still to be done.
func (r *Rules) take(ctx context.Context, run Run, turn int64) error {
	switch {
	case turn < run.turn || slices.Contains([]string{RunStopped, RunFinished, RunStale}, run.State):
		return nil
	case run.State == RunHeld && turn < run.turn+released:
		return nil
	case turn > run.turn:
		return errors.New("the run has not come to this turn yet")
	case run.State != RunWaiting:
		return nil
	}
	ctx = r.in(ctx)
	if err := kset.Known(ctx); err != nil {
		return err
	}
	return r.turn(ctx, run)
}

// A job is made just before its run moves to the turn of the job, so a quick worker looks again this often, this far
// apart. A person who asked to try again then does not wait for the queue to bring the job back.
const (
	looks = 10
	apart = 100 * time.Millisecond
)

// arrived reads the run of a job, and gives it a moment to come to the turn of the job. A run that is gone has no id.
func (r *Rules) arrived(ctx context.Context, t ticket) (Run, error) {
	for look := 1; ; look++ {
		row, err := r.st.Get(ctx, runsTable, t.Run)
		if err != nil || row == nil {
			return Run{}, err
		}
		run, err := runOf(row)
		if err != nil || t.Turn <= run.turn || look == looks {
			return run, err
		}
		select {
		case <-ctx.Done():
			return Run{}, ctx.Err()
		case <-time.After(apart):
		}
	}
}

// turn takes a run on, unless its rule is paused or its change is not true any more.
func (r *Rules) turn(ctx context.Context, run Run) (err error) {
	ctx, done := telemetry.Work(ctx, "rules", "turn")
	defer func() { done(err) }()
	rule, err := r.row(ctx, run.Rule)
	switch {
	case errors.Is(err, fault.ErrNotFound):
		return r.end(ctx, run, store.Row{"state": RunStopped})
	case err != nil:
		return err
	case rule.State != Live:
		return r.hold(ctx, run)
	}
	g, err := r.graph(ctx)
	if err != nil {
		return err
	}
	stands, err := g.Stands(ctx, run.change)
	if err != nil {
		return err
	}
	if !stands {
		return r.end(ctx, run, store.Row{"state": RunStale, "step": ""})
	}
	return r.goOn(ctx, rule, run)
}

// end writes the last word of a turn. When a person was faster, theirs stays.
func (r *Rules) end(ctx context.Context, run Run, vals store.Row) error {
	_, err := r.moved(ctx, run, vals)
	return err
}

// hold keeps a run until its rule is published again.
func (r *Rules) hold(ctx context.Context, run Run) error {
	if err := r.end(ctx, run, store.Row{"state": RunHeld}); err != nil {
		return err
	}
	return r.recheck(ctx, run.Rule)
}

// may tells whether a run may still act: it was not stopped, and its rule is live.
func (r *Rules) may(ctx context.Context, run Run) error {
	row, err := r.st.Get(ctx, runsTable, run.ID)
	if err != nil {
		return err
	}
	if row == nil || store.Str(row, "state") != RunWaiting || store.Int(row, "turn") != run.turn {
		return errOver
	}
	rule, err := r.row(ctx, run.Rule)
	switch {
	case errors.Is(err, fault.ErrNotFound):
		return errOver
	case err == nil && rule.State != Live:
		return errHeld
	}
	return err
}

// goOn runs the steps of a run with the version of the rule it started with.
func (r *Rules) goOn(ctx context.Context, rule Rule, run Run) error {
	row, err := r.st.Get(ctx, versionsTable, versionID(run.Rule, run.Version))
	if err != nil {
		return err
	}
	w, as, err := r.world(ctx)
	if err != nil {
		return err
	}
	checked, problems := inspect(store.Str(row, "source"), w)
	if len(problems) > 0 {
		return r.misfit(ctx, rule, run, problems)
	}
	h := &host{actions: as, ready: func(ctx context.Context) error { return r.may(ctx, run) }}
	res, err := flow.Run(ctx, checked, flow.Start{ID: run.ID, At: run.begins, Event: run.Event},
		journal{st: r.st, run: run.ID}, h, r.o.Now)
	switch {
	case errors.Is(err, errOver):
		return nil
	case errors.Is(err, errHeld):
		return r.hold(ctx, run)
	case err != nil:
		return err
	}
	if err := r.settle(context.WithoutCancel(ctx), run, res); err != nil {
		return err
	}
	if h.misfit != nil && rule.Version == run.Version {
		return r.halt(ctx, run.Rule, "A call did not fit its action: "+h.misfit.Error())
	}
	return r.trim(ctx, run.Rule)
}

// misfit stops a run whose rule does not fit the graph or the actions any more. The rule is paused and the run waits
// for the repair. A run of an earlier version fails instead, since the rule has been changed after it.
func (r *Rules) misfit(ctx context.Context, rule Rule, run Run, problems flow.Problems) error {
	if rule.Version != run.Version {
		return r.end(ctx, run, store.Row{"state": RunFailed, "fault": flow.Fault("configuration",
			http.StatusConflict, "The version this run started with no longer fits", problems.Error())})
	}
	if err := r.end(ctx, run, store.Row{"state": RunHeld}); err != nil {
		return err
	}
	return r.halt(ctx, run.Rule, "It no longer fits: "+problems.Error())
}

// settle writes how a run stands.
func (r *Rules) settle(ctx context.Context, run Run, res flow.Result) error {
	vals := store.Row{"step": res.Key, "fault": nil, "tries": 0}
	if res.Fault != nil {
		vals["fault"] = res.Fault
	}
	switch res.Outcome {
	case flow.Asleep:
		_, err := r.next(ctx, run, res.Until, vals)
		return err
	case flow.Later:
		tries := int64(1)
		if res.Key == run.Step {
			tries = run.tries + 1
		}
		if tries > maxLater {
			vals["state"] = RunFailed
			return r.end(ctx, run, vals)
		}
		vals["tries"] = tries
		_, err := r.next(ctx, run, r.o.Now().Add(min(firstLater<<(tries-1), time.Hour)), vals)
		return err
	case flow.Asks:
		vals["state"] = RunAsks
	case flow.Broken:
		vals["state"] = RunFailed
	default:
		vals["state"], vals["step"] = RunFinished, ""
	}
	return r.end(ctx, run, vals)
}
