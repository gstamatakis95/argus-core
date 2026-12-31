# Namespaces

A namespace is one knowledge base with its documents, ontology and facts. This domain keeps the list of them, clones them and holds their settings.

<picture><source media="(max-width: 1199px)" srcset="../../docs/diagrams/clone-steps-phone.svg">
<img src="../../docs/diagrams/clone-steps.svg" alt="How a namespace is cloned"></picture>

## Words

| Word | What it means here |
| --- | --- |
| Namespace | One knowledge base inside a workspace |
| Clone | A copy of a namespace, as it is now or as it was on an earlier day |
| Part | What one domain copies when a namespace is cloned |
| Settings | What a deployment, a workspace, a namespace or one request asks for, the narrowest one wins |

## Packages

| Package | What it does | Service | Tables in |
| --- | --- | --- | --- |
| `namespaces` | The list, the clones, deleting and the settings | `NamespacesService`, `SettingsService` | `settings`, and the list in the default namespace |

## Rules

- The domains own their tables. This one knows them only as parts, which `internal/core` hands it.
- A clone replaces what a domain holds in the target, so a job that runs again starts over.
- A namespace is ready only when every part is copied.
- Deleting closes a namespace at once, and a job erases it. The list keeps its name, so that nothing that comes late brings it back. Making it again by its name takes that off.
- Whatever writes into a namespace asks `Standing` first.

## Read more

- [Cloning](../../docs/pages/workbench.html#clone-a-namespace)
- [Deleting a namespace](../../docs/pages/workbench.html#delete-a-namespace)
- [Configuration](../../docs/pages/configuration.html)
