# Guidance in your own words

Tell Argus what matters to you: what to look for in your documents, how to name things, how an answer should read. You write it as you would tell a new colleague, and a model reads it with every call for that part of the work.

<picture><source media="(max-width: 1199px)" srcset="diagrams/guidance-layers-phone.svg">
<img src="diagrams/guidance-layers.svg" alt="The standard text, the words for all namespaces, those of your namespace and those of one question go into one call to a model, in this order. Quotes, sources and the form of the answer cannot be changed."></picture>

Press **Prompts** on the screen you are on, write, and save. It counts from the next call on.

| On | You can guide |
| --- | --- |
| Ask | Answers |
| Sources, and an open source | Facts and entities |
| Ontology | The ontology and entities |
| Facts | Facts and changes |
| Entities, and the summary of one | Entities and summaries |

**Prompts and guidance**, under Setup, has all of them.

## See the whole prompt

**See the whole prompt** shows exactly what a model is sent for each step: the fixed rules, the standard text, your ontology as it is now, and your words, marked. It follows what you type, so you can look before you save.

![The prompt for reading a text, with the words of a person marked in it](img/workbench/whole-prompt.png)

You can change your own words here. The fixed rules around them are the same for everybody, see [Reading and changing the prompts](llm-gateway.md#reading-and-changing-the-prompts).

## The parts

| Part | What you can say | For example |
| --- | --- | --- |
| About (`about`) | What the namespace is for, and words that only you use. Every part below is told | "We sell booking software to hotels. A property is always a hotel." |
| Facts (`facts`) | What to look for, and what to leave out | "Always note prices and deadlines. Leave out travel plans." |
| Entities (`entities`) | What counts as a thing of its own, how to name it, which names mean the same | "HQ and the main office are the same place." |
| Ontology (`ontology`) | How fine classes and properties are, and how they are named | "Keep it small. Use the words of our price list." |
| Changes (`changes`) | When a newer fact ends an older one | "An offer never ends the price in a contract." |
| Summaries (`summaries`) | How the summary of an entity reads | "Start with the contract and its end date." |
| Answers (`answers`) | How a question is answered, with Reflect too | "Always name the customer's plan." |
| Live Documents (`documents`) | How [live documents](live-documents.md) read | "Write for the sales team. Open points come first." |

Each part except the first has a standard text, so you need to write nothing. You see it next to your own. Your text **adds to** it, or takes its place when you choose **Use only mine**. The standard texts are files in [prompts/guidance](../prompts/README.md#guidance).

## For one question

Whoever may ask can say how this one answer should read: on the Ask screen under **Options**, or in the request. The settings of the namespace stay as they are.

```sh
curl -G localhost:8080/ask --data-urlencode "q=Which plan is Juniper Retail on?" \
  -d mode=claude --data-urlencode "guidance=Answer in Greek, in one sentence."
```

`guidance_replace=true` leaves out everything said about answers before. Over gRPC it is the field `guidance` of `AskRequest`.

Any other part can be set for one request too, such as a run over some documents, by somebody who manages the settings:

```sh
curl localhost:8080/runs/population -H 'Content-Type: application/json' \
  -H 'Argus-Settings: {"guidance": {"facts": {"text": "Note every price."}}}' -d '{}'
```

## For all namespaces

An operator writes it into [argus.yaml](configuration.md#the-file). A namespace adds to it, or replaces it for itself.

```yaml
settings:
  guidance:
    about: {text: "We sell booking software to hotels."}
    answers: {text: "Answer in British English."}
```

## Over the API and with agents

| | Read | Change |
| --- | --- | --- |
| REST | `GET /ui/guidance` | `PUT /ui/guidance/facts` with `{"text": "...", "replace": false}` |
| gRPC | `SettingsService.GetGuidance` | `SettingsService.SetGuidance` |
| Agents, over MCP | `get_guidance` | `set_guidance` |

The whole prompt is `POST /ui/guidance/facts/preview`, `SettingsService.PreviewGuidance` and `preview_guidance`. With a `text` it shows the prompt as if that was saved, and saves nothing.

Reading it needs the right to see the workspace, and changing it the right to manage settings. Every change is a version of the settings, with who made it.

## Good to know

- **It needs a model.** Steps that work by rules do not read it, and the screen says for which parts that is so. Your text is kept for when a model does the step. See [Without a model](without-a-model.md).
- **Facts that were read before stay.** To apply new guidance to a document, read it again with a population run that names it. Nothing that was found before is removed by that.
- **It cannot loosen the rules.** A fact still needs its exact quote and an answer its sources. The code checks both, whatever the text says.
- **It is not a source.** What you write here never becomes a fact by itself. Add a document for that.
- **Corrections are for single cases.** Reject or fix a fact in the [review](review.md), and the agents learn from it. Both lists stand on the same screen.
- **Adding works better than replacing.** In a small trial, adding to the standard text dropped exactly what the guidance asked to leave out. Replacing it also lost facts about who works where.
- **Keep it short.** Each text goes into every call for its part, so it costs a little each time. One layer can say up to 4,000 characters about a part.

To change the prompts themselves, see [Reading and changing the prompts](llm-gateway.md#reading-and-changing-the-prompts).
