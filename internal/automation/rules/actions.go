// Action is the border between the rules and what they can do. A rule only knows the name, the input and the
// output of an action. Whether it writes a log line, posts a message, asks a model or sends an agent to look, it is
// called in the same way, and it learns nothing about rules, runs or where they are kept.

package rules

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/outbound"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/tool"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

// Action is one thing a rule can do.
type Action struct {
	flow.Tool
	// Title and About tell people what it does.
	Title string
	About string
	// Reads is set when the action changes nothing outside and costs nothing, so a trial run may carry it out.
	Reads bool
	// Do carries it out in the scope of the context. A failure is a *flow.Error that says whether the call was carried
	// out. Any other error means that it was not even tried, and the run tries again.
	Do func(ctx context.Context, r flow.Request) (any, error)
}

// Source offers actions in the scope of the context. The words of the ontology shape what some of them give back.
type Source interface {
	Actions(ctx context.Context, v flow.Vocabulary) ([]Action, error)
}

// Func is a source made of a function.
type Func func(ctx context.Context, v flow.Vocabulary) ([]Action, error)

// Actions calls the function.
func (f Func) Actions(ctx context.Context, v flow.Vocabulary) ([]Action, error) {
	return f(ctx, v)
}

// JoinActions offers the actions of several sources.
func JoinActions(sources ...Source) Source {
	return Func(func(ctx context.Context, v flow.Vocabulary) ([]Action, error) {
		var out []Action
		for _, s := range sources {
			as, err := s.Actions(ctx, v)
			if err != nil {
				return nil, err
			}
			out = append(out, as...)
		}
		return out, nil
	})
}

// Facts is what actions may read of the graph.
type Facts interface {
	// Facts are the facts that hold about a thing now, a field per property.
	Facts(ctx context.Context, entity string) (map[string]any, error)
	// Incoming lists the things whose facts lead to a thing now, by one property or by any.
	Incoming(ctx context.Context, entity, property string) ([]any, error)
}

// The kinds of connection.
const (
	SlackKind   = "slack"
	WebhookKind = "webhook"
	MCPKind     = "mcp"
)

// Endpoint is a place outside that an administrator let the rules of a namespace reach.
type Endpoint struct {
	Name  string       `json:"name"`
	Kind  string       `json:"kind"`
	URL   string       `json:"url"`
	Tools []RemoteTool `json:"tools"`
}

// RemoteTool is a tool of an MCP server that rules may call.
type RemoteTool struct {
	Name       string         `json:"name"`
	About      string         `json:"about"`
	Repeatable bool           `json:"repeatable"`
	Input      map[string]any `json:"input"`
	Output     map[string]any `json:"output,omitempty"`
}

// Connections gives the connections of the scope of the context, and the secret of one, empty when it has none.
type Connections interface {
	Connections(ctx context.Context) ([]Endpoint, error)
	Secret(ctx context.Context, name string) (string, error)
}

// Builtin holds the actions that come with Argus: a log line, a web hook, a Slack message, a question to a
// model, an agent that looks into something, two reads of the graph, and the tools of connected MCP servers. Each is
// an rules.Source of its own, so any of them can be left out or replaced.

// named is the full name of a built-in action.
func named(name string) string {
	return name + ":1.0.0@default"
}

// gives says that an action always gives the same type.
func gives(t *flow.Type) func(map[string]*flow.Type) *flow.Type {
	return func(map[string]*flow.Type) *flow.Type { return t }
}

// only offers one action in every scope.
func only(a Action) Source {
	return Func(func(context.Context, flow.Vocabulary) ([]Action, error) {
		return []Action{a}, nil
	})
}

// text reads a text argument.
func text(with map[string]any, name string) string {
	s, _ := with[name].(string)
	return s
}

// Log writes a line to the log of the process.
func Log(l *slog.Logger) Source {
	return only(Action{Title: "Write a log line", About: "Writes a line to the log of the server.",
		Tool: flow.Tool{Name: named("log"), Repeatable: true, Output: gives(flow.NullType),
			Input: flow.Record(map[string]*flow.Type{"text": flow.StringType, "data": flow.AnyType})},
		Do: func(ctx context.Context, r flow.Request) (any, error) {
			s, _ := scope.From(ctx)
			l.InfoContext(ctx, "rule: "+text(r.With, "text"), "tenant", s.Tenant, "namespace", s.Namespace,
				"run", r.Run,
				"data", r.With["data"])
			return nil, nil
		}})
}

// Reads offers the two reads of the graph. graph gives the graph of the scope of a context.
func Reads(graph func(ctx context.Context) (Facts, error)) Source {
	return Func(func(_ context.Context, v flow.Vocabulary) ([]Action, error) {
		facts := Action{Title: "Read the facts of a thing", Reads: true,
			About: "Gives the facts that hold about a thing now, one field per property.",
			Tool: flow.Tool{Name: named("graph-facts"), Repeatable: true,
				Input:  flow.Record(map[string]*flow.Type{"entity": flow.StringType}),
				Output: func(with map[string]*flow.Type) *flow.Type { return factsType(v, with["entity"]) }},
			Do: func(ctx context.Context, r flow.Request) (any, error) {
				g, err := graph(ctx)
				if err != nil {
					return nil, err
				}
				return g.Facts(ctx, text(r.With, "entity"))
			}}
		incoming := Action{Title: "List what points to a thing", Reads: true,
			About: "Lists the things whose facts lead to a thing now, by one property or by any.",
			Tool: flow.Tool{Name: named("graph-incoming"), Repeatable: true, Output: gives(flow.ThingsType(v)),
				Input: flow.Record(map[string]*flow.Type{"entity": flow.StringType,
					"property": propertyType(v).Optional()})},
			Do: func(ctx context.Context, r flow.Request) (any, error) {
				g, err := graph(ctx)
				if err != nil {
					return nil, err
				}
				return g.Incoming(ctx, text(r.With, "entity"), text(r.With, "property"))
			}}
		return []Action{facts, incoming}, nil
	})
}

// factsType is the type of the facts of the thing an argument names.
func factsType(v flow.Vocabulary, entity *flow.Type) *flow.Type {
	if entity == nil {
		return flow.AnyType
	}
	return flow.FactsType(v, entity.Of)
}

// propertyType is a text that names a property.
func propertyType(v flow.Vocabulary) *flow.Type {
	var ids []string
	for _, p := range v.Properties() {
		ids = append(ids, p.ID)
	}
	return flow.OneOf(ids...)
}

// failed turns the error of a request into what the run needs to know: whether it was carried out.
func failed(err error) *flow.Error {
	f := flow.Fault("communication", http.StatusServiceUnavailable, "The other side did not answer", plain(err))
	switch {
	case errors.Is(err, outbound.ErrInside):
		return flow.Fault("configuration", http.StatusBadRequest, "The address cannot be used",
			outbound.ErrInside.Error())
	case outbound.NotSent(err):
		f.Later = true
	default:
		f.Unsure = true
	}
	return f
}

// plain is an error without the address, which may hold a secret.
func plain(err error) string {
	msg := err.Error()
	if i := strings.LastIndex(msg, `": `); i >= 0 {
		msg = msg[i+3:]
	}
	return msg
}

// refusedBy turns an HTTP status that is not a success into an error.
func refusedBy(status int, detail string) *flow.Error {
	title := fmt.Sprintf("The other side answered %d", status)
	switch {
	case status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable:
		f := flow.Fault("communication", status, title, detail)
		f.Later = true
		return f
	case status == http.StatusUnauthorized:
		return flow.Fault("authentication", status, title, detail)
	case status == http.StatusForbidden:
		return flow.Fault("authorization", status, title, detail)
	case status >= http.StatusInternalServerError:
		f := flow.Fault("communication", status, title, detail)
		f.Unsure = true
		return f
	}
	return flow.Fault("communication", status, title, detail)
}

// pick lists the connections of a kind.
func pick(ctx context.Context, c Connections, kind string) ([]Endpoint, error) {
	all, err := c.Connections(ctx)
	if err != nil {
		return nil, err
	}
	var out []Endpoint
	for _, x := range all {
		if x.Kind == kind {
			out = append(out, x)
		}
	}
	return out, nil
}

// names lists the names of connections.
func names(cs []Endpoint) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Name
	}
	return out
}

// compact writes a value as JSON.
func compact(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

// The tools of connected MCP servers. An administrator picks the tools that rules may call. Their input and output are
// kept with the connection, so a rule is checked against them without a call.

// listing is how long asking a server for its tools may take.
const listing = 20 * time.Second

// bearer adds the token of a server to every request.
type bearer struct {
	token string
	next  http.RoundTripper
}

// RoundTrip sends the request with the token.
func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	if b.token != "" {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer "+b.token)
	}
	return b.next.RoundTrip(r)
}

// connect opens a session with a server.
func connect(ctx context.Context, c *http.Client, url, token string) (*mcp.ClientSession, error) {
	hc := *c
	hc.Transport = bearer{token: token, next: c.Transport}
	client := mcp.NewClient(&mcp.Implementation{Name: "argus-rules", Version: "1.0.0"}, nil)
	return client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: url, HTTPClient: &hc, MaxRetries: -1,
		DisableStandaloneSSE: true}, nil)
}

// ListTools asks a server for its tools. Whether one may be repeated is what the server says of it.
func ListTools(ctx context.Context, c *http.Client, url, token string) ([]RemoteTool, error) {
	ctx, stop := context.WithTimeout(ctx, listing)
	defer stop()
	s, err := connect(ctx, c, url, token)
	if err != nil {
		return nil, errors.New("the server did not answer: " + plain(err))
	}
	defer func() { _ = s.Close() }()
	var out []RemoteTool
	for t, err := range s.Tools(ctx, nil) {
		if err != nil {
			return nil, errors.New("the server did not list its tools: " + plain(err))
		}
		x := RemoteTool{Name: t.Name, About: t.Description}
		x.Input, _ = t.InputSchema.(map[string]any)
		x.Output, _ = t.OutputSchema.(map[string]any)
		if a := t.Annotations; a != nil {
			x.Repeatable = a.ReadOnlyHint || a.IdempotentHint
		}
		out = append(out, x)
	}
	return out, nil
}

// MCP offers the picked tools of the connected servers.
func MCP(cs Connections, c *http.Client) Source {
	return Func(func(ctx context.Context, _ flow.Vocabulary) ([]Action, error) {
		servers, err := pick(ctx, cs, MCPKind)
		if err != nil {
			return nil, err
		}
		var out []Action
		for _, s := range servers {
			for _, t := range s.Tools {
				out = append(out, remote(cs, c, s, t))
			}
		}
		return out, nil
	})
}

// remote is one tool of a server as an action.
func remote(cs Connections, c *http.Client, s Endpoint, t RemoteTool) Action {
	give := flow.AnyType
	if t.Output != nil {
		give = flow.FromSchema(t.Output)
	}
	want := flow.FromSchema(t.Input)
	if want.Kind != flow.Object {
		want = &flow.Type{Kind: flow.Object, Open: true, Fields: map[string]*flow.Type{}}
	}
	return Action{Title: s.Name + ": " + t.Name, About: t.About,
		Tool: flow.Tool{Name: flow.RemoteTool(s.URL, t.Name), Repeatable: t.Repeatable, Input: want,
			Output: gives(give)},
		Do: func(ctx context.Context, r flow.Request) (any, error) {
			token, err := key(ctx, cs, s.Name)
			if err != nil {
				return nil, err
			}
			return callRemote(ctx, c, s.URL, token, t.Name, r)
		}}
}

// callRemote calls a tool of a server. Until the session is open nothing was carried out.
func callRemote(ctx context.Context, c *http.Client, url, token, name string, r flow.Request) (any, error) {
	s, err := connect(ctx, c, url, token)
	if err != nil {
		f := failed(err)
		f.Later, f.Unsure = f.Later || f.Unsure, false
		return nil, f
	}
	defer func() { _ = s.Close() }()
	res, err := s.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: r.With})
	if err != nil {
		return nil, failed(err)
	}
	var texts []string
	for _, p := range res.Content {
		if t, ok := p.(*mcp.TextContent); ok {
			texts = append(texts, t.Text)
		}
	}
	said := strings.Join(texts, "\n")
	if res.IsError {
		return nil, flow.Fault("runtime", http.StatusUnprocessableEntity, "The tool could not do it", said)
	}
	if res.StructuredContent != nil {
		return res.StructuredContent, nil
	}
	return said, nil
}

// Actions that use a model: one question, and an agent that looks into something with the agent tools of Argus. Both
// go through the LLM Gateway, with the models and limits of the namespace. Neither can change the graph: the agent may
// leave a suggestion, which waits until a person decides.

const (
	// maxTurns is how often an agent may ask for tools before it has to report.
	maxTurns = 12
	// maxResult is how much of the answer of a tool an agent is shown.
	maxResult = 20000
	// reportTool is how an agent ends its work.
	reportTool = "report"
)

// Models are what the two actions need: the gateway and the most a run may spend.
type Models struct {
	Gen    llmgateway.Generator
	Budget float64
}

// verdictSchema is the JSON Schema of what both actions give back.
func verdictSchema() map[string]any {
	str := map[string]any{"type": "string"}
	return map[string]any{"type": "object", "additionalProperties": false, "required": []any{"summary", "answer",
		"unsure"}, "properties": map[string]any{"summary": str, "answer": str,
		"unsure": map[string]any{"type": "boolean"}}}
}

// verdictType is the type of what both actions give back.
var verdictType = flow.Record(map[string]*flow.Type{"summary": flow.StringType, "answer": flow.StringType,
	"unsure": flow.BoolType})

// questionType is what both actions take.
func questionType() *flow.Type {
	return flow.Record(map[string]*flow.Type{"question": flow.StringType, "data": flow.AnyType})
}

// request starts a request to the gateway.
func (m Models) request(ctx context.Context, step, run, system string, with map[string]any) (*gatewayv1.GenerateRequest,
	error) {
	if m.Gen == nil || !kset.LLMOn(ctx, step) {
		return nil, flow.Fault("configuration", http.StatusServiceUnavailable, "No model is switched on here", step)
	}
	s, _ := scope.From(ctx)
	spec := llmgateway.Resolve(ctx, step, nil)
	msg := text(with, "question")
	if d := with["data"]; d != nil {
		msg += "\n\nData:\n" + compact(d)
	}
	return &gatewayv1.GenerateRequest{Model: spec, MaxTokens: spec.GetMaxTokens(), System: system,
		Context: &gatewayv1.CallContext{Step: step, RunId: run, BudgetUsd: m.Budget,
			Scope: &commonv1.Scope{Tenant: s.Tenant, Namespace: s.Namespace}},
		Messages: []*gatewayv1.Message{said("user",
			&gatewayv1.ContentPart{Part: &gatewayv1.ContentPart_Text{Text: msg}})},
	}, nil
}

// said is a message.
func said(role string, parts ...*gatewayv1.ContentPart) *gatewayv1.Message {
	return &gatewayv1.Message{Role: role, Content: parts}
}

// modelFault turns an error of the gateway into one of the run.
func modelFault(err error) error {
	if errors.Is(err, llmgateway.ErrBudget) {
		return flow.Fault("runtime", http.StatusPaymentRequired, "The run has spent what it may on models", "")
	}
	f := flow.Fault("communication", http.StatusBadGateway, "The model did not answer", plain(err))
	f.Later = true
	return f
}

// AskModel asks a model one question and gives back a summary, an answer and whether it is unsure.
func AskModel(m Models) Source {
	return only(Action{Title: "Ask a model", About: "Asks a model one question about data you give it.",
		Tool: flow.Tool{Name: named("ask-model"), Repeatable: true, Input: questionType(), Output: gives(verdictType)},
		Do: func(ctx context.Context, r flow.Request) (any, error) {
			q, err := m.request(ctx, "ask_model", r.Run, prompts.Text("automations/ask_model"), r.With)
			if err != nil {
				return nil, err
			}
			if q.OutputSchema, err = structpb.NewStruct(verdictSchema()); err != nil {
				return nil, err
			}
			res, err := m.Gen.Generate(ctx, q)
			if err != nil {
				return nil, modelFault(err)
			}
			out := res.GetStructured().AsMap()
			for _, p := range res.GetContent() {
				if len(out) == 0 {
					_ = json.Unmarshal([]byte(p.GetText()), &out)
				}
			}
			return verdict(out)
		}})
}

// verdict checks what a model gave back.
func verdict(out map[string]any) (any, error) {
	if err := flow.Fits(verdictType, out); err != nil {
		f := flow.Fault("runtime", http.StatusBadGateway, "The model gave an answer that cannot be used", err.Error())
		f.Later = true
		return nil, f
	}
	return out, nil
}

// maySuggest are the tools that write which an agent may use. What they leave waits for a person.
var maySuggest = []string{"suggest_fact", "report_wrong_answer", "suggestion_status"}

// Investigate sends an agent to look into a question with the agent tools.
func Investigate(m Models, tools tool.Set) Source {
	return only(Action{Title: "Let an agent look into it",
		About: "An agent searches the graph and the documents for the answer. It may leave suggestions for a person.",
		Tool: flow.Tool{Name: named("investigate"), Repeatable: true, Input: questionType(),
			Output: gives(verdictType)},
		Do: func(ctx context.Context, r flow.Request) (any, error) {
			q, err := m.request(ctx, "investigate", r.Run, prompts.Text("automations/investigate"), r.With)
			if err != nil {
				return nil, err
			}
			return dig(ctx, m, q, tools)
		}})
}

// dig lets the agent use tools until it reports.
func dig(ctx context.Context, m Models, q *gatewayv1.GenerateRequest, tools tool.Set) (any, error) {
	may := map[string]bool{}
	for _, t := range tools.Tools() {
		if !t.Writes || slices.Contains(maySuggest, t.Name) {
			may[t.Name] = true
			if err := offer(q, t.Name, t.Description, t.InputSchema); err != nil {
				return nil, err
			}
		}
	}
	if err := offer(q, reportTool, prompts.Text("automations/report_tool"), verdictSchema()); err != nil {
		return nil, err
	}
	for range maxTurns {
		res, err := m.Gen.Generate(ctx, q)
		if err != nil {
			return nil, modelFault(err)
		}
		var answers []*gatewayv1.ContentPart
		for _, p := range res.GetContent() {
			u := p.GetToolUse()
			if u == nil {
				continue
			}
			if u.GetName() == reportTool {
				return verdict(u.GetInput().AsMap())
			}
			answers = append(answers, use(ctx, tools, may, u))
		}
		if len(answers) == 0 {
			answers = append(answers, &gatewayv1.ContentPart{Part: &gatewayv1.ContentPart_Text{
				Text: prompts.Text("automations/report_now")}})
		}
		q.Messages = append(q.Messages, said("assistant", res.GetContent()...), said("user", answers...))
	}
	return nil, flow.Fault("timeout", http.StatusRequestTimeout, "The agent came to no answer", "")
}

// offer adds a tool to a request.
func offer(q *gatewayv1.GenerateRequest, name, about string, schema map[string]any) error {
	if schema == nil {
		schema = map[string]any{"type": "object"}
	}
	b, err := json.Marshal(schema)
	if err != nil {
		return err
	}
	st := &structpb.Struct{}
	if err := st.UnmarshalJSON(b); err != nil {
		return err
	}
	q.Tools = append(q.Tools, &gatewayv1.Tool{Name: name, Description: about, InputSchema: st})
	return nil
}

// use runs a tool for the agent. What goes wrong is told to the agent, which can try something else.
func use(ctx context.Context, tools tool.Set, may map[string]bool, u *gatewayv1.ToolUse) *gatewayv1.ContentPart {
	res := &gatewayv1.ToolResult{ToolUseId: u.GetId()}
	args, err := json.Marshal(u.GetInput().AsMap())
	if err == nil && !may[u.GetName()] {
		err = tool.Unknown(u.GetName())
	}
	var out any
	if err == nil {
		out, err = tools.Call(ctx, u.GetName(), args)
	}
	if err != nil {
		res.IsError, res.Content = true, err.Error()
	} else {
		res.Content = compact(out)
	}
	if r := []rune(res.Content); len(r) > maxResult {
		res.Content = string(r[:maxResult]) + " (cut off here)"
	}
	return &gatewayv1.ContentPart{Part: &gatewayv1.ContentPart_ToolResult{ToolResult: res}}
}

// Actions that go out over HTTP: a web hook and a Slack message.

// maxAnswer is how much of an answer is read.
const maxAnswer = 256 << 10

// reply is what a server said: the status, how long it asks to wait, and the start of the body.
type reply struct {
	status int
	wait   string
	body   []byte
}

// post sends JSON and returns what the server said.
func post(ctx context.Context, c *http.Client, url, token, media string, v any) (reply, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return reply{}, err
	}
	q, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return reply{}, err
	}
	q.Header.Set("Content-Type", media)
	if token != "" {
		q.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := c.Do(q)
	if err != nil {
		return reply{}, err
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer))
	return reply{status: res.StatusCode, wait: res.Header.Get("Retry-After"), body: body}, err
}

// key reads the key of a connection. Without it nothing was sent, so the call can be made again later.
func key(ctx context.Context, cs Connections, name string) (string, error) {
	v, err := cs.Secret(ctx, name)
	if err != nil {
		f := flow.Fault("configuration", http.StatusServiceUnavailable, "The key of "+name+" could not be read", "")
		f.Later = true
		return "", f
	}
	return v, nil
}

// Webhook sends a CloudEvent to one of the web hooks an administrator connected. Its id is the same each time the
// same call is sent, so the receiver can tell a repeat, and the call may be repeated.
func Webhook(cs Connections, c *http.Client) Source {
	return Func(func(ctx context.Context, _ flow.Vocabulary) ([]Action, error) {
		hooks, err := pick(ctx, cs, WebhookKind)
		if err != nil {
			return nil, err
		}
		to := flow.OneOf(names(hooks)...)
		if len(hooks) == 0 {
			to = flow.OneOf("(no web hook is connected)")
		}
		return []Action{{Title: "Call a web hook",
			About: "Sends data to a connected web hook as a CloudEvent, and gives back what it answers.",
			Tool: flow.Tool{Name: named("webhook"), Repeatable: true, Output: gives(flow.AnyType),
				Input: flow.Record(map[string]*flow.Type{"to": to, "data": flow.AnyType})},
			Do: func(ctx context.Context, r flow.Request) (any, error) {
				return hook(ctx, cs, c, hooks, r)
			}}}, nil
	})
}

// hook sends one CloudEvent.
func hook(ctx context.Context, cs Connections, c *http.Client, hooks []Endpoint, r flow.Request) (any,
	error) {
	i := slices.IndexFunc(hooks, func(h Endpoint) bool { return h.Name == text(r.With, "to") })
	if i < 0 {
		return nil, flow.Fault("configuration", http.StatusNotFound, "This web hook is not connected",
			text(r.With, "to"))
	}
	token, err := key(ctx, cs, hooks[i].Name)
	if err != nil {
		return nil, err
	}
	event := map[string]any{"specversion": "1.0", "id": r.Run + r.Key, "source": "/argus/rules",
		"type": "argus.rule.call",
		"time": time.Now().UTC().Format(time.RFC3339), "datacontenttype": "application/json", "data": r.With["data"]}
	res, err := post(ctx, c, hooks[i].URL, token, "application/cloudevents+json", event)
	if err != nil {
		return nil, failed(err)
	}
	if res.status < 200 || res.status > 299 {
		return nil, refusedBy(res.status, "")
	}
	var out any
	if json.Unmarshal(res.body, &out) != nil {
		return string(res.body), nil
	}
	return out, nil
}

// SlackURL is where Slack messages are posted.
const SlackURL = "https://slack.com/api/chat.postMessage"

// Slack posts a message as the connected Slack app. Slack has no way to tell a repeat, so a message is never sent
// again by itself when nobody knows whether it arrived.
func Slack(cs Connections, c *http.Client, url string) Source {
	str := flow.StringType
	return Func(func(ctx context.Context, _ flow.Vocabulary) ([]Action, error) {
		apps, err := pick(ctx, cs, SlackKind)
		if err != nil {
			return nil, err
		}
		channel := str
		if len(apps) == 0 {
			channel = flow.OneOf("(Slack is not connected)")
		}
		return []Action{{Title: "Post a Slack message",
			About: "Posts a message to a channel as the connected app.",
			Tool: flow.Tool{Name: named("slack-post"), Input: flow.Record(map[string]*flow.Type{"channel": channel,
				"text": str, "thread": str.Optional()}),
				Output: gives(flow.Record(map[string]*flow.Type{"channel": str, "ts": str}))},
			Do: func(ctx context.Context, r flow.Request) (any, error) {
				if len(apps) == 0 {
					return nil, flow.Fault("configuration", http.StatusNotFound, "Slack is not connected", "")
				}
				token, err := key(ctx, cs, apps[0].Name)
				if err != nil {
					return nil, err
				}
				return say(ctx, c, url, token, r)
			}}}, nil
	})
}

// bare takes the meaning from the signs that Slack reads as a link or as a call to everybody. The text can hold what a
// document said, and a document must not be able to do either.
var bare = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// say posts one message.
func say(ctx context.Context, c *http.Client, url, token string, r flow.Request) (any, error) {
	msg := map[string]any{"channel": text(r.With, "channel"), "text": bare.Replace(text(r.With, "text"))}
	if t := text(r.With, "thread"); t != "" {
		msg["thread_ts"] = t
	}
	res, err := post(ctx, c, url, token, "application/json; charset=utf-8", msg)
	if err != nil {
		return nil, failed(err)
	}
	if res.status != http.StatusOK {
		wait, _ := strconv.Atoi(res.wait)
		f := refusedBy(res.status, "")
		if wait > 0 {
			f.Detail = "Slack asks to wait " + strconv.Itoa(wait) + " seconds"
		}
		return nil, f
	}
	var out struct {
		OK      bool   `json:"ok"`
		Error   string `json:"error"`
		Channel string `json:"channel"`
		TS      string `json:"ts"`
	}
	if err := json.Unmarshal(res.body, &out); err != nil {
		f := flow.Fault("communication", http.StatusBadGateway, "Slack gave an answer that cannot be read", "")
		f.Unsure = true
		return nil, f
	}
	if !out.OK {
		return nil, slackFault(out.Error)
	}
	return map[string]any{"channel": out.Channel, "ts": out.TS}, nil
}

// slackFault sorts the errors Slack names.
func slackFault(name string) *flow.Error {
	switch name {
	case "ratelimited", "service_unavailable":
		f := flow.Fault("communication", http.StatusTooManyRequests, "Slack is busy", name)
		f.Later = true
		return f
	case "invalid_auth", "not_authed", "token_revoked", "account_inactive", "token_expired":
		return flow.Fault("authentication", http.StatusUnauthorized, "Slack does not accept the token", name)
	case "missing_scope", "not_in_channel", "is_archived", "restricted_action":
		return flow.Fault("authorization", http.StatusForbidden, "Slack does not let the app post there", name)
	case "internal_error", "fatal_error":
		f := flow.Fault("communication", http.StatusBadGateway, "Slack failed", name)
		f.Unsure = true
		return f
	}
	return flow.Fault("validation", http.StatusBadRequest, "Slack refused the message", name)
}
