// The changelog of a fact: what changed about it, when, who did it and why, newest first. It is read from the plane of
// its property, which has every version of every value. A new value is a new fact, so a list of the versions of one fact
// alone would miss what came before it.
import { doer, html, useState, api, useData, href, timeView, Modal, Loading, Quote, act, reviewer, plural } from "./ui.js"

export const ms = v => (v ? new Date(v.length === 10 ? v + "T00:00:00Z" : v).getTime() : null)
export const day = v => (v ? new Date(ms(v)).toLocaleDateString([], { day: "numeric", month: "short", year: "numeric", timeZone: "UTC" }) : "")
export const moment = v => (v ? new Date(v).toLocaleString([], { day: "numeric", month: "short", year: "numeric", hour: "2-digit", minute: "2-digit" }) : "")
export const span = (f, t) => (f || t ? `${f ? day(f) : "unknown start"} to ${t ? day(t) : "now"}` : "no dates known")

// ---- the model: pure functions over the plane --------------------------------------------------------------
const NEAR = 2000   // the two halves of one replacement are written in one go, this many milliseconds apart at most
const near = (a, b) => Math.abs(ms(a.tx_from) - ms(b.tx_from)) <= NEAR
const keyOf = r => (r.object_id ? "o:" + r.object_id : "v:" + r.value)
const byTime = (a, b) => (a.tx_from < b.tx_from ? -1 : a.tx_from > b.tx_from ? 1 : 0)

// The ending of another fact that the first version of a fact came with: a person corrected it, or a later statement
// took its place on the day the new one starts. Only a property with one value at a time has its value replaced by another.
// An ending that another entry tells already does not count.
function endedBy(first, facts, one, told) {
  let replaced = null
  for (const vs of facts.values()) {
    if (vs[0].id === first.id) continue
    for (let i = 1; i < vs.length; i++) {
      const v = vs[i], was = vs[i - 1]
      if (v.state === was.state || told.has(v.vid) || !near(v, first)) continue
      if (v.state === "rejected" && first.author_kind === "human" && v.author === first.author && v.tx_from === first.tx_from) return { v, was, corrected: true }
      if (v.state === "superseded" && first.valid_from && v.valid_to === first.valid_from && (one || keyOf(v) === keyOf(first))) replaced = { v, was }
    }
  }
  return replaced
}

function firstEvent(v, pair, older) {
  if (pair && pair.corrected) return "corrected"
  if (v.assertion_status === "negated") return "denied"
  if (pair) return keyOf(pair.v) === keyOf(v) ? "again" : "replaced"
  if (v.state === "pending") return "held"
  if (v.state === "superseded") return "earlier"
  return older ? "also" : "first"
}

const ENDS = { superseded: "ended", rejected: "rejected", retracted: "withdrawn", merged: "folded", pending: "held" }
function nextEvent(v, p, sources) {
  if (v.state !== p.state) return ENDS[v.state] || (p.state === "pending" ? "accepted" : "restored")
  if (v.property !== p.property) return "property"
  if (v.here !== p.here) return "moved"
  if (keyOf(v) !== keyOf(p) || v.value !== p.value) return "value"
  if (v.assertion_status !== p.assertion_status) return "reading"
  if (v.valid_from !== p.valid_from || v.valid_to !== p.valid_to) return "dates"
  if (sources.length) return "confirmed"
  if (v.locked !== p.locked) return v.locked ? "locked" : "unlocked"
  return v.confidence !== p.confidence ? "confidence" : null
}

// Which version of its fact a quote came with: the one the same run wrote, else the one that held when it arrived.
function quotesOf(plane, facts) {
  const out = new Map(), seen = new Set()
  for (const s of plane.sources) {
    const vs = facts.get(s.fact_id)
    if (!vs || seen.has(s.id)) continue
    seen.add(s.id)
    const v = (s.reason && vs.find(x => x.reason === s.reason && near(x, s))) || vs.findLast(x => ms(x.tx_from) <= ms(s.tx_from) + NEAR) || vs[0]
    out.set(v.vid, [...(out.get(v.vid) || []), s])
  }
  return out
}

// Everything that happened to the values of one property, newest first. Each entry names the facts it is about.
export function changes(plane) {
  const facts = new Map()
  for (const r of [...plane.rects].sort(byTime)) facts.set(r.id, [...(facts.get(r.id) || []), r])
  const quotes = quotesOf(plane, facts), told = new Set(), out = []
  const births = [...facts.values()].map(vs => vs[0]).sort(byTime)
  births.forEach((v, i) => {
    const pair = endedBy(v, facts, plane.cardinality === "one", told)
    if (pair) told.add(pair.v.vid)
    out.push({ kind: firstEvent(v, pair, i > 0), v, was: pair && pair.was, facts: pair ? [v.id, pair.v.id] : [v.id], sources: pair && pair.corrected ? [] : quotes.get(v.vid) || [] })
  })
  for (const vs of facts.values()) for (let i = 1; i < vs.length; i++) {
    const v = vs[i], sources = quotes.get(v.vid) || [], kind = told.has(v.vid) ? null : nextEvent(v, vs[i - 1], sources)
    if (kind) out.push({ kind, v, was: vs[i - 1], facts: [v.id], sources })
  }
  return out.sort((a, b) => byTime(b.v, a.v))
}

// The entries about one value: those of the fact, of facts that say the same, and of what was corrected into or from them.
export function about(list, plane, id) {
  const mine = plane.rects.filter(r => r.id === id).map(keyOf)
  const ids = new Set(plane.rects.filter(r => mine.includes(keyOf(r))).map(r => r.id))
  for (let n = -1; n !== ids.size;) {
    n = ids.size
    for (const e of list) if (e.kind === "corrected" && e.facts.some(f => ids.has(f))) e.facts.forEach(f => ids.add(f))
  }
  return list.filter(e => e.facts.some(f => ids.has(f)))
}

// ---- the list ------------------------------------------------------------------------------------------------
const TITLE = { first: "First recorded", also: "Recorded", earlier: "Learned an earlier value", replaced: "Changed", corrected: "Corrected", denied: "No longer holds", again: "Holds again",
  held: "Held back for review", ended: "Ended", rejected: "Rejected", withdrawn: "Withdrawn", folded: "Merged with the same fact", accepted: "Accepted", restored: "Brought back",
  property: "Property changed", moved: "Moved here with a merge", value: "Value changed", reading: "Read another way", dates: "Dates changed", confirmed: "Confirmed by another source",
  locked: "Locked", unlocked: "Unlocked", confidence: "Confidence changed" }
const TONE = { first: "add", also: "add", earlier: "add", again: "add", restored: "add", accepted: "add", denied: "end", ended: "end", rejected: "end", withdrawn: "end", held: "hold" }
const WHO = { human: "a person", agent: "the agents", seed: "the seed schema", system: "the system" }
const PLAIN = /^(run |edit fact$|add fact$|a later statement replaced it$|later denied$)/   // the title says these already
const who = v => (v.author_kind === "agent" ? doer(v.author, v.author_kind) : v.author_kind === "human" && v.author ? doer(v.author, v.author_kind) : WHO[v.author_kind] || v.author_kind)
const percent = n => (n == null ? "unknown" : Math.round(n * 100) + "%")
const during = (f, t) => (!t ? "since " + day(f) : !f ? "until " + day(t) : `${day(f)} to ${day(t)}`)
const Moved = ({ from, to }) => html`<s>${from}</s> <span class="to" aria-label="became">→</span> <b>${to}</b>`

function What({ e }) {
  const { v, was, kind } = e
  if (kind === "dates") return html`<b>${String(v.value ?? "")}</b>, true <${Moved} from=${span(was.valid_from, was.valid_to)} to=${span(v.valid_from, v.valid_to)}/>`
  if (kind === "property") return html`<${Moved} from=${was.property} to=${v.property}/>`
  if (kind === "reading") return html`<${Moved} from=${was.assertion_status} to=${v.assertion_status}/>`
  if (kind === "confidence") return html`<${Moved} from=${percent(was.confidence)} to=${percent(v.confidence)}/>`
  if (was && String(was.value) !== String(v.value)) return html`<${Moved} from=${String(was.value ?? "")} to=${String(v.value ?? "")}/>`
  return html`<b>${String(v.value ?? "")}</b>`
}

function Entry({ e }) {
  const { v, was, kind } = e, quotes = e.sources.filter(s => s.quote && s.quote !== "[purged]")
  const sure = kind === "confirmed" && was.confidence !== v.confidence
  return html`<li class=${TONE[kind] || ""} data-kind=${kind}>
    <div class="row"><b class="kind">${TITLE[kind]}</b><span class="grow"></span><time class="faint small" datetime=${v.tx_from}>${moment(v.tx_from)}</time></div>
    <div class="what"><${What} e=${e}/></div>
    <div class="small dim">${kind !== "dates" && (v.valid_from || v.valid_to) ? `${v.assertion_status === "negated" ? "Not true" : "True"} ${during(v.valid_from, v.valid_to)}. ` : ""}${sure ? `Confidence ${percent(was.confidence)} to ${percent(v.confidence)}. ` : ""}By ${who(v)}.${v.reason && !PLAIN.test(v.reason) ? ` Why: ${v.reason}` : ""}</div>
    ${quotes.slice(0, 2).map(s => s.doc_title ? html`<${Quote} ev=${s} factId=${v.id}/>` : html`<p class="small faint">“${s.quote}” The source was deleted.</p>`)}
    ${quotes.length > 2 && html`<span class="faint small">and ${plural(quotes.length - 2, "more quote")}</span>`}</li>`
}

const STEP = 30
async function load(id) {
  const h = await api(`/temporal/history/fact/${id}`), last = h.versions[h.versions.length - 1]
  const plane = await api(`/temporal/plane/${last.fact.subject_id}/${last.fact.property_id}`)
  return { last, plane, list: changes(plane) }
}

function Log({ id, d }) {
  const one = d.plane.cardinality === "one"
  const [all, setAll] = useState(one), [n, setN] = useState(STEP)
  const mine = about(d.list, d.plane, id), shown = all ? d.list : mine
  return html`<div class="clog">
    ${mine.length < d.list.length && html`<div class="seg" role="group" aria-label="Which changes">
      <button aria-pressed=${!all} onClick=${() => setAll(false)}>This value<span class="n">${mine.length}</span></button>
      <button aria-pressed=${all} onClick=${() => setAll(true)}>Every value of “${d.plane.property}”<span class="n">${d.list.length}</span></button></div>`}
    <ol>${shown.slice(0, n).map(e => html`<${Entry} key=${e.v.vid} e=${e}/>`)}</ol>
    ${shown.length > n && html`<button class="btn sm" onClick=${() => setN(n + STEP)}>Show ${Math.min(STEP, shown.length - n)} older changes</button>`}
    ${d.plane.truncated && html`<p class="small faint">There are more changes than fit here, so the newest are left out.</p>`}
  </div>`
}

// The changelog on the page of a fact.
export function Changelog({ id }) {
  const state = useData(() => load(id), [id])
  return html`<${Loading} state=${state}>${d => html`<${Log} id=${id} d=${d}/>`}<//>`
}

// The changelog over any screen, with a way to say when the fact was true.
export function FactHistory({ id, onClose }) {
  const state = useData(() => load(id), [id])
  const [edit, setEdit] = useState(null)
  const off = timeView.active()
  return html`<${Modal} title="Changelog" onClose=${onClose}><div class="fhist">
    <${Loading} state=${state}>${d => {
      const last = d.last
      const save = e => {
        e.preventDefault()
        act(() => api(`/temporal/facts/${id}/validity`, { method: "POST", body: { valid_from: edit.f || null, valid_to: edit.t || null, reviewer: reviewer(), reason: "set in the workbench" } }), "Saved when this fact was true. It is locked now.").then(r => r && setEdit(null))
      }
      return html`<p class="dim" style="margin:2px 0 .75rem">${last.label}</p>
      <${Log} id=${id} d=${d}/>
      ${edit ? html`<form class="row" style="margin-top:.75rem;flex-wrap:wrap" onSubmit=${save}>
          <label class="small">True from <input class="field" type="date" value=${edit.f} onInput=${e => setEdit({ ...edit, f: e.target.value })}/></label>
          <label class="small">until <input class="field" type="date" value=${edit.t} onInput=${e => setEdit({ ...edit, t: e.target.value })}/></label>
          <button class="btn primary">Save</button><button type="button" class="btn quiet" onClick=${() => setEdit(null)}>Cancel</button></form>`
        : html`<div class="row" style="margin-top:.875rem"><button class="btn" disabled=${off} title=${off ? "Go back to now to edit" : ""} onClick=${() => setEdit({ f: (last.valid_from || "").slice(0, 10), t: (last.valid_to || "").slice(0, 10) })}>Set when it was true</button>
          <a class="btn quiet" href=${href("item", "fact/" + id).replace("%2F", "/")} onClick=${onClose}>Open the fact</a><span class="grow"></span><button class="btn quiet" onClick=${onClose}>Close</button></div>`}`
    }}<//>
  </div><//>`
}

// The button next to a fact that opens its changelog.
export function ChangelogButton({ id }) {
  const [open, setOpen] = useState(false)
  return html`<button class="btn sm quiet" title="What changed about this, when, by whom and why" onClick=${e => {
    e.stopPropagation()
    setOpen(true)
  }}>Changelog</button>${open && html`<div onClick=${e => e.stopPropagation()}><${FactHistory} id=${id} onClose=${() => setOpen(false)}/></div>`}`
}
