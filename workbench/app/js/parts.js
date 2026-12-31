// The frame every screen is built in: its header, the tabs of a place, questions and keys. docs/pages/design.html says
// when to use which, and #/parts shows them all.
import { html, Caret, useState, useEffect, useRef, useOutside, bus, href, useData, af, Modal, reviewCall, teamCall } from "./ui.js"
import { TABS, SCREENS, placeOf } from "./screens.js"

// What the bar says about the open screen, set by its PageHead.
let about = null
const tellAbout = to => {
  about = to
  bus.emit("about")
}

// The top of a screen: the way back, one title, one sentence, and what can be done here. The main action comes last. A
// screen of the menu has its title in the bar already, so its title is for those who listen, and the sentence is behind
// the question mark in the bar.
export function PageHead({ title, lede, back, meta, children }) {
  const place = !back && SCREENS.some(([, name]) => name === title)
  useEffect(() => {
    if (place && lede) tellAbout({ title, lede })
    return () => tellAbout(null)
  }, [place, title, lede])
  return html`<header class="page-head ${place ? "place" : ""}">
  <div class="page-title ${place ? "sr" : ""}">${back && html`<nav class="crumbs" aria-label="Way back">${back.map(([label, to]) => html`${to ? html`<a href=${to}>${label}</a>` : html`<span>${label}</span>`}<i>›</i>`)}</nav>`}
    <h1>${title}</h1>${lede && html`<p class="lede">${lede}</p>`}${meta}</div>
  <div class="actions">${children}</div></header>`
}

// ---- the bar --------------------------------------------------------------------------------------------------------
// A button in the bar that opens something under it. It closes when something in it was chosen, on Escape and on a click
// beside it. `children` gets the way to close it.
export function Drop({ button, label, bare, cls = "", children }) {
  const [open, setOpen] = useState(false), ref = useRef(), shut = () => setOpen(false)
  useOutside(ref, open, shut)
  useEffect(() => { if (open) ref.current.querySelector(".pop [aria-current], .pop a, .pop button")?.focus() }, [open])
  return html`<div class="drop ${cls}" ref=${ref}><button type="button" class=${bare ? "bare" : ""} aria-label=${label} aria-expanded=${open} title=${label} onClick=${() => setOpen(!open)}>${button}</button>
    ${open && children(shut)}</div>`
}

// What the open screen is for.
export function About() {
  const [, tick] = useState(0)
  useEffect(() => bus.on("about", () => tick(n => n + 1)), [])
  if (!about) return null
  return html`<${Drop} bare label="What this screen is for" button=${html`<svg width="16" height="16" viewBox="0 0 16 16" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.4"><circle cx="8" cy="8" r="6.6"/><path d="M8 7.2v4M8 4.6v1.2" stroke-width="1.7"/></svg>`}>
    ${() => html`<div class="pop about" role="note"><h2>${about.title}</h2><p>${about.lede}</p></div>`}<//>`
}

// How much waits behind the tabs of Review.
function useWaiting(place) {
  const ask = call => () => place === "review" ? call().then(d => d.total, () => 0) : Promise.resolve(0)
  return { conflicts: useData(ask(() => teamCall("ListConflicts")), [place]).data, suggestions: useData(ask(() => reviewCall("ListSuggestions", { limit: 1 })), [place]).data }
}

// The screens of the open place, when it has several.
export function ScreenTabs({ view, id, query, counts }) {
  const place = placeOf(view), waiting = useWaiting(place), tabs = TABS[place]
  if (!tabs) return null
  const tab = view === "review" ? query.tab || (id ? "schema" : "") : "", open = ([v, , q]) => v === view && (q?.tab || "") === tab
  const count = ([v, , q]) => counts[v] || waiting[q?.tab], now = tabs.find(open) || tabs[0]
  return html`<${Drop} cls="tabs" label="In this place" button=${html`<span>${now[1]}</span>${count(now) ? html`<span class="n">${count(now)}</span>` : null}<${Caret}/>`}>
    ${shut => html`<nav class="tabs pop" aria-label="In this place">${tabs.map(t => html`<a href=${href(t[0], null, t[2])} aria-current=${open(t) ? "page" : null} onClick=${shut}>${t[1]}${count(t) ? html`<span class="n">${count(t)}</span>` : null}</a>`)}</nav>`}<//>`
}

// ---- a list with a pane ---------------------------------------------------------------------------------------------
// The pane beside a list, with all about the row that is picked. On a narrow window it comes up when somebody picks a
// row (`open`), and goes away with `onClose`.
export const Pane = ({ label, open, onClose, children }) => html`<aside class="pane ${open ? "open" : ""}" aria-label=${label}>
  <button type="button" class="btn sm pane-close" onClick=${onClose}>Close</button>${children}</aside>`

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
// becomes the current one, so a list can be worked through without a mouse. `pane` goes on the Pane beside the list.
export function useCursor(n, noun) {
  const [at, set] = useState(0), [picked, setPicked] = useState(false), rows = useRef([]), cur = Math.max(0, Math.min(n - 1, at))
  const pick = i => {
    set(i)
    setPicked(true)
  }
  const move = d => {
    const to = Math.max(0, Math.min(n - 1, cur + d))
    set(to)
    rows.current[to]?.scrollIntoView({ block: "nearest" })
  }
  return { cur, set, pick, pane: { open: picked, onClose: () => setPicked(false) }, ref: i => el => { rows.current[i] = el }, keys: [[["j", "ArrowDown"], `Next ${noun}`, () => move(1)], [["k", "ArrowUp"], `${noun[0].toUpperCase()}${noun.slice(1)} before`, () => move(-1)]] }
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
