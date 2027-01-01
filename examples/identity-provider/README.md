# An identity provider of your own

This provider is for an Argus behind a proxy that signs people in, such as oauth2-proxy. The proxy passes on who they are in headers, and the provider reads them. It is one type with two methods, in [main.go](main.go).

| Header | What it is |
| --- | --- |
| `X-Proxy-Secret` | A secret only the proxy knows, so that nobody can go around it |
| `X-Forwarded-User` | The id of the person |
| `X-Forwarded-Email` | Their address, which the proxy checked |
| `X-Forwarded-Preferred-Username` | Their name (optional) |
| `X-Forwarded-Groups` | Their groups, with commas between them (optional) |

The proxy has to remove these headers from what people send, and set them itself.

## Run it

Built into Argus:

```sh
echo s3 > /tmp/proxy.secret
go run ./examples/identity-provider -secret-file /tmp/proxy.secret -owner ann@example.org
```

Be the proxy, and see that Ann owns the workspace:

```sh
curl -s localhost:8080/argus.access.v1.AccessService/Me -H 'content-type: application/json' -d '{}' \
  -H 'X-Proxy-Secret: s3' -H 'X-Forwarded-User: ann' -H 'X-Forwarded-Email: ann@example.org'
```

Or as a plug-in, next to an Argus that you do not build yourself:

```sh
go run ./examples/identity-provider -secret-file /tmp/proxy.secret -plugin -addr 127.0.0.1:9100
argus serve --set 'sign_in.plugins=[http://127.0.0.1:9100]' --set 'sign_in.owners=[ann@example.org]'
```

[The guide](../../docs/pages/people-and-access.html#your-own-sign-in) has the rest: a button to sign in, the test suite, invites and teams that follow a group.
