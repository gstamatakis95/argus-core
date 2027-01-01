// Facts: one row component shared by every screen that shows a fact, its inline editor, and the fact explorer.
import { html, useState, useEffect, act, useData, Loading, Pager, StatusFilter, StatusPicker, Status, Lock, Conf, Quote, EntityPicker, ClassSelect, Modal, href, go, plural, toast, factValue, STATUS_LABEL, af, openSource, Empty, setStatus, can, once, knowledgeCall, reviewCall } from "./ui.js"
import { PageHead, KeysButton, useKeys, useCursor, Pane } from "./parts.js"

import { Marks, AssignMenu, SavedViews, ExportMenu } from "./team.js"
import { ChangelogButton } from "./changelog.js"
import { GuideButton } from "./guidance.js"

const STANCE = { asserted: "Stated as true", negated: "Stated as not true", hypothetical: "Being considered", requested: "Asked for" }
const REASONS = { wrong_value: "The value is wrong", wrong_entity: "It is about a different thing", not_stated: "The source does not say this", outdated: "No longer true", other: "Another reason" }

export const Triple = ({ f, link = true }) => html`<span class="triple">
  ${f.subject ? html`<a class="name" href=${link ? href("entities", f.subject.id) : null}>${f.subject.name}</a>` : html`<span class="faint">unknown</span>`}
  <a class="p" href=${href("ontology", f.property.id)} title="Open this property">${f.property.label}</a>
  ${f.object ? html`<a class="name" href=${href("entities", f.object.id)}>${f.object.name}</a>` : html`<span class="v">${String(f.value ?? "")}</span>`}
  ${f.assertion_status !== "asserted" && html`<span class="tag ${f.assertion_status}" title=${STANCE[f.assertion_status]}>${f.assertion_status}</span>`}
</span>`

// Why a fact waits, in words. The service says for each reason which rule it is about.
const RULES = [
  [/^enum: '(.*)' not in \[(.*)\]$/, (_, value, list) => `“${value}” is not an allowed value. Allowed are ${list.replaceAll("'", "").replaceAll('"', "")}`],
  [/^datatype: expected (\S+), got \S+$/, (_, type) => `The value should be ${{ number: "a number", integer: "a whole number", date: "a date", money: "an amount of money", boolean: "yes or no" }[type] || "of another type"}`],
  [/^(domain|range): (subject|object) /, "the $2 "], [/^\w+: /, ""],
]
const upper = s => s && s[0].toUpperCase() + s.slice(1)
const whyHeld = f => (f.violations || []).map(v => {
  const [from, to] = RULES.find(([r]) => r.test(v)) || ["", ""]
  return `${upper(v.replace(from, to))}.`
}).join(" ")
const Held = ({ f }) => f.state === "pending" ? html`<span class="tag flag" title=${whyHeld(f) || "It does not count until a person accepts it"}>held back</span>` : null
const WhyHeld = ({ f }) => f.state === "pending" && whyHeld(f) ? html`<p class="help" data-testid="why-held">${whyHeld(f)}</p>` : null

// Marks a fact that an agent suggested and a person accepted.
const SuggestedBy = ({ f }) => f.suggested_by ? html`<span class="tag why" title="An agent suggested this and a person accepted it">suggested by ${f.suggested_by}</span>` : null

function FactEditor({ f, properties, onDone }) {
  const [pid, setPid] = useState(f.property.id)
  const prop = properties.find(p => p.id === pid) || f.property
  const [obj, setObj] = useState(f.object)
  const [value, setValue] = useState(f.object ? "" : String(f.value ?? ""))
  const [stance, setStance] = useState(f.assertion_status)
  const [reason, setReason] = useState("wrong_value")
  const [busy, setBusy] = useState(false)
  const save = async () => {
    const edit = {}
    if (pid !== f.property.id) edit.property_id = pid
    if (prop.kind === "object") { if (obj && (!f.object || obj.id !== f.object.id || edit.property_id)) edit.object_id = obj.id }
    else if (value !== String(f.value ?? "") || edit.property_id) edit.value = value
    if (stance !== f.assertion_status) edit.assertion_status = stance
    if (!Object.keys(edit).length) return onDone()
    if (prop.kind === "object" && !obj) return toast("Choose the entity this fact points to", true)
    setBusy(true)
    const r = await act(() => knowledgeCall("EditFact", { id: f.id, edit, reason }), "Saved the corrected fact. The old version is kept as rejected.")
    setBusy(false)
    if (r) onDone()
  }
  return html`<div class="editor" onClick=${e => e.stopPropagation()}>
    <div class="cols">
      <label>Property<select class="field" value=${pid} onChange=${e => {
        setPid(e.target.value)
        setObj(null)
      }}>
        ${properties.filter(p => p.status === "accepted").map(p => html`<option value=${p.id}>${p.label} (${p.domain_label || ""})</option>`)}</select></label>
      ${prop.kind === "object"
        ? html`<label>Points to<${EntityPicker} value=${obj} classId=${prop.range} onPick=${setObj}/></label>`
        : html`<label>Value<input class="field" ref=${af} value=${value} onInput=${e => setValue(e.target.value)}/></label>`}
      <label>How the source says it<select class="field" value=${stance} onChange=${e => setStance(e.target.value)}>
        ${Object.entries(STANCE).map(([k, v]) => html`<option value=${k}>${v}</option>`)}</select></label>
      <label>What was wrong<select class="field" value=${reason} onChange=${e => setReason(e.target.value)}>
        ${Object.entries(REASONS).map(([k, v]) => html`<option value=${k}>${v}</option>`)}</select></label>
    </div>
    <div class="row"><button class="btn primary" disabled=${busy} onClick=${save}>Save correction</button><button class="btn quiet" onClick=${onDone}>Cancel</button>
      <span class="help">Later runs learn from this: the same wording will not be read the old way again.</span></div>
  </div>`
}

// Everything about one fact: the statement, its status, why the agents believed it, and the fixes.
export function FactBody({ f, why = true, properties, quotes = 2, showTriple = true, log = true, editing, setEditing }) {
  const [own, setOwn] = useState(false)
  const isEditing = editing ?? own, setEd = setEditing || setOwn
  const gone = f.state !== "committed" && f.state !== "pending"
  return html`<div class="fact ${gone ? "gone" : ""}">
    ${showTriple && html`<${Triple} f=${f}/>`}
    <div class="fact-meta">
      <${StatusPicker} kind="fact" id=${f.id} status=${f.review}/>
      <${Lock} on=${f.locked}/>
      ${f.origin === "agent" && html`<${Conf} value=${f.confidence}/>`}
      <${SuggestedBy} f=${f}/>
      ${f.flagged && !gone && f.review === "UNREVIEWED" && html`<span class="tag flag" title="The agents were not sure about this one">needs a look</span>`}
      ${f.state === "superseded" && html`<span class="tag" title="A newer value replaced this one">replaced${f.valid_to ? " on " + f.valid_to : ""}</span>`}
      <${Held} f=${f}/>
      ${(f.valid_from || f.valid_to) && !gone && html`<span class="faint small" title="When this was true in the world">${f.valid_from ? "since " + f.valid_from.slice(0, 10) : ""}${f.valid_to ? " until " + f.valid_to.slice(0, 10) : ""}</span>`}
      ${f.state === "merged" && html`<span class="tag" title="The same fact was stated more than once. Its sources were moved to the fact that was kept">merged into another fact</span>`}
      ${f.state === "retracted" && html`<span class="tag" title="Its only source was deleted, or its property was retired">withdrawn</span>`}
      ${!gone && !isEditing && can("curate") && html`<button class="btn sm quiet" onClick=${e => {
        e.stopPropagation()
        setEd(true)
      }}>Edit</button>`}
      ${log && html`<${ChangelogButton} id=${f.id}/>`}
      <${Marks} kind="fact" id=${f.id} label=${`${f.subject ? f.subject.name : "?"}, ${f.property.label}, ${factValue(f)}`}/>
    </div>
    ${why && html`<${WhyHeld} f=${f}/>`}
    ${(f.evidence || []).slice(0, quotes).map(ev => html`<${Quote} ev=${ev} factId=${f.id}/>`)}
    ${f.evidence_count > quotes && html`<div class="faint small mt1">and ${plural(f.evidence_count - quotes, "more source")} saying the same</div>`}
    ${!f.evidence_count && f.origin === "human" && html`<div class="faint small mt1">Entered by a person, no source quote.</div>`}
    ${isEditing && html`<${FactEditor} f=${f} properties=${properties} onDone=${() => setEd(false)}/>`}
  </div>`
}

// A fact with a pane to itself.
export const FactInFull = ({ f, ...rest }) => html`<div><h2><a href=${f.object ? href("entities", f.object.id) : null}>${factValue(f)}</a></h2>
  <p class="dim">${f.subject ? html`<a class="link" href=${href("entities", f.subject.id)}>${f.subject.name}</a>` : "unknown"}${" "}${f.property.label}${f.subject && html` <span class="tag class">${f.subject.class}</span>`}</p>
  <${FactBody} f=${f} quotes=${6} showTriple=${false} ...${rest}/></div>`

async function bulkTag(kind, ids, review) {
  const r = await act(() => reviewCall("TagMany", { items: ids.map(id => ({ kind, id, review })) }),
    r => r.failed.length ? `${r.tagged} marked ${STATUS_LABEL[review].toLowerCase()}, ${r.failed.length} could not be changed: ${r.failed[0].error}` : `Marked ${plural(r.tagged, kind, kind === "entity" ? "entities" : null)} ${STATUS_LABEL[review].toLowerCase()}`)
  return r
}

export function BulkBar({ kind, ids, clear, children }) {
  if (!ids.length || !can("curate")) return null
  const tag = s => bulkTag(kind, ids, s).then(r => r && clear())
  return html`<div class="bulk" role="region" aria-label="Actions for the selection">
    <b class="num">${ids.length} selected</b>
    <button class="btn" onClick=${() => tag("ACCEPTED")}>Accept</button>
    <button class="btn" onClick=${() => tag("REVIEWED")}>Mark reviewed</button>
    <button class="btn" onClick=${() => tag("REJECTED")}>Reject</button>
    <button class="btn" onClick=${() => tag("UNREVIEWED")}>Mark unreviewed</button>
    <${AssignMenu} kind=${kind} ids=${ids} onDone=${clear}/>
    ${children}
    <button class="btn quiet" onClick=${clear}>Clear</button>
  </div>`
}

export function AddFact({ subject, properties, onClose }) {
  const mine = properties.filter(p => p.status === "accepted")
  const [pid, setPid] = useState(mine[0] && mine[0].id)
  const prop = mine.find(p => p.id === pid)
  const [obj, setObj] = useState(null)
  const [value, setValue] = useState("")
  const [stance, setStance] = useState("asserted")
  const save = async () => {
    const r = await act(() => knowledgeCall("AddFact", { subject_id: subject.id, property_id: pid, object_id: obj && obj.id, value: value || null, assertion_status: stance }), "Added the fact")
    if (r) onClose()
  }
  if (!prop) return html`<${Modal} title="Add a fact" onClose=${onClose}><p>The class of “${subject.name}” has no properties yet. Add one in the ontology first.</p><div class="row"><button class="btn" onClick=${onClose}>Close</button></div><//>`
  return html`<${Modal} title=${`Add a fact about ${subject.name}`} onClose=${onClose}>
    <div class="editor m0"><div class="cols">
      <label>Property<select class="field" value=${pid} onChange=${e => {
        setPid(e.target.value)
        setObj(null)
      }}>${mine.map(p => html`<option value=${p.id}>${p.label}</option>`)}</select></label>
      ${prop.kind === "object" ? html`<label>Points to (${prop.range_label})<${EntityPicker} value=${obj} classId=${prop.range} onPick=${setObj}/></label>`
        : html`<label>Value (${prop.range})<input class="field" value=${value} onInput=${e => setValue(e.target.value)}/></label>`}
      <label>Kind of statement<select class="field" value=${stance} onChange=${e => setStance(e.target.value)}>${Object.entries(STANCE).map(([k, v]) => html`<option value=${k}>${v}</option>`)}</select></label>
    </div></div>
    <div class="row"><button class="btn primary" onClick=${save}>Add fact</button><button class="btn quiet" onClick=${onClose}>Cancel</button></div><//>`
}

// The state of a fact when it is not simply true now, in a word or two.
const GONE = { superseded: ["replaced", "A newer value replaced this one"], merged: ["merged", "The same fact was stated more than once. Its sources were moved to the fact that was kept"], retracted: ["withdrawn", "Its only source was deleted, or its property was retired"], rejected: ["rejected", ""] }

const CONF = { "": "Any confidence", low: "Under 0.75", mid: "0.75 to 0.9", high: "Over 0.9" }
const CONF_RANGE = { low: [null, 0.7499], mid: [0.75, 0.9], high: [0.9001, null] }

export function FactsView({ query, graph }) {
  const q = { q: "", review: "", property_id: "", class_id: "", conf: "", flagged: "", state: "live", sort: "recent", offset: 0, ...query }
  const set = patch => go("facts", null, { ...q, offset: 0, ...patch })
  const limit = 40
  const [lo, hi] = CONF_RANGE[q.conf] || [null, null]
  const state = useData(() => knowledgeCall("ListFacts", { q: q.q, review: q.review, state: q.state, property_id: q.property_id, class_id: q.class_id, entity_id: q.entity_id, doc_id: q.doc_id,
    sort: q.sort, flagged: q.flagged === "true" || null, min_conf: lo, max_conf: hi, offset: +q.offset, limit }), [JSON.stringify(q)])
  // What somebody is correcting stays where it is, also when the list no longer has it on this page.
  const [editing, setEditing] = useState(null)
  const found = state.data ? state.data.items : [], left = editing && !found.some(f => f.id === editing.id)
  const rows = left ? [editing, ...found] : found, list = useCursor(rows.length, "fact")
  const [sel, setSel] = useState(new Set())
  const [text, setText] = useState(q.q)
  useEffect(() => setText(q.q), [q.q])
  useEffect(() => {
    setSel(new Set())
    setEditing(null)
    list.set(0)
  }, [JSON.stringify(q)])
  const toggle = id => setSel(s => {
    const n = new Set(s)
    n.has(id) ? n.delete(id) : n.add(id)
    return n
  })
  const f = rows[list.cur]
  const pick = i => {
    if (i !== list.cur) setEditing(null)
    list.pick(i)
  }
  const mark = s => f && once(f, s) && setStatus("fact", f.id, s)
  useKeys([
    ...list.keys,
    ...can("curate") ? [
      [["a"], "Accept", () => mark("ACCEPTED")],
      [["x"], "Reject", () => mark("REJECTED")],
      [["u"], "Mark as unreviewed", () => mark("UNREVIEWED")],
      [["e"], "Edit", () => f && setEditing(f)],
      [[" "], "Select", () => f && toggle(f.id)],
    ] : [],
    [["Enter"], "Read the source", () => {
      const ev = f && f.evidence[0]
      if (ev) openSource(ev.doc_id, [ev.start, ev.end], f.id)
    }],
  ])
  const props = graph.properties
  const pager = state.data && html`<${Pager} total=${state.data.total} offset=${+q.offset} limit=${limit} noun="fact" onChange=${o => go("facts", null, { ...q, offset: o })}/>`
  return html`<div>
    <${PageHead} title="Facts" lede="Every statement the agents extracted, with the words it came from. All of it is usable now. Correct what is wrong when you see it.">
      <${GuideButton} parts=${["facts", "changes"]}/><${SavedViews} view="facts" query=${q}/><${ExportMenu} what="facts" params=${{ ...q, conf: null, offset: null, min_conf: lo, max_conf: hi }}/><//>
    <div class="toolbar">
      <form onSubmit=${e => {
        e.preventDefault()
        set({ q: text })
      }}><input class="field" style="width:11.5rem" placeholder="Filter by name or value" value=${text} onInput=${e => setText(e.target.value)} onBlur=${() => text !== q.q && set({ q: text })}/></form>
      <select class="field" value=${q.property_id} onChange=${e => set({ property_id: e.target.value })} aria-label="Property"><option value="">Any property</option>
        ${props.filter(p => p.status === "accepted").map(p => html`<option value=${p.id}>${p.label} (${p.facts})</option>`)}</select>
      <${ClassSelect} classes=${graph.classes} value=${q.class_id} onChange=${v => set({ class_id: v })}/>
      <select class="field" value=${q.conf} onChange=${e => set({ conf: e.target.value })} aria-label="Confidence">${Object.entries(CONF).map(([k, v]) => html`<option value=${k}>${v}</option>`)}</select>
      <select class="field" value=${q.state} onChange=${e => set({ state: e.target.value })} aria-label="Which facts"><option value="live">Current facts</option><option value="all">Include replaced and rejected</option><option value="superseded">Replaced only</option></select>
      <${StatusFilter} value=${q.review} counts=${state.data ? state.data.facets.review : {}} onChange=${v => set({ review: v })}/>
      <label class="row g1"><input type="checkbox" checked=${q.flagged === "true"} onChange=${e => set({ flagged: e.target.checked ? "true" : "" })}/>Needs a look</label>
      <span class="grow"></span>
      <${KeysButton}/>
    </div>
    <${Loading} state=${state}>${() => rows.length ? html`<div class="beside"><div class="slim">
      <div class="panel"><table class="list facts">
      <thead><tr><th class="check"><input type="checkbox" disabled=${state.old} aria-label="Select all on this page" checked=${rows.length && rows.every(f => sel.has(f.id))}
          onChange=${e => setSel(e.target.checked ? new Set(rows.map(f => f.id)) : new Set())}/></th>
        <th><button aria-sort=${q.sort === "subject" ? "ascending" : null} onClick=${() => set({ sort: q.sort === "subject" ? "recent" : "subject" })}>Subject</button></th><th>Property</th><th>Value</th><th class="since">Since</th><th class="r">Sources</th>
        <th><button aria-sort=${q.sort.includes("confidence") ? "other" : null} onClick=${() => set({ sort: q.sort === "confidence" ? "-confidence" : "confidence" })}>Confidence ${q.sort === "confidence" ? "↑" : q.sort === "-confidence" ? "↓" : ""}</button></th>
        <th>Status</th></tr></thead>
      <tbody>${rows.map((f, i) => {
        const gone = f.state !== "committed" && f.state !== "pending", [word, help] = GONE[f.state] || []
        return html`<tr key=${f.id} ref=${list.ref(i)} aria-current=${i === list.cur ? "true" : null}
            class="${sel.has(f.id) ? "sel" : ""} ${i === list.cur ? "cur" : ""} ${gone ? "gone" : ""}" onClick=${e => !e.target.closest("a, input") && pick(i)}>
          <td class="check"><input type="checkbox" disabled=${state.old} aria-label="Select this fact" checked=${sel.has(f.id)} onChange=${() => toggle(f.id)}/></td>
          <td class="cut">${f.subject ? html`<a class="name" href=${href("entities", f.subject.id)} title=${`${f.subject.name}, ${f.subject.class}`}>${f.subject.name}</a>` : html`<span class="faint">unknown</span>`}</td>
          <td class="cut"><a class="p" href=${href("ontology", f.property.id)} title="Open this property">${f.property.label}</a></td>
          <td class="cut wide-cut"><div class="fit">${f.object ? html`<a class="v" href=${href("entities", f.object.id)}>${f.object.name}</a>` : html`<span class="v" title=${factValue(f)}>${String(f.value ?? "")}</span>`}
            ${f.assertion_status !== "asserted" && html` <span class="tag ${f.assertion_status}" title=${STANCE[f.assertion_status]}>${f.assertion_status}</span>`}
            ${f.flagged && !gone && f.review === "UNREVIEWED" && html` <span class="tag flag" title="The agents were not sure about this one">needs a look</span>`}
            ${word && html` <span class="tag" title=${help}>${word}</span>`} <${Held} f=${f}/></div></td>
          <td class="num dim since">${f.valid_from ? f.valid_from.slice(0, 10) : ""}</td>
          <td class="r num" title=${f.evidence_count ? null : f.suggested_by ? "No source quote" : "Entered by a person"}>${f.evidence_count || ""}</td>
          <td>${f.origin === "agent" ? html`<${Conf} value=${f.confidence}/>` : html`<span class="faint small">${f.origin === "suggested" ? "accepted" : "by hand"}</span>`}</td>
          <td class="oneline"><${StatusPicker} kind="fact" id=${f.id} status=${f.review}/><${Lock} on=${f.locked}/><${Marks} kind="fact" id=${f.id} label=${`${f.subject ? f.subject.name : "?"}, ${f.property.label}, ${factValue(f)}`}/></td></tr>`
      })}</tbody></table></div>
      ${pager}</div>
      <${Pane} label="The picked fact" ...${list.pane}>${f && html`<${FactInFull} key=${f.id} f=${f} properties=${props} editing=${editing?.id === f.id} setEditing=${on => setEditing(on ? f : null)}/>`}<//></div>`
      : html`<div class="panel"><${Empty} title="No facts match these filters" inside>Clear a filter, or run the agents from the overview to extract more.<//></div>${pager}`}<//>
    <${BulkBar} kind="fact" ids=${[...sel]} clear=${() => setSel(new Set())}/>
  </div>`
}
