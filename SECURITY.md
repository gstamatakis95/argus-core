# Security

## Report a hole

Please report it in private: open the [Security tab](https://github.com/gstamatakis95/argus-knowledge-base/security/advisories/new) and press **Report a vulnerability**. Do not open an issue or a pull request for it, both are public at once.

Tell us the version (`argus version`), how Argus was set up, and the steps or the request that show the problem. Leave out real customer data, keys and passwords.

This is a small project, so there is no promised answer time. You will be told whether the report is accepted, and named in the advisory if you want to be.

## Versions that get fixes

Only the newest release. A fix comes as a new version, and [CHANGELOG.md](CHANGELOG.md) says when it is about security.

## What counts

- Reading or changing data without the right to, or across workspaces and namespaces
- Getting past a sign-in, a role or the limits of an agent
- A web page or a document that makes Argus do something nobody asked for
- Secrets that show up in logs, answers or exports

These are known and described, so they are no holes:

- Whoever can reach a new Argus can sign in with `admin` and `admin` until you [change that password](https://argus-docs.argus-wiki.workers.dev/docs/people-and-access/#sign-in). `argus serve` listens to your own machine only, unless you tell it otherwise.
- `sign_in.open: true` lets everybody in. That is what it is for.
- Whoever can open the database, or change `argus.yaml`, can do everything.
- With a model switched on, the text of your documents goes to the provider you chose. Without one, [nothing leaves Argus](https://argus-docs.argus-wiki.workers.dev/docs/without-a-model/).
