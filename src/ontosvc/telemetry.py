"""Telemetry port: metrics, spans and LLM call records, sent nowhere unless a sink is switched on.

Core code reports what it does through this module and never imports a vendor library. The sink is chosen by
`ARGUS_TELEMETRY` and is off by default, so nothing here can slow down or break a run without Datadog:

    none       (default for core alone) every call is a no-op
    log        one JSON line per metric on the `argus.telemetry` logger (debugging, local runs)
    memory     kept in a list (tests: `telemetry.memory_sink()`)
    datadog    from the platform package (`pip install ontoplatform[datadog]`), registered under the entry point
               group `ontosvc.telemetry_sinks`, like the store backends

An installed package may name the default sink (entry point group `ontosvc.telemetry_default`): the platform
names `datadog`, so the platform has every integration on unless `ARGUS_TELEMETRY=none`.
A sink that fails to load or raises is replaced by `none` with one warning: telemetry never fails a request.

Metric names are a closed catalogue (`METRICS`) and tags a closed low-cardinality set (`TAGS`): no query text,
title, user, e-mail or IP address ever becomes a tag. `argus-platform's tests/test_observability.py` checks that every
`argus.*` metric the Terraform dashboards and monitors read is in the catalogue.
"""
from __future__ import annotations

import contextlib
import json
import logging
import os
import threading
import time
import warnings
from collections.abc import Callable, Iterator
from dataclasses import dataclass, field
from typing import Any, Protocol

ENTRY_POINTS = "ontosvc.telemetry_sinks"
DEFAULT_ENTRY_POINT = "ontosvc.telemetry_default"
log = logging.getLogger("argus.telemetry")


@dataclass(frozen=True)
class Metric:
    kind: str  # count | gauge | histogram
    unit: str
    description: str
    tags: tuple[str, ...] = ()


# The closed catalogue. A new metric needs an entry here, then a widget or a monitor in
# argus-platform's deploy/terraform/datadog that reads it.
METRICS: dict[str, Metric] = {
    # HTTP API (the lab router and the platform API share it)
    "argus.http.requests": Metric("count", "request", "HTTP requests served", ("route", "method", "status_class")),
    "argus.http.latency": Metric("histogram", "second", "HTTP request latency", ("route", "method", "status_class")),
    "argus.http.in_flight": Metric("gauge", "request", "HTTP requests being served"),
    # model calls (backends/claude.py)
    "argus.llm.calls": Metric("count", "call", "Model calls made", ("step", "model", "provider", "outcome")),
    "argus.llm.latency": Metric("histogram", "second", "Model call latency", ("step", "model", "provider")),
    "argus.llm.tokens.input": Metric("count", "token", "Input tokens, uncached", ("step", "model")),
    "argus.llm.tokens.cache_read": Metric("count", "token", "Input tokens read from the prompt cache", ("step", "model")),
    "argus.llm.tokens.cache_write": Metric("count", "token", "Input tokens written to the prompt cache", ("step", "model")),
    "argus.llm.tokens.output": Metric("count", "token", "Output tokens", ("step", "model")),
    "argus.llm.cost_usd": Metric("count", "dollar", "Model spend", ("step", "model")),
    "argus.llm.cache_hits": Metric("count", "call", "Model calls answered from the local response cache", ("step",)),
    "argus.llm.budget_exceeded": Metric("count", "call", "Model calls refused by the budget cap", ("step",)),
    # runs: discovery and population (service.py)
    "argus.runs": Metric("count", "run", "Agent runs finished", ("kind", "outcome")),
    "argus.run.duration": Metric("histogram", "second", "Agent run duration", ("kind", "outcome")),
    "argus.run.documents": Metric("count", "document", "Documents processed by runs", ("kind",)),
    "argus.extraction.facts": Metric("count", "fact", "Facts proposed by population runs", ("outcome",)),
    "argus.discovery.ops": Metric("count", "operation", "Schema change operations proposed by discovery"),
    # ingestion and uploads
    "argus.ingest.documents": Metric("count", "document", "Documents ingested", ("format",)),
    "argus.uploads.files": Metric("count", "file", "Files dropped in the workbench", ("format", "outcome")),
    "argus.uploads.bytes": Metric("count", "byte", "Bytes of dropped files", ("format",)),
    # reads
    "argus.search.queries": Metric("count", "query", "Search queries", ("mode",)),
    "argus.search.latency": Metric("histogram", "second", "Search latency", ("mode",)),
    "argus.search.results": Metric("histogram", "item", "Results returned per search", ("mode",)),
    "argus.ask.questions": Metric("count", "question", "Questions answered by Ask", ("outcome",)),
    "argus.ask.latency": Metric("histogram", "second", "Ask latency", ("outcome",)),
    # people in the loop
    "argus.review.decisions": Metric("count", "decision", "Review decisions", ("kind", "action")),
    # the read side follower (search/follow.py; the relay in production)
    "argus.relay.batches": Metric("count", "batch", "Follower refreshes that wrote something"),
    "argus.relay.versions": Metric("count", "version", "Version-log rows applied to the read side"),
    "argus.relay.ops": Metric("count", "operation", "Op-log rows applied to the read side"),
    "argus.relay.batch.duration": Metric("histogram", "second", "Follower refresh duration"),
    "argus.relay.lag_seconds": Metric("gauge", "second", "Age of the newest log row the read side has applied"),
    "argus.relay.errors": Metric("count", "error", "Follower refreshes that failed"),
    # the platform worker that pulls changes from the edge queue (ontoplatform/ingest/worker.py)
    "argus.worker.batch_size": Metric("gauge", "message", "Messages in the last batch the worker pulled"),
    # platform components (ontoplatform API, MCP and flags; the edge Worker sends argus.edge.*). Listed here so the
    # platform dashboard and monitors stay inside the closed catalogue.
    "argus.auth.requests": Metric("count", "request", "Requests checked for a sign-in or machine token",
                                  ("method", "outcome")),
    "argus.mcp.calls": Metric("count", "call", "MCP tool calls through the AgentCore Gateway", ("tool", "outcome")),
    "argus.flags.evaluations": Metric("count", "evaluation", "Feature flag evaluations", ("flag", "variant")),
    "argus.edge.rate_limited": Metric("count", "request", "Requests the edge Worker refused for rate limit", ("route",)),
    "argus.edge.turnstile": Metric("count", "check", "Turnstile checks at the edge Worker", ("outcome",)),
    "argus.tenant.llm_cost_usd": Metric("count", "dollar", "Model spend by tenant and who pays (BYOK or platform)",
                                        ("tenant", "payer")),
    # the live change tap (edge Worker reports it; listed so dashboards and monitors stay in the catalogue)
    "argus.tap.last_event_age_seconds": Metric("gauge", "second", "Age of the last change event the tap received"),
    # the knowledge base itself, sampled once a minute by sinks that poll (Service.metrics)
    "argus.kb.documents": Metric("gauge", "document", "Documents in the store"),
    "argus.kb.entities": Metric("gauge", "entity", "Active entities"),
    "argus.kb.assertions": Metric("gauge", "fact", "Facts by status", ("status",)),
    "argus.kb.review_open": Metric("gauge", "item", "Open review items"),
    "argus.kb.changesets_proposed": Metric("gauge", "changeset", "Schema change sets waiting for review"),
    "argus.kb.changesets_unreviewed": Metric("gauge", "changeset", "Applied schema change sets nobody reviewed yet"),
    "argus.kb.rules": Metric("gauge", "rule", "Active reviewer rules"),
}

# Every tag any metric may carry, besides the env, service and version the sink adds.
TAGS = frozenset(t for m in METRICS.values() for t in m.tags)


class Sink(Protocol):
    """What a telemetry backend implements. Every method must be cheap and must not raise."""

    def metric(self, name: str, kind: str, value: float, tags: dict[str, str]) -> None: ...

    def span(self, name: str, resource: str | None, tags: dict[str, str]) -> contextlib.AbstractContextManager[Any]: ...

    def llm(self, record: dict[str, Any]) -> None: ...

    def close(self) -> None: ...


class NullSink:
    name = "none"

    def metric(self, name: str, kind: str, value: float, tags: dict[str, str]) -> None:
        return None

    def span(self, name: str, resource: str | None, tags: dict[str, str]) -> contextlib.AbstractContextManager[Any]:
        return contextlib.nullcontext()

    def llm(self, record: dict[str, Any]) -> None:
        return None

    def close(self) -> None:
        return None


class LogSink(NullSink):
    name = "log"

    def metric(self, name: str, kind: str, value: float, tags: dict[str, str]) -> None:
        log.info(json.dumps({"metric": name, "type": kind, "value": value, "tags": tags}, sort_keys=True))

    def llm(self, record: dict[str, Any]) -> None:
        log.info(json.dumps({"llm": record}, sort_keys=True, default=str))


@dataclass
class MemorySink(NullSink):
    name = "memory"
    points: list[tuple[str, str, float, dict[str, str]]] = field(default_factory=list)
    spans: list[tuple[str, str | None, dict[str, str]]] = field(default_factory=list)
    llm_calls: list[dict[str, Any]] = field(default_factory=list)

    def metric(self, name: str, kind: str, value: float, tags: dict[str, str]) -> None:
        self.points.append((name, kind, value, tags))

    def span(self, name: str, resource: str | None, tags: dict[str, str]) -> contextlib.AbstractContextManager[Any]:
        self.spans.append((name, resource, tags))
        return contextlib.nullcontext()

    def llm(self, record: dict[str, Any]) -> None:
        self.llm_calls.append(record)

    def total(self, name: str, **tags: str) -> float:
        return sum(v for n, _, v, t in self.points if n == name and all(t.get(k) == x for k, x in tags.items()))


_lock = threading.Lock()
_sink: Any = NullSink()
_configured = False
_gauge_sources: list[Callable[[], None]] = []


def _load(name: str) -> Any:
    if name in ("", "none", "off", "0", "false"):
        return NullSink()
    if name == "log":
        return LogSink()
    if name == "memory":
        return MemorySink()
    from importlib.metadata import entry_points

    for ep in entry_points(group=ENTRY_POINTS):
        if ep.name == name:
            return ep.load()()
    raise ValueError(f"no telemetry sink {name!r} (install ontoplatform[datadog] for datadog)")


def default_sink() -> str:
    """`ARGUS_TELEMETRY`, or else the sink an installed package declares as its default (entry point group
    `ontosvc.telemetry_default`, name `default`): the platform turns Datadog on by default, core alone stays off."""
    env = os.environ.get("ARGUS_TELEMETRY")
    if env is not None and env.strip():
        return env
    from importlib.metadata import entry_points

    for ep in entry_points(group=DEFAULT_ENTRY_POINT):
        if ep.name == "default":
            return ep.value.split(":")[-1] if ":" in ep.value else ep.value
    return "none"


def configure(name: str | None = None) -> Any:
    """Switch the sink (default: `default_sink()`). Idempotent; a sink that fails to start leaves telemetry off."""
    global _sink, _configured
    chosen = (name if name is not None else default_sink()).strip().lower()
    with _lock:
        old = _sink
        try:
            _sink = _load(chosen)
        except Exception as e:  # never fail the process over telemetry
            warnings.warn(f"telemetry sink {chosen!r} is off: {e}", RuntimeWarning, stacklevel=2)
            _sink = NullSink()
        _configured = True
    if old is not _sink:
        with contextlib.suppress(Exception):
            old.close()
    return _sink


def sink() -> Any:
    if not _configured:
        configure()
    return _sink


def enabled() -> bool:
    return type(sink()) is not NullSink


def memory_sink() -> MemorySink:
    """Tests: record into memory and return the recorder."""
    s = configure("memory")
    assert isinstance(s, MemorySink)
    return s


def _clean(name: str, tags: dict[str, Any]) -> dict[str, str]:
    m = METRICS.get(name)
    if m is None:
        raise KeyError(f"metric {name!r} is not in ontosvc.telemetry.METRICS")
    return {k: str(v)[:64] for k, v in tags.items() if k in m.tags and v is not None}


def _emit(name: str, value: float, tags: dict[str, Any]) -> None:
    s = sink()
    if type(s) is NullSink:
        if name not in METRICS:
            raise KeyError(f"metric {name!r} is not in ontosvc.telemetry.METRICS")
        return
    try:
        s.metric(name, METRICS[name].kind, float(value), _clean(name, tags))
    except KeyError:
        raise
    except Exception:  # pragma: no cover - a sink bug must not break the caller
        log.debug("telemetry sink failed", exc_info=True)


def count(name: str, value: float = 1, **tags: Any) -> None:
    _emit(name, value, tags)


def gauge(name: str, value: float, **tags: Any) -> None:
    _emit(name, value, tags)


def histogram(name: str, value: float, **tags: Any) -> None:
    _emit(name, value, tags)


@contextlib.contextmanager
def span(name: str, resource: str | None = None, **tags: Any) -> Iterator[None]:
    """A trace span (APM with the datadog sink). Tags here may be richer than metric tags but stay PII-free."""
    s = sink()
    try:
        cm = s.span(name, resource, {k: str(v)[:200] for k, v in tags.items() if v is not None})
    except Exception:  # pragma: no cover
        cm = contextlib.nullcontext()
    with cm:
        yield


@contextlib.contextmanager
def timed(name: str, **tags: Any) -> Iterator[dict[str, Any]]:
    """Record the block's duration in seconds into histogram `name`. The yielded dict can add or change tags."""
    t0 = time.perf_counter()
    extra: dict[str, Any] = {}
    try:
        yield extra
    finally:
        histogram(name, time.perf_counter() - t0, **{**tags, **extra})


def llm_call(*, step: str, model: str, provider: str, latency_s: float, outcome: str, input_tokens: int = 0,
             cache_read_tokens: int = 0, cache_write_tokens: int = 0, output_tokens: int = 0, cost_usd: float = 0.0) -> None:
    """One model call: metrics plus a record for LLM Observability (the datadog sink also traces the SDK call)."""
    count("argus.llm.calls", step=step, model=model, provider=provider, outcome=outcome)
    histogram("argus.llm.latency", latency_s, step=step, model=model, provider=provider)
    for metric, v in (("argus.llm.tokens.input", input_tokens), ("argus.llm.tokens.cache_read", cache_read_tokens),
                      ("argus.llm.tokens.cache_write", cache_write_tokens), ("argus.llm.tokens.output", output_tokens),
                      ("argus.llm.cost_usd", cost_usd)):
        if v:
            count(metric, v, step=step, model=model)
    s = sink()
    if type(s) is NullSink:
        return
    with contextlib.suppress(Exception):
        s.llm({"step": step, "model": model, "provider": provider, "latency_s": latency_s, "outcome": outcome,
               "input_tokens": input_tokens, "cache_read_tokens": cache_read_tokens,
               "cache_write_tokens": cache_write_tokens, "output_tokens": output_tokens, "cost_usd": cost_usd})


def add_gauge_source(fn: Callable[[], None]) -> None:
    """Register a function that reports gauges; sinks that poll (datadog) call every source once a minute."""
    with _lock:
        _gauge_sources.append(fn)


def poll_gauges() -> None:
    for fn in list(_gauge_sources):
        with contextlib.suppress(Exception):
            fn()


def service_gauges(svc: Any) -> Callable[[], None]:
    """A gauge source for one Service: the knowledge base counts of `Service.metrics()`."""

    def report() -> None:
        c = svc.metrics()["counts"]
        gauge("argus.kb.documents", c["documents"])
        gauge("argus.kb.entities", c["entities"])
        for status, n in (c.get("assertions") or {}).items():
            gauge("argus.kb.assertions", n, status=status)
        gauge("argus.kb.review_open", c["open_review_items"])
        gauge("argus.kb.changesets_proposed", c["proposed_changesets"])
        gauge("argus.kb.changesets_unreviewed", c["unreviewed_applied_changesets"])
        gauge("argus.kb.rules", c["rules"])

    return report


def status_class(code: int) -> str:
    return f"{code // 100}xx"
