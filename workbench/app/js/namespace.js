// Namespace picker: one tenant can keep several knowledge graphs apart (each with its own ontology, sources, review
// and history). The choice is a cookie, which a page reads once when it opens (ui.js) and then names in every request. A
// tab that is open already therefore stays in its namespace when another tab chooses one. On the hosted service the tenant comes from sign-in. Here it is always the default one. A namespace
// can be cloned from here, and a sample opened (samples.js), as it is now or as it was known at earlier moments, one clone per moment.
import { html, useState, useEffect, useRef, toast, timeView, plural, bus, Modal, namespace, forget, can, spaceCall, historyCall, setTenant, chosenTenant } from "./ui.js"

const COOKIE = "argus_ns"
export const currentNamespace = () => namespace

const opened = select => { try { return select.matches(":open") } catch { return false } }
// On a closed list a key would choose the next entry at once, and choosing loads the page again. So it opens the list,
// and Enter chooses.
const openFirst = e => {
  if (e.ctrlKey || e.metaKey || e.altKey || !/^(Arrow|Page|Home|End|[^ ]$)/.test(e.key) || !e.target.showPicker || opened(e.target)) return
  e.preventDefault()
  e.target.showPicker()
}

export function choose(name) {
  document.cookie = `${COOKIE}=${encodeURIComponent(name)}; path=/; SameSite=Lax; max-age=31536000`
  setTenant(chosenTenant())   // the cookie is about a namespace of this workspace, whatever another tab chose
  forget()
  location.hash = "#/overview"
  location.reload()
}

const pad = n => String(n).padStart(2, "0")
const minute = d => `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`
const moment = v => new Date(v).toLocaleString([], { day: "numeric", month: "short", year: "numeric", hour: "2-digit", minute: "2-digit" })
export const slug = v => v.trim().toLowerCase().replace(/[^a-z0-9_-]+/g, "-").replace(/^[-_]+/, "")
const FILLING = { cloning: "copying", loading: "loading" }
const busy = list => list.some(n => FILLING[n.state])

// The name a clone gets until someone types another: the source and the day, or "copy" for now, numbered when taken.
function suggest(source, at, taken) {
  const base = `${source.slice(0, 40)}-${at ? at.slice(0, 10) : "copy"}`
  let name = base
  for (let i = 2; taken.has(name); i++) name = `${base}-${i}`
  return name
}

// Fill in the names nobody typed, each different from the others and from the namespaces there are.
function named(rows, source, list) {
  const taken = new Set([...list.filter(n => n.state !== "failed").map(n => n.name), ...rows.filter(r => r.typed).map(r => r.name)])
  return rows.map(r => {
    if (r.typed) return r
    const name = suggest(source, r.at, taken)
    taken.add(name)
    return { ...r, name }
  })
}

function CloneRow({ row, first, onChange, onRemove }) {
  const now = !row.at && !row.past
  return html`<li class="clone-row" data-testid="clone-row">
    <div class="seg" role="group" aria-label="Which moment to clone">
      <button type="button" aria-pressed=${now} onClick=${() => onChange({ at: "", past: false })}>As it is now</button>
      <button type="button" aria-pressed=${!now} data-testid="clone-past" onClick=${() => onChange({ past: true })}>As it was</button>
    </div>
    ${!now && html`<label class="small">Known at
      <input class="field" type="datetime-local" data-testid="clone-at" required value=${row.at} min=${first ? minute(new Date(first)) : null} max=${minute(new Date())}
        onInput=${e => onChange({ at: e.target.value })}/></label>`}
    <label class="small clone-name">Name of the clone
      <input class="field" data-testid="clone-name" required value=${row.name} onInput=${e => onChange({ name: e.target.value, typed: true })}/></label>
    ${onRemove && html`<button type="button" class="btn sm quiet" onClick=${onRemove} aria-label=${`Leave out ${row.name}`}>Remove</button>`}
  </li>`
}

const STATE = { cloning: "Copying", ready: "Ready", failed: "Failed" }

function CloneProgress({ made, onClose }) {
  const left = made.filter(n => n.state === "cloning").length
  return html`<p class="small" role="status">${left ? `Copying ${plural(left, "namespace")}. You can close this and go on working.` : "Done."}</p>
    <ul class="clone-list">${made.map(n => html`<li data-testid="clone-status" data-state=${n.state} key=${n.name}>
      <span class="clone-state ${n.state}">${STATE[n.state] || n.state}</span>
      <span class="grow"><b>${n.title}</b><span class="faint small">As known ${moment(n.as_of)}</span>${n.error && html`<span class="ns-bad small">${n.error}</span>`}</span>
      ${n.state === "ready" && html`<button class="btn sm" data-testid="clone-open" onClick=${() => choose(n.name)}>Open</button>`}</li>`)}</ul>
    <div class="row"><span class="grow"></span><button class="btn" onClick=${onClose}>Close</button></div>`
}

function CloneDialog({ data, setData, onClose }) {
  const source = data.namespaces.find(n => n.name === data.current) || { name: data.current, title: data.current }
  const viewed = timeView.get().tx_at
  const [rows, setRows] = useState(() => named([{ id: 0, at: viewed ? minute(new Date(viewed)) : "", past: !!viewed }], source.name, data.namespaces))
  const [first, setFirst] = useState("")
  const [err, setErr] = useState("")
  const [sent, setSent] = useState(null)
  const [sending, setSending] = useState(false)
  useEffect(() => { historyCall("GetAxes").then(a => setFirst(a.tx.min || ""), () => {}) }, [])
  const change = next => {
    setErr("")
    setRows(named(next, source.name, data.namespaces))
  }
  const submit = async e => {
    e.preventDefault()
    setSending(true)
    const targets = rows.map(r => ({ name: slug(r.name), title: r.name.trim(), as_of: r.past && r.at ? new Date(r.at).toISOString() : "" }))
    try {
      setData(await spaceCall("Clone", { targets }))
      setSent(targets.map(t => t.name))
    }
    catch (x) { setErr(x.message || "The clone could not be started.") }
    setSending(false)
  }
  if (sent) return html`<${Modal} title=${`Cloning ${source.title}`} onClose=${onClose}>
    <${CloneProgress} made=${data.namespaces.filter(n => sent.includes(n.name))} onClose=${onClose}/><//>`
  return html`<${Modal} title=${`Clone ${source.title}`} onClose=${onClose}>
    <p class="small">A clone gets the ontology, sources, facts, reviews and settings, with their history. After that the two change apart.</p>
    <form onSubmit=${submit} data-testid="clone-form">
      <ul class="clone-list">${rows.map((r, i) => html`<${CloneRow} key=${r.id} row=${r} first=${first}
        onChange=${p => change(rows.map((x, j) => (j === i ? { ...x, ...p } : x)))}
        onRemove=${rows.length > 1 ? () => change(rows.filter((_, j) => j !== i)) : null}/>`)}</ul>
      ${first && html`<p class="faint small">The history of ${source.title} starts ${moment(first)}.</p>`}
      ${err && html`<p class="ns-bad" role="alert">${err}</p>`}
      <div class="row"><button type="button" class="btn quiet" data-testid="clone-add" disabled=${rows.length >= 20}
          onClick=${() => change([...rows, { id: rows[rows.length - 1].id + 1, at: "", past: true }])}>Add another moment</button>
        <span class="grow"></span><button type="button" class="btn" onClick=${onClose}>Cancel</button>
        <button class="btn primary" type="submit" data-testid="clone-start" disabled=${sending}>${rows.length > 1 ? `Make ${rows.length} clones` : "Clone"}</button></div>
    </form><//>`
}

export function NamespacePicker() {
  const [data, setData] = useState(null)
  const [adding, setAdding] = useState(false)
  const [cloning, setCloning] = useState(false)
  const [name, setName] = useState("")
  const [err, setErr] = useState("")
  const before = useRef({})
  useEffect(() => { spaceCall("List").then(setData).catch(() => setData(null)) }, [])
  useEffect(() => {
    if (!data) return
    for (const n of data.namespaces) {
      if (before.current[n.name] === "cloning" && n.state === "ready") toast(`${n.title} is ready.`)
      if (before.current[n.name] === "cloning" && n.state === "failed") toast(`${n.title} could not be cloned. ${n.error || ""}`, true)
    }
    before.current = Object.fromEntries(data.namespaces.map(n => [n.name, n.state]))
    if (!busy(data.namespaces)) return
    const again = setTimeout(() => spaceCall("List").then(setData, () => setData(d => ({ ...d }))), 1500)
    return () => clearTimeout(again)
  }, [data])
  if (!data) return null
  const add = async e => {
    e.preventDefault()
    const n = name.trim().toLowerCase().replace(/\s+/g, "-")
    try {
      await spaceCall("Create", { name: n, title: name.trim() })
      choose(n)
    }
    catch (x) { setErr(x.message || "That name is not allowed") }
  }
  const here = data.namespaces.find(n => n.name === data.current)
  const shown = data.namespaces.filter(n => n.state !== "failed" || n === here)
  if (!here) shown.push({ name: data.current, title: data.current })   // never listed, or deleted by somebody else
  return html`<div class="ns-picker" data-testid="namespace-picker">
    <label for="ns-select">Namespace</label>
    ${adding
      ? html`<form onSubmit=${add} class="ns-new">
          <input id="ns-select" data-testid="namespace-new" value=${name} placeholder="e.g. claims" autofocus
            onInput=${e => {
              setName(e.target.value)
              setErr("")
            }}/>
          <button class="plain" type="submit">Create</button><button class="plain" type="button" onClick=${() => setAdding(false)}>Cancel</button>
          ${err && html`<span class="ns-err" role="alert">${err}</span>`}
        </form>`
      : html`<select id="ns-select" data-testid="namespace-select" value=${data.current} onKeyDown=${openFirst}
          onChange=${e => e.target.value === "+" ? setAdding(true) : choose(e.target.value)}>
          ${shown.map(n => html`<option value=${n.name} disabled=${!!FILLING[n.state]}>${n.title}${FILLING[n.state] ? ` (${FILLING[n.state]})` : ""}</option>`)}
          ${can("steward") && html`<option value="+">New namespace…</option>`}
        </select>
        ${can("steward") && html`<button class="plain ns-clone" type="button" data-testid="namespace-clone" onClick=${() => setCloning(true)} title="Copy this namespace, as it is now or as it was">Clone</button>`}
        <button class="plain ns-clone" type="button" data-testid="samples-open" onClick=${() => bus.emit("samples")} title="A ready made namespace to look around in">Explore a sample</button>`}
    ${here?.cloned_from && html`<span class="ns-origin" data-testid="namespace-origin">Cloned from ${here.cloned_from} as known ${moment(here.as_of)}</span>`}
  </div>
  ${cloning && html`<${CloneDialog} data=${data} setData=${setData} onClose=${() => setCloning(false)}/>`}`
}
