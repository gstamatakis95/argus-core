"""Fetch entries from your own systems and print them for Argus, one JSON object a line.

    python examples/entries/fetch.py | argus load --source mine --sample 50 -
    python examples/entries/fetch.py | argus load --source mine -

Two places are yours, both marked TODO: `fetch`, which gets the records, and `EXAMPLE` with `to_entry`, which say what a
record looks like and how it becomes an entry. Never commit real records: this repository is public.
"""

import json
import sys
from collections.abc import Iterator

# TODO: put one record here, made up or cleaned, in the shape that your API returns.
EXAMPLE: dict = {}


def fetch() -> Iterator[dict]:
    """Yield the raw records, a page at a time so that they never have to fit in memory together."""
    # TODO: call your remote API here and yield each record.
    if EXAMPLE:
        yield EXAMPLE


def to_entry(record: dict) -> dict:
    """Turn a record into an entry. Only id and text are needed. Leave out what a record does not have."""
    # TODO: rename to the fields of EXAMPLE.
    return {
        "id": record["id"],
        "kind": record.get("kind", ""),  # event, channel summary
        "title": record.get("title", ""),
        "text": record["text"],  # what happened
        "people": record.get("people", []),  # who was involved
        "tags": record.get("tags", []),
        "happened_at": record.get("happened_at", ""),  # a day or an instant with its zone
        "valid_from": record.get("valid_from", ""),  # from when it holds
        "valid_to": record.get("valid_to", ""),  # the first moment it no longer holds
        # The entries it cancels: an id, or {"id": ..., "from": day} to end one on a day, or {"id": ..., "void": true}
        # for one that was wrong and never held.
        "cancels": record.get("cancels", []),
        "data": record.get("data", {}),  # anything else worth keeping
    }


def main() -> None:
    """Print every entry."""
    for record in fetch():
        sys.stdout.write(json.dumps(to_entry(record), ensure_ascii=False) + "\n")


if __name__ == "__main__":
    main()
