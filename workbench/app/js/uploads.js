// Adding sources by hand: drop files anywhere on the window (or choose them), or paste a text. Watch them being read.
// Nothing here waits for a person: a file is sent, read and extracted in the background, and what comes out
// is live as soon as it exists. The tray only reports what stage each file is at.
import { named, html, useState, useEffect, useRef, bus, href, plural, toast, timeView, baseHeaders, noticeGone, when, can, sourceCall, short, ModelPick, Modal, PAST, af } from "./ui.js"

const FALLBACK = ["pdf", "docx", "pptx", "xlsx", "xlsm", "csv", "tsv", "md", "markdown", "txt", "text", "html", "htm", "xhtml", "vtt", "srt", "json", "jsonl", "ndjson"]
const KIND = { pdf: "PDF", docx: "Word", pptx: "Slides", xlsx: "Excel", xlsm: "Excel", csv: "CSV", tsv: "TSV", md: "Markdown", markdown: "Markdown", txt: "Text", text: "Text", html: "Web page", htm: "Web page", xhtml: "Web page", vtt: "Subtitles", srt: "Subtitles", json: "JSON", jsonl: "JSON", ndjson: "JSON" }
const ext = name => (/\.([^.\\/]+)$/.exec(name || "") || [, ""])[1].toLowerCase()
export const fileKind = name => KIND[ext(name)] || ext(name).toUpperCase()
const sizeOf = n => n >= 1048576 ? (n / 1048576).toFixed(1) + " MB" : n >= 1024 ? Math.round(n / 1024) + " KB" : n + " B"
const KEY = "argus.uploads"

// ---- state shared by the tray, the drop layer and the Sources page -------------------------------------------
const S = { items: [], accepts: FALLBACK, maxMb: 50, open: true }
const changed = () => {
  sessionStorage.setItem(KEY, JSON.stringify(S.items.filter(i => i.id).map(i => i.id).slice(-40)))
  bus.emit("uploads")
}
const busy = i => i.phase === "sending" || i.phase === "waiting" || (i.u && (i.u.status === "queued" || i.u.status === "running"))
// What a list of things being added is called.
const nounOf = items => items.every(i => i.text) ? "text" : items.some(i => i.text) ? "source" : "file"
const nameOf = u => u.text && u.title || u.name
function useUploads() {
  const [, bump] = useState(0)
  useEffect(() => bus.on("uploads", () => bump(n => n + 1)), [])
  return S
}

let polling = null, sending = 0
const waiting = []

function poll() {
  if (polling) return
  polling = setInterval(async () => {
    const ids = S.items.filter(i => i.id && busy(i)).map(i => i.id)
    if (!ids.length) {
      if (!sending && !waiting.length) {
        clearInterval(polling)
        polling = null
        finished()
      }
      return
    }
    let res
    try { res = await sourceCall("ListUploads", { ids, limit: 200 }) } catch { return }
    const by = Object.fromEntries(res.items.map(u => [u.id, u]))
    let landed = false
    for (const it of S.items) {
      const u = by[it.id]
      if (!u) continue
      if (it.u.status !== u.status && u.status === "done") landed = true
      it.u = u
    }
    bus.emit("uploads")
    if (landed) {
      bus.emit("changed")
      setTimeout(() => bus.emit("changed"), 1500)
    }  // the second one is for reads served from the search index
  }, 700)
}

let batch = []
function finished() {
  const mine = batch
  batch = []
  if (!mine.length) return
  const done = mine.filter(i => i.u && i.u.status === "done")
  const fresh = done.filter(i => !i.u.duplicate && !i.u.pending), dup = done.filter(i => i.u.duplicate).length, held = done.filter(i => i.u.pending).length
  const bad = mine.length - done.length
  const sum = key => fresh.reduce((a, i) => a + (i.u[key] || 0), 0), facts = sum("facts"), records = sum("records")
  const parts = []
  if (fresh.length) parts.push(`${plural(fresh.length, nounOf(fresh))} read: ${records ? `${plural(records, "record")}${facts ? ` and ${plural(facts, "fact")}` : ""}` : plural(facts, "fact")} added`)
  if (dup) parts.push(`${dup} already here`)
  if (held) parts.push(`${held} stored until there is an ontology`)
  if (bad) parts.push(`${bad} could not be read`)
  toast(parts.join(". "), !done.length)
  bus.emit("changed")
}

function send(it, file) {
  return new Promise(done => {
    const x = new XMLHttpRequest()
    const q = new URLSearchParams(it.text || { name: file.name })
    if (file.lastModified) q.set("modified", new Date(file.lastModified).toISOString().slice(0, 10))
    x.open("POST", "/ui/uploads?" + q)
    for (const [k, v] of Object.entries(baseHeaders())) x.setRequestHeader(k, v)
    x.setRequestHeader("content-type", it.text ? "text/plain" : "application/octet-stream")
    x.upload.onprogress = e => {
      if (e.lengthComputable) {
        it.pct = Math.round(100 * e.loaded / e.total)
        bus.emit("uploads")
      }
    }
    x.onload = () => {
      let data = null
      try { data = JSON.parse(x.responseText) } catch { /* not JSON */ }
      if (x.status === 202 && data) {
        it.phase = "server"
        it.id = data.id
        it.u = data
        changed()
        poll()
      }
      else {
        it.phase = "refused"
        it.error = (data && typeof data.detail === "string" && data.detail) || `The service refused this ${nounOf([it])} (${x.status}).`
        if (x.status === 401) bus.emit("auth")
        noticeGone(it.error)
        bus.emit("uploads")
      }
      done()
    }
    x.onerror = () => {
      it.phase = "refused"
      it.error = "The service did not answer. Check that it is still running."
      bus.emit("uploads")
      done()
    }
    x.send(file)
  })
}

async function pump() {
  while (sending < 3 && waiting.length) {
    const [it, file, sent] = waiting.shift()
    sending++
    it.phase = "sending"
    bus.emit("uploads")
    send(it, file).then(() => {
      sending--
      if (sent) sent()
      pump()
      if (!sending && !waiting.length && !polling) finished()
    })
  }
}

function addFiles(files, { quietSkips = 0 } = {}) {
  files = [...files]
  if (!files.length && !quietSkips) return
  if (timeView.active()) return toast(PAST, true)
  for (const f of files) {
    const it = { key: Math.random().toString(36).slice(2), name: f.name, size: f.size, phase: "waiting", pct: 0, id: null, u: null, error: null }
    if (!S.accepts.includes(ext(f.name))) {
      it.phase = "refused"
      it.error = `${ext(f.name) ? "." + ext(f.name) + " files are" : "Files without an extension are"} not read. PDF, Word, slides, spreadsheets, Markdown, text, web pages, JSON and transcripts are.`
    }
    else if (!f.size) {
      it.phase = "refused"
      it.error = "This file is empty."
    }
    else if (f.size > S.maxMb * 1048576) {
      it.phase = "refused"
      it.error = `Larger than ${S.maxMb} MB.`
    }
    else waiting.push([it, f])
    S.items.push(it)
    batch.push(it)
  }
  if (quietSkips) toast(`Left out ${plural(quietSkips, "file")} of kinds that are not read.`)
  S.open = true
  bus.emit("uploads")
  pump()
}

// Sends a text that somebody wrote or pasted. Gives the reason when the service does not take it, so that the dialog
// stays open and the words are not lost.
function addText({ title, day, words }) {
  const file = new Blob([words]), named = title.trim()
  const it = { key: Math.random().toString(36).slice(2), name: named || short(words.trim().split("\n")[0], 80), text: { title: named, ...(day ? { modified: day } : {}) }, size: file.size, phase: "waiting", pct: 0, id: null, u: null, error: null }
  return new Promise(answer => {
    waiting.push([it, file, () => {
      const refused = it.phase === "refused" && it.error
      if (refused) {
        S.items = S.items.filter(i => i !== it)
        batch = batch.filter(i => i !== it)
      }
      bus.emit("uploads")
      answer(refused)
    }])
    S.items.push(it)
    batch.push(it)
    S.open = true
    bus.emit("uploads")
    pump()
  })
}

function clearFinished() {
  S.items = S.items.filter(busy)
  changed()
}

// Bring back what this tab was adding before a reload, and learn what the service accepts.
export async function restoreUploads() {
  let ids = []
  try { ids = JSON.parse(sessionStorage.getItem(KEY) || "[]") } catch { /* start clean */ }
  try {
    const res = await sourceCall("ListUploads", { ids, limit: ids.length ? 200 : 1 })
    S.accepts = res.accepts || FALLBACK
    S.maxMb = res.max_mb || 50
    S.backend = res.backend
    if (ids.length) {
      const known = new Set(S.items.map(i => i.id))
      const back = res.items.filter(u => !known.has(u.id)).reverse().map(u => ({ key: u.id, name: nameOf(u), text: u.text, size: u.size, phase: "server", pct: 100, id: u.id, u, error: null }))
      S.items = [...back.filter(i => busy(i)), ...S.items]  // only what is still being worked on, finished work is on the Sources page
      if (S.items.some(busy)) poll()
    }
    bus.emit("uploads")
  } catch { /* the tray simply starts empty */ }
}

// ---- reading a drop: files, and folders walked to their files -------------------------------------------------
async function fromDrop(dt) {
  const entries = [...(dt.items || [])].map(i => i.webkitGetAsEntry && i.webkitGetAsEntry()).filter(Boolean)
  if (!entries.some(e => e.isDirectory)) return { files: [...dt.files], skipped: 0 }
  const files = []
  let skipped = 0
  const walk = async e => {
    if (files.length >= 300) return
    if (e.isFile) {
      const f = await new Promise((ok, no) => e.file(ok, no)).catch(() => null)
      if (f && !f.name.startsWith(".") && S.accepts.includes(ext(f.name))) files.push(f)
      else if (f && !f.name.startsWith(".")) skipped++
    } else if (e.isDirectory) {
      const r = e.createReader()
      for (;;) {
        const part = await new Promise((ok, no) => r.readEntries(ok, no)).catch(() => [])
        if (!part.length) break
        for (const c of part) await walk(c)
      }
    }
  }
  for (const e of entries) await walk(e)
  return { files, skipped }
}

// The whole window is the drop target. Shown only while files are being dragged over it.
export function DropLayer() {
  const [over, setOver] = useState(false)
  const depth = useRef(0)
  const s = useUploads()
  useEffect(() => {
    const has = e => e.dataTransfer && [...e.dataTransfer.types].includes("Files")
    const enter = e => {
      if (!has(e)) return
      e.preventDefault()
      depth.current++
      setOver(true)
    }
    const move = e => {
      if (!has(e)) return
      e.preventDefault()
      e.dataTransfer.dropEffect = "copy"
    }
    const leave = e => {
      if (!has(e)) return
      depth.current = Math.max(0, depth.current - 1)
      if (!depth.current) setOver(false)
    }
    const drop = async e => {
      if (!has(e)) return
      e.preventDefault()
      depth.current = 0
      setOver(false)
      const { files, skipped } = await fromDrop(e.dataTransfer)
      addFiles(files, { quietSkips: skipped })
    }
    addEventListener("dragenter", enter)
    addEventListener("dragover", move)
    addEventListener("dragleave", leave)
    addEventListener("drop", drop)
    return () => {
      removeEventListener("dragenter", enter)
      removeEventListener("dragover", move)
      removeEventListener("dragleave", leave)
      removeEventListener("drop", drop)
    }
  }, [])
  if (!over) return null
  return html`<div class="droplayer" role="presentation"><div>
    <svg width="44" height="44" viewBox="0 0 44 44" aria-hidden="true"><path d="M12 5h14l8 8v26H12z" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linejoin="round"/><path d="M26 5v8h8" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linejoin="round"/><path d="M23 34V20m-6 6 6-6 6 6" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"/></svg>
    <b>Drop to add as sources</b>
    <span>They are read and extracted right away. You can correct what comes out afterwards.</span>
    <small>${s.accepts.filter(a => !["markdown", "text", "htm", "xhtml"].includes(a)).map(a => "." + a).join("  ")}, up to ${s.maxMb} MB each. Folders work too.</small></div></div>`
}

// ---- the tray ----------------------------------------------------------------------------------------------
const STEPS = ["Send", "Read", "Ontology", "Facts"]
// which step a file is on (0..3), 4 when everything is done
function stepOf(it) {
  if (it.phase === "waiting" || it.phase === "sending") return 0
  const st = it.u ? it.u.stage : ""
  return { queued: 1, reading: 1, schema: 2, facts: 3, linking: 3, done: 4 }[st] ?? 1
}
function line(it) {
  if (it.phase === "refused") return it.error
  if (it.phase === "waiting") return "Waiting to be sent"
  if (it.phase === "sending") return `Sending, ${it.pct}%`
  const u = it.u
  if (u.status === "failed") return u.error || "Could not be read"
  if (u.status === "done" && u.records) return `${plural(u.records, "record")}. Every field can be searched and filtered.`
  if (u.status === "done") return u.pending ? "Stored. Waiting for an ontology to read it against." : u.duplicate ? `Already here, nothing new to read. ${plural(u.facts || 0, "fact")} came from it.`
    : `${plural(u.facts || 0, "fact")} about ${plural(u.entities || 0, "entity", "entities")}${u.revision > 1 ? `, revision ${u.revision}` : ""}`
  return { queued: "Waiting for its turn", reading: `Reading the ${nounOf([it])}`, schema: "Looking for new classes and properties", facts: "Extracting facts", linking: "Facts are in. Finishing the batch" }[u.stage] || "Working"
}
const toneOf = it => it.phase === "refused" || (it.u && it.u.status === "failed") ? "bad" : it.u && it.u.status === "done" ? (it.u.pending ? "wait" : "ok") : "run"

function UploadRow({ it }) {
  const step = stepOf(it), tone = toneOf(it), u = it.u
  return html`<li class="up ${tone}" data-upload=${it.id || ""} data-state=${tone}>
    <span class="kind">${it.text ? "Text" : fileKind(it.name)}</span>
    <div class="what"><div class="name" title=${it.name}>${u && u.doc_id && u.status === "done" ? html`<a href=${href("sources", u.doc_id)}>${it.name}</a>` : it.name}</div>
      <div class="msg">${line(it)}</div>
      ${tone === "run" && html`<div class="steps" role="progressbar" aria-valuemin="0" aria-valuemax="4" aria-valuenow=${step} aria-label="Progress of ${it.name}">
        ${STEPS.map((s, k) => html`<i class=${k < step ? "done" : k === step ? "now" : ""} title=${s}>${k === 0 && step === 0 && it.phase === "sending" ? html`<b style="width:${it.pct}%"></b>` : null}</i>`)}</div>`}
      ${u && u.note && u.status === "done" && !u.pending && html`<div class="msg dim">${u.note}</div>`}</div>
    ${u && u.doc_id && u.status === "done" ? html`<a class="btn sm" href=${href("sources", u.doc_id)}>Open</a>` : u && u.records && u.status === "done" ? html`<a class="btn sm" href=${href("records")}>Open</a>` : html`<span class="size num">${sizeOf(it.size || 0)}</span>`}
  </li>`
}

export function UploadTray() {
  const s = useUploads()
  if (!s.items.length) return null
  const active = s.items.filter(busy).length, bad = s.items.filter(i => toneOf(i) === "bad").length
  const title = active ? `Adding ${plural(active, nounOf(s.items))}` : bad === s.items.length ? `${plural(bad, nounOf(s.items))} not added` : `${plural(s.items.length - bad, nounOf(s.items))} added${bad ? `, ${bad} not` : ""}`
  return html`<section class="tray" aria-label="Sources being added" aria-live="polite">
    <header><b class="grow">${title}</b>
      ${!active && html`<button class="btn sm quiet" onClick=${clearFinished}>Clear</button>`}
      <button class="btn sm quiet" aria-expanded=${s.open} onClick=${() => {
        s.open = !s.open
        bus.emit("uploads")
      }}>${s.open ? "Hide" : "Show"}</button></header>
    ${s.open && html`<ul>${[...s.items].reverse().map(it => html`<${UploadRow} it=${it} key=${it.key}/>`)}</ul>`}
    ${s.open && s.backend && html`<footer>Read with the “${s.backend}” backend. Everything it adds starts as unreviewed.${s.backend === "model" && html`<${ModelPick} saved steps=${["extract"]}/>`}</footer>`}
  </section>`
}

// A button that opens the file chooser, the same path as a drop.
export function AddFiles({ label = "Add files", cls = "btn primary" }) {
  const input = useRef()
  const s = useUploads()
  if (!can("sources.upload")) return null
  return html`<span><input ref=${input} type="file" multiple hidden accept=${s.accepts.map(a => "." + a).join(",")} data-testid="file-input"
      onChange=${e => {
        addFiles(e.target.files)
        e.target.value = ""
      }}/>
    <button class=${cls} onClick=${() => input.current.click()}>${label}</button></span>`
}

// What was typed stays when the dialog closes before it was sent.
const BLANK = { title: "", day: "", words: "" }
let draft = BLANK

function TextDialog({ onClose }) {
  const [f, setF] = useState(draft), [busy, setBusy] = useState(false), [error, setError] = useState("")
  const on = name => e => setF(draft = { ...draft, [name]: e.target.value })
  const save = async e => {
    e.preventDefault()
    setBusy(true)
    const refused = await addText(f)
    setBusy(false)
    if (refused) return setError(refused)
    draft = BLANK
    onClose()
  }
  return html`<${Modal} title="Add a text" onClose=${onClose}><form class="editor tform add-text" onSubmit=${save}>
    <label>Text<textarea class="field" name="words" rows="12" ref=${af} required placeholder="Write or paste notes, an email, a page or a call" value=${f.words} onInput=${on("words")}></textarea>
      <span class="help">Markdown headings, lists and tables are understood. Two people taking turns in lines such as “Dana: hello” are read as a call.</span></label>
    <div class="cols"><label>Title<input class="field" name="title" maxlength="200" placeholder="The first line, when left empty" value=${f.title} onInput=${on("title")}/></label>
      <label>The day it is from<input class="field" type="date" name="day" value=${f.day} onInput=${on("day")}/><span class="help">Today, when left empty.</span></label></div>
    ${error && html`<p class="err" role="alert">${error}</p>`}
    <div class="row end"><button type="button" class="btn" onClick=${onClose}>Cancel</button><button class="btn primary" disabled=${busy || !f.words.trim()}>Add the text</button></div></form><//>`
}

// A button that opens the dialog for a text, for who has no file.
export function AddText() {
  const [open, setOpen] = useState(false)
  if (!can("sources.upload")) return null
  return html`<button class="btn" onClick=${() => timeView.active() ? toast(PAST, true) : setOpen(true)}>Add text</button>${open && html`<${TextDialog} onClose=${() => setOpen(false)}/>`}`
}

// What the whole team added lately, from the service (the tray only knows this browser tab).
export function RecentUploads() {
  const [res, setRes] = useState(null)
  const load = () => sourceCall("ListUploads", { limit: 8 }).then(setRes, () => {})
  useEffect(() => {
    load()
    const a = bus.on("changed", load), b = bus.on("uploads", () => {
      clearTimeout(load.t)
      load.t = setTimeout(load, 400)
    })
    return () => {
      a()
      b()
      clearTimeout(load.t)
    }
  }, [])
  if (!res || !res.items.length) return null
  return html`<div class="panel recent-uploads mb3"><header><h3 class="grow">Added by hand lately</h3><span class="small dim">newest first</span></header>
    <table class="list"><tbody>${res.items.map(u => {
      const it = { name: nameOf(u), text: u.text, size: u.size, phase: "server", id: u.id, u }
      const tone = toneOf(it)
      const read = u.doc_id && u.status === "done"
      return html`<tr key=${u.id}><td style="width:1%"><span class="tag">${fileKind(u.name)}</span></td>
        <td>${read ? html`<a class="name" href=${href("sources", u.doc_id)}>${u.title || u.name}</a>` : u.records && u.status === "done" ? html`<a class="name" href=${href("records")}>${u.name}</a>` : html`<span class="name">${it.name}</span>`}
          ${read && !u.text && u.title && u.title !== u.name && html`${" "}<span class="dim small">${u.name}</span>`}</td>
        <td class="upstate ${tone}">${line(it)}</td><td class="dim small nowrap">${named(u.by)}, ${when(u.at)}</td></tr>`
    })}</tbody></table></div>`
}
