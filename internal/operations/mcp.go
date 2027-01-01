// Mcp serves the agent tools over the Model Context Protocol: stateless streamable HTTP for a server, stdio
// for an agent on the same machine. Names, descriptions and arguments of the tools are the domains' own (their
// tools.json, and that of internal/operations), and every call runs in the scope bound to its context. Only here are
// answers made short, see mcp.go.

package operations

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/tool"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

// Caller runs one tool with its JSON arguments in the context's scope.
type Caller func(ctx context.Context, name string, args []byte) (any, error)

// Naming says which operation a call is about, empty when none. Telemetry shows it, so it is never what an agent made
// up.
type Naming func(tool string, args []byte) string

// NewMCP makes the MCP server of some tools over a caller.
func NewMCP(version string, tools []tool.Tool, call Caller, operation Naming) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "argus", Version: version},
		&mcp.ServerOptions{Instructions: prompts.Text("agents/instructions")})
	for _, t := range tools {
		s.AddTool(&mcp.Tool{Name: t.Name, Description: t.Description, InputSchema: listed(t),
			Annotations: annotations(t)}, handler(t.Name, call, operation))
	}
	return s
}

// annotations tell a client whether a tool only reads. One that writes adds a suggestion and destroys nothing, and the
// same call twice leaves one suggestion. One that edits may do anything a person can, so a client had better ask.
func annotations(t tool.Tool) *mcp.ToolAnnotations {
	yes, no := true, false
	if t.Edits {
		return &mcp.ToolAnnotations{DestructiveHint: &yes, OpenWorldHint: &yes}
	}
	if !t.Writes {
		return &mcp.ToolAnnotations{ReadOnlyHint: true}
	}
	return &mcp.ToolAnnotations{DestructiveHint: &no, IdempotentHint: true, OpenWorldHint: &no}
}

// handler answers one tool: its result as structured content and as JSON text. Telemetry gets how the call went and
// how long it took, and never the arguments, the answer or who the agent works for.
func handler(name string, call Caller, operation Naming) mcp.ToolHandler {
	return func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		start, op := time.Now(), operation(name, r.Params.Arguments)
		tags := map[string]string{"tool": name, "operation": op, "agent": mcpKnown(client(r))}
		ctx, end := telemetry.Span(ctx, "argus.mcp.tool", cmp.Or(op, name),
			map[string]string{"tool": name, "operation": op, "client": client(r)})
		cut, rows, args := asked(name, r.Params.Arguments)
		out, err := call(ctx, name, args)
		if err == nil && cut {
			out, err = short(out, rows)
		}
		tags["outcome"] = outcome(out, err)
		telemetry.Count("argus.mcp.calls", 1, tags)
		telemetry.Timed(ctx, "argus.mcp.latency", start, tags)
		end(err)
		if err != nil {
			return nil, err
		}
		b, err := json.Marshal(out)
		if err != nil {
			return nil, err
		}
		res := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}
		if m, ok := out.(map[string]any); ok {
			res.StructuredContent = m
			_, res.IsError = m["error"]
		}
		return res, nil
	}
}

// outcome is how a call went: ok, refused for want of a right, invalid when it asked for something that does not fit
// or is not there, or error when argus failed.
func outcome(out any, err error) string {
	m, _ := out.(map[string]any)
	code, _ := m["status"].(int)
	switch {
	case err != nil || code >= http.StatusInternalServerError:
		return "error"
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return "refused"
	case m["error"] != nil:
		return "invalid"
	}
	return "ok"
}

// agents are the programs that have a name of their own in the metrics, by a part of what they call themselves.
var agents = []string{"claude", "codex", "chatgpt", "openai", "cursor", "copilot", "vscode", "gemini", "windsurf",
	"zed", "goose", "cline", "inspector"}

// mcpKnown is a program by its name in the metrics. Anybody can send any name, so the rest are one: other.
func mcpKnown(client string) string {
	client = strings.ToLower(client)
	for _, a := range agents {
		if strings.Contains(client, a) {
			return a
		}
	}
	return "other"
}

// client is the program an agent runs in: the name it gave, or the first word of its User-Agent. Over HTTP every
// request stands alone, and an older client gives its name only when it connects.
func client(r *mcp.CallToolRequest) string {
	if r.Session != nil {
		if p := r.Session.InitializeParams(); p != nil && p.ClientInfo != nil && p.ClientInfo.Name != "" {
			return p.ClientInfo.Name
		}
	}
	if r.Extra == nil {
		return ""
	}
	name, _, _ := strings.Cut(r.Extra.Header.Get("User-Agent"), "/")
	return name
}

// MCPHandler serves the protocol over HTTP: every request stands alone and is answered with JSON.
func MCPHandler(s *mcp.Server) http.Handler {
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
}

// spoken are the messages that a client on the same machine sends, one a line. A line that is no message is answered
// with an error of JSON-RPC and left out, so that the session goes on and nothing that was asked before is lost.
type spoken struct {
	in   *bufio.Reader
	from io.Closer
	out  io.WriteCloser
	left []byte // what is not handed on yet of the line that was read last
}

// Read hands on the lines that hold a message.
func (l *spoken) Read(p []byte) (int, error) {
	for len(l.left) == 0 {
		line, err := l.in.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) == 0 {
			if err != nil {
				return 0, err
			}
			continue
		}
		code, why := unread(line)
		if why == nil {
			l.left = append(line, '\n')
			continue
		}
		b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": nil,
			"error": map[string]any{"code": code, "message": why.Error()}})
		if err != nil {
			return 0, err
		}
		if _, err := l.out.Write(append(b, '\n')); err != nil {
			return 0, err
		}
	}
	n := copy(p, l.left)
	l.left = l.left[n:]
	return n, nil
}

// Close closes what the lines come from.
func (l *spoken) Close() error { return l.from.Close() }

// unread says why a line is no message of JSON-RPC, with the code for it. Several messages in one line are each looked
// at.
func unread(line []byte) (int, error) {
	if !json.Valid(line) {
		return jsonrpc.CodeParseError, errors.New("this line is not JSON: send one message a line")
	}
	all := []json.RawMessage{line}
	if line[0] == '[' {
		if err := json.Unmarshal(line, &all); err != nil || len(all) == 0 {
			return jsonrpc.CodeInvalidRequest, errors.New("this line holds no message")
		}
	}
	for _, one := range all {
		if _, err := jsonrpc.DecodeMessage(one); err != nil {
			return jsonrpc.CodeInvalidRequest, fmt.Errorf("this is no message of JSON-RPC: %w", err)
		}
	}
	return 0, nil
}

// whole lets one line be written at a time.
type whole struct {
	mu sync.Mutex
	io.Writer
}

// Write writes a line.
func (w *whole) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.Writer.Write(b)
}

// Close leaves standard output open.
func (*whole) Close() error { return nil }

// MCPStdio serves the protocol on standard input and output until the client leaves or ctx ends.
func MCPStdio(ctx context.Context, s *mcp.Server) error {
	out := &whole{Writer: os.Stdout}
	err := s.Run(ctx, &mcp.IOTransport{Writer: out,
		Reader: &spoken{in: bufio.NewReader(os.Stdin), from: os.Stdin, out: out}})
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// Answers over MCP are short unless the agent asks for all of them. Only here: rules and services that call the same
// tools get every field.

// wordy are the tools whose answers hold more than an agent needs most of the time.
var wordy = []string{"diff_points", "facts_in_range", "get_entity", "get_ontology", "review_queue", "search",
	"search_facts", "what_changed"}

// listed is the schema of a tool as agents see it, small because every session reads it: without titles, which say the
// name of an argument again, and without saying that what may be left out may also be null. A wordy tool also takes how
// much of its answer the agent wants.
func listed(t tool.Tool) map[string]any {
	schema := maps.Clone(t.InputSchema)
	delete(schema, "title")
	own, _ := schema["properties"].(map[string]any)
	props := make(map[string]any, len(own)+1)
	for name, p := range own {
		props[name] = plain(p)
	}
	if slices.Contains(wordy, t.Name) {
		props["detail"] = map[string]any{"type": "string", "enum": []any{"short", tool.Full}}
	}
	schema["properties"] = props
	return schema
}

// nothing are the defaults that say no more than that the argument may be left out.
var nothing = []string{"<nil>", "", "0", "false", "[]", "map[]"}

// plain is the schema of one argument without its title, without null and without a default that says nothing.
func plain(p any) any {
	m, ok := p.(map[string]any)
	if !ok {
		return p
	}
	out := maps.Clone(m)
	delete(out, "title")
	if slices.Contains(nothing, fmt.Sprint(out["default"])) {
		delete(out, "default")
	}
	kinds, _ := m["anyOf"].([]any)
	kinds = slices.DeleteFunc(slices.Clone(kinds), func(k any) bool {
		one, _ := k.(map[string]any)
		return one["type"] == "null"
	})
	if len(kinds) != 1 {
		return out
	}
	delete(out, "anyOf")
	if one, ok := kinds[0].(map[string]any); ok {
		maps.Copy(out, one)
	}
	return out
}

// asked takes the detail out of the arguments of a wordy tool, and reads how many entries the agent wants. The first
// result says whether the answer is to be cut.
func asked(name string, raw []byte) (bool, int, []byte) {
	in := map[string]any{}
	if !slices.Contains(wordy, name) || len(raw) > 0 && json.Unmarshal(raw, &in) != nil {
		return false, 0, raw
	}
	limit, _ := in["limit"].(float64)
	detail, given := in["detail"]
	if given {
		delete(in, "detail")
		if b, err := json.Marshal(in); err == nil {
			raw = b
		}
	}
	return detail != tool.Full, int(limit), raw
}

// short cuts an answer. A list stays a list when nothing was cut from it.
func short(out any, rows int) (any, error) {
	if m, ok := out.(map[string]any); ok && m["error"] != nil {
		return out, nil
	}
	v, cuts, err := tool.Short(out, rows)
	if err != nil || len(cuts) == 0 {
		return v, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		m = map[string]any{"items": v}
	}
	m["cut"] = cuts
	m["note"] = `Narrow the question, give a limit, or ask again with detail "full".`
	return m, nil
}
