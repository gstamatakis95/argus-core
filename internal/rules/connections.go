// Connections: the places outside that an administrator lets the rules of a namespace reach. A rule can only name a
// connection, never an address of its own. The secret of a connection goes into the secret store and is not shown
// again.

package rules

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/outbound"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules/action"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules/builtin"
	"github.com/gstamatakis95/argus-knowledge-base/ports/secrets"
)

// Connection is a connection as people see it.
type Connection struct {
	action.Connection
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

var _ action.Connections = connections{}

// Connections lists the connections.
func (c connections) Connections(ctx context.Context) ([]action.Connection, error) {
	s, _ := scope.From(ctx)
	r, err := c.r.For(ctx, s)
	if err != nil {
		return nil, err
	}
	all, err := r.connections(ctx)
	out := make([]action.Connection, len(all))
	for i, x := range all {
		out[i] = x.Connection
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
		out[i] = Connection{Connection: action.Connection{Name: store.Str(row, "id"), Kind: store.Str(row, "kind"),
			URL: store.Str(row, "url"), Tools: []action.RemoteTool{}}, Secret: secret, At: timeOf(row, "updated_at"),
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
	w, _, err := r.world(ctx)
	if err != nil {
		return nil, err
	}
	for i, c := range out {
		used, err := r.usedBy(ctx, w, c)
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
	if c.Kind != action.Webhook || err != nil || strings.Trim(u.Path, "/")+u.RawQuery == "" {
		return c.URL
	}
	return u.Scheme + "://" + u.Host + "/…"
}

// usedBy lists the live rules that use a connection. A web hook is named in an argument, so every rule that calls web
// hooks and names it counts.
func (r *Rules) usedBy(ctx context.Context, w flow.World, c Connection) ([]string, error) {
	switch c.Kind {
	case action.MCP:
		prefix := flow.RemoteTool(c.URL, "")
		return r.uses(ctx, w, func(name string) bool { return strings.HasPrefix(name, prefix) })
	case action.Slack:
		return r.uses(ctx, w, func(name string) bool { return strings.HasPrefix(name, "slack-post:") })
	}
	used, err := r.uses(ctx, w, func(name string) bool { return strings.HasPrefix(name, "webhook:") })
	if err != nil {
		return nil, err
	}
	var out []string
	for _, id := range used {
		rule, err := r.row(ctx, id)
		if err != nil {
			return nil, err
		}
		if strings.Contains(rule.Source, c.Name) {
			out = append(out, id)
		}
	}
	return out, nil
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
func (r *Rules) Offer(ctx context.Context, in ConnectionIn) ([]action.RemoteTool, error) {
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
	out, err := builtin.ListTools(ctx, r.o.Client, in.URL, token)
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
	tools := []action.RemoteTool{}
	if in.Kind == action.MCP {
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
			shown(Connection{Connection: action.Connection{Kind: in.Kind, URL: in.URL}}))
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
	case in.Kind == action.Slack:
		return r.checkSlack(ctx, in, there)
	case in.Kind != action.Webhook && in.Kind != action.MCP:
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
	if slices.ContainsFunc(all, func(c Connection) bool { return c.Kind == action.Slack && c.Name != in.Name }) {
		return fault.Conflict("a Slack app is connected already")
	}
	return nil
}

// picked reads the chosen tools from the server, with their input and output.
func (r *Rules) picked(ctx context.Context, in ConnectionIn) ([]action.RemoteTool, error) {
	offered, err := r.Offer(ctx, in)
	if err != nil {
		return nil, err
	}
	out := []action.RemoteTool{}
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
	w, _, err := r.world(ctx)
	if err != nil {
		return err
	}
	used, err := r.usedBy(ctx, w, c)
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
