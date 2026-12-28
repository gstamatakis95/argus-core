// Actions that go out over HTTP: a web hook and a Slack message.

package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jq"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules/action"
)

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
func key(ctx context.Context, cs action.Connections, name string) (string, error) {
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
func Webhook(cs action.Connections, c *http.Client) action.Source {
	return action.Func(func(ctx context.Context, _ flow.Vocabulary) ([]action.Action, error) {
		hooks, err := pick(ctx, cs, action.Webhook)
		if err != nil {
			return nil, err
		}
		to := jq.OneOf(names(hooks)...)
		if len(hooks) == 0 {
			to = jq.OneOf("(no web hook is connected)")
		}
		return []action.Action{{Title: "Call a web hook",
			About: "Sends data to a connected web hook as a CloudEvent, and gives back what it answers.",
			Tool: flow.Tool{Name: named("webhook"), Repeatable: true, Output: gives(jq.AnyType),
				Input: jq.Record(map[string]*jq.Type{"to": to, "data": jq.AnyType})},
			Do: func(ctx context.Context, r flow.Request) (any, error) {
				return hook(ctx, cs, c, hooks, r)
			}}}, nil
	})
}

// hook sends one CloudEvent.
func hook(ctx context.Context, cs action.Connections, c *http.Client, hooks []action.Connection, r flow.Request) (any,
	error) {
	i := slices.IndexFunc(hooks, func(h action.Connection) bool { return h.Name == text(r.With, "to") })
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
func Slack(cs action.Connections, c *http.Client, url string) action.Source {
	str := jq.StringType
	return action.Func(func(ctx context.Context, _ flow.Vocabulary) ([]action.Action, error) {
		apps, err := pick(ctx, cs, action.Slack)
		if err != nil {
			return nil, err
		}
		channel := str
		if len(apps) == 0 {
			channel = jq.OneOf("(Slack is not connected)")
		}
		return []action.Action{{Title: "Post a Slack message",
			About: "Posts a message to a channel as the connected app.",
			Tool: flow.Tool{Name: named("slack-post"), Input: jq.Record(map[string]*jq.Type{"channel": channel,
				"text": str, "thread": str.Optional()}),
				Output: gives(jq.Record(map[string]*jq.Type{"channel": str, "ts": str}))},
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
