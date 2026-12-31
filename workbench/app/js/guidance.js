// Prompts and guidance: what people tell the models in their own words, with the whole prompt it goes into, what the
// service has learned from people, and plain-language edits. GuideButton opens the prompts on any other screen.
import { named, html, useState, useEffect, useRef, act, useData, Loading, Modal, bus, when, plural, href, Empty, settingsCall, ontologyCall, reviewCall, rows, gatewayCall, ModelPick, stepsOf } from "./ui.js"
import { PageHead, askFirst } from "./parts.js"
import { can, useTeam } from "./team.js"

const GROUP = { forbid_type: "Schema", forbid_property: "Schema", force_parent: "Schema", rejected_op: "Schema", must_link: "Names", cannot_link: "Names", type_example: "Names", forbid_entity: "Names",
  block_fact: "Facts", predicate_status: "Facts", fact_example: "Facts" }

function Curator() {
  const [msg, setMsg] = useState(""), [draft, setDraft] = useState(null), [busy, setBusy] = useState(false)
  const ask = async () => {
    setBusy(true)
    const r = await act(() => ontologyCall("CreateDraft", { message: msg }))
    setBusy(false)
    if (r) setDraft(r)
  }
  const apply = async () => {
    const r = await act(() => ontologyCall("ApplyDraft", { id: draft.changeset_id }), r => `Applied ${plural(r.applied, "change")}. The ontology is now version ${r.version}.`)
    if (r) {
      setDraft(null)
      setMsg("")
    }
  }
  const d = draft && draft.diff
  return html`<section class="panel"><header><h2>Ask for a change in plain words</h2></header><div class="body stack">
    <textarea class="field" placeholder="For example: rename client to customer, and make integration a kind of feature" value=${msg} onInput=${e => setMsg(e.target.value)}></textarea>
    <div class="row"><button class="btn primary" disabled=${!msg.trim() || busy} onClick=${ask}>Draft the change</button><${ModelPick} steps=${stepsOf("CreateDraft")}/></div>
    <p class="help">You see the exact edits before anything is applied.</p>
    ${draft && html`<div class="editor m0">
      ${draft.problems && draft.problems.length > 0 && html`<p class="err">${draft.problems.join(", ")}</p>`}
      ${draft.ops.length > 0 ? html`<div><p class="mb1"><b>This would make ${plural(draft.ops.length, "change")}:</b></p>
        <div class="diff">${d.added.map(x => html`<div class="add"><b>+</b><span>${x.label}</span></div>`)}
          ${d.changed.map(x => html`<div class="chg"><b>~</b><span>${x.label}: ${Object.keys(x.fields).filter(f => f !== "locked").join(", ")} changed</span></div>`)}
          ${d.removed.map(x => html`<div class="del"><b>−</b><span>${x.label}</span></div>`)}</div>
        <div class="row mt2"><button class="btn primary" onClick=${apply}>Apply ${plural(draft.ops.length, "change")}</button><button class="btn quiet" onClick=${() => setDraft(null)}>Discard</button></div></div>`
        : html`<p>No edit was recognised in that request. Name the classes or properties as they appear in the ontology.</p>`}</div>`}
  </div></section>`
}

function Rules() {
  const state = useData(() => rows(reviewCall("ListRules")), [])
  const [open, setOpen] = useState("")
  return html`<section class="panel"><header><h2 class="grow">What the agents have learned from you</h2></header>
    <${Loading} state=${state}>${rules => {
      if (!rules.length) return html`<${Empty} title="Nothing yet" inside>Each correction you make becomes a rule here: a rejected class is not proposed again, a merged name keeps resolving to the same entity, a corrected reading is applied to later documents.<//>`
      const groups = {}
      rules.forEach(r => (groups[GROUP[r.kind] || "Other"] ||= []).push(r))
      return html`<div class="body stack">${Object.entries(groups).map(([g, list]) => html`<div><div class="row"><h3 class="grow">${g}: ${plural(list.length, "rule")}</h3>
          ${list.length > 6 && html`<button class="link small" onClick=${() => setOpen(open === g ? "" : g)}>${open === g ? "Show fewer" : "Show all"}</button>`}</div>
        ${(open === g ? list : list.slice(0, 6)).map(r => html`<div class="row line oneline top-row">
          <span class="grow">${r.text}<span class="faint small"> from ${named(r.by)}, ${when(r.at)}</span></span>
          ${can("steward") && html`<button class="btn sm quiet" onClick=${async () => await askFirst("Forget this rule?", "The agents may repeat the mistake it prevents.", "Forget the rule") && act(() => reviewCall("DeleteRule", { id: r.id }), "Forgot the rule")}>Forget</button>`}</div>`)}</div>`)}</div>`
    }}<//></section>`
}

// What each model step does, for people.
const STEP = { extract: "Reading a text", cluster: "Grouping names", canon_types: "Sorting kinds of things", canon_preds: "Sorting relations", define: "Writing a definition", same_concept: "Comparing two classes or properties",
  choose_parent: "Choosing a parent class", taxonomy: "Arranging classes", questions: "Asking what a text answers", repair: "Finding a better property", curate: "Editing the ontology on request", contradict: "Comparing two facts", summarize: "Writing a summary", answer: "Answering a question", reflect: "Reflecting on a question", document: "Writing a document",
  rerank: "Ordering what a search found", verify: "Checking a fact against its text", grade: "Grading an answer", ask_model: "Answering in an automation", investigate: "Investigating in an automation",
  name_topics: "Naming clusters", read_pattern: "Naming the fields of a pattern", explain_cluster: "Explaining a cluster", check_clusters: "Checking clusters", regroup_clusters: "Grouping clusters by a wish", report_clusters: "Reporting what changed",
  draft_labels: "Proposing labels", label_documents: "Labelling documents", subjects: "Changing a taxonomy", file_documents: "Filing documents" }

// A prompt with what people say in it marked.
function Marked({ text, said }) {
  const out = []
  let rest = text
  while (rest) {
    const next = said.map(s => ({ s, at: rest.lastIndexOf(s) })).filter(x => x.at >= 0).sort((a, b) => b.at + b.s.length - a.at - a.s.length)[0]
    if (!next) break
    out.unshift(html`<mark>${next.s}</mark>`, rest.slice(next.at + next.s.length))
    rest = rest.slice(0, next.at)
    said = said.filter(s => s !== next.s)
  }
  return html`<pre class="guide-prompt" tabindex="0">${rest}${out}</pre>`
}

// What a model is sent for each step that reads a part, with the text as it stands in the box, saved or not.
function WholePrompt({ part, text, replace }) {
  const [said, setSaid] = useState({ text, replace }), [step, setStep] = useState("")
  useEffect(() => {
    const t = setTimeout(() => setSaid({ text, replace }), 300)
    return () => clearTimeout(t)
  }, [text, replace])
  const state = useData(() => settingsCall("PreviewGuidance", { part, guide: said }), [part, said])
  return html`<div class="guide-whole stack"><${Loading} state=${state}>${d => {
    const p = d.prompts.find(p => p.step === step) || d.prompts[0]
    return html`<div class="stack">
      ${d.prompts.length > 1 && html`<label class="row small dim">What the model is doing<select class="field" value=${p.step} onChange=${e => setStep(e.target.value)}>${d.prompts.map(p => html`<option value=${p.step}>${STEP[p.step] || p.step}</option>`)}</select></label>`}
      <div><b class="small">Instructions</b><span class="faint small"> ${p.said && p.said.length ? "Your words are marked." : "Nothing of yours is in it yet."}</span><${Marked} text=${p.system} said=${p.said || []}/></div>
      <div><b class="small">Message</b><span class="faint small"> The data of each call goes into the places in braces.</span><pre class="guide-prompt">${p.message}</pre></div>
      ${p.off && html`<p class="help">No model does this step here now. This is what one would be sent.</p>`}</div>`
  }}<//></div>`
}

// What people say about one part, the standard text it adds to or replaces, and the whole prompt.
function PartEditor({ p, id, onSaved }) {
  const own = p.own || {}
  const [text, setText] = useState(own.text || ""), [only, setOnly] = useState(!!own.replace), [busy, setBusy] = useState(false), [whole, setWhole] = useState(false)
  const shown = useRef(own)   // only a text that was saved since replaces what is in the box, not the first one
  useEffect(() => {
    if (shown.current.text === own.text && shown.current.replace === own.replace) return
    shown.current = own
    setText(own.text || "")
    setOnly(!!own.replace)
  }, [own.text, own.replace])
  useTeam()
  const mayEdit = can("settings.manage"), said = !!(own.text || own.replace), off = (p.steps_off || []).length === (p.steps || []).length
  const save = async (text, replace, done) => {
    setBusy(true)
    const r = await act(() => settingsCall("SetGuidance", { part: p.part, guide: { text, replace } }), done)
    setBusy(false)
    if (r) onSaved(r)
  }
  return html`<div class="guide-body stack" id=${id}>
    <textarea class="field" aria-label=${p.title} maxlength="4000" readonly=${!mayEdit} placeholder=${mayEdit ? "For example: " + p.example : "Nothing yet"} value=${text} onInput=${e => setText(e.target.value)}></textarea>
    ${mayEdit && (p.standard || p.above) && html`<div class="seg" role="group" aria-label="How your text is used"><button aria-pressed=${!only} onClick=${() => setOnly(false)}>Add to the text below</button>
      <button aria-pressed=${only} onClick=${() => setOnly(true)}>Use only mine</button></div>`}
    ${p.above && html`<div class=${only ? "guide-text out" : "guide-text"}><span class="faint small">Set for all namespaces</span><p>${p.above}</p></div>`}
    ${p.standard && html`<div class=${only || (!p.standard_used && !own.replace) ? "guide-text out" : "guide-text"}><span class="faint small">Standard text</span><p>${p.standard}</p></div>`}
    ${off && html`<p class="help">No model does this step here now, so your text is kept and has no effect yet.</p>`}
    ${!mayEdit && html`<p class="help">You can read this. Changing it needs the right to manage settings.</p>`}
    <div class="row">${mayEdit && html`<button class="btn primary" disabled=${busy || (text.trim() === (own.text || "") && only === !!own.replace)} onClick=${() => save(text, only, "Saved. It counts from the next call to a model on.")}>Save</button>`}
      ${mayEdit && said && html`<button class="btn quiet" disabled=${busy} onClick=${() => save("", false, "Back to the text without yours")}>Remove mine</button>`}
      <span class="grow"></span><button class="link small" aria-expanded=${whole} onClick=${() => setWhole(!whole)}>${whole ? "Hide the whole prompt" : "See the whole prompt"}</button></div>
    ${whole && html`<${WholePrompt} part=${p.part} text=${text} replace=${only}/>`}
  </div>`
}

// One part of the work: its name and whose words count, and the editor when it is open.
function Part({ p, open, onOpen, onSaved }) {
  const own = p.own || {}, id = "guide-" + p.part
  return html`<div class="guide">
    <button class="guide-head" aria-expanded=${open} aria-controls=${id} onClick=${onOpen}>
      <span class="grow"><b>${p.title}</b><span class="dim small">${p.does}</span></span>
      ${own.text || own.replace ? html`<span class="tag flag">${own.replace ? "yours only" : "yours added"}</span>` : p.above ? html`<span class="tag">set for all</span>` : html`<span class="faint small">${p.standard ? "standard" : "nothing yet"}</span>`}
    </button>
    ${open && html`<${PartEditor} p=${p} id=${id} onSaved=${onSaved}/>`}</div>`
}

// The parts, or some of them by name, one open at a time.
function Parts({ only, first = "" }) {
  const state = useData(() => settingsCall("GetGuidance"), [])
  const [open, setOpen] = useState(first), [saved, setSaved] = useState(null)
  return html`<${Loading} state=${state}>${d => {
    const all = (saved || d).parts
    return html`<div>${(only ? only.map(n => all.find(p => p.part === n)).filter(Boolean) : all).map(p => html`<${Part} key=${p.part} p=${p} open=${open === p.part} onOpen=${() => setOpen(open === p.part ? "" : p.part)} onSaved=${setSaved}/>`)}</div>`
  }}<//>`
}

// The prompts that matter on a screen, to read and edit without leaving it. `parts` are names of parts, the first is
// open. The dialog hangs at the top of the page, so that a button can also stand in a form.
export const GuideButton = ({ parts, small }) => html`<button type="button" class=${small ? "btn sm quiet" : "btn"} title="Read and change what the models are told here" onClick=${() => bus.emit("prompts", parts)}>Prompts</button>`

// The dialog that GuideButton opens.
export function GuideDialog() {
  const [parts, setParts] = useState(null), close = () => setParts(null)
  useEffect(() => bus.on("prompts", setParts), [])
  return parts && html`<${Modal} title="Your prompts" onClose=${close}><div class="guide-dialog">
    <p class="help">Your text goes into every call to a model for that part, in this namespace only.</p>
    <${Parts} only=${parts} first=${parts[0]}/>
    <div class="row"><a class="link small" href=${href("guidance")} onClick=${close}>All prompts</a><span class="grow"></span><button class="btn" onClick=${close}>Close</button></div></div><//>`
}

// Which model does which step in this namespace, for all of its people and for what runs by itself.
function Models() {
  const state = useData(() => gatewayCall("Models"), [])
  const all = state.data?.steps || [], steps = Object.keys(STEP).map(name => all.find(s => s.step === name)).filter(s => s?.standard)
  if (!steps.length) return null
  return html`<section class="panel" id="models"><header><h2>Which model does what</h2></header>
    <p class="help guide-lede">This holds for everybody here, and for what runs by itself, such as reading a new file. On the screens that ask a model you can choose another one for yourself.</p>
    <div class="body model-steps">${steps.map(s => s.choices.length > 1 ? html`<${ModelPick} key=${s.step} saved steps=${[s.step]} label=${STEP[s.step]}/>` : html`<p><span>${STEP[s.step]}</span><span class="dim">${s.standard.id}</span></p>`)}</div></section>`
}

export function GuidanceView() {
  return html`<div>
    <${PageHead} title="Prompts and guidance" lede="Tell the models what matters to you, read the whole prompt, and prune what the agents learned from your corrections."/>
    <div class="stack g4"><section class="panel"><header><h2>Your prompts</h2></header>
      <p class="help guide-lede">Your text goes into every call to a model for that part, in this namespace only. The rules about sources and quotes always hold. Facts that were read before stay as they are until a document is read again.</p>
      <${Parts}/></section><${Models}/><${Rules}/>${can("steward") && html`<${Curator}/>`}</div></div>`
}
