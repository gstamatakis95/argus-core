"""The ports of ontosvc: everything an adapter outside core (the platform) may implement or rely on (interface I1).

Core never knows which database, search engine, model provider or cloud it runs on. Each outside system is an
adapter behind one of these ports, chosen in one place from configuration:

    Store backend    `Backend` / `Tx` (db/backends.py). Core ships SQLite and an in-memory snapshot store; others
                     register under the `ontosvc.backends` entry point group by URL scheme (ONTOSVC_DATABASE_URL).
    Search index     `LogIndex` (search/follow.py): an engine's copy of the projected documents, kept current by
                     following the version log. Registered under `ontosvc.search_indexes` (ONTOSVC_SEARCH_URL).
    LLM backend      `StepBackend` (backends/base.py): heuristic or Claude, chosen by ONTOSVC_BACKEND.
    Embedder         `Embedder` (search/embed.py).
    Source connector `Connector` (ingest.py), and `SourceEvent` for live change streams (contracts/source-event.schema.json).
    Agent tools      `Registry` / `AgentTool` (agent_tools.py), exposed over MCP by the platform.

The platform may import this module, `ontosvc.service`, `ontosvc.agent_tools`, `ontosvc.lab.http`, `ontosvc.config`,
`ontosvc.store` (the tables), `ontosvc.wiki` and `ontosvc.testing`. Everything else is private to core, and the check
in tools/check_boundary.py fails on any other import.
"""
from __future__ import annotations

from .agent_tools import AgentTool, Registry, build_registry, register_all
from .backends.base import StepBackend
from .db.backends import BACKEND_ENTRY_POINTS, Backend, SqlBackend, Tx, autoinc, clauses, defaults, key_of
from .ingest import Connector, Redactor
from .search.embed import Embedder
from .search.follow import HAS_VECTOR, INDEX_ENTRY_POINTS, LogIndex
from .search.project import KINDS

__all__ = ["AgentTool", "BACKEND_ENTRY_POINTS", "Backend", "Connector", "Embedder", "HAS_VECTOR", "INDEX_ENTRY_POINTS", "KINDS",
           "LogIndex", "Redactor", "Registry", "SqlBackend", "StepBackend", "Tx", "autoinc", "build_registry", "clauses", "defaults", "key_of",
           "register_all"]
