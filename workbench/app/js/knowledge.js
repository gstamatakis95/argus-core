// Entity summaries with their proof, and the two review items that come from the knowledge passes:
// possible duplicate entities and facts that a newer fact may have ended.
import { html, useState, api, act, reviewer, useData, Quote, href, plural, when, can } from "./ui.js"
import { GuideButton } from "./guidance.js"

const who = () => ({ reviewer: reviewer() })

export function SummaryPanel({ entityId }) {
  const state = useData(() => api(`/entities/${entityId}/summary`), [entityId])
  const [open, setOpen] = useState(null), [edit, setEdit] = useState(null)
  const s = state.data
  if (!s || (!s.text && !edit)) return null
  const save = () => act(() => api(`/entities/${entityId}/summary`, { method: "PUT", body: { text: edit, ...who() } }), "Saved your wording. The agents will not overwrite it.").then(() => setEdit(null))
  return html`<section class="panel body summary mb4" aria-label="Summary">
    <div class="row mb1"><h3>Summary</h3>
      <span class="tag" title="Separate passages in the sources that support what is known about this entity">${plural(s.proof_count, "supporting passage")}</span>
      ${s.locked && html`<span class="tag">Written by ${s.author}</span>`}
      ${s.stale && html`<span class="tag flag" title="The facts changed after this summary was written">Out of date</span>`}
      <span class="grow"></span>
      ${edit === null && html`<${GuideButton} parts=${["summaries"]} small/>`}
      ${edit === null && can("curate") && html`<button class="btn sm quiet" onClick=${() => setEdit(s.text)}>Edit</button>`}
      ${edit === null && !s.locked && s.stale && can("curate") && html`<button class="btn sm quiet" onClick=${() => act(() => api(`/entities/${entityId}/summary/refresh`, { method: "POST" }), "Summary brought up to date")}>Refresh</button>`}
      ${edit === null && s.locked && can("curate") && html`<button class="btn sm quiet" title="Go back to a summary generated from the facts" onClick=${() => act(() => api(`/entities/${entityId}/summary/release`, { method: "POST", body: who() }), "Summary is generated from the facts again")}>Use generated</button>`}</div>
    ${edit !== null ? html`<div><textarea class="field wide" value=${edit} onInput=${e => setEdit(e.target.value)}></textarea>
        <div class="row mt2"><button class="btn primary sm" disabled=${!edit.trim()} onClick=${save}>Save</button><button class="btn sm" onClick=${() => setEdit(null)}>Cancel</button>
          <span class="help">Your wording is kept as written and marked out of date when the facts change.</span></div></div>`
      : s.sentences.length ? html`<div>${s.sentences.map((x, i) => html`<div class="line-in" key=${i}>
          <button class="link sentence" aria-expanded=${open === i} title="Show the quotes behind this sentence" onClick=${() => setOpen(open === i ? null : i)}>
            <span class=${x.current ? "" : "dim"}>${x.text}</span> <span class="faint small num">${x.proof_count} ${x.proof_count === 1 ? "quote" : "quotes"}</span></button>
          ${open === i && html`<div class="inset">${x.quotes.map(q => html`<${Quote} ev=${q}/>`)}
            ${x.proof_count > x.quotes.length && html`<div class="faint small mt1">and ${plural(x.proof_count - x.quotes.length, "more passage")}</div>`}</div>`}</div>`)}</div>`
      : html`<p class="prewrap">${s.text}</p>`}
    <div class="faint small mt1">Version ${s.version}${s.created_at ? `, ${when(s.created_at)}` : ""}. Every sentence is built from facts on this page. Select one to read its sources.</div>
  </section>`
}

const Why = ({ ev }) => html`<ul class="dim small inset">
  ${ev.key_equal && html`<li>Same value of the identifying property</li>`}
  ${ev.name_reason && html`<li>Names: ${ev.name_reason}</li>`}
  ${(ev.shared_facts || []).length > 0 && html`<li>Both: ${ev.shared_facts.join(", ")}</li>`}
  ${(ev.shared_company || []).length > 0 && html`<li>Mentioned alongside the same: ${ev.shared_company.join(", ")}</li>`}
  ${(ev.vetoes || []).map(v => html`<li><b>Against:</b> ${v}</li>`)}</ul>`

export function DuplicateItem({ it, decide, on }) {
  const d = it.detail || {}, [a, b] = d.pair || []
  if (!a || !b) return html`<p class="dim">These two have already been merged.</p>`
  return html`<div><p>Are <a class="name" href=${href("entities", a.id)}>${a.name}</a> and <a class="name" href=${href("entities", b.id)}>${b.name}</a> the same ${a.class}?</p>
    <${Why} ev=${d.evidence || {}}/>
    ${can("curate") && html`<div class="row mt2"><button class="btn sm ${on ? "primary" : ""}" onClick=${() => decide(it.id, "accept", {}, "Merged the two entities")}>Same, merge them</button>
      <button class="btn sm" onClick=${() => decide(it.id, "reject", {}, "Kept apart. The agents will not suggest this pair again.")}>Different, keep apart</button></div>`}</div>`
}

const Line = ({ f, label }) => f ? html`<div class="row g1"><span class="faint small" style="width:3.5rem">${label}</span>
  <b>${f.subject}</b> ${f.assertion_status === "negated" ? "does not: " : ""}${f.property} <b>${String(f.object ?? "")}</b>
  <span class="faint small"> ${f.valid_from ? `from ${f.valid_from}` : "no date"}${f.locked ? ", confirmed by a person" : ""}</span>
  ${(f.quotes || []).slice(0, 1).map(q => html`<div class="quote sg-plain">“${q}”</div>`)}</div>` : null

export function ContradictionItem({ it, decide, on }) {
  const d = it.detail || {}
  const [date, setDate] = useState(d.valid_to || "")
  return html`<div><p class="mb1">The newer fact looks like it ends the older one${d.reason === "denial" ? " (the same statement, asserted and denied)" : ""}.
      ${d.note ? html` <span class="dim">Not done automatically: ${d.note}.</span>` : !d.valid_to ? html` <span class="dim">Not done automatically: the two cannot be ordered in time.</span>` : null}</p>
    <${Line} f=${d.newer} label="Newer"/><${Line} f=${d.older} label="Older"/>
    ${can("curate") && html`<div class="row mt2"><label class="small dim">Older fact held until <input class="field" type="date" value=${date} onInput=${e => setDate(e.target.value)}/></label>
      <button class="btn sm ${on ? "primary" : ""}" onClick=${() => decide(it.id, "accept", { edit: date ? { valid_to: date } : {} }, "The older fact is kept as history and no longer shown as current.")}>End the older fact</button>
      <button class="btn sm" onClick=${() => decide(it.id, "reject", {}, "Both stay current. The agents will not raise this pair again.")}>Both still hold</button></div>`}</div>`
}

// What the knowledge passes did to this entity on their own, each with an undo.
export function AgentActions({ entityId }) {
  const m = useData(() => api("/resolution/merges", { params: { status: "applied", entity_id: entityId } }), [entityId])
  const c = useData(() => api("/contradictions", { params: { entity_id: entityId } }), [entityId])
  const merges = m.data || [], ended = c.data || []
  if (!merges.length && !ended.length) return null
  return html`<section><h3>Done by the agents</h3>
    ${merges.map(x => html`<div class="row line"><span class="grow">Merged <b>${x.source_name}</b> into <b>${x.target_name}</b>
        <span class="faint small"> ${x.evidence && x.evidence.key_equal ? "same identifying value" : (x.evidence && x.evidence.name_reason) || ""}</span></span>
      ${can("curate") && html`<button class="btn sm quiet" onClick=${() => act(() => api(`/resolution/merges/${x.id}/undo`, { method: "POST", body: who() }), "Separated again. The two will be kept apart.")}>Undo</button>`}</div>`)}
    ${ended.map(x => html`<div class="row line"><span class="grow">Ended <b>${x.older ? `${x.older.property} ${x.older.object}` : "a fact"}</b> on ${x.ended_at}
        <span class="faint small"> ${x.reason === "denial" ? "denied later" : `replaced by ${x.newer ? x.newer.object : "a newer fact"}`}${x.detail && x.reason !== "denial" ? `: “${x.detail}”` : ""}</span></span>
      ${can("curate") && html`<button class="btn sm quiet" onClick=${() => act(() => api(`/contradictions/${x.id}/undo`, { method: "POST", body: who() }), "The fact is current again and will not be ended by the agents.")}>Undo</button>`}</div>`)}
  </section>`
}
