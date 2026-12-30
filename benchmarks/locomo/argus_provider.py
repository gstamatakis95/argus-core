"""Argus as a memory system of agent-memory-benchmark, https://github.com/vectorize-io/agent-memory-benchmark.

It talks to a running `argus serve` over its calls and needs only the standard library. Each conversation gets a namespace
of its own, each session becomes a transcript with its date, and a question gets the passages the search finds, in the
order of time. No model is asked anything here.

ARGUS_URL is where argus listens, with who signs in there (http://admin:admin@127.0.0.1:8080), and ARGUS_PASSAGES how
many passages a question gets (20).
"""

import base64
import json
import os
import re
import urllib.error
import urllib.parse
import urllib.request
from datetime import datetime

from memory_bench.memory.base import MemoryProvider
from memory_bench.models import Document

AT = urllib.parse.urlsplit(os.environ.get("ARGUS_URL", "http://admin:admin@127.0.0.1:8080"))
URL = f"{AT.scheme}://{AT.netloc.rpartition('@')[2]}{AT.path}"
LOGIN = base64.b64encode(urllib.parse.unquote(AT.netloc.rpartition("@")[0]).encode()).decode()
SPACES = "/argus.namespaces.v1.NamespacesService/"
PUT = "/argus.ingest.v1.IngestService/PutDocument"
SEARCH = "/argus.search.v1.SearchService/Search"
PASSAGES = int(os.environ.get("ARGUS_PASSAGES", "20"))


def call(method, path, namespace, body=None):
    """Sends one request to argus and returns its answer."""
    data = None if body is None else json.dumps(body).encode()
    headers = {"Content-Type": "application/json", "X-Argus-Namespace": namespace}
    if LOGIN:
        headers["Authorization"] = "Basic " + LOGIN
    req = urllib.request.Request(URL + path, data=data, method=method, headers=headers)
    with urllib.request.urlopen(req, timeout=120) as resp:
        return json.load(resp)


def namespace_of(user_id):
    """The namespace that holds what one user said."""
    return "locomo-" + re.sub(r"[^a-z0-9]+", "-", str(user_id or "all").lower()).strip("-")


def turns_of(content):
    """The turns of a session, which the benchmark hands over as JSON. Their texts stay exactly as they are."""
    found = json.loads(content)
    if isinstance(found, dict):
        found = next(v for v in found.values() if isinstance(v, list))
    out = []
    for turn in found:
        text = turn.get("text") or ""
        if turn.get("blip_caption"):
            text += f" [shares a picture: {turn['blip_caption']}]"
        if turn.get("query"):
            text += f" [picture found with: {turn['query']}]"
        out.append({"speaker": turn.get("speaker"), "text": text})
    return out


def title_of(day):
    """The name of a session: when it took place, with the day of the week."""
    try:
        return "Chat of " + datetime.fromisoformat(day).strftime("%A %d %B %Y, %H:%M")
    except ValueError:
        return f"Chat of {day}"


class ArgusMemoryProvider(MemoryProvider):
    """Sessions in, passages out."""

    name = "argus"
    description = "Argus: hybrid search over dated transcripts, no model at ingestion or search"
    kind = "local"
    concurrency = 4

    def __init__(self):
        """Starts with nothing read in."""
        self.known = set()
        self.dates = {}

    def ingest(self, documents):
        """Reads every session in, under its date."""
        for doc in documents:
            space = namespace_of(doc.user_id)
            if space not in self.known:
                self.open(space)
            day = str(doc.timestamp or "")
            content = {"title": title_of(day), "date": day[:10], "turns": turns_of(doc.content)}
            made = call("POST", PUT, space, {"format": "transcript_json", "ref": doc.id, "content": content})
            self.dates[made["id"]] = day

    def open(self, space):
        """Makes a namespace, unless it is there."""
        if space not in [n["name"] for n in call("POST", SPACES + "List", "default", {})["namespaces"]]:
            call("POST", SPACES + "Create", "default", {"name": space})
        self.known.add(space)

    def retrieve(self, query, k=10, user_id=None, query_timestamp=None, filters=None):
        """The passages that fit a question best, in the order they were said."""
        asked = {"query": query, "kinds": ["passage"], "limit": PASSAGES}
        rows = call("POST", SEARCH, namespace_of(user_id), asked)["results"]
        rows.sort(key=lambda r: (self.dates.get(r["doc_id"], r["label"]), r["doc_id"], r["start"]))
        return [Document(id=r["id"], content=f"{r['label']}\n{r['text']}", user_id=user_id) for r in rows], None
