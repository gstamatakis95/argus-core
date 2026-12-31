// Live documents: a person says in plain words what a document is about, argus writes it from the facts and passages
// with its sources, and writes it again when they change. The clock in the top bar holds here too: a document reads as
// it was known at that moment, and can be written for another day in the world.
import { inWords, cost, html, useState, useEffect, useRef, act, reviewer, useData, af, Loading, Menu, Modal, Quote, href, go, plural, when, timeView, Empty, factHref, service, ModelPick } from "./ui.js"
import { PageHead, askFirst } from "./parts.js"
import { GuideButton } from "./guidance.js"
import { Person } from "./team.js"

const call = service("argus.livedocs.v1.LiveDocsService")
const author = () => ({ kind: "AUTHOR_KIND_HUMAN", id: reviewer() })
const busy = d => ["STATUS_WAITING", "STATUS_WRITING"].includes(d.state?.status)
const WRITER = { rules: "by rules, without a model", model: "by a model", person: "by a person", mixed: "by more than one writer" }
const day = iso => new Date(iso.length === 10 ? iso + "T12:00:00" : iso).toLocaleDateString([], { day: "numeric", month: "long", year: "numeric" })
const FIRST_SOURCES = 6

// How current a document is, in words and a mark.
function State({ d }) {
  const s = d.state || {}
  const [kind, text] = s.status === "STATUS_WRITING" ? ["busy", "Being written"]
    : !s.written_at && busy(d) ? ["busy", "Being written"]
      : s.status === "STATUS_FAILED" ? ["bad", "Could not be written"]
        : s.stale ? ["old", "Out of date"] : s.written_at ? ["good", "Up to date"] : ["busy", "Not written yet"]
  return html`<span class="ld-state ${kind}">${text}</span>`
}

// ---- describing a document ------------------------------------------------------------------------------------------
const BLANK = { name: "", prompt: "", sections: [], refresh: "REFRESH_MODE_ON_CHANGE", min_minutes: "", budget_usd: "", as_of: "", rules_only: false, include: {} }
const KINDS = [["facts", "Facts"], ["passages", "Source passages"], ["summaries", "Summaries of things"], ["inferred", "What follows by logic"], ["pending", "Facts held for review"]]
const toForm = d => ({ ...BLANK, ...d, sections: (d.sections || []).map(s => ({ ...s })), min_minutes: d.min_minutes || "", budget_usd: d.budget_usd || "", include: d.include || {} })
const fromForm = f => ({ ...f, min_minutes: +f.min_minutes || 0, budget_usd: +f.budget_usd || 0, include: Object.keys(f.include).length ? f.include : undefined })

function Sections({ list, set }) {
  const put = (i, k, v) => set(list.map((s, j) => j === i ? { ...s, [k]: v } : s))
  const move = (i, by) => {
    const next = [...list]
    next.splice(i + by, 0, ...next.splice(i, 1))
    set(next)
  }
  return html`<div class="stack">
    ${list.map((s, i) => html`<fieldset class="ld-part" key=${s.id || i}><legend class="small dim">Section ${i + 1}</legend>
      <div class="row"><input class="field grow" name="title" aria-label=${`Title of section ${i + 1}`} required maxlength="200" placeholder="Title" value=${s.title || ""} onInput=${e => put(i, "title", e.target.value)}/>
        <button type="button" class="btn quiet sm" disabled=${!i} aria-label=${`Move section ${i + 1} up`} onClick=${() => move(i, -1)}>Up</button>
        <button type="button" class="btn quiet sm" disabled=${i === list.length - 1} aria-label=${`Move section ${i + 1} down`} onClick=${() => move(i, 1)}>Down</button>
        <button type="button" class="btn quiet sm" aria-label=${`Remove section ${i + 1}`} onClick=${() => set(list.filter((_, j) => j !== i))}>Remove</button></div>
      <textarea class="field" name="section-prompt" rows="2" maxlength="900" aria-label=${`What belongs in section ${i + 1}`} placeholder="What belongs in this section" value=${s.prompt || ""} onInput=${e => put(i, "prompt", e.target.value)}></textarea></fieldset>`)}
    <div><button type="button" class="btn sm" disabled=${list.length >= 12} onClick=${() => set([...list, { title: "", prompt: "" }])}>Add a section</button></div></div>`
}

function More({ f, set }) {
  const on = k => e => set({ ...f, [k]: e.target.type === "checkbox" ? e.target.checked : e.target.value })
  const include = (k, v) => {
    const next = { ...f.include }
    if (v == null || v === "" || v === false && k === "reviewed_only") delete next[k]
    else next[k] = v
    set({ ...f, include: next })
  }
  return html`<details><summary>When it is written, and from what</summary><div class="stack ld-more">
    <label>When its sources change<select class="field" name="refresh" value=${f.refresh} onChange=${on("refresh")}><option value="REFRESH_MODE_ON_CHANGE">Write the sections it touches again</option><option value="REFRESH_MODE_MANUAL">Only mark it as out of date</option></select></label>
    <div class="cols"><label>Most dollars for one refresh<input class="field" type="number" name="budget" min="0" max="20" step="0.01" placeholder="0.25" value=${f.budget_usd} onInput=${on("budget_usd")}/></label>
      <label>Least minutes between two refreshes<input class="field" type="number" name="wait" min="0" max="10080" placeholder="30 with a model, 0 without" value=${f.min_minutes} onInput=${on("min_minutes")}/></label></div>
    <label>The day it is about<input class="field" type="date" name="as_of" value=${f.as_of} onInput=${on("as_of")}/><span class="help">Leave it empty for a document about today.</span></label>
    <fieldset class="ld-kinds"><legend>It may rest on</legend>${KINDS.map(([k, label]) => html`<label class="tick"><input type="checkbox" name=${k} checked=${f.include[k] !== false} onChange=${e => include(k, e.target.checked ? null : false)}/> ${label}</label>`)}
      <label class="tick"><input type="checkbox" name="reviewed_only" checked=${!!f.include.reviewed_only} onChange=${e => include("reviewed_only", e.target.checked)}/> Only facts a person reviewed</label></fieldset>
    <label class="tick"><input type="checkbox" name="rules_only" checked=${f.rules_only} onChange=${on("rules_only")}/> Never ask a model for this document</label>
    ${!f.rules_only && html`<${ModelPick} steps=${["document"]} label="Model that writes it" value=${f.models?.steps?.document} onChange=${m => set({ ...f, models: m && { steps: { document: m } } })}/>`}</div></details>`
}

function Describe({ id, start }) {
  const [f, set] = useState(toForm(start || {})), [shown, setShown] = useState(null), [working, setWorking] = useState("")
  const on = k => e => set({ ...f, [k]: e.target.value })
  const run = async (what, fn) => {
    setWorking(what)
    try { return await fn() } finally { setWorking("") }
  }
  const save = e => {
    e.preventDefault()
    run("save", async () => {
      const d = await act(() => call("PutDocument", { id, definition: fromForm(f), author: author() }), id ? "Saved. What asks for something else is written again." : "Saved. argus writes it now.")
      if (d) go("live", d.id)
    })
  }
  const preview = () => run("preview", async () => {
    const text = await act(() => call("PreviewDocument", { definition: fromForm(f) }))
    if (text) setShown(text)
  })
  return html`<div class="ld-describe"><form class="panel" onSubmit=${save}><div class="body stack editor tform">
      <label>Name<input class="field" name="name" ref=${af} required maxlength="200" placeholder="Acme Corp, account brief" value=${f.name} onInput=${on("name")}/></label>
      <label>What is it about?<textarea class="field" name="prompt" rows="4" required maxlength="900" placeholder="What we know about Acme Corp: the plan they are on, who decides, and what went wrong this year." value=${f.prompt} onInput=${on("prompt")}></textarea>
        <span class="help">Plain words are enough. Name the people, companies and things it should cover.</span></label>
      <div class="stack"><h3>Sections</h3>${!f.sections.length && html`<p class="small dim">Without sections it is one text. With sections, a change rewrites only the ones it touches.</p>`}
        <${Sections} list=${f.sections} set=${sections => set({ ...f, sections })}/></div>
      <${More} f=${f} set=${set}/>
      <div class="row"><button type="button" class="btn" disabled=${!!working || !f.name || !f.prompt} onClick=${preview}>${working === "preview" ? "Writing" : "Preview"}</button><${GuideButton} parts=${["documents", "about"]}/><span class="grow"></span>
        <a class="btn" href=${href("live", id)}>Cancel</a><button class="btn primary" disabled=${!!working}>Save</button></div></div></form>
    <section aria-live="polite">${shown ? html`<p class="small dim">A preview. Nothing of it is kept${shown.spend_usd ? `, and it cost ${cost(shown.spend_usd)}` : ""}.</p><${Body} text=${shown}/>`
      : html`<${Empty} title=${working === "preview" ? "Writing a preview" : "Preview it before you save"} inside>${working === "preview" ? "With a model this takes up to a minute." : "It is written from what is on record now, and nothing is kept."}<//>`}</section></div>`
}

// ---- reading --------------------------------------------------------------------------------------------------------
const KIND = { passage: "source text", summary: "summary of facts", inferred: "follows by logic", fact: "" }
function Sources({ list, hot, setHot }) {
  const [all, setAll] = useState(false)
  const shown = all || hot > FIRST_SOURCES ? list : list.slice(0, FIRST_SOURCES)
  return html`<ol class="ld-sources" aria-label="Sources">${shown.map(s => {
    const q = (s.quotes || [])[0], to = s.kind === "fact" ? factHref(s.id) : s.kind === "summary" ? href("entities", s.id) : null
    return html`<li class=${hot === s.n ? "hot" : ""} data-n=${s.n} onMouseEnter=${() => setHot(s.n)} onMouseLeave=${() => setHot(null)}><span class="n">${s.n}</span><div>
      ${to ? html`<a class="name" href=${to}>${s.text}</a>` : html`<span>${s.text}</span>`}
      <span class="small faint">${[KIND[s.kind], s.valid_from && `since ${day(s.valid_from)}`, s.valid_to && `until ${day(s.valid_to)}`].filter(Boolean).join(", ")}</span>
      ${q && html`<${Quote} ev=${{ quote: q.quote, doc_id: q.doc_id, doc_title: q.doc_title, start: q.start || 0, end: q.end || 0 }} factId=${s.kind === "fact" ? s.id : null}/>`}</div></li>` })}
    ${shown.length < list.length && html`<li class="more"><button class="link small" onClick=${() => setAll(true)}>Show all ${list.length} sources</button></li>`}</ol>`
}

function Said({ s, hot, setHot }) {
  const how = (s.kind || "").replace("STATEMENT_KIND_", "").toLowerCase()
  return html`<span class="ld-said ${how}" title=${how === "concluded" ? "Worked out from the sources, none of them says it" : null}>${s.text.replace(/^- /, "")}${(s.citations || []).map(n => html`<button class="ld-cite ${hot === n ? "hot" : ""}" aria-label=${`Source ${n}`} onMouseEnter=${() => setHot(n)} onMouseLeave=${() => setHot(null)} onFocus=${() => setHot(n)} onBlur=${() => setHot(null)}>${n}</button>`)}</span> `
}

// A section as paragraphs and lists: statements that begin with a dash are items.
function Words({ x, hot, setHot }) {
  if (x.erased) return html`<p class="dim">The words of this section were erased, because a source it quoted was deleted for good.</p>`
  if (x.own_words) return html`<div class="ld-own">${x.own_words}</div>`
  const blocks = []
  for (const s of x.statements || []) {
    const item = s.text.startsWith("- "), last = blocks[blocks.length - 1]
    if (last && last.item === item) last.list.push(s)
    else blocks.push({ item, list: [s] })
  }
  return blocks.map(b => b.item ? html`<ul>${b.list.map(s => html`<li><${Said} s=${s} hot=${hot} setHot=${setHot}/></li>`)}</ul>`
    : html`<p>${b.list.map(s => html`<${Said} s=${s} hot=${hot} setHot=${setHot}/>`)}</p>`)
}

function Section({ x, reasons, tools }) {
  const [hot, setHot] = useState(null)
  return html`<section class="ld-section" data-id=${x.id}><div class="ld-text">
      <div class="ld-title">${x.title && html`<h2>${x.title}</h2>`}${reasons.length > 0 && html`<span class="ld-state old">Out of date</span>`}<span class="grow"></span>${tools}</div>
      <${Words} x=${x} hot=${hot} setHot=${setHot}/>
      ${x.note && html`<p class="small dim">${inWords(x.note)}</p>`}${x.model && html`<p class="small faint">Written by ${x.model}</p>`}
      ${x.own_words && html`<p class="small dim">Worded by <${Person} name=${x.by?.id || "somebody"}/> ${when(x.written_at)}. argus does not overwrite it.</p>`}</div>
    ${(x.sources || []).length > 0 && html`<${Sources} list=${x.sources} hot=${hot} setHot=${setHot}/>`}</section>`
}

function Body({ text, reasons = [], tools }) {
  return html`<article class="ld-body">${(text.sections || []).map(x => html`<${Section} key=${x.id} x=${x} reasons=${reasons.filter(r => r.section_id === x.id)} tools=${tools && tools(x)}/>`)}</article>`
}

function OwnWords({ d, x, onClose }) {
  const [words, setWords] = useState(x.own_words || (x.statements || []).map(s => s.text).join("\n"))
  const save = async e => {
    e.preventDefault()
    if (await act(() => call("EditSection", { id: d.id, section_id: x.id, own_words: words, author: author() }), "Saved. This section is yours now.")) onClose()
  }
  return html`<${Modal} title=${x.title ? `Word “${x.title}” yourself` : "Word it yourself"} onClose=${onClose}><form class="editor tform" onSubmit=${save}>
    <label>Your text<textarea class="field" name="words" rows="10" ref=${af} required maxlength="20000" value=${words} onInput=${e => setWords(e.target.value)}></textarea>
      <span class="help">argus never overwrites your words. When a source of this section changes, it is marked as out of date.</span></label>
    <div class="row"><span class="grow"></span><button type="button" class="btn" onClick=${onClose}>Cancel</button><button class="btn primary">Save my words</button></div></form><//>`
}

const CHANGE = { new: "New", changed: "Changed", gone: "Gone" }
function Reasons({ d }) {
  const list = d.state?.reasons || []
  if (!list.length) return null
  const name = id => (d.definition.sections || []).find(s => s.id === id)?.title
  return html`<details class="ld-why"><summary>${list.length >= 20 ? "At least " : ""}${plural(list.length, "source")} changed since it was written</summary><ul>${list.map(r => html`<li><b>${CHANGE[r.change] || r.change}</b> ${r.text || "a source"}${name(r.section_id) ? html` <span class="faint small">for ${name(r.section_id)}</span>` : ""}</li>`)}</ul></details>`
}

function Versions({ d, at }) {
  const state = useData(() => call("ListVersions", { id: d.id }), [d.id, d.state?.written_at])
  const list = state.data?.versions || []
  if (list.length < 2) return null
  return html`<${Menu} cls="ld-versions" button=${(open, toggle) => html`<button class="btn" aria-haspopup="menu" aria-expanded=${open} onClick=${toggle}>${plural(list.length, "version")}</button>`}>
    ${list.map((v, i) => html`<a role="menuitem" href=${href("live", d.id, i ? { at: v.at } : {})} aria-current=${(i ? v.at : undefined) === at ? "true" : null}><b>${i ? when(v.at) : `Now, since ${when(v.at)}`}</b>
      <small>${v.reason[0].toUpperCase() + v.reason.slice(1)}${i < list.length - 1 && v.changed?.filter(Boolean).length ? `. Differs in ${v.changed.filter(Boolean).join(", ")}` : ""}</small></a>`)}<//>`
}

// A document about today, asked for while the clock shows another day.
function OtherDay({ d, view }) {
  const [text, setText] = useState(null), [working, setWorking] = useState(false)
  const write = async () => {
    setWorking(true)
    const x = await act(() => call("PreviewDocument", { id: d.id, as_of: view.valid_at, known_at: view.tx_at || "" }))
    setWorking(false)
    if (x) setText(x)
  }
  if (text) return html`<div class="stack"><p class="small dim">Written for ${day(view.valid_at)} and not kept.</p><${Body} text=${text}/></div>`
  return html`<${Empty} title=${`This document is about ${d.definition.as_of ? day(d.definition.as_of) : "today"}`}>argus can write it as it would read about ${day(view.valid_at)}. Nothing of that is kept.
    <div class="mt3"><button class="btn primary" disabled=${working} onClick=${write}>${working ? "Writing" : `Write it for ${day(view.valid_at)}`}</button></div><//>`
}

function Reader({ id, at }) {
  const view = timeView.get(), then = at || view.tx_at || ""
  const gone = useRef(false)   // a deleted document is not read again
  const state = useData(() => gone.current ? new Promise(() => {}) : call("GetDocument", { id, known_at: then }), [id, then, view.valid_at])
  const [own, setOwn] = useState(null), wait = useRef(1500), d = state.data
  useEffect(() => {
    if (!d || then || !busy(d)) {
      wait.current = 1500
      return
    }
    if (state.loading) return
    const t = setTimeout(state.reload, wait.current)
    wait.current = Math.min(wait.current * 1.5, 30000)
    return () => clearTimeout(t)
  }, [d, state.loading])
  const refresh = section_id => act(() => call("RefreshDocument", { id, section_id, author: author() }), "argus writes it again now")
  const remove = async () => {
    if (!await askFirst("Delete this document?", "Its text goes with it, and all its versions.", "Delete the document")) return
    gone.current = true
    if (await act(() => call("DeleteDocument", { id, author: author() }), "Deleted")) go("live")
    else gone.current = false
  }
  const tools = x => then ? null : html`<${Menu} button=${(open, toggle) => html`<button class="btn quiet sm" aria-haspopup="menu" aria-expanded=${open} aria-label=${`Change ${x.title || "the text"}`} onClick=${toggle}>Change</button>`}>
      <button role="menuitem" onClick=${() => setOwn(x)}><b>${x.own_words ? "Change your words" : "Word it yourself"}</b><small>argus never overwrites your words.</small></button>
      ${x.own_words ? html`<button role="menuitem" onClick=${() => act(() => call("EditSection", { id, section_id: x.id, own_words: "", author: author() }), "argus writes this section again")}><b>Give it back to argus</b><small>Your words go, and argus writes the section.</small></button>`
        : html`<button role="menuitem" onClick=${() => refresh(x.id)}><b>Write it again</b><small>From what is on record now.</small></button>`}<//>`
  return html`<${Loading} state=${state}>${d => html`<div class="stack ld-reader">
    <${PageHead} title=${d.definition.name} back=${BACK} lede=${d.definition.prompt}><${Versions} d=${d} at=${at}/>${then ? html`<a class="btn primary" href=${href("live", id)} onClick=${() => view.tx_at && timeView.set({ ...view, tx_at: "" })}>Back to now</a>`
        : html`<a class="btn" href=${href("live", id, { edit: 1 })}>Describe it differently</a><button class="btn" onClick=${remove}>Delete</button><button class="btn primary" disabled=${d.state?.status === "STATUS_WRITING"} onClick=${() => refresh("")}>Refresh now</button>`}<//>
    <div class="ld-strip">${then ? html`<span>As it was known ${when(d.known_at || then)}</span>` : html`<${State} d=${d}/>${d.state?.written_at && html`<span class="dim">Written ${when(d.state.written_at)} ${WRITER[d.state.writer] || ""}${d.state.spend_usd ? `. The last refresh cost $${d.state.spend_usd.toFixed(3)}` : ""}</span>`}
        ${busy(d) && d.text && html`<span class="dim">It is written again soon</span>`}<${Reasons} d=${d}/>`}
      ${d.state?.note && html`<p class="small dim">${inWords(d.state.note)}</p>`}</div>
    ${view.valid_at ? html`<${OtherDay} key=${view.valid_at + then} d=${d} view=${view}/>` : d.text ? html`<${Body} text=${d.text} reasons=${d.state?.reasons || []} tools=${tools}/>`
      : html`<${Empty} title=${then ? "It was not written yet" : "argus writes it now"}>${then ? "Choose a later moment." : "The text shows up here as soon as it is there."}<//>`}
    ${own && html`<${OwnWords} d=${d} x=${own} onClose=${() => setOwn(null)}/>`}</div>`}<//>`
}

const BACK = [["Live documents", href("live")]]

// ---- the list -------------------------------------------------------------------------------------------------------
function Templates() {
  const state = useData(() => call("ListTemplates"), [])
  return html`<div class="ld-templates">${(state.data?.templates || []).map(t => html`<a class="panel" href=${href("live", "new", { template: t.id })}><b>${t.definition.name}</b><span class="small dim">${t.about}</span></a>`)}
    <a class="panel" href=${href("live", "new")}><b>Your own</b><span class="small dim">Say in your own words what it is about.</span></a></div>`
}

function List() {
  const state = useData(() => call("ListDocuments"), [])
  const going = (state.data?.documents || []).some(d => busy(d) && !d.state.written_at)
  useEffect(() => {
    if (!going || state.loading) return
    const t = setTimeout(state.reload, 3000)
    return () => clearTimeout(t)
  }, [going, state.loading])
  return html`<${PageHead} title="Live documents" lede="Say what a document is about. argus writes it from what is on record, with its sources, and keeps it current.">
      <div class="row"><${GuideButton} parts=${["documents", "about"]}/>${(state.data?.documents || []).length > 0 && html`<a class="btn primary" href=${href("live", "new")}>New document</a>`}</div><//>
    <${Loading} state=${state}>${({ documents = [] }) => documents.length ? html`<ul class="panel ld-list">${documents.map(d => html`<li key=${d.id}><a href=${href("live", d.id)}><div><b>${d.definition.name}</b><span class="small dim">${d.definition.prompt}</span></div>
          <${State} d=${d}/><span class="small faint">${d.state?.written_at ? `Written ${when(d.state.written_at)}` : ""}</span></a></li>`)}</ul>`
      : html`<div class="stack"><h2>Start with one of these</h2><${Templates}/></div>`}<//>`
}

function New({ template }) {
  const state = useData(() => call("ListTemplates"), [])
  return html`<${PageHead} title="New live document" back=${BACK}/>
    <${Loading} state=${state}>${({ templates = [] }) => html`<div class="stack">
      <div class="row small"><span class="dim">Start from</span>${templates.map(t => html`<a class="link" aria-current=${t.id === template ? "true" : null} href=${href("live", "new", { template: t.id })}>${t.definition.name}</a>`)}</div>
      <${Describe} key=${template || "own"} start=${templates.find(t => t.id === template)?.definition}/></div>`}<//>`
}

function Change({ id }) {
  const state = useData(() => call("GetDocument", { id }), [id])
  return html`<${Loading} state=${state}>${d => html`<${PageHead} title="Describe it differently" back=${[...BACK, [d.definition.name, href("live", id)]]}/>
    <${Describe} id=${id} start=${d.definition}/>`}<//>`
}

export function LiveDocsView({ id, query }) {
  if (id === "new") return html`<div class="live"><${New} template=${query.template}/></div>`
  if (id && query.edit) return html`<div class="live"><${Change} id=${id}/></div>`
  return html`<div class="live">${id ? html`<${Reader} key=${id} id=${id} at=${query.at}/>` : html`<${List}/>`}</div>`
}
