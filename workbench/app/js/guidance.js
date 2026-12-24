// Guidance: what the service has learned from people, and plain-language edits.
import { named, html, useState, api, act, reviewer, useData, Loading, when, plural, href, toast } from "./ui.js"

const GROUP = { forbid_type: "Schema", forbid_property: "Schema", force_parent: "Schema", rejected_op: "Schema", must_link: "Names", cannot_link: "Names", type_example: "Names", forbid_entity: "Names",
  block_fact: "Facts", predicate_status: "Facts", fact_example: "Facts" }

function Curator() {
  const [msg, setMsg] = useState(""), [draft, setDraft] = useState(null), [busy, setBusy] = useState(false)
  const ask = async () => {
    setBusy(true)
    const r = await act(() => api("/curator", { method: "POST", body: { message: msg, reviewer: reviewer() } }))
    setBusy(false)
    if (r) setDraft(r)
  }
  const apply = async () => {
    const r = await act(() => api(`/curator/${draft.changeset_id}/apply`, { method: "POST", params: { reviewer: reviewer() } }), r => `Applied ${plural(r.applied, "change")}. The ontology is now version ${r.version}.`)
    if (r) {
      setDraft(null)
      setMsg("")
    }
  }
  const d = draft && draft.diff
  return html`<section class="panel"><header><h2>Ask for a change in plain words</h2></header><div class="body stack">
    <textarea class="field" placeholder="For example: rename client to customer, and make integration a kind of feature" value=${msg} onInput=${e => setMsg(e.target.value)}></textarea>
    <div class="row"><button class="btn primary" disabled=${!msg.trim() || busy} onClick=${ask}>Draft the change</button><span class="help">You see the exact edits before anything is applied.</span></div>
    ${draft && html`<div class="editor" style="margin:0">
      ${draft.problems && draft.problems.length > 0 && html`<p class="err">${draft.problems.join(", ")}</p>`}
      ${draft.ops.length > 0 ? html`<div><p style="margin-bottom:.375rem"><b>This would make ${plural(draft.ops.length, "change")}:</b></p>
        <div class="diff">${d.added.map(x => html`<div class="add"><b>+</b><span>${x.label}</span></div>`)}
          ${d.changed.map(x => html`<div class="chg"><b>~</b><span>${x.label}: ${Object.keys(x.fields).filter(f => f !== "locked").join(", ")} changed</span></div>`)}
          ${d.removed.map(x => html`<div class="del"><b>−</b><span>${x.label}</span></div>`)}</div>
        <div class="row" style="margin-top:.625rem"><button class="btn primary" onClick=${apply}>Apply ${plural(draft.ops.length, "change")}</button><button class="btn quiet" onClick=${() => setDraft(null)}>Discard</button></div></div>`
        : html`<p>No edit was recognised in that request. Name the classes or properties as they appear in the ontology.</p>`}</div>`}
  </div></section>`
}

function Rules() {
  const state = useData(() => api("/ui/rules"), [])
  const [open, setOpen] = useState("")
  return html`<section class="panel"><header><h2 class="grow">What the agents have learned from you</h2></header>
    <${Loading} state=${state}>${rules => {
      if (!rules.length) return html`<div class="empty"><b>Nothing yet</b>Each correction you make becomes a rule here: a rejected class is not proposed again, a merged name keeps resolving to the same entity, a corrected reading is applied to later documents.</div>`
      const groups = {}
      rules.forEach(r => (groups[GROUP[r.kind] || "Other"] ||= []).push(r))
      return html`<div class="body stack">${Object.entries(groups).map(([g, list]) => html`<div><div class="row"><h3 class="grow">${g}: ${plural(list.length, "rule")}</h3>
          ${list.length > 6 && html`<button class="link small" onClick=${() => setOpen(open === g ? "" : g)}>${open === g ? "Show fewer" : "Show all"}</button>`}</div>
        ${(open === g ? list : list.slice(0, 6)).map(r => html`<div class="row" style="padding:.375rem 0;border-bottom:1px solid var(--line-2);flex-wrap:nowrap;align-items:flex-start">
          <span class="grow">${r.text}<span class="faint small"> from ${named(r.by)}, ${when(r.at)}</span></span>
          <button class="btn sm quiet" onClick=${() => confirm("Forget this rule? The agents may repeat the mistake it prevents.") && act(() => api(`/rules/${r.id}`, { method: "DELETE" }), "Forgot the rule")}>Forget</button></div>`)}</div>`)}</div>`
    }}<//></section>`
}

export function GuidanceView() {
  return html`<div>
    <div class="page-head"><div><h1>Guidance</h1><p class="lede">How you steer the agents beyond fixing single items: ask for edits in plain words, and see and prune what they learned from your corrections.</p></div></div>
    <div class="stack" style="gap:1.125rem"><${Curator}/><${Rules}/></div></div>`
}
