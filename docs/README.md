# Docs

Short guides to how Argus works. Read them in order, or open the one you need. A running Argus shows them too, at [http://localhost:8080/docs/](http://localhost:8080/docs/), with no network needed. `make site site-serve` builds the public site, which adds interactive examples and a live demo.

| Understand it | |
| --- | --- |
| [How it works](how-it-works.md) | From a sentence in a call to a fact, step by step. **Start here.** |
| [Time](time.md) | When something was true, and when we knew it |
| [Review](review.md) | How people correct the graph, what the queue shows next, alerts |
| [Ask and search](ask-and-search.md) | How a question becomes an answer with quotes |
| [The reasoner](reasoner.md) | "Is a piston part of a vehicle?", with the proof |

| Use it | |
| --- | --- |
| [Usage](usage.md) | Commands, the API by task, running with a model |
| [Loading many entries](entries.md) | A hundred thousand dated entries, when each one holds, and what cancels what |
| [Numbers, codes and ids](references.md) | How `#incident-123` becomes one of many incidents, and how thousands of them stay out of your way |
| [Without a model](without-a-model.md) | Everything from a file to an answer with no LLM, and what you give up |
| [Guidance](guidance.md) | Tell the models in your own words what to look for, how to name it and how to answer |
| [Live documents](live-documents.md) | Pages you describe once, written with their sources and kept current |
| [Automations](automations.md) | Rules that send a message, ask a model or start an agent when the graph changes |
| [Working with your agents](agents.md) | Connect Claude, Cursor or Codex, what they can do, how a role decides, and how it is tested |
| [Answer tests](answer-tests.md) | Your own questions with expected answers, and what a change made worse |
| [The workbench](workbench.md) | Every screen, adding files, standards and exports |
| [Exploring a sample](samples.md) | Real press releases of NASA to look around in, with a tour |
| [People and access](people-and-access.md) | People, agents, teams and roles, and what each may do |
| [Cloning a namespace](cloning.md) | Copy everything under a new name, as it is now or as it was |
| [Configuration](configuration.md) | Every setting, in one file |

| Change it | |
| --- | --- |
| [Architecture](architecture.md) | The parts, how they talk, settings, jobs, using core as a library |
| [Two layers](layers.md) | Documents below, knowledge above, and how to bring your own document store |
| [Ontology versions](ontology-versions.md) | How reads stay fast however long the history is |
| [Your own sign-in](identity-providers.md) | An identity provider in one Go type, or next to Argus in any language |
| [Swapping a part](swapping-parts.md) | Another database, file store or model, and running with no server at all |
| [Swapping an algorithm](algorithms.md) | Another way to read, merge or check, or other numbers for the one there is |
| [Designing the workbench](design.md) | The jobs people do, the parts of a screen, when to ask first, and how to add a screen |
| [The LLM Gateway](llm-gateway.md) | How models are called, chosen and paid for |
| [Telemetry](telemetry.md) | Traces, metrics and model calls in the monitoring you already have |
| [Benchmarks](../benchmarks/README.md) | Score a change in seconds with `make bench` |
| [Quality](quality.md) | How good the results are and how that is measured |
| [Datadog on pull requests](datadog-on-pull-requests.md) | Optional review comments, test results and coverage |

The hosted service has its own docs in [argus-platform](https://github.com/gstamatakis95/argus-platform/blob/main/docs/README.md).

## How to read the diagrams

Colour means the same thing in every one.

| Colour | Stands for |
| --- | --- |
| Yellow | What people said or wrote: calls, files, pages |
| Blue | Work that an agent or an algorithm does |
| Green | What is stored |
| Rose | A person |
| White or dashed | Everything else, and things that are left out |

Every diagram comes in two shapes: a wide one, and one for a phone or a narrow window in which everything stands in one column. The page picks the right one by itself, so the text is about as large as the text around it on any screen. Both follow the light or dark mode of your system.

A diagram is two short Go functions in [tools/diagrams](../tools/diagrams), one for each shape. To change one, edit both and run `make diagrams`. It refuses to draw text that spills out of its box, arrows that cross words, and a phone version that leaves something out. It also says how to put a new diagram on a page.
