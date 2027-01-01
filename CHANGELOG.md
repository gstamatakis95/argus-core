# Changelog

What changes from one version to the next. The newest is on top. Read the part Upgrading of each version from yours to the new one. [What a version number promises](docs/pages/upgrades.html#what-a-version-number-promises) is in the guide.

## Next

### Agents follow links, count and load more at once

- **New tool `count`**: exact numbers over every fact, such as customers per product, complaints per month or the most common plan. No model is called. [The guide](docs/pages/agents.html#links-and-numbers)
- **`neighbours` takes `property_ids`, `direction` and a day or a period**, such as "which tools did Acme use in March?". Each link names its newest fact and when it holds. Without a day it now shows only what holds today, where it also showed links that had ended.
- **`find_paths` is a tool of its own.** It takes names, and can keep to some properties. `KnowledgeService/FindPaths` has the new field `property_id`, gives the dates of each step, and without a day leaves out links that have ended.
- **Add up to 100 documents in one call** with the operation `add_documents` or `IngestService/PutDocuments`. One that is refused does not hold back the others.
- **Three commands in Claude Code**: `/argus-load` for a folder, `/argus-brief` for a page on a customer, and `/argus-news` for what changed. [The guide](docs/pages/agents.html#commands-in-claude-code)

### The plugin for Claude Code has the name of the repository

- **The plugin and its marketplace are called `argus-knowledge-base`**, so they no longer clash with another marketplace called `argus`. If you have the old one, run `claude plugin uninstall argus@argus` and `claude plugin marketplace remove argus`, then install the new one with the same token. [The guide](docs/pages/agents.html#connect-claude-code)
- **Connect an agent** says when the namespace you chose has nothing in it yet.

### A README that shows the product

- The README explains every group of features with screens of the program, and all screenshots are new. The guides begin with **Getting Started**.
- The diagrams of the guides look like the workbench, and show real amounts where there are some. Those of Getting Started are plainer.
- The guide to upgrades says again how to go back when search is in another Postgres.
- **Explain a question looks at as much as Ask does again.** It had asked each way of searching for up to 200 results instead of the number in the settings, so a source could look safe that Ask had lost. A request that names `ranking.candidates` now gets that many, whatever its `limit`.

### Small repairs

- **Compare two presets** shows its page at once and says that the questions are being tried, where it showed no heading for up to ten seconds.
- A start with `ANTHROPIC_API_KEY` or `OPENAI_API_KEY` in the environment says in the log that it is not read any more, and where the key goes.
- A complete count, such as the answer to "Which company has the largest contract award?", no longer offers an overview that reads more, and a list says "6 companies" and not "6 companys".
- **A restart no longer pauses automations.** Automations of every namespace other than `default` were checked against the ontology of `default` at the start, and paused with "It no longer fits". One that was paused this way has to be turned on once more.
- **Reading documents no longer hangs at rare moments** when Argus runs in memory, without a database. It happened when the copy of the settings ran out while a document was being marked as read. Explain a document also names the model that its own namespace reads with.
- Explain a question and the list of stages keep their words inside their columns on a laptop.

### See and tune the whole pipeline

- **New place Pipeline**, under Setup. Every step from a file to an answer is on one page, with who does it and how careful it is. Press a step to change it. A change is a draft that the other screens already use, until you save it. [The guide](docs/pages/pipeline.html)
- **See why an answer was found.** Explain a question shows what each step of a search kept, how long it took, and where the source of the right answer came. Graph walk shows what the links reach.
- **See what became of a document.** Explain a document shows how many facts were read and why some are not in use. Other screens show how words became classes, which names count as the same, and how groups of documents form.
- **Presets.** Keep settings under a name, load them, download them, and compare two of them on your own questions, without a model.
- Questions of answer tests can name the words of their source, `checks.source`, also in a CSV file.
- New calls: `ListPresets`, `PutPreset`, `LoadPreset` and `DeletePreset` of `SettingsService`, `TryPresets` of `AnswerTestsService` and `GetReading` of `ExtractionService`. Searches say how long each step took.

### An overview for broad questions

- **Ask about everything at once.** "What do customers complain about?" gets an overview: many facts and passages in groups, each with a name, its size and its best sources. It says how much it read, and when the sources may not cover the question. It calls no model and stores nothing. [The guide](docs/pages/ask-and-search.html#overview)
- The Ask screen has a button **Overview**, and a plain answer offers one when the question names nothing on record. The sample's tour has a stop for it.
- `AskRequest` takes the mode `overview` and `limits.groups`, and the answer has `overview` with the groups, and `broad`. The agent tool `ask_graph` takes `overview`.
- `limits.facts` and `limits.passages` go up to 500.

### Themes, groups of linked entities

- **Argus finds what hangs together in your graph.** Entities that are closely linked by facts form a theme, and large themes hold finer ones. Each has a report: a summary, a rating and its main findings with their sources. They follow the facts by themselves, and a day in the past shows the themes of that day. No model is called. [The guide](docs/pages/themes.html)
- **New screen Themes**, beside Graph. The page of an entity lists the themes it is in.
- **Ask a broad question with Themes.** Every theme of a level gives a partial answer with a score, and the best are joined.
- New calls `KnowledgeService/ListThemes` and `GetTheme`. `AskRequest` takes the mode `themes` and `level`, and the agent tool `ask_graph` takes `themes`. The new stage `themes` has the algorithm `leiden`.
- **Neighbours and paths are fast on large graphs.** The agent tool `neighbours` and `KnowledgeService/FindPaths` read only what lies around the entities they are asked about. On a million entities that takes 3 to 21 milliseconds, where it took 8 to 9 seconds.

### A model can judge a broad question

- **Let a model judge an overview or the themes.** It scores what each group says about the question, drops those that do not help, reads finer themes only inside the ones that do, and writes one answer with sources. It is off until you turn it on in Ask or set `judge` in a request. [The guide](docs/pages/ask-and-search.html#let-a-model-judge)
- **A model can write the report of a theme**, with a title, a summary and findings that name their facts. It is shown while its facts stay the same, and deleted when one of them is purged. [The guide](docs/pages/themes.html#a-report-by-a-model)
- New call `KnowledgeService/WriteThemeReport`, and the new model steps `weigh` and `theme_report`. The groups of an overview have `score` and `points`.

### Counts and top lists

- **"Which customer has the most incidents?" gets an exact answer.** Ask goes through every fact on record instead of the best few: the most, the fewest, the highest, the latest, the top 5, the most common, and how many for each. The answer says what was counted and shows the facts behind each number. No model is called. [The guide](docs/pages/ask-and-search.html#which-has-the-most)
- A count that names no kind of thing and no property says that it covers only what the search found.
- The answer has the table as `standing`. Reflect has the tool `count_facts`, so a model does not count by itself.

### Say how much evidence a class needs

- **How often something has to come up before it joins the ontology is a setting now**: examples, documents and pairs. Press **Evidence needed** on the Ontology or the Overview, move a slider, and see what it means for what was read so far before you save. [The guide](docs/pages/ontology.html#how-much-evidence-it-takes)
- **The limit can grow with your documents**, as a share of them. That keeps slips out of large collections of speech and scans. It is off unless you choose it.
- The settings have a new part `evidence`, for the whole program, a workspace, a namespace or one request. `ExtractionService/PreviewEvidence` tries limits without changing anything. The algorithm `discovery` has the new parameter `min_share`.

### One environment variable

- **Only `ARGUS_DATABASE_URL` is left.** Keys of model providers go on the screen Models, those of Slack and web hooks under Connections. Nothing has to be set up for that any more: Argus makes the key that encrypts them, and keeps it in `argus.key`. [Keys and passwords](docs/pages/configuration.html#keys-and-passwords)
- **In `argus.yaml` a credential is a file** that holds only that, as Docker and Kubernetes mount them.

**When you upgrade**, move each of these. A start says so when one of the first two is still set.

| It was | Now |
|---|---|
| `ARGUS_SECRETS_KEY` | its value in the file that `secrets_key_file` names (`argus.key`). Without it, the keys that people entered before cannot be read |
| `ARGUS_API_TOKEN` | its value in the file that `api_token_file` names |
| `ANTHROPIC_API_KEY`, `OPENAI_API_KEY` | not read any more: add the provider on the screen Models, or under `models.providers` with `key_file` |
| `key_env`, `password_env` | `key_file`, `password_file` |
| `otlp.headers_env` | `otlp.header_files` |

### Search in Postgres

- **OpenSearch is gone. Postgres is all that Argus needs.** The search index is in the database, beside the data: the full text search of Postgres for words, and the extension pgvector for meaning. It is as good at finding as OpenSearch was, and an installation needs about a gigabyte less memory. [How it ranks](docs/pages/ask-and-search.html#how-the-index-ranks)
- **A word counts by how rare it is in your namespace.** Nothing of another namespace or workspace changes your ranking.
- It uses only what Amazon RDS and other rented databases have. `search_url` can name another Postgres for search alone. [Where search lives](docs/pages/configuration.html#where-search-lives)

### A time limit for every search

- **A search stops after 10 seconds and a question after 2 minutes**, also in the database and at the model, where they ran as long as it took. Change it for one search or question, or as the standard of a namespace, up to 10 minutes. [The guide](docs/pages/ask-and-search.html#a-time-limit)
- **When a model is too slow you get the answer by rules**, with a note, and results that a model did not rank in time keep the order they had. Any other search that runs out of time ends with the status 504 and the code `deadline_exceeded`.
- **Stop a search or a question while it runs**, on the screens Search and Ask.
- New field `timeout_ms` in `Search`, `Similar`, `SearchAll` and the search of documents, in the `limits` of a question, in the tools `search`, `search_facts`, `search_entities` and `ask_graph`, and in the settings `search` and `ask`.

### Tune how search walks the graph

- **Choose how many links a search follows, and what counts how much**, for one question or search, or as the standard of a namespace: links to follow, links out of each thing, where it starts, how much closeness counts, words or meaning, what is left out when it is far, and how many results each method brings. [The guide](docs/pages/ask-and-search.html#tune-the-search)
- **New screen Search**, beside Ask. It ranks everything for a text, and says for each result how many links away it is and why it is there. The box in the bar leads to it.
- `SearchRequest`, `AskRequest` and the runs of answer tests take one `ranking` with all of it, and so do the agent tools `search`, `search_facts` and `ask_graph`. `SearchService/Rankings` lists the recipes with their values.
- The agent tool `neighbours` goes up to three links.

### A new look

- **The workbench has a new design.** One slim bar replaces the menu at the left and the rows of tabs. It holds a menu with all places in six groups, the screens of the place you are in, the namespace, the search, the day and your own list. All of the window is for your data. [Designing the workbench](docs/pages/design.html#look)
- **Much more fits on one screen.** Facts, Entities, Sources, Review and Alerts show one line for each thing, with thin rules between. Pick a line and the pane beside the list shows everything about it, with its quotes and its editor. Review shows 40 things at once, where it showed 15.
- **Choices are lists that open** where they were rows of buttons. Merge and Split stand in the menu.
- New typeface Instrument Sans, new colours for light and dark, and a new mark. The public site has them too. Addresses, keys and rights stay as they are.

### Merge and split ontologies

- **Bring another ontology into yours**, under Ontology, Merge. It comes from a namespace, with its entities, facts, quotes and documents, or from a file in OWL or JSON. Each class and property is the same as one here, new, or left out, and you see it all before anything changes. [The guide](docs/pages/ontology.html#merge-and-split-whole-ontologies)
- **Move a part of the ontology into a namespace of its own**, or copy it, under the new tab Split. Everything known about the part goes with it.
- **Split a class or property that covers two things**, the reverse of a merge. Argus suggests which part each entity or fact belongs to, without a model. [The guide](docs/pages/review.html#splitting-a-class-or-property)
- **All three can be undone**, also later under History. An undo of a large change takes seconds where it took minutes.
- New calls of `OntologyService`: `PlanSplit`, `CompareOntologies`, `MergeOntology`, `PlanOntologySplit` and `SplitOntology`. The op `split` of `EditOntology` now takes properties too, and each part can say what it `takes`, its `members`, and whether it gets the `rest`.
- `EditOntology` refuses a new property whose kind is neither `object` nor `data`. It took any word, and the values of such a property were lost.

### An ontology that fits the facts

- **The checkup finds where the ontology and the facts disagree**: a class that holds two kinds of things, a text that is really a short list, a property that only ever has one value, is too wide or too narrow, or lacks a value. Each problem shows the facts behind it and the change that settles it. No model is asked. [The guide](docs/pages/ontology.html#the-checkup)
- **Phase a class or property out** before you retire it, with the reason, a day and what to use instead. Agents and new documents use the replacement at once, whichever call an agent writes with, and old facts stay. [The guide](docs/pages/ontology.html#phasing-something-out)
- **Say how long a value stays good.** A job title that nothing confirmed for a year comes back to Review, and Accept makes it good for as long again. [The guide](docs/pages/review.html#values-that-need-a-fresh-look)
- **See what uses a class or property**: automations, answer tests, statements, kinds of records and who watches it.
- **See what is usually known and missing here.** The page of an entity lists the properties that most things of its class have and it has not.
- New calls of `OntologyService`: `Checkup`, `SetAside` and `GetUses`. New ops of `EditOntology`: `phase_out` and `set_good_for`. `TeamService/ListWork` takes the kind `aged`, `GetEntity` answers with `missing`, and each property of a class in `GetPage` with `known`.

### Guides

- **Every algorithm is explained**, from fact extraction to taxonomies: what it does step by step, the numbers it starts with and why. [The guide](docs/pages/algorithms.html), with a short version in the README.

### Models

- **Choose the model on the screen that asks it.** Ask, Clusters, Taxonomies, Live documents, Answer tests, summaries, the runs on the Overview and a change in plain words each have a list of the models on offer, with prices. The answer says which model wrote it. Under Models a namespace sets the model of every step, also for what runs by itself. See [the guide](docs/pages/llm-gateway.html#on-a-screen-of-the-workbench).
- **Register providers, and under each the models it may use.** A provider has a name, a kind (Anthropic, OpenAI and what speaks as it does, OpenRouter, HTTP or a plug-in), a key, limits and models. There can be any number of one kind, such as several Anthropic keys with other limits. Limits, pauses and spend are counted for each one. A model has settings of its own: name, effort, limits, longest answer, price and more. See [the guide](docs/pages/llm-gateway.html#registering-a-provider).
- **A workspace registers its own** on the new screen Models or with `PutProvider`, while Argus runs. They take its calls first. Keys are kept encrypted and never shown again. The limits of a workspace are on this screen too.
- **Turn models off and on for a namespace** on the screen Models. It says when they are off, as they are in every sample. When Argus cannot keep a key, the form for a provider says so before anybody types one, and `Providers` says why in `no_keys`.
- **The models on offer are the registered ones.** `LLMGatewayService/Models` lists them for each step. Argus asks no provider for its list. Everybody who may ask may choose one of these, and another one still takes the right to manage settings. That is now also checked for models that are named in the message of a call.
- **A provider that is over its limit does not hold a call up** when another one has the model. The call goes there at once.
- **Each answer names its models** in the header `x-argus-models`. A labelling of documents keeps the model it was started with.

### The API

- **The REST API is gone, and calls take its place.** Every part of Argus is one service in `proto/`, which answers gRPC, gRPC-Web and plain JSON over POST, at `/argus.<package>.v1.<Service>/<Method>`. Plain HTTP stays for files (`POST /ui/uploads`, `GET /ontology/export`, `GET /temporal/export`, `GET /ui/team/export/{what}`), signing in, `/health`, the guides and `/mcp`. The guide has [the API by task](docs/pages/usage.html#the-api-by-task). What each route became:

| It was | Now call |
|---|---|
| `/ui/entities`, `/entities`, `/ui/facts`, `/resolution`, `/contradictions`, `/ui/instances`, `/knowledge/run`, `/temporal/duplicates`, `/temporal/.../validity` | `argus.knowledge.v1.KnowledgeService` |
| `/ui/documents`, `GET /ui/uploads`, `/sources/sync`, `DELETE /documents/{id}` | `argus.knowledge.v1.SourcesService` |
| `POST /documents`, `GET /documents/{id}` | `argus.ingest.v1.IngestService` |
| `/temporal/...`, SPARQL too | `argus.knowledge.v1.HistoryService` |
| `/ontology`, `/ui/graph`, `/ui/elements`, `/ui/versions`, `/ui/changesets`, `/changesets`, `/curator`, `/validate`, `/ui/ontology` | `argus.registry.v1.OntologyService` |
| `/review`, `/rules`, `/ui/rules`, `/ui/learn`, `/agent-changes` | `argus.review.v1.ReviewService` |
| `/ui/team` | `argus.review.v1.TeamService` |
| `/ui/team/alerts` | `argus.alerts.v1.AlertsService` |
| `/runs` | `argus.extraction.v1.ExtractionService` |
| `/ui/summary`, `/ui/search`, `/ui/history`, `/log`, `/metrics` | `argus.workbench.v1.WorkbenchService` |
| `/ui/samples`, `/ui/namespaces` | `argus.namespaces.v1.NamespacesService` |
| `/ui/settings`, `/ui/guidance` | `argus.settings.v1.SettingsService` |
| `/ui/automations` | `argus.rules.v1.RulesService` |
| `/search` | `argus.search.v1.SearchService` |
| `/ask` | `argus.ask.v1.AskService` |

- **What was in the address is in the message.** `GET /ui/facts/{id}` is `GetFact` with `id`, and `?limit=5` is `"limit": 5`. A list answers `{"items": [...]}`, also where a route gave a bare list. `effective` and `reason` have the names they had. Who does it comes from the sign-in or the header `x-argus-actor`, so `reviewer` can be left out.
- **A run is waited for by itself.** `StartDiscovery` and `StartPopulation` have no `wait`. Their answer is the run, with its `state` and numbers such as `facts_written` in place of `status` and `stats`.
- **Search and Ask answer in typed fields.** `Follow` streams the steps to an answer. What was `include` and `exclude` is `include` with true or false for each source, the limits are in `limits` and the ranking in `ranking`, `known` is `known_at`, and the mode `claude` is `model`. `result_json` and `by_kind` are gone.
- **Alerts have fewer calls.** `SetState` also snoozes, and `Watch` also changes a watch. The field `memberId` is `member`, `at` is `created_at`, and `counts` holds `open` by kind and `unread`. The operations `snooze_alert` and `edit_watch` for agents are part of `set_alert_state` and `add_watch`.
- **One status for one kind of refusal.** What cannot be done as things stand now, such as a change while you look at a day in the past or a run without an ontology, is `failed_precondition`, which is 400 over JSON. A change over something that another person changed since you loaded it is `aborted`, which is 409. Work that is too large is `resource_exhausted`, which is 429, and 413 for a file. The text no longer starts with "invalid: ".
- **A field that a call does not know is refused** in JSON (400). The error names the field and the ones there are. v0.3.0 ignored it, so a question with `txAt` in place of `knownAt` got the answer of today. gRPC and binary Protobuf still ignore fields that they do not know.
- **An upload may be a form**, as `curl -F file=@call.txt` sends it. Before, the form around the file was stored as part of its text. A form with no file or with several is refused.
- **An address where nothing is answers in JSON** with `code` and `message`, as a call does. It names the call that was meant when one is spelled nearly like it, and for a route of v0.3.0 the service that took its place.
- `X-Argus-Seen` with something that is no time is refused with 400, where it answered 500, and is in [the guide](docs/pages/usage.html#the-api-by-task). The operation `add_document` takes a text without a `format`.
- **While OpenSearch is away, search says so** with 503 `unavailable`, where it answered 500 "something went wrong". A question is still answered from the facts, with a note that the texts were not looked at.
- **Calls answer JSON with the names of `proto/`**, such as `created_at` where it was `createdAt`, and also write a field that is zero, false or empty. What you send may use either name.
- **Every call takes part in the same things.** The headers `x-valid-at` and `x-tx-at` ask a call that reads for a point in time, and a change can be undone with one click.
- **A fact says how its source puts it.** `assertion_status` is `asserted`, `negated`, `hypothetical` or `requested`, and takes the place of `negated` in `WriteFacts`, `Watch`, `AddFacts` and the agent tools `add_facts` and `suggest_fact`. `Preview`, `FindPaths`, the history and the answers to agents have it too. Before, "might grow to 26 seats" looked the same as a plain fact there.
- **Text without a format gives facts.** `PutDocument` without a `format` and without blocks reads the content as text, or as a conversation when it is one. `Preview` reads a text as it would be read when stored, and takes a `format`. Before, both found no facts without a model and did not say why.

### Facts and names

- **A left out middle name is suggested as a duplicate.** "Christina Koch" and "Christina Hammock Koch" are shown to a person when they have something in common, and are never merged without one.
- **Accepting facts no longer lowers others.** A fact from a spreadsheet, a record or an agent went from 1.00 to about 0.8 with the first verdicts on other facts. It now stays where its reader put it, until verdicts on facts like it say otherwise.
- **What waits for a fixed list stays out until a person decides.** A name that is not on the list, or that was rejected, and every fact about it are left out of Ask, search, the graph, paths, the film, summaries, the agent tools and the exports. Before, they came back as if they were true. The search index is built again by itself after the upgrade.
- **An undo closes a fixed list again.** What had come onto the list only because a merge or a switch had opened it waits again, unless a person decided about it in between.
- **Allowed values match in any writing.** “High” on the list and “high” in a text are the same value, in every alphabet. A list keeps each value once and no empty ones.
- **Refusals say why.** Accepting many facts at once gives the same sentence for a refused one as accepting it alone. A report on clusters that the model did not write in a readable form says so. Both said "something went wrong on the server". A run of answer tests on a namespace that does not exist is refused, where it used to finish with every answer wrong.
- `ListVersions` of the ontology says in `author_kind` whether a person or an agent made a version.
- **Messages name things and not ids.** A refused edit of the ontology says “account” and not `cls_0e2e`, and that something is retired or was merged into what. When a model fails, people read whether the provider did not answer, refused the call or is over a limit. Its address and its answer are in the log of the server only.
- **A web hook says what changed.** Its event carries the change, unless a rule gives data of its own. It used to be empty.
- **What left the graph leaves the list of entities, and comes back as the same row.** After a source was removed, or a kind of record was taken out, its entities stood in Entities without a fact, and a second time once they came back.
- **Tables with the same columns are read the same way.** The rows of a second sheet became things of a kind called "name" and lost their facts, because only the name of the first file said what its rows are.
- **A fact written by hand has to fit its property.** A date takes a date, a number or an amount a number, and a list one of its values. Spaces alone are no value, and a contact has no monthly price. The refusal says what the property takes.
- **A large text file is looked through for new classes in seconds.** Fifteen thousand short sentences kept a workspace busy for minutes, and every later upload of it waited.
- **Nothing of a deleted workspace stays in the database.** Copies of its ontology, the names its automations use and the history of its answer tests were left behind. The same holds for a sample that is removed.
- **Two people who merge the same two entities at once, each into the other name, no longer both read that it worked.** The second one is told which name was kept.
- **A search for facts with a filter finds what the filter names.** A search for “launch date” among the launch dates found nothing, because the words also name a launch pad and only its neighbourhood was looked at.
- **A filter value that does not exist is refused with the values that do.** The lists of facts and entities, the graph and the search answered with an empty list.
- **An agent can try a change first in every namespace.** With `preview`, `change_operation` failed in any namespace but `default`, and `merge_ontology` from a namespace failed in all of them.
- **An agent no longer takes away what a person accepted by rejecting the thing it is about.** It could reject an entity with accepted facts on it, and facts and entities marked as reviewed. What nobody confirmed it may still reject.
- **“How many missions are there?” counts the missions.** Ask read the word as the first half of “mission specialist” and counted two of those. When a part of a question could not be read and nothing matches, it no longer says 0.
- **“Which missions launch before 2027 but after Artemis I?” lists the launches before 2027** and says that it did not compare with Artemis I. It was read as the last day of 2026.

### Removed

- **The alignment to schema.org and FIBO**, with its screen Standards, its exports and the vocabularies that came along. The exports of the ontology as OWL and SHACL stay.
- **The workflow language of automations.** A rule is a form now: what starts it, conditions, waits and actions, with values such as `{subject.name}` in its texts. The editor for the file and the expressions in jq are gone. The guide has [conditions, waits and values](docs/pages/automations.html#conditions-waits-and-values).
- **The second way to find an ontology**, `discovery: profile`, and the choice on the Overview. The parameter `tree_block` of the reader is gone too, which arranged classes in blocks and scored worse.
- The folder `contracts`.
- In Go: `access.AddActions`, `blob.Open` and `blob.Register`, `documents.Check`, and `Server.DocumentsChanged`. Nothing used them.

### Upgrading

- **Take `search_url` out of `argus.yaml`** if it names an OpenSearch. The start says so too. Search is then in the database.
- **Your Postgres needs the extension pgvector.** With `docker-compose.yml` there is nothing to do but `docker compose up -d --remove-orphans`: its new image is the same Postgres 16 with pgvector, and it opens the data you have. `docker volume rm <project>_searchdata` deletes what OpenSearch kept, where `<project>` is the name of your folder. In another Postgres install the package, such as `postgresql-16-pgvector`. Then let an administrator of it run `CREATE EXTENSION vector; CREATE EXTENSION fuzzystrmatch;` once, unless Argus connects as one. [Every way](docs/pages/configuration.html#where-search-lives)
- **The index is built once more** in the first search of each namespace. A namespace that embeds with a paid model pays for its vectors again.
- **Raise `ask.timeout_ms` if your model is slow**, such as one on your own machine. A question ends after 2 minutes now, and you then get the answer by rules.
- `opensearch_fallback` is gone from the settings of a namespace. It did nothing. Take it out of `argus.yaml` if it is there.
- In Go, the package `ports/search/opensearch` and `config.LocalSearch` are gone. `ports/search/postgres` takes their place, and a filter of `search.Query` has to be one of the fields it lists.
- **In a search request, `recipe`, `reranker` and `vector_weight` stand inside `ranking`**, as in a question. The old fields are refused by name. `Suggest` no longer lists recipes and rerankers, `SearchService/Rankings` does.
- **Automations are carried over** when they say what the form can say: kinds of change, one class and property, simple conditions, waits, and calls with values in their texts. Any other is paused with a note, and the workbench shows its old text so that you can write it again. Look at the list of automations after the upgrade. The actions have shorter names, `log` in place of `log:1.0.0@default`.
- **Alignments are not carried over.** Export them as SSSOM from v0.3.0 first when you need them. Argus leaves the schema `align` in the database, but does not read it, and does not empty it when a namespace is deleted. `DROP SCHEMA align CASCADE` removes it.
- **Take `vocabularies`, `settings.align`, `discovery: {name: profile}` and `tree_block` out of `argus.yaml`.** The start names what it does not know. In the settings of namespaces they go by themselves.
- **Write `models` in `argus.yaml` anew** if you have it. The start names what it does not know. `models` of a provider is now a list of models with an `id`, and what was a short name there is its `name`. Prices are `input_usd` and `output_usd` of the model in place of `models.prices`. `embed_model` is a model with `embeds: true`, and `no_effort` is `effort: none`. An entry under `models.limits` counts for each workspace, so `each_workspace` is gone, and a limit for everybody together stands at the provider or its model. [The guide](docs/pages/configuration.html#the-file) has every field.
- **OpenRouter is a kind of its own.** Its models have to be registered, as in [the guide](docs/pages/llm-gateway.html#openrouter).
- In Go, a provider says its models and prices in `Info`. The method `Price`, `ModelMap`, `Prices` and the aliases are gone from `ports/llmgateway`, and the built-in providers are in `ports/llmgateway/providers`.
- **Upgrade Argus before the programs that call it.** A program made for a newer version may send a JSON field that an older Argus refuses.
- **Move your programs to calls** before you upgrade what they talk to. The table above says which service each route went to, and v0.3.0 answers many of the calls already.
- **From v0.3.0 there is no way back without a backup.** Make one, and stop v0.3.0 before you start this version. The first start moves the database over by itself: documents, facts, reviews, settings, people and the whole history. The guide has [every step](docs/pages/upgrades.html).
- **A database from before v0.3.0** is refused and not changed. Start v0.3.0 on it once, and then this version.
- **Ask first.** `argus migrate --check` says what an upgrade would do and changes nothing.
- An upgrade is one transaction for the whole database. When anything fails, the database is as it was.
- An older version that meets a database of a newer one goes on when the newer one only added something. Else it stops, says which version to start, and writes nothing. `/readyz` and the calls of that older version give 503 with the reason, whichever part was changed.
- **Fewer tables.** Argus has 150 where it had 181. Each part has one file that shows all of its tables. The table `migrations` of each schema says which files ran and which version ran them, and `goose_db_version` is gone.
- Gone or merged: the tables for versions, long texts and small notes in schemas that never used them, the unused `review.team_members`, `index_state` and `index_name` of search, `states` and `readings` of clusters, the column `layer` of both logs, and five indexes that others covered. If you query the database yourself, look at these.
- In Go, a job store of your own (`ports/jobs.Store`) needs the new method `Clear`, which deletes all jobs of a namespace and says how many were running.
- In Go, `server.Migrate` takes the version of the program, and `server.Look` compares a database with it.
- In Go, some packages of `ports` have moved. `ports/entries` is in `ports/documents` (`documents.Entry`, `documents.EntrySource`, `documents.NewEntryMapping`), `ports/llmgateway/adapter` is in `ports/llmgateway`, and every package of tests for an adapter is in `ports/porttest` (`porttest.Access`, `porttest.Identity` and so on).

### The sample

- **A new Argus is never empty.** The first start, and each new workspace, comes with the sample in a namespace of its own. Your own namespace starts empty, a sample that you deleted stays away, and an Argus that was in use gets none by itself. `no_sample: true` turns it off.
- **Every feature has something to show.** Beside the 28 press releases the sample has the records of 121 NASA photos, a spreadsheet of facilities, clusters, a taxonomy, live documents, automations, answer tests, suggestions of an agent, and a made-up team at work. It still loads in seconds and without a model.
- **The tour goes through all features**, in five parts and 45 stops, with timelines, graphs and charts of the sample.
- **A short tour comes first.** Ten highlights take a few minutes. **Every feature** beside them opens the whole tour, which goes on with what you have not seen.
- A dataset of answer tests can belong to one namespace (`only_in`). It shows there only, and goes with it.
- The Reasoner no longer shows an id in place of a name for things that only an added statement speaks of.
- In Go, `Server.Welcome` loads the sample on a first start, for programs that hold Argus in themselves.
- **After an upgrade the old sample says what it is.** It showed the tour of the new one, with stops for things it never had. Its bar now offers the new sample, which is loaded beside the old one.

### Clusters

- **Clusters of up to a million documents and more.** The limit of 20,000 is gone. Each document is read once, new ones join the groups that are there, and topics stay the same topics while documents come. The guide has [times and memory](docs/pages/clusters.html#many-documents).
- **Topics agree better with how people sort texts.** The algorithm `kmeans` makes small groups first and merges the closest, and has a new parameter, `small`. The default of `restarts` is 2. The guide says [which embedding model](docs/pages/clusters.html#which-embedding-model) to take.
- **Choose where topics come from**: the subjects of a taxonomy, the meaning of the texts, the words they share, or a field that the documents carry, such as severity. When a taxonomy has filed most of the documents, its subjects come first. The number of topics is then a level of its tree.
- **Look inside one group**: a subject or a value of a field can be grouped again on its own, by any of these.
- **Pictures of the clusters**: a map to zoom into, documents over time, how alike the topics are, and how they split and join when their number changes. A pattern shows a usual document with the places marked that differ.
- **Look closer at clusters**: what changed, what may be wrong, groups by your own words, and a summary of each cluster. All of it works without a language model, and a button asks one for more.
- **Names for topics by a language model**, off by default: a name, a sentence, and a hint when two topics are the same subject. It never moves a document. Turn it on with `algorithms.cluster_names`.
- **Labels by a language model**, only when you start them: a model reads the documents a few at a time and gives each a label, by what it is about or by your own words, such as "root cause". You see the number of calls first and set a limit. The guide has [scores and costs](docs/pages/clusters.html#labels-by-a-language-model).
- **Facts from a pattern.** Argus reads a pattern of texts once, you check its fields, and all of its documents give their facts, new ones too. A fact says when its sources have the same wording.
- Documents can be taken out of a pinned cluster, and stay out.
- The parameters of the algorithm `patterns` have new defaults, and there is a new one, `alike`.
- A pinned cluster follows its documents to their newer texts, and two people who pin the same one at once get one pin.
- **Clusters stay fast with many documents.** For a pinned cluster Argus looks only at the documents that changed, and it counts what a labelling has not read yet as documents come. Labels count toward the documents that a process keeps in memory.

### Taxonomies

- **Taxonomies**: trees of subjects that you own. Argus drafts a tree from your documents or takes yours, files each new document under it with the sentence that says why, and suggests changes when the tree no longer fits. Subjects you touched change only when you say so. All of it works without a language model, and each step can use one. The guide has [the whole feature](docs/pages/taxonomies.html).
- **Taxonomies from the top down** with a language model, off by default: it reads a sample of the documents, divides it into subjects, and divides those again. Every other document is filed without a model. Turn it on with `algorithms.taxonomy_build`.
- **Taxonomies stay fast with many documents.** Counts and pages come from the database, so a job on 100,000 documents that finds nothing new takes 0.03 seconds instead of 0.6.
- Subjects that you add before there are enough documents for a draft are the tree. No draft is made beside them.
- An undo that would put a subject below itself, or give two subjects in one place the same name, is refused.

### Ways in

- **Argus listens to Kafka.** Name a topic in `argus.yaml`, and its messages come in as entries in the background. A crash loses none of them, and a broken message does not hold up the others. Other queues fit behind the same interface. See [the guide](docs/pages/streams.html).
- A process that Kafka gave up on no longer replaces a newer message with an older one of the same id (Kafka 3.1 or later).
- **A namespace that was made by writing into it is in the list**, also one from before. A slip in the header `Argus-Namespace` or in `--namespace` used to put data where nobody found it.
- **`argus load` no longer fails over entries that give too little for an ontology.** It ends with exit code 0, says that they are stored and not read yet, and counts them under `left`. Without a file it says that it reads standard input, and it stops there on SIGTERM.
- `argus mcp` answers a line that is no JSON-RPC message with an error and goes on, where the whole session ended.
- `argus load` refuses an entry that the database can never store and goes on, where it used to stop.
- **A stream waits for its workspace.** It takes no message while the workspace was not made yet, is paused or is being deleted.
- Long numbers in the data of an entry, and long ids in Excel files, keep all of their digits.
- Every call or page in a JSON file with several becomes a document of its own. Before, only the last one counted.
- Rows of a table with only a name are kept. Excel cells show times with minutes and seconds as Excel does.
- A CSV file with a quote that is never closed is refused, with the reason.

### Records

- **Records that name each other are linked.** A ticket with the `customer_id` C-100 leads to the customer record with that id, and not to a thing called C-100. Argus finds such fields by comparing the values, and you can set them on the page of a kind. See [the guide](docs/pages/records.html#records-that-name-each-other).
- **Each item of a list can be a thing of its own**, so that values that are only true together stay together. A vulnerability that affects two packages has each package with its own repaired version, where the versions used to stand on the vulnerability without their packages. Argus proposes it when the values prove it, and you can set it on the page of a kind or with `GOES_ITEM` in `SetKind`. See [the guide](docs/pages/records.html#items-of-a-list).
- **Filters on fields of one list hold for the same item of it.** A package and a version found every record that had both somewhere. Records from before are read again for this in the background, after the first such search or the next change.
- A fact about a thing in a list is no longer lost when the record names several. It goes to the thing in the same item.
- Taking a kind out of the graph also takes what its records said in older texts. An older value came back as if it were true.
- A kind of record is no longer stuck when the class of one of its things gets another name.
- An item that moves to another place in its list stays in the graph, and what a record no longer says goes also when its text changed several times at once.
- Argus goes on learning a kind after a change of it was taken back.

### Reading texts

- **Fixed lists.** A person can say that a class is complete, such as the services or the customers. Agents then link to what is on the list and never add to it. A name that is not on it waits in Review with its facts, beside the closest names on the list, so a real one that is spelled differently is not lost. It is a switch on the class, and the op `set_fixed`. The guide has [the details](docs/pages/ontology.html#fixed-lists).
- **An entity that was rejected can be brought back.** Accepting it also lets agents name it again. Before, its name stayed forbidden.
- **Four ways to help a model read**, all off by default: sentences like the text whose facts people confirmed, the properties closest to a text when there are many, questions and answers before the facts, and a second look at facts that do not fit the ontology. Solved examples raised F1 on Text2KGBench from 0.46 to 0.56. Questions and close properties brought no gain. See [Help a model read](docs/pages/algorithms.html#help-a-model-read).
- The vectors for similar examples and properties count toward the budget of the run, and its statistics say when words stood in for them (`ranked_by_words`).
- **Quotes are checked more strictly.** One that runs from one sentence, paragraph or row into the next without saying so is not found, nor one whose number has another sign.
- A name counts as named by a document only when more than a common word of it is there.

### Workbench and guides

- **Paste a text as a source.** Add text, beside Add files under Sources and on an empty Overview, takes notes, an email, a page or a call that is in no file, with a title and the day it is from. A program sends plain text without a `name` to `POST /ui/uploads`. [The guide](docs/pages/workbench.html#adding-a-text)
- **An owner can delete a namespace.** **Delete** under the namespace menu erases any namespace but `default` with all that is in it, after its name is typed. It closes at once, running work in it stops, whoever stands in it lands in `default`, and nothing that comes late brings it back. Over the API it is `NamespacesService/Delete`, for agents `delete_namespace`. See [the guide](docs/pages/workbench.html#delete-a-namespace).
- **A tab in a namespace that is not there says so.** When a sample was deleted, or the browser remembers a name from another Argus, the workbench goes to `default` with a word about it. It used to show an empty Overview under the old name. A program that wants the same refusal sends `X-Argus-Only-There: 1`.
- **Ask says "not read yet" in place of only "nothing on record".** An answer that finds nothing, or only a part, names how many documents wait, were never read or failed.
- **Ask says when a name is not on record.** Without a model, a question about Zebra Logistics was answered with the facts of Juniper Logistics, and one about Apollo 11 with those of other missions. Now the answer names what is not on record. "Artemis 2" finds Artemis II. A name in small letters is found by its place in the question. An answer that could do nothing with a word of the question is partial and names the word.
- **Ask says when it is not sure.** Without a model, an answer counts as answered only when every part of the question was used. Otherwise it is marked as partial, on the screen too, and its first note says what was left out. `status` is then `partial` where it was `answered`.
- **Ask finds dates by time.** "Which missions launch in 2028?" lists the launch dates that fall in 2028. Before, it listed every date that was on record as true in that year.
- Every screenshot of the guides and the README is new, most of them from the sample of NASA's Artemis program that each new user finds. `make pictures` takes them again.
- **The web UI is called Argus Workbench**, where it said Ontology workbench. Addresses stay as they are.
- **A more formal look for the workbench**: IBM Plex Sans, white sheets on cool grey with one dark blue, a light menu, and tighter tables. Screens and addresses stay as they are.
- **Seven fewer guides.** Two layers and swapping parts are in [architecture](docs/pages/architecture.html), your own sign-in in [people and access](docs/pages/people-and-access.html#your-own-sign-in), numbers and codes in [entities and facts](docs/pages/entities-and-facts.html#numbers-codes-and-ids), versions in [the ontology](docs/pages/ontology.html), and clones in [the workbench](docs/pages/workbench.html#clone-a-namespace). The one on Datadog belongs to argus-platform.
- **[Every feature on one page](docs/pages/features.html)**, with what it does for you, where to find it and the guide that explains it. New guides cover [entities, facts and the graph](docs/pages/entities-and-facts.html), [the ontology](docs/pages/ontology.html), [progress, trust and history](docs/pages/quality-and-history.html), and [queries and exports](docs/pages/query-and-export.html).
- The guides inside the program show all of their pictures. Three were missing.
- **Long lists are read faster from Postgres.** A list that is read page by page now follows its index, where every page sorted all rows before. The first look at the clusters of a million documents takes 20 seconds in place of 70.
- Escape closes a dialog also at the moment its form appears.
- **What you type stays.** A form that is open keeps its input when the screen reads new data in the background. A field of a kind of records that you put back right after saving stays put back.
- **Alerts, Inbox and the bell open for people who signed in.** The workbench sent a made up name with their requests, and the service refused them what is their own. It now ignores such a name from somebody who signed in.
- **In a workspace that you made, changes carry your name.** They said "reviewer" for whoever signed in as `admin`.
- **Somebody taken out of a workspace while in it lands on the welcome screen.** The screen stayed where it was and every click was refused.
- **Somebody new can make their first workspace** on the screen that welcomes them, where they may.
- **The workspace you are in stands above the namespace menu**, and a tab stays in its workspace when it loads again.
- **A session that ends no longer costs what you were writing.** You sign in again and the form is still there. Before you sign in, the workbench asks the service nothing but who you are.
- **Edit the values that a property may have** on the page of the property, and when you add one. Before, only the API could. Once a value is allowed, the facts that waited for it count.
- **A fact that is held back says why**, in Facts and in Review, such as a value that is not on the list.
- **Whoever may only read is offered no button that is refused**: the runs on the Overview, merging and telling apart, undoing a version, forgetting a rule, and loading or deleting the sample.
- **Looking at a day in the past**, the screens that always show today say so in a line at the top, and that comments, hand-overs and watches are saved all the same.
- **What people did stands apart from what agents did** on the page of an entity. History names the person whose account a program used.
- **A run of answer tests says when the model does not answer.** It stood still without a word. It names the model that grades only once one did.
- **A limit for a model that nobody knows is asked about** before it is saved.
- **On a phone the tour keeps the sentence that says what to do.**
- The first arrow key in the namespace menu opens the list and moves nobody to another namespace.
- Messages use words in place of ids and names of fields. The address of the provider of a model is shown only to people who manage the settings. Long values are cut, with the whole of them on hover. A page number out of range shows the last page. A press release in Sources is a page, not a wiki page.

### Telemetry

- **Dashboards on your machine.** One more compose file starts Grafana with seven dashboards: overview, requests, background work, documents, models, search, database. See [the guide](docs/pages/telemetry.html#dashboards-on-your-machine).
- **Every feature reports its work**: each step, job, SQL statement and call of another service has a duration and an outcome. `make check` refuses a feature without it.
- **One action is one trace**: what a request sets off in the background is in its trace, with every statement, search and model call. A chart leads to its traces, a trace to its log and to a chart of steps like it. See [Follow one action](docs/pages/telemetry.html#follow-one-action).
- **Postgres and OpenSearch report too**: their numbers and logs are on the dashboard of the database.
- `telemetry.Timed`, `telemetry.Histogram` and `Sink.Metric` take a context, and `telemetry.Linker` has `Continue`. A sink of your own needs both.
- **The log goes along with `telemetry: otlp`**, each line with its trace, and one line for each request. Set `otlp.skip_log` to keep it on the machine.
- **A wrong `telemetry` or `otlp.url` stops the start and says why.** Before, the program hung without a word and could only be killed. In Go, `telemetry.Configure` returns the error in place of a line in the log.
- Metrics go out every 15 seconds, where it was once a minute, with memory and CPU of the process.
- The number of documents that a population run read was always 0. It is right now.
- `argus.clusters.duration` is gone, `argus.work.duration` with the feature `clusters` has it. `argus.auth.requests`, `argus.edge.rate_limited` and `argus.tap.last_event_age_seconds` were never sent and are gone.

### Rights

- Reading clusters, records and taxonomies takes the right to read the ontology, and downloading a taxonomy the right to export, as the documents they are made of do. A model is asked only for people who may ask questions.
- What an agent does to a kind or a taxonomy is always marked as done by an agent.
- **After 20 wrong passwords in a minute the right one is refused too**, until the minute is over. Before, it was let in, so whoever was guessing went on during the wait. A program that sends a password with each call has to wait as well, so give it a token.
- A copy of a namespace finishes the work on its clusters, records and taxonomies that the original had not done yet.

## v0.3.0

The first release of Argus as one program in Go. It turns calls, documents and wiki pages into a knowledge graph with an ontology, quotes and dates, which people and agents use and correct.

### Start

Download the archive for your system, check it against `checksums.txt`, and run:

```bash
ARGUS_DATABASE_URL=memory:// ./argus demo   # sample data in memory, http://localhost:8080
```

Sign in as `admin` with the password `admin`, and change it before others can reach your Argus. To keep your data, use Postgres and OpenSearch, as in the [usage guide](https://argus-docs.argus-wiki.workers.dev/docs/usage/).

- With Go 1.26.12 or newer: `go install github.com/gstamatakis95/argus-knowledge-base/cmd/argus@v0.3.0`
- As a library: `go get github.com/gstamatakis95/argus-knowledge-base@v0.3.0`, then `server.Open`
- On a Mac, the binaries are not notarized. After a download with a browser, run `xattr -d com.apple.quarantine argus` once.

### What is in it

- **An ontology that builds itself** from your texts, with or without a schema to start from, and that people edit, merge and undo
- **Facts with a quote**, checked against the source, and with two kinds of time: when it was true, and when Argus learned it
- **A workbench** in the browser: search, Ask with cited answers, the timeline, the review queue, live documents, automations and alerts
- **Files and entries**: PDF, Word, slides, Markdown, HTML and calls, tables as CSV, TSV and Excel (.xlsx and .xlsm, up to 10,000 rows a file), and `argus load` for large bodies of dated entries
- **Documents with many fields**: JSON files and entries of any shape, up to thousands of fields each, filtered by any field, with a mapping for each kind of record that says which fields go to the graph
- **Clusters**: documents with the same wording or about the same thing, found with or without a model, which you can pin to the graph
- **Agents over MCP**, which can do what a person can, as far as their role allows, and never override what a person confirmed
- **People, teams, roles and workspaces**, with passwords, tokens or a sign-in of your own
- **No model needed.** Rules read plain texts without one. Claude, any server that speaks the OpenAI API and your own provider can be switched on, under a budget.
- **Exports** as OWL, SHACL, LinkML, JSON Schema and JSON-LD, and SPARQL queries

### Coming from v0.2.0

v0.2.0 was a Python program. Nothing carries over, neither its database nor its settings, so start with an empty database. The module path is new too: `github.com/gstamatakis95/argus-knowledge-base`.

### Good to know

- The newest changes were tested without a real language model. The [quality numbers](https://argus-docs.argus-wiki.workers.dev/docs/quality/) with Claude are from December 2026, before those changes.
- No real customer data has been measured yet.
- There are binaries for Linux and macOS, not for Windows.
