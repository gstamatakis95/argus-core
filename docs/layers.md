# Two layers

Argus is two things, one on top of the other. Below is a **document store**, which keeps files and their text and finds passages in them. Above is the **knowledge base**, which reads those documents and keeps the ontology, the entities and the facts.

<picture>
  <source media="(max-width: 1199px)" srcset="diagrams/layers-phone.svg">
  <img src="diagrams/layers.svg" alt="The knowledge base asks through one door, ports/documents. Behind it is the store Argus comes with, one in memory, or your own">
</picture>

The split lets you keep your documents where they already are. The knowledge base only needs something that answers the questions of `ports/documents`.

## From a new document to facts

<picture>
  <source media="(max-width: 1199px)" srcset="diagrams/new-document-phone.svg">
  <img src="diagrams/new-document.svg" alt="A new document appears in the list of changes, a job reads it and writes facts. When a document is deleted, what was read from it goes too">
</picture>

The setting `extraction.read_new` (`ARGUS_READ_NEW`) says which new documents are read without anyone asking:

| Value | What is read |
| --- | --- |
| `uploads` | Files that people drop in. This is the default |
| `all` | Every new document |
| `none` | Nothing, until someone starts a run |

## Bring your own document store

Write a Go type for `documents.Store` and pass it as `server.Options.Documents`. The least it must have is a stable id, the text and the namespace of each document. For everything else it says what it can do, and Argus works around the rest:

| If your store cannot | Argus |
| --- | --- |
| Rank passages for a question | Puts its own search index in front |
| List what changed | Compares what is there now with what it saw before |
| Say where a passage lies in the text | Looks the passage up in the text |
| Show older days | Still answers about facts on an older day, but refuses to show a document as it was then |

Then run the ready-made tests in `ports/documents/documentstest` against it. `documents.Memory` is a small example to start from.

A document that only some people may read is left out of the knowledge base, because a fact read from it would be visible to everyone.

## Keeping them apart

The linter refuses an import across the line, in either direction. The document layer cannot know a fact or a model, and the knowledge layer cannot reach a table of documents.
