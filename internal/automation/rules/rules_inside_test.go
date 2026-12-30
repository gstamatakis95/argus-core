// Tests of what automations report.

package rules

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/structpb"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/outbound"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/tool"
)

// TestActionNamesAreAFewWords checks that the name of a connected tool, which has an address in it, never becomes a
// tag.
func TestActionNamesAreAFewWords(t *testing.T) {
	for tool, want := range map[string]string{"slack-post:1.0.0@default": "slack-post", "log:1.0.0@default": "log",
		"mcp https://example.com/mcp create_issue": "connected-tool", "webhook": "connected-tool"} {
		if got := actionName(tool); got != want {
			t.Errorf("%s is reported as %s, want %s", tool, got, want)
		}
	}
}

// Tests of the built-in actions against servers and models in the test: what is sent, and what each kind of failure
// tells the run.

// links are the connections of a test, each with the secret "key".
type links []Endpoint

// Connections lists them.
func (l links) Connections(context.Context) ([]Endpoint, error) { return l, nil }

// Secret is the same for all.
func (l links) Secret(context.Context, string) (string, error) { return "key", nil }

// one is the only action of a source.
func one(t *testing.T, s Source) Action {
	t.Helper()
	as, err := s.Actions(context.Background(), nil)
	if err != nil || len(as) != 1 {
		t.Fatalf("%v %v", as, err)
	}
	return as[0]
}

// builtinAnswer is a server that always answers the same and keeps what it was sent.
func builtinAnswer(t *testing.T, status int, body string, got *map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer key" {
			t.Errorf("no token: %v", r.Header)
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, got)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// client reaches the test servers.
func client() *http.Client { return outbound.Client("test", 2*time.Second, true) }

// faultOf is the fault of an error.
func faultOf(t *testing.T, err error) *flow.Error {
	t.Helper()
	var f *flow.Error
	if !errors.As(err, &f) {
		t.Fatalf("not a fault: %v", err)
	}
	return f
}

// TestSlack posts a message and sorts the failures.
func TestSlack(t *testing.T) {
	var got map[string]any
	q := flow.Request{Run: "run_1", Key: "/do/0", With: map[string]any{"channel": "#ops", "text": "hello"}}
	app := links{{Name: "slack", Kind: SlackKind}}
	srv := builtinAnswer(t, 200, `{"ok":true,"channel":"C1","ts":"1.2"}`, &got)
	a := one(t, Slack(app, client(), srv.URL))
	out, err := a.Do(t.Context(), q)
	if err != nil || out.(map[string]any)["ts"] != "1.2" || got["text"] != "hello" || got["channel"] != "#ops" ||
		a.Repeatable {
		t.Errorf("%v %v %v", out, err, got)
	}
	loud := flow.Request{Run: "run_1", Key: "/do/0", With: map[string]any{"channel": "#ops", "text": "<!here> a & b"}}
	if _, err := a.Do(t.Context(), loud); err != nil || got["text"] != "&lt;!here&gt; a &amp; b" {
		t.Errorf("%v %v", got["text"], err)
	}
	for _, c := range []struct {
		status        int
		body          string
		later, unsure bool
	}{{200, `{"ok":false,"error":"channel_not_found"}`, false, false}, {200, `{"ok":false,"error":"ratelimited"}`, true,
		false}, {429, ``, true, false}, {500, ``, false, true}, {200, `<html>`, false, true}} {
		_, err := one(t, Slack(app, client(), builtinAnswer(t, c.status, c.body, &got).URL)).Do(t.Context(), q)
		if f := faultOf(t, err); f.Later != c.later || f.Unsure != c.unsure {
			t.Errorf("%d %s: %+v", c.status, c.body, f)
		}
	}
	if _, err := one(t, Slack(app, client(), "http://127.0.0.1:1")).Do(t.Context(), q); !faultOf(t, err).Later {
		t.Errorf("a server that is away: %v", err)
	}
	if _, err := one(t, Slack(links{}, client(), srv.URL)).Do(t.Context(), q); faultOf(t, err).Later {
		t.Errorf("no app: %v", err)
	}
}

// TestWebhook sends a CloudEvent whose id stays the same.
func TestWebhook(t *testing.T) {
	var got map[string]any
	srv := builtinAnswer(t, 200, `{"done":true}`, &got)
	a := one(t, Webhook(links{{Name: "pager", Kind: WebhookKind, URL: srv.URL}}, client()))
	q := flow.Request{Run: "run_1", Key: "/do/0/tell",
		With: map[string]any{"to": "pager", "data": map[string]any{"a": 1}}}
	out, err := a.Do(t.Context(), q)
	if err != nil || out.(map[string]any)["done"] != true || got["id"] != "run_1/do/0/tell" ||
		got["specversion"] != "1.0" {
		t.Errorf("%v %v %v", out, err, got)
	}
	if err := flow.Fits(a.Input, map[string]any{"to": "other", "data": nil}); err == nil {
		t.Error("a web hook that is not connected fits")
	}
}

// TestLog writes a line.
func TestLog(t *testing.T) {
	var b strings.Builder
	a := one(t, Log(slog.New(slog.NewTextHandler(&b, nil))))
	if _, err := a.Do(t.Context(), flow.Request{Run: "run_1", With: map[string]any{"text": "hi"}}); err != nil ||
		!strings.Contains(b.String(), "rule: hi") {
		t.Errorf("%v %s", err, b.String())
	}
}

// script is a model that gives one answer after the other.
type script struct {
	answers []*gatewayv1.GenerateResponse
	asked   []*gatewayv1.GenerateRequest
	err     error
}

// Generate gives the next answer.
func (s *script) Generate(_ context.Context, q *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	s.asked = append(s.asked, q)
	if s.err != nil {
		return nil, s.err
	}
	a := s.answers[0]
	if len(s.answers) > 1 {
		s.answers = s.answers[1:]
	}
	return a, nil
}

// record makes a struct.
func record(v map[string]any) *structpb.Struct {
	s, err := structpb.NewStruct(v)
	if err != nil {
		panic(err)
	}
	return s
}

// uses is an answer that calls a tool.
func uses(name string, in map[string]any) *gatewayv1.GenerateResponse {
	return &gatewayv1.GenerateResponse{Content: []*gatewayv1.ContentPart{{Part: &gatewayv1.ContentPart_ToolUse{
		ToolUse: &gatewayv1.ToolUse{Id: "t", Name: name, Input: record(in)}}}}}
}

// found is what both actions give back.
var found = map[string]any{"summary": "Ann owns it", "answer": "Ann", "unsure": false}

// TestAskModel asks one question.
func TestAskModel(t *testing.T) {
	m := &script{answers: []*gatewayv1.GenerateResponse{{Structured: record(found)}}}
	a := one(t, AskModel(Models{Gen: m, Budget: 0.5}))
	q := flow.Request{Run: "run_1", With: map[string]any{"question": "Who?", "data": map[string]any{"x": 1}}}
	out, err := a.Do(t.Context(), q)
	c := m.asked[0].GetContext()
	if err != nil || out.(map[string]any)["answer"] != "Ann" || c.GetRunId() != "run_1" || c.GetBudgetUsd() != 0.5 ||
		!strings.Contains(m.asked[0].GetMessages()[0].GetContent()[0].GetText(), `{"x":1}`) {
		t.Errorf("%v %v %v", out, err, m.asked)
	}
	m.err = errors.New("away")
	if _, err := a.Do(t.Context(), q); !faultOf(t, err).Later {
		t.Errorf("%v", err)
	}
	if _, err := one(t, AskModel(Models{})).Do(t.Context(), q); faultOf(t, err).Later {
		t.Errorf("without a model: %v", err)
	}
}

// kitTools are the agent tools of the test, one that reads and one that writes.
type kitTools struct{ called []string }

// Tools lists them.
func (*kitTools) Tools() []tool.Tool {
	return []tool.Tool{{Name: "search"}, {Name: "suggest_fact", Writes: true}, {Name: "delete_all", Writes: true}}
}

// Call notes the call.
func (k *kitTools) Call(_ context.Context, name string, _ []byte) (any, error) {
	k.called = append(k.called, name)
	return map[string]any{"ok": true}, nil
}

// TestInvestigate lets an agent use the tools it may, and refuses the others.
func TestInvestigate(t *testing.T) {
	k := &kitTools{}
	m := &script{answers: []*gatewayv1.GenerateResponse{uses("search", map[string]any{"q": "x"}),
		uses("delete_all", nil),
		{}, uses(reportTool, found)}}
	a := one(t, Investigate(Models{Gen: m}, k))
	q := flow.Request{Run: "run_1", With: map[string]any{"question": "Who?"}}
	out, err := a.Do(t.Context(), q)
	if err != nil || out.(map[string]any)["summary"] != "Ann owns it" || strings.Join(k.called, " ") != "search" {
		t.Fatalf("%v %v %v", out, err, k.called)
	}
	if offered := m.asked[0].GetTools(); len(offered) != 3 {
		t.Errorf("%v", offered)
	}
	refused := m.asked[2].GetMessages()[4].GetContent()[0].GetToolResult()
	if !refused.GetIsError() {
		t.Errorf("%v", refused)
	}
	m.answers = []*gatewayv1.GenerateResponse{uses("search", nil)}
	if _, err := a.Do(t.Context(), q); faultOf(t, err).Status != http.StatusRequestTimeout {
		t.Errorf("an agent that never reports: %v", err)
	}
}

// TestFactsType knows the facts of the thing an argument names.
func TestFactsType(t *testing.T) {
	if factsType(nil, nil).Kind != flow.Any {
		t.Error("nothing is known without an argument")
	}
}
