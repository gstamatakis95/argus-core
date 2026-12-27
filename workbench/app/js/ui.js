// Shared pieces: the API client, tiny stores, and the components every screen uses.
import { html, useState, useEffect, useRef, useCallback } from "../vendor/htm-preact.js"
export { html, useState, useEffect, useRef, useCallback }
export { useMemo, render } from "../vendor/htm-preact.js"

// ---- API ---------------------------------------------------------------------------------
export const reviewer = () => localStorage.getItem("argus.reviewer") || "reviewer"
export const setReviewer = v => {
  localStorage.setItem("argus.reviewer", v.trim() || "reviewer")
  bus.emit("identity")
}
const token = () => sessionStorage.getItem("argus.token") || ""
export const setToken = v => {
  sessionStorage.removeItem("argus.identity")
  sessionStorage.setItem("argus.token", v)
  localStorage.removeItem("argus.tenant")
}
// Who the service takes this tab for: "token" when the token says who signed in, "name" when the reader says it.
// Until the service has told, a tab with a token sends no name, so it never sends the one of who sat here before.
const identity = () => sessionStorage.getItem("argus.identity") || (token() ? "" : "name")
// Notes what /ui/team/me told about a new token. Says true when the name was missing from the requests so far.
export const learnIdentity = me => {
  if (identity()) return false
  const signedIn = me.mode === "members" && me.member
  sessionStorage.setItem("argus.identity", signedIn ? "token" : "name")
  return !signedIn
}

// What the server clock said when this tab last loaded data. Sent with every write so the service can refuse
// to save over something another person changed in the meantime.
let seenAt = ""
// The workspace this browser chose under People, empty for the one the service takes by itself.
export const setTenant = v => localStorage.setItem("argus.tenant", v)
export const baseHeaders = () => {
  const h = identity() === "name" ? { "x-argus-actor": encodeURIComponent(reviewer()) } : {}
  if (token()) h.authorization = "Bearer " + token()
  if (localStorage.getItem("argus.tenant")) h["x-argus-tenant"] = localStorage.getItem("argus.tenant")
  return h
}

// The point in time every screen looks at: a day in the world and a moment of our knowledge. Empty means now.
export const timeView = {
  get() { try { return JSON.parse(sessionStorage.getItem("argus.time") || "{}") } catch { return {} } },
  active() {
    const t = this.get()
    return !!(t.valid_at || t.tx_at)
  },
  set(v) {
    const t = {}
    if (v.valid_at) t.valid_at = v.valid_at
    if (v.tx_at) t.tx_at = v.tx_at
    sessionStorage.setItem("argus.time", JSON.stringify(t))
    bus.emit("time")
    bus.emit("changed")
  },
}
// The change behind an answer, when the service kept what it takes to undo it.
const undoOf = new WeakMap()
const PRESENT_ONLY = /^\/(argus\.(access|llmgateway)[^/]*|ui\/team|ui\/uploads|ui\/namespaces|ui\/automations|temporal\/(diff|axes|check|history|plane|film)|app\/)/

export async function api(path, { method = "GET", body, params, force } = {}) {
  let url = path
  if (timeView.active() && !PRESENT_ONLY.test(path)) {
    if (method !== "GET") throw new Error("You are looking at another point in time. Go back to now (the clock in the top bar) to make changes.")
    const t = timeView.get()
    params = { valid_at: t.valid_at, tx_at: t.tx_at, ...(params || {}) }
  }
  if (params) {
    const q = new URLSearchParams()
    for (const [k, v] of Object.entries(params)) if (v !== "" && v != null) q.set(k, v)
    const s = q.toString()
    if (s) url += (url.includes("?") ? "&" : "?") + s
  }
  const headers = { "content-type": "application/json", ...baseHeaders() }
  if (method !== "GET" && seenAt) headers["x-argus-seen"] = seenAt
  if (method !== "GET") headers["x-argus-undo"] = "1"
  if (force) headers["x-argus-force"] = "1"
  let res
  try {
    res = await fetch(url, { method, headers, body: body === undefined ? undefined : JSON.stringify(body) })
  } catch {
    throw new Error("The service did not answer. Check that it is still running.")
  }
  if (method === "GET" && res.ok && res.headers.get("x-argus-now")) seenAt = res.headers.get("x-argus-now")
  const text = await res.text()
  let data
  try { data = JSON.parse(text) } catch { data = text }
  if (!res.ok) {
    if (res.status === 401) bus.emit("auth")
    if (res.status === 409 && data && data.conflict && !force)   // someone else got there first: let the person decide
      return new Promise((resolve, reject) => bus.emit("conflict", { conflict: data.conflict,
        retry: () => api(path, { method, body, params, force: true }).then(resolve, reject),
        cancel: () => {
          bus.emit("changed")
          reject(new Error(""))
        } }))
    const d = data && (data.detail || data.message)
    throw new Error(typeof d === "string" ? d : Array.isArray(d) ? d.map(x => x.msg).join(", ") : `Request failed (${res.status})`)
  }
  const change = res.headers.get("x-argus-undo")
  if (change && data && typeof data === "object") undoOf.set(data, change)
  return data
}

// Fetch a file with the same credentials as every other call and hand it to the browser as a download.
export async function download(path, params) {
  const q = new URLSearchParams(Object.entries(params || {}).filter(([, v]) => v !== "" && v != null)).toString()
  try {
    const res = await fetch(path + (q ? "?" + q : ""), { headers: baseHeaders() })
    if (!res.ok) throw new Error(`The export failed (${res.status})`)
    const name = (/filename="([^"]+)"/.exec(res.headers.get("content-disposition") || "") || [])[1] || "export"
    const a = Object.assign(document.createElement("a"), { href: URL.createObjectURL(await res.blob()), download: name })
    document.body.appendChild(a)
    a.click()
    a.remove()
    setTimeout(() => URL.revokeObjectURL(a.href), 2000)
    toast(`Downloaded ${name}`)
  } catch (e) { toast(e.message, true) }
}

// The names that a sample made up, which /ui/team/me tells. They are on what the sample says they did and in no list.
let samples = new Set()
export const setSamples = names => { samples = new Set(names || []) }
export const isSample = name => samples.has(name)
// A name in a sentence, marked when a sample made it up.
export const named = name => name && isSample(name) ? `${name} (sample)` : name
// Who did something: a person by name, an agent by name with whom it works for, and argus's own steps as the agents.
let agents = {}
export const setAgents = byName => { agents = byName || {} }
export const doer = (name, kind) => kind === "human" ? named(name) : agents[name] || (kind === "agent" ? "the agents" : named(name))

// Run a write, say what happened, offer to undo it when that can be done, and tell every open view to reload.
export async function act(fn, done) {
  try {
    const r = await fn()
    const change = r && undoOf.get(r)
    if (done) toast(typeof done === "function" ? done(r) : done, false, change && (() => act(() => api(`/agent-changes/${change}/undo`, { method: "POST", body: { reviewer: reviewer() } }), "Undone")))
    bus.emit("changed")
    return r
  } catch (e) {
    if (e.message) toast(e.message, true)
    return undefined
  }
}

// ---- event bus, toasts, routing ----------------------------------------------------------
export const bus = {
  subs: {},
  on(ev, fn) {
    (this.subs[ev] ||= new Set()).add(fn)
    return () => this.subs[ev].delete(fn)
  },
  emit(ev, arg) { (this.subs[ev] || []).forEach(fn => fn(arg)) },
}
export const toast = (text, bad = false, undo) => bus.emit("toast", { text, bad, undo, id: Math.random() })
export const openSource = (docId, span, factId) => bus.emit("source", { docId, span, factId })

function parseHash() {
  const raw = location.hash.replace(/^#\/?/, "")
  const [path, qs] = raw.split("?")
  const parts = path.split("/").filter(Boolean).map(decodeURIComponent)
  return { view: parts[0] || "overview", id: parts[1] || null, query: Object.fromEntries(new URLSearchParams(qs || "")) }
}
export function href(view, id, query) {
  const q = new URLSearchParams(Object.entries(query || {}).filter(([, v]) => v !== "" && v != null)).toString()
  return `#/${view}${id ? "/" + encodeURIComponent(id) : ""}${q ? "?" + q : ""}`
}
export const go = (view, id, query) => { location.hash = href(view, id, query) }
// The page of one fact.
export const factHref = id => `#/item/fact/${id}`
export function useRoute() {
  const [r, set] = useState(parseHash())
  useEffect(() => {
    const f = () => set(parseHash())
    addEventListener("hashchange", f)
    f()   // the address may have changed since the first drawing
    return () => removeEventListener("hashchange", f)
  }, [])
  return r
}

// Load data for a view, reloads when deps change or after any write.
export function useData(fn, deps) {
  const [state, set] = useState({ data: null, error: null, loading: true })
  const seq = useRef(0)
  const load = useCallback(() => {
    const n = ++seq.current
    set(s => ({ ...s, loading: true }))
    fn().then(data => n === seq.current && set({ data, error: null, loading: false }),
              error => n === seq.current && set(s => ({ data: s.data, error, loading: false })))
  }, deps)
  useEffect(load, [load])
  useEffect(() => bus.on("changed", load), [load])
  return { ...state, reload: load }
}

// Closes the thing that was opened last when Escape is pressed.
const opened = []
document.addEventListener("keydown", e => {
  if (e.key === "Escape" && opened.length) opened[opened.length - 1].current(e)
})
export function useEscape(open, close) {
  const now = useRef()
  now.current = close
  useEffect(() => {
    if (!open) return
    opened.push(now)
    return () => { opened.splice(opened.indexOf(now), 1) }
  }, [open])
}

// Closes a menu or a list of results that is open, on a click beside it and on Escape.
export function useOutside(ref, open, close) {
  useEscape(open, close)
  useEffect(() => {
    if (!open) return
    const f = e => { if (ref.current && !ref.current.contains(e.target)) close() }
    document.addEventListener("mousedown", f)
    return () => document.removeEventListener("mousedown", f)
  }, [open])
}

// For `ref`: the field that has the focus when it appears. It is called before a dialog is in the page, hence the wait.
export const af = el => {
  if (!el || el.dataset.af) return
  el.dataset.af = 1
  queueMicrotask(() => {
    el.focus()
    if (el.select) el.select()
  })
}

// ---- formatting ---------------------------------------------------------------------------
export const STATUSES = ["UNREVIEWED", "REVIEWED", "ACCEPTED", "REJECTED"]
export const STATUS_LABEL = { UNREVIEWED: "Unreviewed", REVIEWED: "Reviewed", ACCEPTED: "Accepted", REJECTED: "Rejected" }
const STATUS_HELP = {
  UNREVIEWED: "Nobody has looked at this yet. Agents may still change it.",
  REVIEWED: "A person changed or created this. Locked against agent changes.",
  ACCEPTED: "A person confirmed this as it is. Locked against agent changes.",
  REJECTED: "Wrong. Kept for the record, taken out of the live view, not proposed again.",
}
export const plural = (n, one, many) => `${n.toLocaleString()} ${n === 1 ? one : many || one + "s"}`
export function when(iso) {
  if (!iso) return ""
  const d = new Date(iso), now = new Date()
  const mins = Math.round((now - d) / 60000)
  if (mins < 1) return "just now"
  if (mins < 60) return `${mins} min ago`
  if (d.toDateString() === now.toDateString()) return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })
  return d.toLocaleDateString([], { day: "numeric", month: "short" }) + " " + d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })
}
export const factValue = f => f.object ? f.object.name : String(f.value ?? "")

// ---- small components ----------------------------------------------------------------------
export function Glyph({ status, size = 13 }) {
  const r = size / 2 - 1.2, c = size / 2
  return html`<svg width=${size} height=${size} viewBox="0 0 ${size} ${size}" aria-hidden="true">
    ${status === "UNREVIEWED" && html`<circle cx=${c} cy=${c} r=${r} fill="none" stroke="currentColor" stroke-width="1.6" stroke-dasharray="2.4 2"/>`}
    ${status === "REVIEWED" && html`<g><circle cx=${c} cy=${c} r=${r} fill="none" stroke="currentColor" stroke-width="1.6"/><path d="M${c} ${c - r}a${r} ${r} 0 0 1 0 ${2 * r}z" fill="currentColor"/></g>`}
    ${status === "ACCEPTED" && html`<circle cx=${c} cy=${c} r=${r + .6} fill="currentColor"/>`}
    ${status === "REJECTED" && html`<g><circle cx=${c} cy=${c} r=${r} fill="none" stroke="currentColor" stroke-width="1.6"/><path d="M${c - r * .7} ${c + r * .7}L${c + r * .7} ${c - r * .7}" stroke="currentColor" stroke-width="1.6"/></g>`}
  </svg>`
}
export const Status = ({ status, label = true }) => html`<span class="st ${status}" title=${STATUS_HELP[status]}><${Glyph} status=${status}/>${label && STATUS_LABEL[status]}</span>`

export function Menu({ button, children, left, cls = "" }) {
  const [open, setOpen] = useState(false)
  const ref = useRef()
  useOutside(ref, open, () => setOpen(false))
  return html`<span class="menu-wrap" ref=${ref}>
    ${button(open, () => setOpen(o => !o))}
    ${open && html`<div class="menu ${left ? "left" : ""} ${cls}" role="menu" onClick=${() => setOpen(false)}>${children}</div>`}
  </span>`
}

// Gives one fact, entity, class or property a review status.
export const setStatus = (kind, id, review, done) => act(() => api("/review/tags", { method: "POST", body: { kind, id, review, reviewer: reviewer() } }), done || `Marked ${STATUS_LABEL[review].toLowerCase()}`)

// The status of one thing, and the control that changes it.
export function StatusPicker({ kind, id, status, onChanged }) {
  const set = s => setStatus(kind, id, s).then(r => r && onChanged && onChanged(s))
  return html`<${Menu} button=${(open, toggle) => html`<button class="st st-btn ${status}" aria-haspopup="menu" aria-expanded=${open} onClick=${e => {
    e.stopPropagation()
    toggle()
  }}
      title="Change review status"><${Glyph} status=${status}/>${STATUS_LABEL[status]}</button>`}>
    ${STATUSES.map(s => html`<button role="menuitem" class="st ${s}" onClick=${() => s !== status && set(s)}>
      <${Glyph} status=${s}/><b>${STATUS_LABEL[s]}${s === status ? " (now)" : ""}</b><small>${STATUS_HELP[s]}</small></button>`)}
  <//>`
}

export const Lock = ({ on }) => on ? html`<span class="lock" title="Locked: agents cannot change this"><svg width="12" height="13" viewBox="0 0 12 13"><rect x="1.5" y="5.5" width="9" height="6.5" rx="1.2" fill="currentColor"/><path d="M3.5 5.5V4a2.5 2.5 0 0 1 5 0v1.5" fill="none" stroke="currentColor" stroke-width="1.5"/></svg></span>` : null

export function Conf({ value }) {
  if (value == null) return null
  return html`<span class="conf ${value < 0.75 ? "low" : ""}" title="How sure the agents were"><i><b style="width:${Math.round(value * 100)}%"></b></i>${value.toFixed(2)}</span>`
}

// What a screen or a part of one says when it has nothing to show: what is missing, and how it gets here. `inside` is
// for one that sits in a panel already, `bad` for something that went wrong.
export const Empty = ({ title, inside, bad, cls = "", children }) => html`<div class="${inside ? "" : "panel"} empty ${bad ? "err" : ""} ${cls}">${title && html`<b>${title}</b>`}${children}</div>`

// Grey lines where the content will be. They wait a moment, so that a quick answer does not flash.
export const Skeleton = ({ children = "Loading" }) => html`<div class="skeleton" role="status"><span class="sr">${children}</span><i></i><i></i><i></i></div>`

export function Loading({ state, children }) {
  if (state.error && !state.data) return html`<${Empty} title="Could not load this" bad>${state.error.message}<button class="btn sm" onClick=${state.reload}>Try again</button><//>`
  if (!state.data) return html`<${Skeleton}/>`
  return children(state.data)
}

export function Pager({ total, offset, limit, onChange, noun = "row" }) {
  if (!total) return null
  return html`<div class="pager"><span class="num">${offset + 1} to ${Math.min(total, offset + limit)} of ${plural(total, noun)}</span>
    <button class="btn sm" disabled=${offset === 0} onClick=${() => onChange(Math.max(0, offset - limit))}>Previous</button>
    <button class="btn sm" disabled=${offset + limit >= total} onClick=${() => onChange(offset + limit)}>Next</button></div>`
}

export function StatusFilter({ value, counts = {}, onChange }) {
  const on = new Set((value || "").split(",").filter(Boolean))
  const toggle = s => {
    on.has(s) ? on.delete(s) : on.add(s)
    onChange(STATUSES.filter(x => on.has(x)).join(","))
  }
  return html`<div class="seg" role="group" aria-label="Filter by review status">
    ${STATUSES.map(s => html`<button aria-pressed=${on.has(s)} onClick=${() => toggle(s)} title=${STATUS_HELP[s]}>
      <span class="st ${on.has(s) ? "" : s}"><${Glyph} status=${s}/></span>${STATUS_LABEL[s]}<span class="n">${(counts[s] || 0).toLocaleString()}</span></button>`)}
  </div>`
}

// A dialog. It takes the focus, keeps it while it is open, and gives it back.
const FOCUSABLE = "a[href], button:not([disabled]), input:not([disabled]), select, textarea, summary, [tabindex='0']"
export function Modal({ title, onClose, children }) {
  const box = useRef(), [before] = useState(document.activeElement)
  useEscape(true, onClose)
  useEffect(() => {
    if (!box.current.contains(document.activeElement)) box.current.focus()
    return () => before && before.isConnected && before.focus()
  }, [])
  const stay = e => {
    if (e.key !== "Tab") return
    const all = [...box.current.querySelectorAll(FOCUSABLE)].filter(el => el.offsetParent), first = all[0], last = all[all.length - 1]
    if (!first || document.activeElement !== (e.shiftKey ? first : last)) return
    e.preventDefault()
    const to = e.shiftKey ? last : first
    to.focus()
  }
  return html`<div><div class="modal-back" onClick=${onClose}></div><div class="modal" role="dialog" aria-modal="true" aria-label=${title} tabindex="-1" ref=${box} onKeyDown=${stay}>
    <h2>${title}</h2>${children}</div></div>`
}

// Type to find an entity. `classId` narrows the list to that class and its subclasses.
export function EntityPicker({ value, onPick, classId, placeholder = "Find an entity", autofocus }) {
  const [q, setQ] = useState(value ? value.name : "")
  const [rows, setRows] = useState(null)
  const ref = useRef()
  useOutside(ref, !!rows, () => setRows(null))
  useEffect(() => { setQ(value ? value.name : "") }, [value && value.id])
  const search = async text => {
    setQ(text)
    if (!text.trim()) return setRows(null)
    const r = await api("/ui/entities", { params: { q: text, class_id: classId, limit: 8 } }).catch(() => ({ items: [] }))
    setRows(r.items.filter(e => e.status === "active"))
  }
  return html`<span class="picker block" ref=${ref}>
    <input class="field wide" value=${q} placeholder=${placeholder} ref=${autofocus ? af : null} onInput=${e => search(e.target.value)} onFocus=${e => e.target.select()}/>
    ${rows && html`<div class="results">${rows.length ? rows.map(e => html`<a href="#" onClick=${ev => {
      ev.preventDefault()
      setRows(null)
      setQ(e.name)
      onPick(e)
    }}>
      <b>${e.name}</b><span class="hint">${e.class}${e.aliases.length ? ", also " + e.aliases.slice(0, 2).join(", ") : ""}</span></a>`)
      : html`<${Empty} inside cls="tight">No entity matches “${q}”.<//>`}</div>`}
  </span>`
}

export function ClassSelect({ classes, value, onChange, any = "Any class", cls = "field" }) {
  // indent by depth so the hierarchy reads in a flat select
  const kids = {}
  classes.filter(c => c.status === "accepted").forEach(c => (kids[c.parent || ""] ||= []).push(c))
  const out = []
  const walk = (p, d) => (kids[p] || []).sort((a, b) => a.label.localeCompare(b.label)).forEach(c => {
    out.push([c, d])
    walk(c.id, d + 1)
  })
  walk("", 0)
  return html`<select class=${cls} value=${value || ""} onChange=${e => onChange(e.target.value)} aria-label="Class">
    ${any !== null && html`<option value="">${any}</option>`}
    ${out.map(([c, d]) => html`<option value=${c.id}>${" ".repeat(d)}${c.label}</option>`)}</select>`
}

// Text that turns into an input when clicked. The two have keys, so that a click on Cancel does not go on to the text that
// takes its place and open it again.
export function Editable({ value, onSave, multiline, placeholder, cls = "" }) {
  const [editing, setEditing] = useState(false)
  const [v, setV] = useState(value)
  useEffect(() => setV(value), [value])
  const closed = useRef(false)
  if (!editing) return html`<span key="text" class="editable ${cls}" tabindex="0" role="button" title="Click to edit"
    onClick=${() => {
      closed.current = false
      setEditing(true)
    }} onKeyDown=${e => {
      if (e.key === "Enter") {
        closed.current = false
        setEditing(true)
      }
    }}>${value || html`<span class="faint">${placeholder}</span>`}</span>`
  const done = save => {
    if (closed.current) return
    closed.current = true
    setEditing(false)
    if (save && v.trim() && v.trim() !== (value || "")) onSave(v.trim())
    else setV(value)
  }
  const keys = e => {
    if (e.key === "Escape") done(false)
    if (e.key === "Enter" && (!multiline || e.metaKey || e.ctrlKey)) {
      e.preventDefault()
      done(true)
    }
  }
  return multiline
    ? html`<span key="input" class="stack"><textarea class="field ${cls}" ref=${af} value=${v} onInput=${e => setV(e.target.value)} onKeyDown=${keys}></textarea>
        <span class="row"><button class="btn sm primary" onClick=${() => done(true)}>Save</button><button class="btn sm quiet" onClick=${() => done(false)}>Cancel</button></span></span>`
    : html`<input class="field ${cls} wide" ref=${af} value=${v} onInput=${e => setV(e.target.value)} onKeyDown=${keys} onBlur=${() => done(true)}/>`
}

export function Aliases({ list, onAdd, onRemove }) {
  const [v, setV] = useState("")
  const add = () => {
    if (v.trim()) {
      onAdd(v.trim())
      setV("")
    }
  }
  return html`<div class="row g1">
    ${list.map(a => html`<span class="chip">${a}<button aria-label="Remove ${a}" onClick=${() => onRemove(a)}>×</button></span>`)}
    <input class="field tight" style="width:9.375rem" placeholder="Add another name" value=${v} onInput=${e => setV(e.target.value)}
      onKeyDown=${e => e.key === "Enter" && add()} onBlur=${add}/></div>`
}

export const Quote = ({ ev, factId }) => html`<button class="quote" onClick=${e => {
  e.stopPropagation()
  openSource(ev.doc_id, [ev.start, ev.end], factId)
}} title="Read this in its source">
  ${ev.context && html`<span class="faint small block prewrap mb1">${ev.context}</span>`}“${ev.quote}”<cite>${ev.speaker ? ev.speaker + ", " : ""}${ev.doc_title || "source"}</cite></button>`
