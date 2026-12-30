// The frame every screen is built in: its header, the tabs of a place, questions and keys. docs/pages/design.html says
// when to use which, and #/parts shows them all.
import { html, useState, useEffect, useRef, bus, href, useData, af, Modal, reviewCall, teamCall } from "./ui.js"
import { TABS, placeOf } from "./screens.js"

// The top of a screen: the way back, one title, one sentence, and what can be done here. The main action comes last.
export const PageHead = ({ title, lede, back, meta, children }) => html`<header class="page-head">
  <div class="page-title">${back && html`<nav class="crumbs" aria-label="Way back">${back.map(([label, to]) => html`${to ? html`<a href=${to}>${label}</a>` : html`<span>${label}</span>`}<i>›</i>`)}</nav>`}
    <h1>${title}</h1>${lede && html`<p class="lede">${lede}</p>`}${meta}</div>
  <div class="actions">${children}</div></header>`

// How much waits behind the tabs of Review.
function useWaiting(place) {
  const ask = call => () => place === "review" ? call().then(d => d.total, () => 0) : Promise.resolve(0)
  return { conflicts: useData(ask(() => teamCall("ListConflicts")), [place]).data, suggestions: useData(ask(() => reviewCall("ListSuggestions", { limit: 1 })), [place]).data }
}

// The screens that share one link in the menu.
export function ScreenTabs({ view, id, query, counts }) {
  const place = placeOf(view), waiting = useWaiting(place), tabs = TABS[place]
  if (!tabs) return null
  const tab = view === "review" ? query.tab || (id ? "schema" : "") : ""
  return html`<nav class="tabs" aria-label="In this place">${tabs.map(([v, label, q]) => {
    const n = counts[v] || waiting[q?.tab]
    return html`<a href=${href(v, null, q)} aria-current=${v === view && (q?.tab || "") === tab ? "page" : null}>${label}${n ? html`<span class="n">${n}</span>` : null}</a>`
  })}</nav>`
}

// ---- questions ------------------------------------------------------------------------------------------------------
// Ask only before what cannot be undone. Everything else happens at once, and its message offers Undo.
const question = q => new Promise(answer => bus.emit("question", { ...q, answer }))
// A yes or no. `yes` names what happens, such as "Delete the rule".
export const askFirst = (title, text, yes, danger = true) => question({ title, text, yes, danger })
// A line of text, null when the person thinks better of it. With `must` only that text is taken.
export const askText = (title, { text, label, value = "", yes = "Save", must }) => question({ title, text, label, value, yes, must, danger: !!must })

// The dialog that puts the questions.
export function Questions() {
  const [q, setQ] = useState(null), [v, setV] = useState("")
  useEffect(() => bus.on("question", x => {
    setQ(x)
    setV(x.value || "")
  }), [])
  if (!q) return null
  const say = x => {
    setQ(null)
    q.answer(x)
  }
  const no = q.label ? null : false
  const ok = q.label ? (q.must ? v.trim() === q.must : !!v.trim()) : true
  return html`<${Modal} title=${q.title} onClose=${() => say(no)}><form class="stack question" onSubmit=${e => {
    e.preventDefault()
    if (ok) say(q.label ? v.trim() : true)
  }}>
    ${q.text && html`<p>${q.text}</p>`}
    ${q.label && html`<label>${q.label}<input class="field" ref=${af} value=${v} placeholder=${q.must || ""} onInput=${e => setV(e.target.value)}/></label>`}
    <div class="row end"><button type="button" class="btn" onClick=${() => say(no)}>Cancel</button><button class="btn ${q.danger ? "danger" : "primary"}" ref=${q.label ? null : af} data-yes disabled=${!ok}>${q.yes}</button></div></form><//>`
}

// ---- keys -----------------------------------------------------------------------------------------------------------
const inUse = new Set()
const NAMES = { " ": "space", Enter: "enter", ArrowLeft: "←", ArrowRight: "→", ArrowUp: "↑", ArrowDown: "↓", Escape: "esc" }
const EVERYWHERE = [[["/", "Ctrl K"], "Search, or go to a screen"], [["?"], "Show the keys of this screen"], [["Escape"], "Close what is open"]]

// The keys of a screen: a list of [keys, what they do, what to run]. They rest while somebody types or a dialog is open,
// and space and enter stay with a focused button. The same key means the same thing on every screen, see docs/pages/design.html.
export function useKeys(keys) {
  const now = useRef()
  now.current = keys
  useEffect(() => {
    inUse.add(now)
    const press = e => {
      if (e.metaKey || e.ctrlKey || e.altKey || e.target.closest("input, textarea, select, [role=dialog]") || document.querySelector("[role=dialog]")) return
      if (NAMES[e.key] && e.target.closest("button, a, [role=button], [role=slider]")) return
      const key = now.current.find(([names]) => names.includes(e.key) || names.includes(e.key.toLowerCase()))
      if (!key) return
      e.preventDefault()
      key[2](e)
    }
    document.addEventListener("keydown", press)
    return () => {
      inUse.delete(now)
      document.removeEventListener("keydown", press)
    }
  }, [])
}

// The current row of a list and the keys that move it. Give each row `ref(i)`. The row after one that leaves the list
// becomes the current one, so a list can be worked through without a mouse.
export function useCursor(n, noun) {
  const [at, set] = useState(0), rows = useRef([]), cur = Math.max(0, Math.min(n - 1, at))
  const move = d => {
    const to = Math.max(0, Math.min(n - 1, cur + d))
    set(to)
    rows.current[to]?.scrollIntoView({ block: "nearest" })
  }
  return { cur, set, ref: i => el => { rows.current[i] = el }, keys: [[["j", "ArrowDown"], `Next ${noun}`, () => move(1)], [["k", "ArrowUp"], `${noun[0].toUpperCase()}${noun.slice(1)} before`, () => move(-1)]] }
}

// Says that a screen has keys, and shows them.
export const KeysButton = () => html`<button type="button" class="btn sm quiet" onClick=${() => bus.emit("keys")}>Keys <kbd>?</kbd></button>`

export function KeysDialog() {
  const [open, setOpen] = useState(false)
  useKeys([[["?"], "", () => setOpen(true)]])
  useEffect(() => bus.on("keys", () => setOpen(true)), [])
  if (!open) return null
  const here = [...inUse].flatMap(k => k.current).filter(([, does]) => does)
  const list = rows => html`<dl class="keys-list">${rows.map(([names, does]) => html`<dt>${names.map(k => html`<kbd>${NAMES[k] || k}</kbd> `)}</dt><dd>${does}</dd>`)}</dl>`
  return html`<${Modal} title="Keys" onClose=${() => setOpen(false)}>${here.length > 0 && html`<h3>On this screen</h3>${list(here)}`}<h3>Everywhere</h3>${list(EVERYWHERE)}<//>`
}
