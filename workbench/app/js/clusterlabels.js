// Labels that a language model gives the documents, on the screen Clusters: the dialog that starts it, with the number of
// calls first, and how far each of them is.
import { html, useState, useEffect, useRef, act, can, useData, Loading, Modal, af, plural, when, ModelPick, stepsOf } from "./ui.js"
import { askFirst } from "./parts.js"
import { call, author } from "./clusterparts.js"

const n = x => (x || 0).toLocaleString()
const SPARE = 1.1   // more calls than planned, for answers that leave something out

function StartForm({ onStart, onClose }) {
  const [criterion, setCriterion] = useState(""), [labels, setLabels] = useState(""), [groups, setGroups] = useState(""), [every, setEvery] = useState(false)
  const [most, setMost] = useState(""), [working, setWorking] = useState(false)
  const state = useData(() => call("PlanLabelling", { every_document: every }), [every]), plan = state.data
  const suggested = plan?.calls ? Math.ceil(plan.calls * SPARE) + 1 : 1
  const save = async e => {
    e.preventDefault()
    setWorking(true)
    const made = await act(() => call("StartLabelling", { criterion: criterion.trim(), groups: +groups || 0, every_document: every, max_calls: +most || suggested,
      labels: labels.split(",").map(l => l.trim()).filter(Boolean), author: author() }), "Started. You can go on working.")
    setWorking(false)
    if (made) onStart(made)
  }
  return html`<${Modal} title="Label the documents" onClose=${onClose}><form class="editor tform" onSubmit=${save}>
    <p>A language model reads the documents a few at a time and gives each one label. The labels are then topics like all others.</p>
    <label>Label them by<input class="field" name="criterion" ref=${af} maxlength="300" placeholder="Root cause, or which team has to act" value=${criterion} onInput=${e => setCriterion(e.target.value)}/>
      <span class="help">In your own words. Leave it empty for what the documents are about.</span></label>
    <label>Labels to start with<input class="field" name="labels" placeholder="Expired token, full disk" value=${labels} onInput=${e => setLabels(e.target.value)}/>
      <span class="help">With commas between them. Leave it empty, and the model proposes some from a sample. It adds others where none fits.</span></label>
    <label>About how many<input class="field" type="number" name="groups" min="1" max="100" placeholder="As many as fit" value=${groups} onInput=${e => setGroups(e.target.value)}/></label>
    <label class="tick"><input type="checkbox" name="every" checked=${every} onChange=${e => setEvery(e.target.checked)}/> Read every document</label>
    <p class="help dim small">Else one of each wording is read, and those that differ only in names and numbers get the same label. Tick it when a name or a number decides, such as a country.</p>
    <${ModelPick} steps=${stepsOf("StartLabelling")} label="Model that reads them"/>
    <${Loading} state=${state}>${p => p.missing ? html`<p class="notice">${p.missing}.</p>` : html`<p class="notice" role="status">That is about <b>${plural(p.calls || 0, "call")}</b> to the language model, for ${plural(p.texts || 0, "text")} of ${plural(p.documents || 0, "document")}.</p>
      <label>Most calls<input class="field" type="number" name="most" required min="1" max="10000" value=${most || suggested} onInput=${e => setMost(e.target.value)}/>
        <span class="help">It stops there and keeps what it has.</span></label>`}<//>
    <div class="row end"><button type="button" class="btn" onClick=${onClose}>Cancel</button><button class="btn primary" disabled=${working || !plan?.texts}>Start</button></div></form><//>`
}

export function NewLabels({ onStart, children = "Label with a language model" }) {
  const [open, setOpen] = useState(false)
  return can("steward") && html`<button type="button" class="btn" onClick=${() => setOpen(true)}>${children}</button>
    ${open && html`<${StartForm} onClose=${() => setOpen(false)} onStart=${made => {
      setOpen(false)
      onStart(made)
    }}/>`}`
}

const told = l => l.state === "LABELLING_STATE_RUNNING" ? `The model has read ${n(l.texts)} of ${plural((l.texts || 0) + (l.left || 0), "text")}.`
  : l.left ? `${l.state === "LABELLING_STATE_DONE" ? "" : "It stopped. "}${n(l.left)} of ${plural((l.texts || 0) + l.left, "text")} ${l.left === 1 ? "is" : "are"} not labelled yet.` : `All ${plural(l.texts || 0, "text")} are labelled.`

// How far the labelling of the view is, with the buttons to stop it, to have it go on and to delete it. `onMove` is
// called when there is more to see, and `onGone` when it was deleted.
export function Progress({ id, atOnce = 15, onMove, onGone }) {
  const state = useData(() => call("ListLabellings", {}), [id]), l = state.data?.labellings?.find(x => x.id === id), seen = useRef()
  const runs = l?.state === "LABELLING_STATE_RUNNING", key = l && `${l.texts} ${l.state} ${l.labels}`
  useEffect(() => {
    if (key && seen.current && seen.current !== key) onMove()
    seen.current = key
    if (!runs) return
    const t = setTimeout(state.reload, 3000)
    return () => clearTimeout(t)
  }, [key, runs, state.loading])
  if (!l) return null
  const change = async (more, said) => {
    if (await act(() => call("ChangeLabelling", { id, ...more }), said)) state.reload()
  }
  const goOn = async () => {
    const calls = Math.ceil(l.left / atOnce) + 2
    if (await askFirst("Go on labelling?", `That is at most ${plural(calls, "call")} to the language model, for ${plural(l.left, "text")}.`, "Go on")) change({ more_calls: calls }, "It goes on")
  }
  const remove = async () => {
    if (await askFirst("Delete these labels?", "The documents stay as they are. To get the labels back, the language model has to read the documents again.", "Delete the labels") && await act(() => call("DeleteLabelling", { id }), "Deleted")) onGone()
  }
  return html`<div class="notice panel cl-inside" role="status"><span>${told(l)} ${l.note} <span class="small dim">${plural(l.calls || 0, "call")} so far${runs ? `, at most ${n(l.max_calls)}` : ""}. ${l.model && `Labelled by ${l.model}. `}Started by ${l.author?.id || "somebody"}, ${when(l.created_at)}.</span></span>
    ${can("steward") && html`${runs ? html`<button type="button" class="btn sm" onClick=${() => change({ stop: true }, "Stopped")}>Stop</button>` : l.left > 0 && html`<button type="button" class="btn sm" onClick=${goOn}>Go on</button>`}
      <button type="button" class="btn sm quiet" onClick=${remove}>Delete the labels</button>`}</div>`
}
