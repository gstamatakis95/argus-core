# An LLM provider plug-in in Go

Argus calls every model through the LLM Gateway. Anthropic, OpenRouter and every server that speaks as OpenAI
does are built in. A provider that is not built in can run as its own process: a plug-in. A plug-in serves
`argus.llmgateway.v1.ProviderService` (see `proto/argus/llmgateway/v1/llmgateway.proto`) over gRPC, gRPC-Web or Connect, in any
language.

This example is a plug-in written in Go. It uses `internal/llmgateway.ServeProvider`, so the plug-in is only its
provider value. The provider implements the same capability interfaces as the built-in adapters
(`ports/llmgateway`):

- `Generate` answers a chat request. Here it repeats the last user message.
- `Stream` sends text deltas, then a final event with the whole answer. A provider without `Stream` still
  streams: the server answers once through `Generate`.
- `Embed` turns texts into vectors. Here it uses the hashing embedder.
- `Decide` picks one of a closed set of options.

`Describe` is answered for you. It lists the capabilities the value implements, so leave out a method to stop
offering that capability.

## Run it

```sh
go run ./examples/llm-plugin --addr 127.0.0.1:9090
argus serve --set 'models.providers=[{kind: plugin, url: "http://127.0.0.1:9090"}]' --set 'models.routes={generate: [echo], decide: [echo]}'
```

A person can also register it on the screen Models, for one workspace.

Each entry of the kind `plugin` under `models.providers` of `argus.yaml` names one plug-in. Argus asks each one what it offers when it
starts, and registers it under the name in the entry, or else the one it gives. The same goes for its models and limits. Routes then use that name like any built-in provider, as
first choice or as a fallback.

## What a request carries

Every request has the model settings already resolved: `model` (an id or alias), `effort`, `max_tokens`,
`temperature`, `thinking_budget_tokens` and provider `options`. These are the built-in default for the step,
overridden by the deployment, the tenant and the caller. Map them onto your upstream's fields. The
`context` names the step, the run and the scope, and is there for logging. Budgets and the spend ledger are
kept by Argus from the `usage` you return, so fill in token counts and `cost_usd` when you know them.

## Errors

Return a Connect error with code `Unavailable` or `ResourceExhausted` for overload and rate limits. Argus
retries those with backoff, then falls back to the next provider of the route. Any other error fails the call.
`ProviderServer` already maps `ports/llmgateway.Transient` errors to `Unavailable`.
