# Prompts

Every text that Argus sends to a language model, one file each. Argus reads them from here when it is built, and [your own versions](../docs/pages/llm-gateway.html#reading-and-changing-the-prompts) from a folder when it starts.

- A file named after a step is its **instructions**, the system prompt.
- One that ends in `_message` is the **message** that goes with them. It holds the data.
- `{words in braces}` are filled in by Argus.

What the data itself looks like, such as one line per fact, is made in the code. So is the list of fields a model answers with.

## Reading documents

| File | What the model does |
| --- | --- |
| [extract](extraction/extract.txt), [message](extraction/extract_message.txt) | Reads a part of a document and lists its facts. The parts below go into it |
| [time](extraction/time.txt) | Part: read when a fact was true. Only with `read_valid_time` |
| [open](extraction/open.txt), [closed](extraction/closed.txt) | Part: may it name new classes, or only use those there are |
| [rejected_types](extraction/rejected_types.txt), [rejected_predicates](extraction/rejected_predicates.txt), [corrections](extraction/corrections.txt) | Part: what people rejected and corrected before |
| [pairs](extraction/pairs.txt), [entities](extraction/entities.txt) | Part: look only at these names |
| [days](extraction/days.txt) | Part: the days that "last week" and the like stand for in the text, worked out by rules |
| [table](extraction/table.txt) | Part: the header row, when the text starts in the middle of a long table |
| [solved](extraction/solved.txt) | Part: sentences like the text whose facts people confirmed. Only with `examples` |
| [shortlist](extraction/shortlist.txt) | Part: the properties closest to the text, when the ontology has many. Only with `relations` |
| [questions](extraction/questions.txt), [message](extraction/questions_message.txt) | Writes down the questions that a text answers, before its facts are read. Only with `questions` |
| [answers](extraction/answers.txt) | Part: those questions with their answers |
| [again](extraction/again.txt) | Reads the same text once more, for what it missed |
| [verify](extraction/verify.txt), [message](extraction/verify_message.txt), [context](extraction/verify_context.txt) | Checks a fact against the words it came from |
| [repair](extraction/repair.txt), [message](extraction/repair_message.txt) | Picks a property that fits for a fact whose own does not. Only with `repair` |
| [cluster](extraction/cluster.txt), [message](extraction/cluster_message.txt) | Groups names of the same thing |

## Building the ontology

| File | What the model does |
| --- | --- |
| [canon_types](extraction/canon_types.txt), [message](extraction/canon_types_message.txt) | Tidies the words for kinds of things |
| [canon_preds](extraction/canon_preds.txt), [message](extraction/canon_preds_message.txt) | Tidies the words for relations |
| [define](extraction/define.txt), [message](extraction/define_message.txt) | Writes a definition |
| [same_concept](extraction/same_concept.txt), [message](extraction/same_concept_message.txt) | Decides whether two classes or properties are the same |
| [choose_parent](extraction/choose_parent.txt), [message](extraction/choose_parent_message.txt) | Picks the class above a class |
| [concept_group](extraction/concept_group.txt) | Part: how a class with several names is shown when it shares its instances with another |
| [concept](extraction/concept.txt) | Part: how one class or property is shown in the messages above |
| [taxonomy](extraction/taxonomy.txt), [message](extraction/taxonomy_message.txt) | Arranges a list of classes under each other |
| [curate](extraction/curate.txt), [message](extraction/curate_message.txt) | Turns a request in plain words into changes of the ontology |

## Taxonomies

Only where a namespace chooses the algorithms that ask a model, or a person asks for it ([Taxonomies](../docs/pages/taxonomies.html)). The message is data only, so it has no file.

| File | What the model does |
| --- | --- |
| [arrange](taxonomies/arrange.txt) | Makes a tree of the groups of documents that were found |
| [topics](taxonomies/topics.txt) | Says in a few words what each document of a sample is about, for a draft from the top down |
| [divide](taxonomies/divide.txt) | Makes one level of a tree of these topics |
| [name](taxonomies/name.txt) | Names subjects and says what belongs there |
| [file](taxonomies/file.txt) | Files the documents that could not be placed by their words |
| [judge](taxonomies/judge.txt) | Judges the changes that counting found |
| [check](taxonomies/check.txt) | Looks at a tree and suggests what to make better |
| [change](taxonomies/change.txt) | Turns a request in plain words into changes of a tree |

## Keeping facts and answering

| File | What the model does |
| --- | --- |
| [contradict](knowledge/contradict.txt), [message](knowledge/contradict_message.txt) | Decides whether a newer fact ends an older one |
| [summarize](knowledge/summarize.txt), [message](knowledge/summarize_message.txt) | Writes the summary of an entity |
| [theme_report](knowledge/theme_report.txt), [message](knowledge/theme_report_message.txt) | Writes the report of a theme, when a person asks for it |
| [name_topics](clusters/name_topics.txt), [message](clusters/name_topics_message.txt) | Gives [topics of documents](../docs/pages/clusters.html) a name and a sentence. Only with `cluster_names=model` |
| [read_pattern](clusters/read_pattern.txt), [message](clusters/read_pattern_message.txt) | Names the places where the documents of a [pattern](../docs/pages/clusters.html) differ, and says which are things and which are facts. Once for a pattern |
| [explain](clusters/explain.txt), [message](clusters/explain_message.txt) | Says what a cluster of documents is about, what the cause may be and what to look at next |
| [check](clusters/check.txt), [message](clusters/check_message.txt) | Looks into suggestions to split or join clusters, or to take documents out of them |
| [regroup](clusters/regroup.txt), [message](clusters/regroup_message.txt) | Puts topics into the groups that somebody asks for in plain words |
| [draft_labels](clusters/draft_labels.txt), [message](clusters/draft_labels_message.txt) | Proposes labels from a sample of the documents, before a language model [labels all of them](../docs/pages/clusters.html) |
| [label_documents](clusters/label_documents.txt), [message](clusters/label_documents_message.txt) | Gives some documents a label each: one that is there already, a new one or none |
| [tidy_labels](clusters/tidy_labels.txt), [message](clusters/tidy_labels_message.txt) | Puts labels together that say nearly the same, once all documents are labelled |
| [fold_labels](clusters/fold_labels.txt), [message](clusters/fold_labels_message.txt) | Puts the small labels under the largest ones, when there are more than a person asked for |
| [report](clusters/report.txt), [message](clusters/report_message.txt) | Writes a short report about clusters that are new, growing or quiet |
| [rerank](search/rerank.txt), [message](search/rerank_message.txt) | Orders search results |
| [answer](ask/answer.txt), [message](ask/answer_message.txt) | Words the answer to a question |
| [weigh](ask/weigh.txt), [message](ask/weigh_message.txt) | Reads groups of sources or themes and scores what each says about a broad question. Only when a question asks for it |
| [join](ask/join.txt), [message](ask/join_message.txt) | Writes the answer to a broad question from the best of these points |
| [cite_again](ask/cite_again.txt) | Asks once more when that answer does not name its sources |
| [document](ask/document.txt), [message](ask/document_message.txt) | Writes a section of a [live document](../docs/pages/live-documents.html) |
| [document_dispute](ask/document_dispute.txt), [document_happened](ask/document_happened.txt), [document_missing](ask/document_missing.txt) | What the writer of a section is told about two sources that contradict each other or of which one settles the other, and when it calls something missing without a search |
| [reflect](ask/reflect.txt), [message](ask/reflect_message.txt) | Searches several times, then answers a question with Reflect |
| [reflect_day](ask/reflect_day.txt), [reflect_known](ask/reflect_known.txt), [reflect_draft](ask/reflect_draft.txt) | Part: the times that Reflect keeps to, and the answer by rules when it starts from one |
| [finish_now](agentloop/finish_now.txt), [use_finish](agentloop/use_finish.txt), [cut_off](agentloop/cut_off.txt) | What Reflect is told when it has to answer, did not use the tool for it, or was cut off |
| [grade](answertests/grade.txt) | Grades an answer in an answer test |

## Guidance

Each part of the work has a standard text that people add to or replace, for a namespace or one question ([Guidance](../docs/pages/guidance.html)). It stands in the prompt that is named here.

| File | What it says, and where |
| --- | --- |
| [facts](guidance/facts.txt), [entities](guidance/entities.txt) | What to look for and how to name it, in [extract](extraction/extract.txt) |
| [ontology](guidance/ontology.txt) | How fine the classes are, in [canon_types](extraction/canon_types.txt) |
| [changes](guidance/changes.txt) | When a newer fact ends nothing, in [contradict](knowledge/contradict.txt) |
| [summaries](guidance/summaries.txt) | How long a summary is, in [summarize](knowledge/summarize.txt) |
| [answers](guidance/answers.txt) | How an answer reads, in [answer](ask/answer.txt) |
| [documents](guidance/documents.txt) | How a live document reads, in [document](ask/document.txt) |
| [own](guidance/own.txt) | Puts what people wrote after a prompt, and says what it may not change |

## Agents and automations

| File | What the model does |
| --- | --- |
| [instructions](agents/instructions.txt) | What an agent that connects over MCP is told about Argus |
| [ask_model](automations/ask_model.txt) | The action "Ask a model" |
| [investigate](automations/investigate.txt) | The action "Let an agent look into it" |
| [report_tool](automations/report_tool.txt), [report_now](automations/report_now.txt) | How that agent hands in its report, and the reminder to do so |
| [decide](llmgateway/decide.txt), [message](llmgateway/decide_message.txt) | Chooses one of several options, for a call to `Decide` |

The agent tools have their descriptions in files too, next to the code that answers them: [ask](../internal/answers/ask/tools.json), [Reflect](../internal/answers/ask/reflect_tools.json), [review](../internal/knowledge/review/tools.json), [reasoner](../internal/ontology/reasoner/tools.json), [the rest](../internal/rest/agenttools.json) and [operations](../internal/operations/tools.json). The skill for Claude Code is in [plugins/argus-knowledge-base](../plugins/argus-knowledge-base).

## Benchmarks

| File | What the model does |
| --- | --- |
| [judge](extraction/judge.txt), [message](extraction/judge_message.txt) | Grades facts against their sources |
| [agent](benchmarks/agent.txt) | Does everyday jobs with the agent tools |
| [hand_in_tool](benchmarks/hand_in_tool.txt), [hand_in_now](benchmarks/hand_in_now.txt) | How it hands in its result, and the reminder to do so |
