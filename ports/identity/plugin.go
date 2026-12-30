// Providers in another process. A plug-in is any server, in any language, that serves argus.identity.v1.ProviderService
// (gRPC, gRPC-Web or Connect JSON). Dial makes it a provider like one in the binary, and Handler serves a provider in
// the binary as a plug-in.

package identity

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"connectrpc.com/connect"

	identityv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/identity/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/identity/v1/identityv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// dialFor is how long a plug-in has to answer. Every request of the people who sign in with it waits for that.
const dialFor = 10 * time.Second

// plugin is a provider served by another process.
type plugin struct {
	client identityv1connect.ProviderServiceClient
	info   *identityv1.DescribeResponse
}

// browserPlugin is one that people can sign in with from the workbench.
type browserPlugin struct{ plugin }

// Dial connects to a plug-in at baseURL and asks who it is. What it gives is a Browser if the plug-in says so.
func Dial(ctx context.Context, httpClient connect.HTTPClient, baseURL string, opts ...connect.ClientOption) (
	Provider, error) {
	if httpClient == nil {
		httpClient = telemetry.Client("identity", &http.Client{Timeout: dialFor})
	}
	c := identityv1connect.NewProviderServiceClient(httpClient, baseURL, append([]connect.ClientOption{
		connect.WithProtoJSON()}, opts...)...)
	info, err := c.Describe(ctx, connect.NewRequest(&identityv1.DescribeRequest{}))
	if err != nil {
		return nil, fmt.Errorf("the identity plug-in at %s: %w", baseURL, err)
	}
	p := plugin{client: c, info: info.Msg}
	if info.Msg.GetBrowser() {
		return browserPlugin{p}, nil
	}
	return p, nil
}

// Name is the name the plug-in gave itself.
func (p plugin) Name() string { return p.info.GetName() }

// Identify asks the plug-in who makes a request.
func (p plugin) Identify(ctx context.Context, h http.Header) (Login, error) {
	r, err := p.client.Identify(ctx, connect.NewRequest(&identityv1.IdentifyRequest{Headers: valuesIn(h)}))
	if err != nil {
		return Login{}, told(err)
	}
	return loginOf(r.Msg.GetLogin()), nil
}

// Title is what the button says, the name when the plug-in did not say.
func (p browserPlugin) Title() string {
	if t := p.info.GetTitle(); t != "" {
		return t
	}
	return p.Name()
}

// Start asks the plug-in where to send somebody.
func (p browserPlugin) Start(ctx context.Context, callback string) (string, []byte, error) {
	r, err := p.client.Start(ctx, connect.NewRequest(&identityv1.StartRequest{Callback: callback}))
	if err != nil {
		return "", nil, told(err)
	}
	return r.Msg.GetRedirect(), r.Msg.GetKeep(), nil
}

// Finish asks the plug-in who came back.
func (p browserPlugin) Finish(ctx context.Context, callback string, answer url.Values, keep []byte) (Login, error) {
	r, err := p.client.Finish(ctx, connect.NewRequest(&identityv1.FinishRequest{Callback: callback,
		Answer: valuesIn(answer), Keep: keep}))
	if err != nil {
		return Login{}, told(err)
	}
	return loginOf(r.Msg.GetLogin()), nil
}

// told turns the codes a plug-in answers with into the errors of the port.
func told(err error) error {
	var e *connect.Error
	if !errors.As(err, &e) {
		return err
	}
	switch e.Code() {
	case connect.CodeNotFound:
		return ErrNotMine
	case connect.CodeUnauthenticated:
		return fmt.Errorf("%w: %s", ErrRefused, e.Message())
	}
	return err
}

// tell is told the other way round.
func tell(err error) error {
	switch {
	case errors.Is(err, ErrNotMine):
		return connect.NewError(connect.CodeNotFound, err)
	case errors.Is(err, ErrRefused):
		return connect.NewError(connect.CodeUnauthenticated,
			errors.New(strings.TrimPrefix(err.Error(), ErrRefused.Error()+": ")))
	}
	return connect.NewError(connect.CodeUnavailable, err)
}

// valuesIn writes headers or query parameters into a message.
func valuesIn(m map[string][]string) map[string]*identityv1.Values {
	out := make(map[string]*identityv1.Values, len(m))
	for k, v := range m {
		out[k] = &identityv1.Values{Values: v}
	}
	return out
}

// valuesOf reads them again.
func valuesOf(m map[string]*identityv1.Values) map[string][]string {
	out := make(map[string][]string, len(m))
	for k, v := range m {
		out[k] = v.GetValues()
	}
	return out
}

// loginOf reads a login. Groups the plug-in left out are nil, and none are none.
func loginOf(l *identityv1.Login) Login {
	out := Login{Subject: l.GetSubject(), Email: l.GetEmail(), EmailVerified: l.GetEmailVerified(), Name: l.GetName(),
		Picture: l.GetPicture()}
	if l.GetGroups() != nil {
		out.Groups = append([]string{}, l.GetGroups().GetNames()...)
	}
	return out
}

// loginIn writes a login into a message.
func loginIn(l Login) *identityv1.Login {
	out := &identityv1.Login{Subject: l.Subject, Email: l.Email, EmailVerified: l.EmailVerified, Name: l.Name,
		Picture: l.Picture}
	if l.Groups != nil {
		out.Groups = &identityv1.Groups{Names: l.Groups}
	}
	return out
}

// Handler is the path and the HTTP handler that serve a provider as a plug-in. Only Argus should reach it.
func Handler(p Provider, opts ...connect.HandlerOption) (string, http.Handler) {
	return identityv1connect.NewProviderServiceHandler(served{p}, opts...)
}

// served is a provider behind the contract.
type served struct{ p Provider }

// Describe says what the provider is called and can do.
func (s served) Describe(context.Context, *connect.Request[identityv1.DescribeRequest]) (
	*connect.Response[identityv1.DescribeResponse], error) {
	out := &identityv1.DescribeResponse{Name: s.p.Name()}
	if b, ok := s.p.(Browser); ok {
		out.Browser, out.Title = true, b.Title()
	}
	return connect.NewResponse(out), nil
}

// Identify says who makes a request.
func (s served) Identify(ctx context.Context, r *connect.Request[identityv1.IdentifyRequest]) (
	*connect.Response[identityv1.IdentifyResponse], error) {
	h := http.Header{}
	for k, vs := range valuesOf(r.Msg.GetHeaders()) {
		h[http.CanonicalHeaderKey(k)] = vs
	}
	l, err := s.p.Identify(ctx, h)
	if err != nil {
		return nil, tell(err)
	}
	return connect.NewResponse(&identityv1.IdentifyResponse{Login: loginIn(l)}), nil
}

// browser is the provider when people can sign in with it.
func (s served) browser() (Browser, error) {
	if b, ok := s.p.(Browser); ok {
		return b, nil
	}
	return nil, connect.NewError(connect.CodeUnimplemented, errors.New("nobody signs in here with a browser"))
}

// Start says where to send somebody.
func (s served) Start(ctx context.Context, r *connect.Request[identityv1.StartRequest]) (
	*connect.Response[identityv1.StartResponse], error) {
	b, err := s.browser()
	if err != nil {
		return nil, err
	}
	to, keep, err := b.Start(ctx, r.Msg.GetCallback())
	if err != nil {
		return nil, tell(err)
	}
	return connect.NewResponse(&identityv1.StartResponse{Redirect: to, Keep: keep}), nil
}

// Finish says who came back.
func (s served) Finish(ctx context.Context, r *connect.Request[identityv1.FinishRequest]) (
	*connect.Response[identityv1.FinishResponse], error) {
	b, err := s.browser()
	if err != nil {
		return nil, err
	}
	l, err := b.Finish(ctx, r.Msg.GetCallback(), valuesOf(r.Msg.GetAnswer()), r.Msg.GetKeep())
	if err != nil {
		return nil, tell(err)
	}
	return connect.NewResponse(&identityv1.FinishResponse{Login: loginIn(l)}), nil
}
