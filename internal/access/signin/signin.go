// Package signin takes people through signing in with their browser: with a username and password, or to a provider and
// back again, and into a session. The access domain knows the passwords and keeps the session, and a provider says who
// somebody is (ports/identity.Browser).
package signin

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/service"
	"github.com/gstamatakis95/argus-knowledge-base/ports/identity"
)

// Path is where people sign in. OutPath ends their session.
const (
	Path    = "/sign-in"
	OutPath = "/sign-out"
)

const (
	underwayCookie = "argus_sign_in"
	// underwayFor is how long somebody may take at the provider.
	underwayFor = 10 * time.Minute
	// maxKeep is the most a provider may keep in the browser, since a cookie holds 4 KB with everything in it.
	maxKeep = 2 << 10
)

// Pages serves everything under Path and OutPath.
type Pages struct {
	Access *service.Service
	// Public is the address people open Argus at. Empty takes it from their request.
	Public string
	// Lasts is how long a session does.
	Lasts time.Duration
	Log   *slog.Logger
}

// underway is a sign-in between Start and Finish, kept in a cookie of the person's browser.
type underway struct {
	Provider string `json:"p"`
	State    string `json:"s"`
	Keep     []byte `json:"k,omitempty"`
	Back     string `json:"b"`
}

// Register adds the routes to a mux.
func (p *Pages) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET "+Path, p.ways)
	mux.HandleFunc("POST "+Path, p.enter)
	mux.HandleFunc("GET "+Path+"/{provider}", p.start)
	mux.HandleFunc("GET "+Path+"/{provider}/callback", p.finish)
	mux.HandleFunc("POST "+OutPath, p.out)
}

// offer is one way to sign in.
type offer struct {
	Name  string `json:"name"`
	Title string `json:"title"`
}

// ways lists the ways to sign in, for the page that asks. While admin has the password every installation starts with,
// it says so, because whoever set the program up has to find it, and nobody else has to look for it either way.
func (p *Pages) ways(w http.ResponseWriter, r *http.Request) {
	standard, err := p.Access.StandardOpen(r.Context())
	if err != nil {
		http.Error(w, "signing in does not work right now", http.StatusBadGateway)
		return
	}
	out := struct {
		Passwords bool    `json:"passwords"`
		Standard  bool    `json:"standard"`
		Providers []offer `json:"providers"`
	}{Passwords: p.Access.Passwords, Standard: standard, Providers: []offer{}}
	for _, i := range p.Access.Providers {
		if b, ok := i.(identity.Browser); ok {
			out.Providers = append(out.Providers, offer{b.Name(), b.Title()})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// maxForm is the most a username and password may take.
const maxForm = 4 << 10

// enter signs somebody in with the username and password in the body, as JSON.
func (p *Pages) enter(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var in struct{ Username, Password string }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxForm)).Decode(&in); err != nil {
		refuse(w, http.StatusBadRequest, "send a username and a password")
		return
	}
	if openToAll(in.Password) && rebound(r, p.Public) {
		refuse(w, http.StatusForbidden, notByName)
		return
	}
	session, err := p.Access.PasswordSession(r.Context(), in.Username, in.Password, p.Lasts)
	var ce *connect.Error
	switch {
	case err == nil:
		p.cookie(w, r, service.SessionCookie, session, "/", p.Lasts)
		w.WriteHeader(http.StatusNoContent)
	case errors.As(err, &ce) && ce.Code() != connect.CodeInternal:
		refuse(w, codes[ce.Code()], ce.Message())
	default:
		refuse(w, http.StatusBadGateway, "signing in does not work right now")
	}
}

// codes are the statuses of the ways a password can be refused.
var codes = map[connect.Code]int{connect.CodeUnauthenticated: http.StatusUnauthorized,
	connect.CodeResourceExhausted: http.StatusTooManyRequests, connect.CodeFailedPrecondition: http.StatusNotFound}

// refuse says why somebody was not signed in, as JSON.
func refuse(w http.ResponseWriter, code int, why string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": why})
}

// named finds the provider a path names.
func (p *Pages) named(r *http.Request) (identity.Browser, bool) {
	for _, i := range p.Access.Providers {
		if b, ok := i.(identity.Browser); ok && b.Name() == r.PathValue("provider") {
			return b, true
		}
	}
	return nil, false
}

// secure tells whether the browser of a request talks to Argus over HTTPS.
func (p *Pages) secure(r *http.Request) bool {
	return r.TLS != nil || strings.HasPrefix(p.Public, "https://") ||
		strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// callback is the address a provider sends people back to.
func (p *Pages) callback(r *http.Request, provider string) string {
	base := strings.TrimRight(p.Public, "/")
	if base == "" {
		base = "http://" + r.Host
		if p.secure(r) {
			base = "https://" + r.Host
		}
	}
	return base + Path + "/" + provider + "/callback"
}

// cookie sets a cookie that no script reads and no other site sends along with a change. A negative age removes it.
func (p *Pages) cookie(w http.ResponseWriter, r *http.Request, name, value, path string, lasts time.Duration) {
	//nolint:gosec // on http://localhost a cookie that is Secure would be lost
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: path, HttpOnly: true, Secure: p.secure(r),
		SameSite: http.SameSiteLaxMode, MaxAge: int(lasts.Seconds())})
}

// local is where in Argus somebody goes on after signing in, the start page for anything that is not a path in Argus.
func local(to string) string {
	u, err := url.Parse(to)
	if err != nil || u.IsAbs() || u.Host != "" || !strings.HasPrefix(to, "/") || strings.HasPrefix(to, "//") ||
		strings.ContainsAny(to, "\\\r\n\t") {
		return "/"
	}
	return to
}

// start sends somebody to a provider.
func (p *Pages) start(w http.ResponseWriter, r *http.Request) {
	b, ok := p.named(r)
	if !ok {
		p.fail(w, http.StatusNotFound, "There is no such way to sign in.")
		return
	}
	to, keep, err := b.Start(r.Context(), p.callback(r, b.Name()))
	u, bad := url.Parse(to)
	if err != nil || bad != nil || u.Host == "" || len(keep) > maxKeep {
		p.broken(w, b.Name(), errors.Join(err, bad, tooMuch(keep)))
		return
	}
	at := underway{Provider: b.Name(), State: rand.Text(), Keep: keep, Back: local(r.URL.Query().Get("to"))}
	raw, _ := json.Marshal(at)
	p.cookie(w, r, underwayCookie, base64.RawURLEncoding.EncodeToString(raw), Path, underwayFor)
	q := u.Query()
	q.Set("state", at.State)
	u.RawQuery = q.Encode()
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, u.String(), http.StatusFound)
}

// tooMuch is the error of a provider that keeps more than a cookie holds.
func tooMuch(keep []byte) error {
	if len(keep) > maxKeep {
		return errors.New("the provider keeps more than fits in a cookie")
	}
	return nil
}

// begun reads the sign-in a browser is in the middle of.
func begun(r *http.Request) (underway, bool) {
	var at underway
	c, err := r.Cookie(underwayCookie)
	if err != nil {
		return at, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(c.Value)
	return at, err == nil && json.Unmarshal(raw, &at) == nil && at.State != ""
}

// finish takes somebody back from a provider and signs them in.
func (p *Pages) finish(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	b, ok := p.named(r)
	at, mine := begun(r)
	answer := r.URL.Query()
	if !ok || !mine || at.Provider != b.Name() ||
		subtle.ConstantTimeCompare([]byte(at.State), []byte(answer.Get("state"))) != 1 {
		p.fail(w, http.StatusBadRequest, "This sign-in took too long, or was started in another browser.")
		return
	}
	p.cookie(w, r, underwayCookie, "", Path, -time.Second)
	l, err := b.Finish(r.Context(), p.callback(r, b.Name()), answer, at.Keep)
	if errors.Is(err, identity.ErrRefused) {
		p.fail(w, http.StatusForbidden, b.Title()+" did not let you in.")
		return
	}
	if err != nil {
		p.broken(w, b.Name(), err)
		return
	}
	session, err := p.Access.OpenSession(r.Context(), b.Name(), l, p.Lasts)
	if err != nil {
		p.broken(w, b.Name(), err)
		return
	}
	p.cookie(w, r, service.SessionCookie, session, "/", p.Lasts)
	http.Redirect(w, r, local(at.Back), http.StatusSeeOther)
}

// out ends a session.
func (p *Pages) out(w http.ResponseWriter, r *http.Request) {
	if err := p.Access.CloseSession(r.Context(), r.Header); err != nil {
		p.broken(w, "", err)
		return
	}
	p.cookie(w, r, service.SessionCookie, "", "/", -time.Second)
	w.WriteHeader(http.StatusNoContent)
}

// broken is the answer when signing in does not work, with the reason in the log.
func (p *Pages) broken(w http.ResponseWriter, provider string, err error) {
	log := p.Log
	if log == nil {
		log = slog.Default()
	}
	log.Error("signing in does not work", "provider", provider, "err", err)
	p.fail(w, http.StatusBadGateway, "Signing in does not work right now.")
}

// page is what somebody sees who was not signed in.
var page = template.Must(template.New("").Parse(`<!DOCTYPE html><html lang="en"><meta charset="utf-8">
<meta name="viewport" content="width=device-width"><title>Not signed in</title>
<body style="font:1rem/1.5 system-ui;margin:15vh auto;max-width:32rem;padding:0 1.5rem">
<h1 style="font-size:1.5rem">You are not signed in</h1><p>{{.}}</p><p><a href="/">Try again</a></p></body></html>`))

// fail tells a person why they were not signed in.
func (p *Pages) fail(w http.ResponseWriter, code int, why string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	w.WriteHeader(code)
	_ = page.Execute(w, why)
}

// Protect refuses a change that another site makes a browser send. A browser brings a session, a password and the
// cookie of a proxy in front by itself, and where nobody signs in it needs none of them. An access token is never
// brought that way, so whoever sends one means it. It also refuses the password of a new installation where the page
// that sends it may be another site's (rebound). public is the address people open Argus at, or empty.
func Protect(next http.Handler, public string) http.Handler {
	var own http.CrossOriginProtection
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, _, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if !strings.EqualFold(scheme, "bearer") && own.Check(r) != nil {
			http.Error(w, "this request came from another site", http.StatusForbidden)
			return
		}
		if _, password, ok := r.BasicAuth(); ok && openToAll(password) && rebound(r, public) {
			http.Error(w, notByName, http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// notByName tells somebody why the password admin does not work at the address they used.
const notByName = "the password admin works only at localhost or an IP address, set another one first: " +
	"argus access password admin <new password>"

// openToAll tells whether a password is the one that every new installation starts with, which any site knows.
func openToAll(password string) bool { return password == service.StandardPassword }

// rebound tells whether a request names a host that anybody on the internet could own. A site can have its own name
// lead to the machine of whoever visits it (DNS rebinding). Its page then counts as a page of the Argus there, and may
// sign in with a password it knows. Names without a dot, those of a private network and public belong to nobody else.
func rebound(r *http.Request, public string) bool {
	at := url.URL{Host: r.Host}
	host := strings.TrimSuffix(strings.ToLower(at.Hostname()), ".")
	if u, err := url.Parse(public); err == nil && strings.EqualFold(u.Hostname(), host) {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil || !strings.Contains(host, ".") {
		return false
	}
	return !slices.ContainsFunc([]string{".localhost", ".local", ".internal"}, func(private string) bool {
		return strings.HasSuffix(host, private)
	})
}

// Dial connects to the plug-ins at some addresses, and fails when two providers have one name.
func Dial(ctx context.Context, providers []identity.Provider, addresses []string) ([]identity.Provider, error) {
	for _, at := range addresses {
		p, err := identity.Dial(ctx, nil, at)
		if err != nil {
			return nil, err
		}
		providers = append(providers, p)
	}
	seen := map[string]bool{}
	for _, p := range providers {
		if name := p.Name(); !identity.NamePattern.MatchString(name) || seen[name] {
			return nil, errors.New("an identity provider needs a name of its own in lower case: " + name)
		}
		seen[p.Name()] = true
	}
	return providers, nil
}
