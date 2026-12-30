// What the screens about clusters share: the calls, the settings of a view, the dialog to pin a cluster, and asking the
// service with or without a language model.
import { html, useState, useEffect, useRef, act, toast, reviewer, useData, af, decoded, Loading, Modal, plural, service, ModelPick, modelOf, stepsOf } from "./ui.js"

export const call = service("argus.clusters.v1.ClustersService")
export const author = () => ({ kind: "AUTHOR_KIND_HUMAN", id: reviewer() })
// The settings of the view as they stand in the address, and as the service takes them.
export const viewOf = q => ({ topics: +q.topics || 0, distance: +q.distance || 0, min_size: +q.min || 0, by: BYS[q.by] || "BY_UNSPECIFIED", of: q.of || "", level: +q.level || 0, ...insideOf(q) })
export const settings = q => ({ topics: q.topics, distance: q.distance, min: q.min, by: q.by, of: q.of, level: q.level, within: q.within })

// What the topics can come from, as the address and as the service say it. Values and subjects are there already, so
// their topics are not found but given.
const BYS = { subject: "BY_SUBJECT", meaning: "BY_MEANING", words: "BY_WORDS", field: "BY_FIELD", label: "BY_LABEL" }
export const wordOf = by => Object.keys(BYS).find(k => BYS[k] === by)
export const given = view => ["BY_SUBJECT", "BY_FIELD", "BY_LABEL"].includes(view?.by)
// Only a topic that was found among all documents can be pinned.
export const pinnable = (view, kind) => kind !== "KIND_TOPIC" || !given(view) && !view?.inside

// The group that the view is inside of stands in the address as one word.
const withinOf = (by, of, label) => [wordOf(by), of, label || ""].map(encodeURIComponent).join("~")
function insideOf(q) {
  if (!q.within) return {}
  const [by, of, label] = q.within.split("~").map(decoded)
  return { inside: { by: BYS[by] || "BY_UNSPECIFIED", of, label } }
}
// The change of the address that goes into a topic that is a value or a subject. Its documents are grouped anew.
export const into = (view, topic) => ({ within: withinOf(view.by, view.of, topic.label), by: "", of: "", topics: "", in: "", on: "" })
// And the change that leads back out, to all the groups that it is one of.
export const outOf = view => ({ within: "", by: wordOf(view.inside.by), of: view.inside.of, topics: "", in: "", on: "" })
// Whether a topic can be gone into. The smallest groups together are no value of their own.
export const enterable = (view, topic) => given(view) && topic.rest !== "REST_OTHERS"

// ---- words and numbers ----------------------------------------------------------------------------------------------
export const MEASURES = [
  ["spread", "Spread inside", "How far its documents are from its centre on average. Lower is tighter."],
  ["gap", "Gap to the nearest", "How far its centre is from the centre of the nearest other cluster. Higher is further apart."],
  ["separation", "Separation", "From -1 to 1. Near 1 it stands clearly apart, near 0 it touches another cluster."],
]
export const number = x => (x || 0).toFixed(2)
export const wordsOf = t => (t.words || []).join(", ") || "No telling words"
export const titleOf = t => t.name || wordsOf(t)

// ---- pinning --------------------------------------------------------------------------------------------------------
// `c` is the cluster. `extra` are further fields of the request, such as other clusters to keep as one with it, and `view`
// is the view when it is not the one in the address.
export function PinForm({ c, query, view, extra, onClose }) {
  const classes = c.classes || []
  const [name, setName] = useState(c.name || ""), [link, setLink] = useState(classes.find(k => k.suggested)?.id || ""), [working, setWorking] = useState(false)
  const save = async e => {
    e.preventDefault()
    setWorking(true)
    const pin = await act(() => call("PinCluster", { view: view || viewOf(query), ...extra, id: c.id, name: name.trim(), link_class_id: link, author: author() }), "Pinned. New documents that fit are added.")
    setWorking(false)
    if (pin) onClose()
  }
  return html`<${Modal} title="Pin to the graph" onClose=${onClose}><form class="editor tform" onSubmit=${save}>
    <p>It becomes an entity of the class ${c.kind === "KIND_TOPIC" ? "Topic" : "Pattern"}, with its documents as evidence. New documents that fit are added.</p>
    <label>Name<input class="field" name="name" ref=${af} required maxlength="200" value=${name} onInput=${e => setName(e.target.value)}/></label>
    <label>Link the entities of its documents<select class="field" name="link" value=${link} onChange=${e => setLink(e.target.value)}><option value="">None</option>${classes.map(k => html`<option value=${k.id}>${k.label}, in ${plural(k.documents, "document")}</option>`)}</select>
      <span class="help">Every entity of this class that its documents name is linked to it.</span></label>
    <div class="row end"><button type="button" class="btn" onClick=${onClose}>Cancel</button><button class="btn primary" disabled=${working || !name.trim()}>Pin to the graph</button></div></form><//>`
}

// Reads a cluster first, and then asks how to pin it.
export function PinSoon({ id, name, query, view, extra, onClose }) {
  const state = useData(() => call("GetCluster", { view: view || viewOf(query), id, limit: 1 }), [id])
  if (state.data) return html`<${PinForm} c=${{ ...state.data, name: name || state.data.name }} query=${query} view=${view} extra=${extra} onClose=${onClose}/>`
  return html`<${Modal} title="Pin to the graph" onClose=${onClose}><${Loading} state=${state}>${() => null}<//><//>`
}

// Says that a language model wrote something, and that it can be wrong.
export const ByModel = ({ of }) => html`<span class="tag" title="A language model wrote this from a few documents. It may be wrong.">By ${modelOf(of) || "a language model"}</span>`

// Asks the service, first without a language model and then with one when somebody presses the button. An answer that
// does not come leaves the one before it on the screen.
export function useAnswer(method, body, first = true) {
  const [state, setState] = useState({}), at = useRef(0), key = JSON.stringify(body)
  const ask = async (use_model, wanted = body) => {
    const n = ++at.current
    setState(s => ({ ...s, busy: use_model ? "model" : "plain" }))
    const got = await call(method, { ...wanted, use_model }).catch(e => {
      toast(e.message, true)
      return null
    })
    if (n === at.current) setState(s => ({ data: got || s.data, failed: !got && !s.data }))
  }
  useEffect(() => {
    if (first) ask(false)
  }, [key])
  return { ...state, ask, steps: stepsOf(method) }
}

export const AskModel = ({ on, state, onAsk, children = "Ask the language model" }) => on && html`<button type="button" class="btn" disabled=${!!state.busy} onClick=${onAsk || (() => state.ask(true))}>${state.busy === "model" ? "The model is reading" : children}</button><${ModelPick} steps=${state.steps}/>`
