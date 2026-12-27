# Signing in with your own provider

Out of the box people sign in with [a username and password](people-and-access.md#sign-in). When you have a sign-in service already, bring it, and it answers a single question: who is this? People, teams, roles, invites and sessions stay in Argus.

<picture><source media="(max-width: 1199px)" srcset="diagrams/sign-in-phone.svg">
<img src="diagrams/sign-in.svg" alt="A request reaches your provider, which says who it is and in which groups. Argus finds the person, puts them in the teams that follow those groups, and the roles decide"></picture>

## Write one

A provider is one Go type with two methods, from [ports/identity](../ports/identity/identity.go):

```go
func (p mine) Name() string { return "mine" }

func (p mine) Identify(ctx context.Context, h http.Header) (identity.Login, error) {
	if h.Get("X-Badge") == "" {
		return identity.Login{}, identity.ErrNotMine // the next provider is asked
	}
	person, err := p.read(h.Get("X-Badge"))
	if err != nil {
		return identity.Login{}, identity.ErrRefused // nobody else is asked
	}
	return identity.Login{Subject: person.ID, Email: person.Email, EmailVerified: true, Groups: person.Groups}, nil
}
```

`Subject` is your own id of the person, and never changes. `Groups` can stay empty.

To get a "Sign in" button in the workbench, add three methods, and the type is an `identity.Browser`:

| Method | What it does |
| --- | --- |
| `Title` | Says what the button says |
| `Start` | Gives the address of your sign-in page |
| `Finish` | Reads what the person comes back with, and says who it is |

Argus sends the person there, checks that the same browser comes back, and keeps them signed in for 12 hours. The session lies in a cookie that no script can read, and a change that another site sends is refused. Only a request with a bearer token of its own is not checked for that, so a proxy in front should not add one to what a browser sends.

## Plug it in

| How | When |
| --- | --- |
| `server.Options{Providers: ...}` | You build your own binary with Argus as a library |
| `sign_in.plugins: [http://127.0.0.1:9100]` in [`argus.yaml`](configuration.md#the-file) | Argus stays as it is, and your provider runs next to it, in any language |

A plug-in serves `argus.identity.v1.ProviderService` ([contract](../proto/argus/identity/v1/identity.proto)). It is JSON over HTTP, so [60 lines of JavaScript](../tests/ui/plugins/identity.js) do it. Argus asks it about every request, so keep it close, and let nobody else reach it. Argus does not start while a plug-in does not answer.

With a provider in place, nobody gets in without signing in or a token, and passwords are off.

## Test it

```go
func TestMine(t *testing.T) {
	identitytest.Run(t, identitytest.Case{Provider: mine{}, Known: badgeOfAnn, Want: ann,
		Wrong: map[string]http.Header{"an expired badge": oldBadge}})
}
```

[The suite](../ports/identity/identitytest/identitytest.go) checks your provider as it is and as a plug-in. It checks that a request for somebody else is left alone, and that a bad one is refused.

[The example](../examples/identity-provider/README.md) is a whole provider, for an Argus behind a proxy that signs people in.

## Who gets in

1. Name the first owner with `sign_in.owners: [ann@example.org]`. They own the workspace `default` once they sign in.
2. They invite others by e-mail address under [People and access](people-and-access.md). Argus sends no mail. The invite waits until the person signs in with that address, and your provider has to say that it checked it.
3. A team can follow a group of your provider, written as `mine:support`. Whoever is in the group and in the workspace is in the team, as of their next sign-in.

Somebody who had an access token before can give it once after signing in, and stays the same person. It has to be a token without an end. If you trust a provider with addresses, name it in `sign_in.trust_email`. Then a checked address is enough. Leave out any provider where people can pick an address that is not theirs.

The first sign-in with a provider ends the password and the tokens that were made for that person before, since somebody else may know them. They make new ones under their name.

`sign_in.owners`, `sign_in.creators` and invites go by address too, and take a checked address of any provider.
