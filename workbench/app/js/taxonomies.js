// Taxonomies: trees of subjects that documents are filed under. argus drafts a tree from the documents, files new ones as
// they arrive and says what to change. People change the tree here, and every change can be undone.
import { inWords, html, useState, useEffect, act, toast, reviewer, can, doer, useData, useBusy, useLast, useWhile, af, save, Loading, Menu, Modal, Pager, href, go, plural, when, Empty, openSource, service, ModelPick, modelOf, stepsOf } from "./ui.js"
import { PageHead, askFirst } from "./parts.js"
import { TreePicture, GrowthPicture, OverlapPicture } from "./taxonomy-pictures.js"

const call = service("argus.taxonomies.v1.TaxonomiesService")
const author = () => ({ kind: "AUTHOR_KIND_HUMAN", id: reviewer() })
const PER_PAGE = 50
const FILES = [["FORMAT_SKOS", "SKOS", "For other taxonomy tools"], ["FORMAT_CSV", "CSV", "For a spreadsheet"]]
const share = x => `${Math.round((x || 0) * 100)}%`
const mayEdit = () => can("steward")
const working = t => t.state === "STATE_DRAFTING" || t.state === "STATE_FILING"

// Runs a change and offers to take it back. `said` says what happened, when the answer has no title.
const change = (method, body, said) => act(() => call(method, { ...body, author: author() }), "").then(r => {
  if (r) toast(r.title || said, false, r.change_id && (() => act(() => call("UndoChange", { id: r.change_id, author: author() }), "Undone")))
  return r
})
const edit = (t, steps) => change("ChangeTaxonomy", { id: t.id, steps })

const exportAs = async (t, format) => {
  const f = await act(() => call("ExportTaxonomy", { id: t.id, format }), "")
  if (f) save(f.file_name, f.content, f.media_type)
}

// How far a taxonomy is, in a sentence.
function Progress({ t }) {
  if (t.state === "STATE_FAILED") return html`<p class="notice panel" role="status">The draft failed. ${inWords(t.note)}</p>`
  if (t.state === "STATE_DRAFTING") return html`<p class="notice panel" role="status">${inWords(t.note || "") || "argus is drafting the subjects from the documents."}</p>`
  const left = (t.documents || 0) - (t.filed || 0)
  return html`<p class="dim">${(t.filed || 0).toLocaleString()} of ${plural(t.documents || 0, "document")} filed${left ? `, ${left.toLocaleString()} ${left === 1 ? "fits" : "fit"} nowhere yet` : ""}.${working(t) ? " argus is still filing." : ""}${t.note ? ` A model did not do its part: ${inWords(t.note)}` : ""}</p>`
}

// ---- all taxonomies -------------------------------------------------------------------------------------------------
const STARTS = [
  ["draft", "Draft it from the documents", "argus groups the documents and names the groups. Nobody has to be asked."],
  ["empty", "Start empty", "You name the subjects, and argus files the documents under them."],
  ["file", "Bring one in from a file", "SKOS in Turtle, or CSV with the columns subject and broader."],
]
const UPKEEP = [["UPKEEP_AUTO", "Make small changes, and suggest those that touch what people did"], ["UPKEEP_ASK", "Suggest every change"], ["UPKEEP_OFF", "Only file new documents"]]

function UpkeepSelect({ value, onChange }) {
  return html`<label>When the documents change, argus should<select class="field" name="upkeep" value=${value} onChange=${e => onChange(e.target.value)}>${UPKEEP.map(([id, label]) => html`<option value=${id}>${label}</option>`)}</select></label>`
}

function Create({ onClose }) {
  const [start, setStart] = useState("draft"), [name, setName] = useState(""), [purpose, setPurpose] = useState(""), [depth, setDepth] = useState(3)
  const [upkeep, setUpkeep] = useState("UPKEEP_AUTO"), [file, setFile] = useState(null), [busy, setBusy] = useState(false)
  const pick = async e => {
    const f = e.target.files[0]
    setFile(f ? { content: await f.text(), format: /\.csv$/i.test(f.name) ? "FORMAT_CSV" : "FORMAT_SKOS" } : null)
  }
  const make = async e => {
    e.preventDefault()
    setBusy(true)
    const t = await act(() => call("CreateTaxonomy", { name: name.trim(), purpose, depth: +depth, upkeep, empty: start === "empty", ...(start === "file" ? file : {}), author: author() }), "Created")
    setBusy(false)
    if (t) go("taxonomies", t.id)
  }
  return html`<${Modal} title="New taxonomy" onClose=${onClose}><form class="editor tform" onSubmit=${make}>
    <label>Name<input class="field" name="name" ref=${af} required maxlength="200" placeholder="Reasons for contact" value=${name} onInput=${e => setName(e.target.value)}/></label>
    <fieldset class="tx-starts"><legend>How it starts</legend>${STARTS.map(([id, label, text]) => html`<label><input type="radio" name="start" value=${id} checked=${start === id} onChange=${() => setStart(id)}/><span><b>${label}</b><small class="dim">${text}</small></span></label>`)}</fieldset>
    ${start === "file" && html`<label>File<input class="field" type="file" name="file" accept=".ttl,.csv,.txt" required onChange=${pick}/></label>`}
    ${start === "draft" && html`<label>Most levels<select class="field" name="depth" value=${depth} onChange=${e => setDepth(e.target.value)}>${[1, 2, 3, 4, 5, 6].map(n => html`<option value=${n}>${n}</option>`)}</select></label>`}
    <label>What it is for<textarea class="field" name="purpose" rows="2" placeholder="Optional. A model reads this when you use one." value=${purpose} onInput=${e => setPurpose(e.target.value)}></textarea></label>
    <${UpkeepSelect} value=${upkeep} onChange=${setUpkeep}/>
    <div class="row end"><button type="button" class="btn" onClick=${onClose}>Cancel</button><button class="btn primary" disabled=${busy || !name.trim() || start === "file" && !file}>Create the taxonomy</button></div></form><//>`
}

function List() {
  const state = useData(() => call("ListTaxonomies"), [])
  const [making, setMaking] = useState(false), add = mayEdit() && html`<button class="btn primary" onClick=${() => setMaking(true)}>New taxonomy</button>`
  useWhile(state, (state.data?.taxonomies || []).some(working))
  return html`<${Loading} state=${state}>${d => {
    const list = d.taxonomies || []
    return html`<${PageHead} title="Taxonomies" lede="Trees of subjects, from broad to narrow, with the documents about each.">${list.length > 0 && add}<//>
      ${list.length ? html`<ul class="panel tx-all">${list.map(t => html`<li key=${t.id}><a class="link" href=${href("taxonomies", t.id)}>${t.name}</a><span class="dim small">${plural(t.subject_count || 0, "subject")}, ${(t.filed || 0).toLocaleString()} of ${plural(t.documents || 0, "document")} filed${t.suggestions ? `, ${plural(t.suggestions, "suggestion")}` : ""}</span></li>`)}</ul>`
        : html`<${Empty} title="No taxonomy yet">argus can draft one from your documents, and files new documents under it as they arrive.<div class="mt3">${add}</div><//>`}`
  }}<//>${making && html`<${Create} onClose=${() => setMaking(false)}/>`}`
}

// ---- the tree -------------------------------------------------------------------------------------------------------
const kidsOf = (t, id) => (t.subjects || []).filter(s => (s.parent_id || "") === id)
const pathOf = (t, id) => {
  const s = (t.subjects || []).find(x => x.id === id)
  return s ? [...pathOf(t, s.parent_id), s.label] : []
}
const belowOf = (t, id) => [id, ...kidsOf(t, id).flatMap(s => belowOf(t, s.id))]
const subjectHref = (t, id, picture) => href("taxonomies", t.id, { subject: id, picture })
const canDrag = () => mayEdit() && matchMedia("(pointer: fine)").matches

// The tree as it would be after a suggestion: what is new, what is gone and what moves are marked.
function foreseen(t, after, steps) {
  const was = new Map((t.subjects || []).map(s => [s.id, s])), now = new Set((after.subjects || []).map(s => s.id))
  const learns = label => steps.find(x => x.add?.label === label)?.add.learn_from?.length
  const list = (after.subjects || []).map(s => {
    const old = was.get(s.id)
    if (!old) return { ...s, mark: "new", documents_below: learns(s.label) || 0 }
    if ((old.parent_id || "") !== (s.parent_id || "")) return { ...s, mark: "moved" }
    return old.label !== s.label ? { ...s, mark: "renamed", was: old.label } : s
  })
  return { ...t, subjects: [...list, ...(t.subjects || []).filter(s => !now.has(s.id)).map(s => ({ ...s, mark: "gone" }))] }
}

// What can be dropped on a subject: another subject, which goes under it, or a document, which is filed there.
const dragged = { it: null }
const lift = (it, e) => {
  dragged.it = it
  e.dataTransfer.effectAllowed = "move"
  e.dataTransfer.setData("text/plain", it.name)
}
function useDrop(t, to) {
  const [over, setOver] = useState(false)
  const fits = () => {
    const it = dragged.it
    return it && (it.doc ? !!to && it.from !== to : it.id !== to && (t.subjects.find(s => s.id === it.id)?.parent_id || "") !== to && !belowOf(t, it.id).includes(to))
  }
  const drop = e => {
    e.preventDefault()
    setOver(false)
    const it = dragged.it
    dragged.it = null
    if (it.doc) change("PlaceDocument", { taxonomy_id: t.id, document_id: it.doc, subject_id: to, from_subject_id: it.from }, `Filed under ${pathOf(t, to).at(-1)}`)
    else edit(t, [{ move: { id: it.id, parent_id: to } }])
  }
  const enter = e => {
    if (!fits()) return
    e.preventDefault()
    setOver(true)
  }
  return [over, canDrag() ? { onDragOver: enter, onDragLeave: () => setOver(false), onDrop: e => fits() && drop(e) } : {}]
}

const MARKS = { new: "New", gone: "Goes", moved: "Moves here" }

function Node({ t, s, view }) {
  const kids = kidsOf(t, s.id).filter(view.fits), open = view.open(s.id), [over, drop] = useDrop(t, s.id), drag = canDrag() && !s.mark
  return html`<li><div class=${`tx-node ${s.mark || ""} ${over ? "over" : ""}`} ...${drop}>${kids.length ? html`<button type="button" class="tx-fold" aria-expanded=${open} aria-label=${`Subjects under ${s.label}`} onClick=${() => view.fold(s.id)}>${open ? "▾" : "▸"}</button>` : html`<i></i>`}
      <a href=${subjectHref(t, s.id, view.picture)} aria-current=${view.chosen === s.id ? "true" : null} draggable=${!!drag} onDragStart=${e => lift({ id: s.id, name: s.label }, e)}><span>${s.label}${s.was && html` <s class="dim">${s.was}</s>`}${MARKS[s.mark] && html` <span class="tag">${MARKS[s.mark]}</span>`}</span><span class="num dim">${(s.documents_below || 0).toLocaleString()}</span></a></div>
      ${kids.length > 0 && open && html`<ul>${kids.map(k => html`<${Node} key=${k.id} t=${t} s=${k} view=${view}/>`)}</ul>`}</li>`
}

// The place to drop a subject on that goes to the top.
function Top({ t }) {
  const [over, drop] = useDrop(t, "")
  return html`<p class=${`small dim tx-top ${over ? "over" : ""}`} ...${drop}>Drag a subject to move it. Drop it here for the top.</p>`
}

function Tree({ t, chosen, picture, after, onAdd }) {
  const [folded, setFolded] = useState(new Set()), [text, setText] = useState(""), left = (t.documents || 0) - (t.filed || 0)
  const shown = after || t, want = text.trim().toLowerCase()
  const fold = id => setFolded(was => {
    const now = new Set(was)
    if (!now.delete(id)) now.add(id)
    return now
  })
  const has = s => [s.label, ...(s.other_names || [])].some(x => x.toLowerCase().includes(want))
  const fits = s => !want || has(s) || kidsOf(shown, s.id).some(fits)
  const view = { chosen, picture, fold, fits, open: id => !!want || !folded.has(id) }, top = kidsOf(shown, "").filter(fits)
  return html`<nav class="panel tx-tree" aria-label="Subjects">
    ${t.subjects?.length > 0 && html`<input class="field" type="search" aria-label="Find a subject" placeholder="Find a subject" value=${text} onInput=${e => setText(e.target.value)}/>`}
    <ul>${top.map(s => html`<${Node} key=${s.id} t=${shown} s=${s} view=${view}/>`)}</ul>
    ${!t.subjects?.length && t.state !== "STATE_DRAFTING" && html`<p class="dim">No subject yet.</p>`}${want && !top.length && html`<p class="dim">No subject has this name.</p>`}
    ${left > 0 && html`<div class="tx-node tx-left"><i></i><a href=${subjectHref(t, "none", picture)} aria-current=${chosen === "none" ? "true" : null}><span>Fits nowhere yet</span><span class="num dim">${left.toLocaleString()}</span></a></div>`}
    ${canDrag() && t.subjects?.length > 1 && !after && html`<${Top} t=${t}/>`}
    ${mayEdit() && html`<button type="button" class="btn sm" onClick=${onAdd}>Add a subject</button>`}</nav>`
}

// ---- forms ----------------------------------------------------------------------------------------------------------
const Places = ({ t, not = [], top }) => html`${top && html`<option value="">${top}</option>`}${(t.subjects || []).filter(s => !not.includes(s.id)).map(s => html`<option value=${s.id}>${pathOf(t, s.id).join(" › ")}</option>`)}`

// Adds a subject, or changes one that is there: its name, what belongs there, its other names and where it is.
function SubjectForm({ t, s, under = "", onClose }) {
  const [label, setLabel] = useState(s?.label || ""), [definition, setDefinition] = useState(s?.definition || "")
  const [others, setOthers] = useState((s?.other_names || []).join(", ")), [parent_id, setParent] = useState(s ? s.parent_id || "" : under)
  const [was] = useState(s), [busy, run] = useBusy()   // the subject as it was when somebody began to change it
  const submit = async () => {
    const other_names = others.split(",").map(x => x.trim()).filter(Boolean), steps = []
    if (!s) steps.push({ add: { label, definition, other_names, parent_id } })
    else {
      const now = { ...label !== was.label && { label }, ...definition !== (was.definition || "") && { definition }, ...others !== (was.other_names || []).join(", ") && { other_names, set_other_names: true } }
      if (parent_id !== (was.parent_id || "")) steps.push({ move: { id: s.id, parent_id } })
      if (Object.keys(now).length) steps.push({ edit: { id: s.id, ...now } })
    }
    if (!steps.length || await edit(t, steps)) onClose()
  }
  return html`<${Modal} title=${s ? `Change ${s.label}` : "Add a subject"} onClose=${onClose}><form class="editor tform" onSubmit=${e => {
    e.preventDefault()
    run(submit)
  }}>
    <label>Name<input class="field" name="label" ref=${af} required maxlength="200" value=${label} onInput=${e => setLabel(e.target.value)}/></label>
    <label>Under<select class="field" name="parent" value=${parent_id} onChange=${e => setParent(e.target.value)}><${Places} t=${t} not=${s ? belowOf(t, s.id) : []} top="Nothing, it is at the top"/></select></label>
    <label>What belongs there<textarea class="field" name="definition" rows="2" value=${definition} onInput=${e => setDefinition(e.target.value)}></textarea></label>
    <label>Other names<input class="field" name="others" value=${others} onInput=${e => setOthers(e.target.value)}/><span class="help">With commas between them. Until a subject has a few documents, argus finds them by these words.</span></label>
    <div class="row end"><button type="button" class="btn" onClick=${onClose}>Cancel</button><button class="btn primary" disabled=${busy || !label.trim()}>${s ? "Save the subject" : "Add the subject"}</button></div></form><//>`
}

// Asks for a subject, to merge into or to put a document under.
function PickForm({ t, title, text, yes, not, onPick, onClose }) {
  const [id, setID] = useState(""), [busy, run] = useBusy()
  const submit = e => {
    e.preventDefault()
    run(async () => await onPick(id) && onClose())
  }
  return html`<${Modal} title=${title} onClose=${onClose}><form class="editor tform" onSubmit=${submit}><p>${text}</p>
    <label>Subject<select class="field" name="subject" required value=${id} onChange=${e => setID(e.target.value)}><${Places} t=${t} not=${not} top="Choose one"/></select></label>
    <div class="row end"><button type="button" class="btn" onClick=${onClose}>Cancel</button><button class="btn primary" disabled=${busy || !id}>${yes}</button></div></form><//>`
}

function SettingsForm({ t, onClose }) {
  const [name, setName] = useState(t.name), [purpose, setPurpose] = useState(t.purpose || ""), [depth, setDepth] = useState(t.depth), [upkeep, setUpkeep] = useState(t.upkeep), [in_graph, setGraph] = useState(!!t.in_graph)
  const [was] = useState(t), [busy, run] = useBusy()
  const submit = e => {
    e.preventDefault()
    const now = { ...name !== was.name && { name }, ...purpose !== (was.purpose || "") && { purpose }, ...+depth !== was.depth && { depth: +depth }, ...upkeep !== was.upkeep && { upkeep }, ...in_graph !== !!was.in_graph && { in_graph } }
    if (!Object.keys(now).length) return onClose()
    run(async () => await act(() => call("UpdateTaxonomy", { id: t.id, ...now, author: author() }), "Saved") && onClose())
  }
  return html`<${Modal} title="Settings of the taxonomy" onClose=${onClose}><form class="editor tform" onSubmit=${submit}>
    <label>Name<input class="field" name="name" ref=${af} required maxlength="200" value=${name} onInput=${e => setName(e.target.value)}/></label>
    <label>What it is for<textarea class="field" name="purpose" rows="2" value=${purpose} onInput=${e => setPurpose(e.target.value)}></textarea></label>
    <${UpkeepSelect} value=${upkeep} onChange=${setUpkeep}/>
    <label>Most levels that argus makes<select class="field" name="depth" value=${depth} onChange=${e => setDepth(e.target.value)}>${[1, 2, 3, 4, 5, 6].map(n => html`<option value=${n}>${n}</option>`)}</select></label>
    <label class="check"><input type="checkbox" name="graph" checked=${in_graph} onChange=${e => setGraph(e.target.checked)}/><span>Show the subjects in the graph<small class="dim">Each becomes an entity of the class Subject, which Ask and the graph know. Its documents are the evidence.</small></span></label>
    <div class="row end"><button type="button" class="btn" onClick=${onClose}>Cancel</button><button class="btn primary" disabled=${busy || !name.trim()}>Save the settings</button></div></form><//>`
}

// The words that a subject is found by, with a bar for how much each says. A wrong one can be taken away.
function Words({ t, s }) {
  const set = list => edit(t, [{ edit: { id: s.id, without_words: list, set_without_words: true } }]), gone = s.without_words || []
  return html`${s.words?.length > 0 && html`<div><p class="small dim">Words that tell it apart</p><ul class="tx-words">${s.words.map(w => html`<li key=${w.text}><span>${w.text}</span><i style=${`width: ${Math.round((w.weight || 0) * 100)}%`}></i>
      ${mayEdit() && html`<button type="button" class="btn quiet sm" aria-label=${`Take away the word ${w.text}`} onClick=${() => set([...gone, w.text])}>×</button>`}</li>`)}</ul></div>`}
    ${gone.length > 0 && html`<p class="small dim">Taken away: ${gone.join(", ")} ${mayEdit() && html`<button type="button" class="link" onClick=${() => set([])}>Put them back</button>`}</p>`}`
}

// ---- one subject ----------------------------------------------------------------------------------------------------
const WHO = { BY_MODEL: "Filed by a model", BY_PERSON: "Filed by a person" }

function Documents({ t, s, d, offset, picture }) {
  const [moving, setMoving] = useState(null)
  const place = (doc, body, said) => change("PlaceDocument", { taxonomy_id: t.id, document_id: doc.id, ...body }, said)
  const put = to => place(moving.doc, { subject_id: to, from_subject_id: moving.from }, `Filed under ${pathOf(t, to).at(-1)}`)
  return html`<ul class="tx-docs">${(d.documents || []).map(x => html`<li key=${x.id} draggable=${!!canDrag()} onDragStart=${e => lift({ doc: x.id, from: s?.id, name: x.title || "Untitled" }, e)}><button type="button" class="tx-doc" onClick=${() => openSource(x.id, x.end ? [x.start || 0, x.end] : undefined)}><b>${x.title || "Untitled"}</b>${x.quote && html`<span class="small dim">“${x.quote}”</span>`}${WHO[x.by] && html`<span class="tag">${WHO[x.by]}</span>`}</button>
      ${mayEdit() && html`<${Menu} button=${(open, toggle) => html`<button class="btn quiet sm" aria-haspopup="menu" aria-expanded=${open} aria-label=${`Refile ${x.title || "this document"}`} onClick=${toggle}>Refile</button>`}>
        ${s && html`<button role="menuitem" onClick=${() => setMoving({ doc: x, from: s.id })}><b>Move it to another subject</b><small>It stays there, also when it changes.</small></button>`}
        <button role="menuitem" onClick=${() => setMoving({ doc: x })}><b>${s ? "Put it under one more" : "Put it under a subject"}</b><small>${s ? "It stays here too." : "It stays there, also when it changes."}</small></button>
        ${s && html`<button role="menuitem" onClick=${() => place(x, { subject_id: s.id, out: true }, `Kept out of ${s.label}`)}><b>It does not belong here</b><small>argus keeps it out of ${s.label}.</small></button>`}
        ${s && x.by === "BY_PERSON" && html`<button role="menuitem" onClick=${() => place(x, { subject_id: s.id, clear: true }, "argus decides again")}><b>Let argus decide</b><small>Takes back what a person said.</small></button>`}<//>`}</li>`)}</ul>
    ${d.total > PER_PAGE && html`<${Pager} total=${d.total} offset=${offset} limit=${PER_PAGE} noun="document" onChange=${o => go("taxonomies", t.id, { subject: s?.id || "none", picture, offset: o || "" })}/>`}
    ${moving && html`<${PickForm} t=${t} title=${moving.from ? "Move it to another subject" : "Put it under a subject"} not=${s ? [s.id] : []} text=${moving.doc.title || "This document"} yes="File it there" onPick=${put} onClose=${() => setMoving(null)}/>`}`
}

function SubjectTools({ t, s, look }) {
  const [form, setForm] = useState(""), done = () => setForm("")
  return html`<div class="row"><button class="btn sm" onClick=${() => setForm("edit")}>Rename or move</button>
    <${Menu} button=${(open, toggle) => html`<button class="btn sm" aria-haspopup="menu" aria-expanded=${open} onClick=${toggle}>More</button>`}>
      <button role="menuitem" onClick=${() => setForm("add")}><b>Add a subject under it</b></button>
      <button role="menuitem" onClick=${() => setForm("merge")}><b>Merge it into another one</b><small>Its documents and names go there.</small></button>
      <button role="menuitem" onClick=${() => look({ kind: "KIND_COUNTS", subject_id: s.id }, "Its documents do not fall into groups")}><b>Split it</b><small>argus looks for groups in its documents.</small></button>
      <button role="menuitem" onClick=${() => edit(t, [{ remove: { id: s.id } }]).then(r => r && go("taxonomies", t.id))}><b>Remove it</b><small>What is under it moves up.</small></button><//>
    ${form === "edit" && html`<${SubjectForm} t=${t} s=${s} onClose=${done}/>`}${form === "add" && html`<${SubjectForm} t=${t} under=${s.id} onClose=${done}/>`}
    ${form === "merge" && html`<${PickForm} t=${t} title=${`Merge ${s.label}`} text="Its documents and names go to the subject you choose." yes="Merge the subjects" not=${[s.id]} onClose=${done}
      onPick=${into => edit(t, [{ merge: { ids: [s.id], into } }]).then(r => r && (go("taxonomies", t.id, { subject: into }), r))}/>`}</div>`
}

function Subject({ t, id, offset, look, picture }) {
  const none = id === "none", s = (t.subjects || []).find(x => x.id === id)
  const state = useData(() => call("GetSubject", { taxonomy_id: t.id, subject_id: none ? "" : id, limit: PER_PAGE, offset, below: true }), [t.id, id, offset, t.filed])
  if (!none && !s) return html`<section class="panel body"><${Empty} inside title="This subject is gone">It was merged, removed or undone.<//></section>`
  const up = none ? [] : pathOf(t, id).slice(0, -1)
  return html`<section class="panel body tx-one" aria-label=${none ? "Fits nowhere yet" : s.label}>
    <div class="tx-head"><div>${up.length > 0 && html`<p class="small dim">${up.join(" › ")}</p>`}<h2>${none ? "Fits nowhere yet" : s.label}</h2></div>${s && mayEdit() && html`<${SubjectTools} t=${t} s=${s} look=${look}/>`}</div>
    ${none ? html`<p class="dim">When enough of these are alike, argus suggests a subject for them.</p>` : html`${s.definition && html`<p>${s.definition}</p>`}
      ${s.other_names?.length > 0 && html`<p class="small dim">Also called ${s.other_names.join(", ")}</p>`}
      <${Words} t=${t} s=${s}/>
      ${s.entity_id && html`<p class="small"><a class="link" href=${href("entities", s.entity_id)}>Show it in the graph</a></p>`}`}
    <${Loading} state=${state}>${d => d.total ? html`<${Documents} t=${t} s=${s} d=${d} offset=${offset} picture=${picture}/>` : html`<${Empty} inside title="No documents yet">New documents about it are filed here as they arrive.<//>`}<//></section>`
}

// ---- suggestions ----------------------------------------------------------------------------------------------------
// A step in words. Subjects are known by their ids, and one that the same change adds by "new:" and its name.
function stepText(t, x) {
  const at = id => (id || "").startsWith("new:") ? id.slice(4) : pathOf(t, id).join(" › ") || "a subject that is gone"
  if (x.add) return `Add ${x.add.parent_id ? `${at(x.add.parent_id)} › ` : ""}${x.add.label}${x.add.learn_from?.length ? ` for ${plural(x.add.learn_from.length, "document")}` : ""}`
  if (x.move) return `Move ${at(x.move.id)} ${x.move.parent_id ? `under ${at(x.move.parent_id)}` : "to the top"}`
  if (x.merge) return `Merge ${x.merge.ids.map(at).join(", ")} into ${at(x.merge.into)}`
  if (x.remove) return `Remove ${at(x.remove.id)}`
  const e = x.edit || {}, said = [e.label && `call it ${e.label}`, e.definition && `say what belongs there: ${e.definition}`, e.other_names?.length && `other names: ${e.other_names.join(", ")}`, e.without_words?.length && `without the words ${e.without_words.join(", ")}`].filter(Boolean)
  return `${at(e.id)}: ${said.join(", ")}`
}

function Suggestion({ t, x, after, onShow }) {
  const on = after?.of === x.id
  const decide = accept => change("DecideSuggestion", { id: x.id, accept }, accept ? "Accepted" : "Turned down. It will not be suggested again.").then(() => onShow(null))
  return html`<li><b>${x.title}</b>${x.reason && html`<p class="small dim">${x.reason}</p>`}
    <ul class="small tx-steps">${(x.steps || []).map(s => html`<li>${stepText(t, s)}</li>`)}</ul>${x.by_model && html`<span class="tag">Suggested by a model</span>`}
    ${mayEdit() && html`<button type="button" class="link small" aria-pressed=${on} aria-label=${`${on ? "Hide" : "Show"} in the tree: ${x.title}`} onClick=${() => onShow(on ? null : x)}>${on ? "Hide it in the tree" : "Show it in the tree"}</button>`}
    ${mayEdit() && html`<div class="row"><button class="btn sm" aria-label=${`Accept: ${x.title}`} onClick=${() => decide(true)}>Accept</button><button class="btn sm" aria-label=${`Turn down: ${x.title}`} onClick=${() => decide(false)}>Turn down</button></div>`}</li>`
}

function AskModel({ look, busy }) {
  const [request, setRequest] = useState("")
  const send = async e => {
    e.preventDefault()
    if (await look({ kind: "KIND_REQUEST", request: request.trim() }, "The model found no change that does this")) setRequest("")
  }
  return html`<form class="tx-ask" onSubmit=${send}><label>Ask for a change<textarea class="field" name="request" rows="2" placeholder="Split Delivery by carrier" value=${request} onInput=${e => setRequest(e.target.value)}></textarea></label>
    <div class="row"><button class="btn sm" disabled=${busy || !request.trim()}>Ask the model</button><button type="button" class="btn sm" disabled=${busy} onClick=${() => look({ kind: "KIND_CHECK" }, "The model has nothing to change")}>Check the tree</button>
      <button type="button" class="btn sm" disabled=${busy} onClick=${() => look({ kind: "KIND_NAMES" }, "The model has no better names")}>Find better names</button></div>
    <${ModelPick} steps=${stepsOf("AskForChanges")}/>
    <p class="small dim">You see its suggestions first. Nothing changes until you accept one.</p></form>`
}

function Suggestions({ t, look, busy, model, why, after, onShow }) {
  const state = useData(() => call("ListSuggestions", { taxonomy_id: t.id }), [t.id, t.suggestions])
  return html`<section class="panel body tx-side" aria-label="Suggested changes"><h2>Suggested changes</h2>
    <${Loading} state=${state}>${d => d.suggestions?.length ? html`<ul class="tx-suggested">${d.suggestions.map(x => html`<${Suggestion} key=${x.id} t=${t} x=${x} after=${after} onShow=${onShow}/>`)}</ul>` : html`<p class="dim">Nothing to decide.</p>`}<//>
    ${mayEdit() && html`<button class="btn sm" disabled=${busy} onClick=${() => look({ kind: "KIND_COUNTS" }, "The documents call for no change")}>Look for changes now</button>
      ${model ? html`<${AskModel} look=${look} busy=${busy}/>` : html`<p class="small faint">With a language model you can also ask for changes in your own words. ${why}</p>`}`}</section>`
}

function History({ t }) {
  const state = useData(() => call("ListChanges", { taxonomy_id: t.id }), [t.id])
  const undo = x => act(() => call("UndoChange", { id: x.id, author: author() }), "Undone")
  return html`<${Loading} state=${state}>${d => html`<ul class="tx-done">${(d.changes || []).map(x => html`<li key=${x.id}><div><b>${x.title}</b><p class="small dim">${doer(x.author?.id, x.author?.kind === "AUTHOR_KIND_HUMAN" ? "human" : "agent")} ${when(x.created_at)}. ${x.reason || ""}${x.undone_by ? ` Undone by ${x.undone_by}.` : ""}</p></div>
    ${mayEdit() && !x.undone_by && html`<button class="btn sm" aria-label=${`Undo: ${x.title}`} onClick=${() => undo(x)}>Undo</button>`}</li>`)}</ul>`}<//>`
}

// ---- pictures -------------------------------------------------------------------------------------------------------
const PICTURES = [["", "The whole tree", TreePicture], ["growth", "Over time", GrowthPicture], ["overlap", "Overlap", OverlapPicture]]

function Pictures({ t, chosen, picture }) {
  const [, title, Picture] = PICTURES.find(p => p[0] === picture) || PICTURES[0]
  return html`<section class="panel body tx-pictures" aria-label="Pictures"><div class="tx-head"><h2>${title}</h2>
    <div class="seg" role="group" aria-label="Which picture">${PICTURES.map(([id, label]) => html`<button type="button" aria-pressed=${(picture || "") === id} onClick=${() => go("taxonomies", t.id, { subject: chosen, picture: id })}>${label}</button>`)}</div></div>
    <${Picture} t=${t} chosen=${chosen} to=${id => subjectHref(t, id, picture)}/></section>`
}

// ---- one taxonomy ---------------------------------------------------------------------------------------------------
const MEASURES = [["filed", "Filed", "The documents that have a subject"], ["in_many", "In several", "The filed documents under more than one subject at the top"], ["repeats", "Repeated names", "The subjects whose name only repeats the one above. Lower is better"],
  ["single_child", "Lonely", "The subjects that have just one subject under them. Lower is better"], ["largest", "Largest", "The filed documents in the largest subject at the top"]]
const Measures = ({ m = {} }) => html`<dl class="tx-measures">${MEASURES.map(([key, name, text]) => html`<div><dt>${name}</dt><dd class="num">${share(m[key])}</dd><p class="small dim">${text}</p></div>`)}</dl>`

function Tools({ t, onSettings }) {
  const remove = async () => {
    const sure = await askFirst(`Delete ${t.name}?`, "The tree goes, with what people decided about its documents. The documents stay. This cannot be undone.", "Delete the taxonomy")
    if (sure && await act(() => call("DeleteTaxonomy", { id: t.id, author: author() }), "Deleted")) go("taxonomies")
  }
  return html`<${Menu} button=${(open, toggle) => html`<button class="btn" aria-haspopup="menu" aria-expanded=${open} onClick=${toggle}>Export</button>`}>${FILES.map(([id, label, text]) => html`<button role="menuitem" onClick=${() => exportAs(t, id)}><b>${label}</b><small>${text}</small></button>`)}<//>
    ${mayEdit() && html`<button class="btn" onClick=${remove}>Delete</button><button class="btn" onClick=${onSettings}>Settings</button>`}`
}

function One({ id, query }) {
  const state = useData(() => call("GetTaxonomy", { id }), [id]), models = useData(() => call("ListTaxonomies"), [])
  const [form, setForm] = useState(""), [busy, setBusy] = useState(false), [after, setAfter] = useState(null), t = state.data
  useWhile(state, !!t && working(t))
  const look = async (body, none) => {
    setBusy(true)
    const was = new Set(((await call("ListSuggestions", { taxonomy_id: id }).catch(() => ({}))).suggestions || []).map(x => x.id))
    const got = await act(() => call("AskForChanges", { taxonomy_id: id, ...body }), "")
    setBusy(false)
    if (!got) return false
    const fresh = (got.suggestions || []).filter(x => !was.has(x.id)).length
    toast(`${fresh ? plural(fresh, "new suggestion") : none}${modelOf(got) ? `. Asked ${modelOf(got)}.` : ""}`)
    return true
  }
  const last = useLast(), shape = JSON.stringify((t?.subjects || []).map(s => [s.id, s.parent_id, s.label]))
  const show = x => {
    if (x) return last(act(() => call("ChangeTaxonomy", { id, steps: x.steps, preview: true }), ""), got => setAfter(got ? { ...foreseen(t, got.taxonomy, x.steps), of: x.id } : null))
    last()
    setAfter(null)
  }
  useEffect(() => show(null), [shape])   // what a suggestion would do to a tree that is another one by now
  if (state.error?.code === "not_found") return html`<${PageHead} title="This taxonomy is gone" back=${[["Taxonomies", href("taxonomies")]]}/><${Empty} title="Somebody deleted it">The documents that were filed under it are still there.<//>`
  const chosen = query.subject || t?.subjects?.[0]?.id || "", picture = query.picture
  return html`<${Loading} state=${state}>${t => html`<div class="stack loose">
    <${PageHead} title=${t.name} lede=${t.purpose} back=${[["Taxonomies", href("taxonomies")]]} meta=${html`<${Progress} t=${t}/>`}><${Tools} t=${t} onSettings=${() => setForm("settings")}/><//>
    ${t.subjects?.length > 0 && html`<${Pictures} t=${t} chosen=${chosen} picture=${picture}/>`}
    <div class="tx-cols"><${Tree} t=${t} chosen=${chosen} picture=${picture} after=${after} onAdd=${() => setForm("add")}/>
      ${chosen ? html`<${Subject} key=${chosen} t=${t} id=${chosen} offset=${+query.offset || 0} look=${look} picture=${picture}/>` : html`<section class="panel body"><${Empty} inside title="Nothing to show yet">${t.state === "STATE_DRAFTING" ? "The subjects show up here once they are drafted." : "Add a subject, and argus files the documents under it."}<//></section>`}
      <${Suggestions} t=${t} look=${look} busy=${busy} after=${after} onShow=${show} model=${models.data?.model} why=${models.data?.why_no_model || ""}/></div>
    <details class="more"><summary>What was changed</summary><${History} t=${t}/></details>
    <details class="more"><summary>How good the tree is</summary><${Measures} m=${t.measures}/></details>
    ${form === "settings" && html`<${SettingsForm} t=${t} onClose=${() => setForm("")}/>`}${form === "add" && html`<${SubjectForm} t=${t} onClose=${() => setForm("")}/>`}</div>`}<//>`
}

export const TaxonomiesView = ({ id, query }) => id ? html`<${One} key=${id} id=${id} query=${query}/>` : html`<${List}/>`
