# Telemetry

Argus can tell your monitoring what it does: how long requests take, what runs find, what models cost. It sends nothing until you ask it to.

<picture><source media="(max-width: 1199px)" srcset="diagrams/telemetry-phone.svg">
<img src="diagrams/telemetry.svg" alt="Requests, work and model calls go to one interface. From there they go nowhere, to the log, out as OTLP, or to a sink of your own."></picture>

Core knows no monitoring service. It speaks OpenTelemetry, which most of them take, and a host can add anything else.

## Turn it on

Put two things into [`argus.yaml`](configuration.md#the-file):

```yaml
telemetry: otlp
otlp:
  url: http://localhost:4318      # the default: a Collector on this machine
```

A service that needs a key gets it in a header. The file names the variable that holds the value, so the key itself stays out of it:

```yaml
otlp:
  url: https://otlp.example.com   # /v1/traces and /v1/metrics are added
  headers_env:
    authorization: OTLP_AUTHORIZATION
```

To have a look on your laptop, start a viewer that takes OTLP and then Argus:

```bash
docker run --rm -p 3000:3000 -p 4318:4318 grafana/otel-lgtm
argus demo --set telemetry=otlp
```

Argus sends OTLP over HTTP as JSON. A service that takes only gRPC or Protobuf needs a Collector in between.

When nobody takes the data, Argus works on and says so in its log, at most once a minute. It tries again for up to 30 seconds when the receiver is busy or cannot be reached, for example while a Collector restarts. Spans that find no room meanwhile are dropped, and no request ever waits for them. When Argus stops, it takes at most 5 seconds to send the rest.

Every process sends its name, its version and a random `service.instance.id`, so several of them can report to one place and their numbers stay apart. Argus does not read the variables of OpenTelemetry, such as `OTEL_RESOURCE_ATTRIBUTES` or `OTEL_TRACES_SAMPLER`. To add the environment or the name of a pod, let a Collector do it.

## What is in a trace

<picture><source media="(max-width: 1199px)" srcset="diagrams/trace-phone.svg">
<img src="diagrams/trace.svg" alt="A question: the request, in it the work on the answer, in that a search with its SQL, and the call to the model"></picture>

| Span | When | What it says |
| --- | --- | --- |
| `GET /search` and the like | every request except health checks | method, route, status. It goes on with the trace of a caller that sends `traceparent` |
| `argus.run`, `argus.ask`, `argus.search` | reading documents, answering, searching | the kind of work |
| `argus.mcp.tool` | an agent uses a tool | the tool or operation |
| `postgres.query` | SQL inside one of the others | the statement, with placeholders |
| `chat` or `embeddings`, and the model | each model call | provider, tokens, cost, the step it was for |

**Never sent:** prompts, answers, documents, and the values of a statement. An error is sent with its message.

All requests are traced. To keep fewer of them, let a Collector choose.

## Metrics

Every metric starts with `argus.`, and [catalogue.go](../ports/telemetry/catalogue.go) lists them all with their units and tags. Metrics go out once a minute.

Model calls are also reported as `gen_ai.client.token.usage` and `gen_ai.client.operation.duration`, with the `gen_ai.*` names of OpenTelemetry on their spans. Dashboards made for language models find them by those names. OpenTelemetry still calls these names a work in progress, so a later version of Argus may rename them.

## Your own sink

Write a Go type for `telemetry.Sink`, register it, and name it in `telemetry`:

```go
telemetry.Register("mine", func() (telemetry.Sink, error) { return newSink() })
telemetry.Configure(cfg.Telemetry)
```

Two more interfaces are optional. `telemetry.Requests` traces requests, and `telemetry.Tracer` hands a trace on to another request. A host that wants OpenTelemetry calls `otlp.Register` from `ports/telemetry/otlp`.

To monitor the browser as well, pass the script of your service as `server.Options.Head`. Core puts it into the head of the workbench page. A host that serves the files itself calls `workbench.WithHead`.

[argus-platform](https://github.com/gstamatakis95/argus-platform) does both of these for Datadog, with dashboards and alerts.
