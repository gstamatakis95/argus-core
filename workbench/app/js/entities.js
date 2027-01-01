// Entities: the list with filters and bulk fixes, and the page for one entity.
import { ThemesOf } from "./themes.js"
import { named, doer, html, useState, useEffect, act, useData, Loading, Pager, StatusFilter, StatusPicker, Lock, EntityPicker, ClassSelect, Modal, Editable, Aliases, href, go, plural, when, af, Empty, can, knowledgeCall } from "./ui.js"
import { PageHead, KeysButton, Pane, useCursor, useKeys } from "./parts.js"
import { FactBody, BulkBar, AddFact } from "./facts.js"
import { EntityTimeline } from "./temporal.js"
import { Marks, SavedViews, ExportMenu, Discussion, AssignControl } from "./team.js"
import { SummaryPanel, AgentActions } from "./knowledge.js"
import { WatchButton, EntityAlerts } from "./alerts.js"
import { GuideButton } from "./guidance.js"

function MergeDialog({ rows, onClose, onDone }) {
  const [keep, setKeep] = useState(rows.slice().sort((a, b) => b.facts - a.facts)[0].id)
  const save = async () => {
    const k = rows.find(r => r.id === keep)
    const r = await act(() => knowledgeCall("MergeEntities", { target: keep, sources: rows.filter(r => r.id !== keep).map(r => r.id) }),
      `Merged ${plural(rows.length - 1, "entity", "entities")} into “${k.name}”`)
    if (r) onDone(keep)
  }
  return html`<${Modal} title="Merge these into one entity" onClose=${onClose}>
    <p>They are the same real-world thing. Choose the name to keep. The others become its aliases, and their facts and mentions move over.</p>
    <div class="stack g1">${rows.map(r => html`<label class="row"><input type="radio" name="keep" checked=${keep === r.id} onChange=${() => setKeep(r.id)}/><b>${r.name}</b>
      <span class="dim small">${r.class}${r.facts != null ? ", " + plural(r.facts, "fact") : ""}</span></label>`)}</div>
    <p class="help">From now on the agents file every one of these names under the entity you keep.</p>
    <div class="row"><button class="btn primary" onClick=${save}>Merge</button><button class="btn quiet" onClick=${onClose}>Cancel</button></div><//>`
}

function RetypeDialog({ ids, graph, onClose, onDone }) {
  const [cls, setCls] = useState("")
  const save = async () => {
    const r = await act(() => knowledgeCall("RetypeEntities", { ids, class_id: cls }), `Changed the class of ${plural(ids.length, "entity", "entities")}`)
    if (r) onDone()
  }
  return html`<${Modal} title=${`Change the class of ${plural(ids.length, "entity", "entities")}`} onClose=${onClose}>
    <${ClassSelect} classes=${graph.classes} value=${cls} onChange=${setCls} any="Choose a class"/>
    <p class="help">Facts that no longer fit the new class are flagged for a look, not deleted.</p>
    <div class="row"><button class="btn primary" disabled=${!cls} onClick=${save}>Change class</button><button class="btn quiet" onClick=${onClose}>Cancel</button></div><//>`
}

function AddEntity({ graph, classId, onClose }) {
  const [name, setName] = useState(""), [cls, setCls] = useState(classId || "")
  const save = async () => {
    const r = await act(() => knowledgeCall("AddEntity", { name, class_id: cls }), `Added “${name}”`)
    if (r) {
      onClose()
      go("entities", r.id)
    }
  }
  return html`<${Modal} title="Add an entity" onClose=${onClose}>
    <div class="editor m0"><label>Name<input class="field" ref=${af} value=${name} onInput=${e => setName(e.target.value)}/></label>
      <label>Class<${ClassSelect} classes=${graph.classes} value=${cls} onChange=${setCls} any="Choose a class"/></label></div>
    <div class="row"><button class="btn primary" disabled=${!name.trim() || !cls} onClick=${save}>Add entity</button><button class="btn quiet" onClick=${onClose}>Cancel</button></div><//>`
}

// Things that are only told apart by a number, such as incident-123, are one row per class until somebody opens them.
const Folded = ({ list, set }) => html`<div class="folded">${list.map(f => html`<button key=${f.class_id} onClick=${() => set({ class_id: f.class_id })}>
  <b>${f.class}</b><span class="dim">${f.n.toLocaleString()} with a number or a code for a name</span><span class="link">Open the list</span></button>`)}</div>`

// What the numbered things of a class have most in common.
const Common = ({ list }) => html`<div class="toolbar common"><span class="help">What they share most</span>
  ${list.map(l => html`<a class="chip" key=${l.property + l.id} href=${href("entities", l.id)}>${l.property} <b>${l.name}</b><span class="dim num">${l.n}</span></a>`)}</div>`

// The picked entity beside the list: what is on record about it, without leaving the list.
function InShort({ e }) {
  const state = useData(() => knowledgeCall("GetEntity", { id: e.id }), [e.id]), d = state.data && state.data.id === e.id ? state.data : null
  const live = d ? d.facts.filter(f => f.state === "committed" || f.state === "pending") : []
  return html`<div><h2><a href=${href("entities", e.id)}>${e.name}</a></h2>
    <p class="dim"><a class="link" href=${href("ontology", e.class_id)}>${e.class}</a>${e.aliases.length ? `, also called ${e.aliases.slice(0, 5).join(", ")}` : ""}</p>
    ${e.about && html`<p class="mt1">${e.about}</p>`}
    <div class="row mt2"><a class="btn sm" href=${href("entities", e.id)}>Open</a><a class="btn sm quiet" href=${href("graph", null, { focus: e.id })}>Show in graph</a><a class="btn sm quiet" href=${href("facts", null, { entity_id: e.id })}>Its facts</a></div>
    <h3>On record</h3>
    ${d ? live.length ? html`<dl class="record">${live.slice(0, 24).map(f => {
      const out = f.subject && f.subject.id === e.id, other = out ? f.object : f.subject
      return html`<dt>${f.property.label}${out ? "" : " of"}</dt><dd>${other ? html`<a href=${href("entities", other.id)}>${other.name}</a>` : String(f.value ?? "")}</dd>`
    })}</dl>${live.length > 24 && html`<p class="help mt1">and ${live.length - 24} more</p>`}` : html`<p class="help">No facts yet.</p>` : html`<p class="help">Loading</p>`}
    ${d && d.missing.length > 0 && html`<h3>Not known yet</h3><p class="dim">${d.missing.map(m => m.label).join(", ")}</p>`}
    ${d && d.documents.length > 0 && html`<h3>Mentioned in ${plural(d.documents.length, "source")}</h3>${d.documents.slice(0, 6).map(x => html`<a class="row line" href=${href("sources", x.id, { entity: e.id })}><span class="grow">${x.title}</span><span class="dim small num">${x.mentions}×</span></a>`)}`}</div>`
}

export function EntitiesView({ query, graph }) {
  const q = { q: "", review: "", class_id: "", sort: "name", offset: 0, ...query }
  const set = patch => go("entities", null, { ...q, offset: 0, ...patch })
  const limit = 50
  const state = useData(() => knowledgeCall("ListEntities", { q: q.q, review: q.review, class_id: q.class_id, sort: q.sort, offset: +q.offset, limit, fold: true }), [JSON.stringify(q)])
  const [sel, setSel] = useState(new Map())
  const [dialog, setDialog] = useState(null)
  const [text, setText] = useState(q.q)
  useEffect(() => setText(q.q), [q.q])
  useEffect(() => setSel(new Map()), [q.q, q.review, q.class_id])
  const toggle = e => setSel(s => {
    const n = new Map(s)
    n.has(e.id) ? n.delete(e.id) : n.set(e.id, e)
    return n
  })
  const rows = state.data ? state.data.items : [], chosen = graph.classes.find(c => c.id === q.class_id && c.status === "accepted")
  const list = useCursor(rows.length, "entity")
  useKeys([...list.keys, [["o", "Enter"], "Open the entity", () => rows[list.cur] && go("entities", rows[list.cur].id)]])
  const folded = (state.data && !+q.offset && state.data.folded) || [], common = (state.data && state.data.common) || []
  const th = (key, label, cls = "") => html`<th class=${cls}><button aria-sort=${q.sort === key ? "ascending" : null} onClick=${() => set({ sort: key })}>${label}</button></th>`
  const pager = state.data && html`<${Pager} total=${state.data.total} offset=${+q.offset} limit=${limit} noun="entity" nouns="entities" onChange=${o => go("entities", null, { ...q, offset: o })}/>`
  return html`<div>
    <${PageHead} title="Entities" lede="The people, accounts, products and other things the agents found. Merge duplicates, fix a class or a name, and mark what you have checked.">
      <${GuideButton} parts=${["entities", "summaries"]}/><${SavedViews} view="entities" query=${q}/><${ExportMenu} what="entities" params=${{ ...q, offset: null }}/>${can("sources.upload") && html`<button class="btn" onClick=${() => setDialog("add")}>Add entity</button>`}<//>
    <div class="toolbar">
      <form onSubmit=${e => {
        e.preventDefault()
        set({ q: text })
      }}><input class="field" style="width:14.375rem" placeholder="Filter by name or alias" value=${text} onInput=${e => setText(e.target.value)} onBlur=${() => text !== q.q && set({ q: text })}/></form>
      <${ClassSelect} classes=${graph.classes} value=${q.class_id} onChange=${v => set({ class_id: v })}/>
      <${StatusFilter} value=${q.review} counts=${state.data ? state.data.facets.review : {}} onChange=${v => set({ review: v })}/>
      ${chosen && can("steward") && html`<a class="link small" href=${href("split", chosen.id)}>Split “${chosen.label}”</a>
        <a class="link small" href=${href("merge", null, { source: chosen.id })}>Merge “${chosen.label}”</a>`}
      <span class="grow"></span><${KeysButton}/></div>
    ${common.length > 0 && html`<${Common} list=${common}/>`}
    ${folded.length > 0 && html`<${Folded} list=${folded} set=${set}/>`}
    <${Loading} state=${state}>${d => d.items.length ? html`<div class="beside"><div class="slim"><div class="panel"><table class="list">
      <thead><tr><th class="check"><input type="checkbox" disabled=${state.old} aria-label="Select all on this page" checked=${rows.length && rows.every(e => sel.has(e.id))}
        onChange=${ev => setSel(ev.target.checked ? new Map(rows.map(e => [e.id, e])) : new Map())}/></th>
        ${th("name", "Name")}${th("class", "Class")}<th>Also called</th>${th("facts", "Facts", "r")}${th("documents", "Sources", "r")}<th>Status</th></tr></thead>
      <tbody>${d.items.map((e, i) => html`<tr key=${e.id} ref=${list.ref(i)} aria-current=${i === list.cur ? "true" : null} onClick=${ev => !ev.target.closest("a, input") && list.pick(i)} class="${sel.has(e.id) ? "sel" : ""} ${i === list.cur ? "cur" : ""} ${e.status === "rejected" ? "gone" : ""}">
        <td class="check"><input type="checkbox" disabled=${state.old} aria-label="Select ${e.name}" checked=${sel.has(e.id)} onChange=${() => toggle(e)}/></td>
        <td><a class="name" href=${href("entities", e.id)}>${e.name}</a> <${Lock} on=${e.locked}/> <${Marks} kind="entity" id=${e.id} label=${e.name}/>${e.status === "waiting" && html` <span class="tag why" title="Not on the fixed list of its class. Accept it to put it there.">not on the list</span>`}
          ${e.about && html`<div class="dim small">${e.about}</div>`}</td>
        <td><a class="tag class" href=${href("ontology", e.class_id)}>${e.class}</a></td>
        <td class="dim">${e.aliases.slice(0, 3).join(", ")}${e.aliases.length > 3 ? ` and ${e.aliases.length - 3} more` : ""}</td>
        <td class="r num">${e.facts}</td><td class="r num">${e.documents}</td>
        <td><${StatusPicker} kind="entity" id=${e.id} status=${e.review}/></td></tr>`)}</tbody></table></div>
      ${pager}</div>
      <${Pane} label="The picked entity" ...${list.pane}>${rows[list.cur] && html`<${InShort} e=${rows[list.cur]}/>`}<//></div>`
      : html`<div class="panel">${folded.length ? html`<${Empty} title="Every entity here has a number or a code for a name" inside>Open a class above to see them.<//>` : html`<${Empty} title="No entities match these filters" inside>Clear a filter, or add the entity yourself.<//>`}</div>${pager}`}<//>
    <${BulkBar} kind="entity" ids=${[...sel.keys()]} clear=${() => setSel(new Map())}>
      <button class="btn" onClick=${() => setDialog("retype")}>Change class</button>
      <button class="btn" disabled=${sel.size < 2} title=${sel.size < 2 ? "Select two or more to merge" : ""} onClick=${() => setDialog("merge")}>Merge</button><//>
    ${dialog === "merge" && html`<${MergeDialog} rows=${[...sel.values()]} onClose=${() => setDialog(null)} onDone=${() => {
      setDialog(null)
      setSel(new Map())
    }}/>`}
    ${dialog === "retype" && html`<${RetypeDialog} ids=${[...sel.keys()]} graph=${graph} onClose=${() => setDialog(null)} onDone=${() => {
      setDialog(null)
      setSel(new Map())
    }}/>`}
    ${dialog === "add" && html`<${AddEntity} graph=${graph} classId=${q.class_id} onClose=${() => setDialog(null)}/>`}
  </div>`
}

// The entity in the middle, what it is linked to around it.
function Ego({ e }) {
  const links = []
  const seen = new Set()
  for (const f of e.facts) {
    if (!f.object || !f.subject || (f.state !== "committed" && f.state !== "pending")) continue
    const out = f.subject.id === e.id, other = out ? f.object : f.subject
    if (other.id === e.id || seen.has(other.id + f.property.id)) continue
    seen.add(other.id + f.property.id)
    links.push({ other, label: f.property.label, out, unsaid: f.assertion_status !== "asserted" })
  }
  const show = links.slice(0, 10)
  if (!show.length) return null
  const W = 340, H = 290, cx = W / 2, cy = H / 2, rx = 84, ry = 108
  return html`<svg class="ego" viewBox="0 0 ${W} ${H}" role="img" aria-label="Entities linked to ${e.name}">
    ${show.map((l, i) => {
      const a = -Math.PI / 2 + (i / show.length) * Math.PI * 2, x = cx + Math.cos(a) * rx, y = cy + Math.sin(a) * ry
      const anchor = Math.abs(Math.cos(a)) < 0.3 ? "middle" : Math.cos(a) > 0 ? "start" : "end"
      return html`<g><line x1=${cx} y1=${cy} x2=${x} y2=${y} stroke-dasharray=${l.unsaid ? "3 3" : null}/>
        <text class="lbl" x=${cx + (x - cx) * 0.6} y=${cy + (y - cy) * 0.6 + 3} text-anchor="middle">${l.label.length > 14 ? l.label.slice(0, 13) + "…" : l.label}</text>
        <a href=${href("entities", l.other.id)}><circle cx=${x} cy=${y} r="4" fill="var(--sheet)" stroke="var(--ink)" stroke-width="1.3"/>
          <text x=${x + (anchor === "start" ? 8 : anchor === "end" ? -8 : 0)} y=${y + (anchor === "middle" ? (Math.sin(a) > 0 ? 17 : -9) : 4)} text-anchor=${anchor}>${l.other.name.length > 13 ? l.other.name.slice(0, 12) + "…" : l.other.name}</text></a></g>`
    })}
    <circle cx=${cx} cy=${cy} r="7" fill="var(--ink)"/>
  </svg>`
}

export function EntityView({ id, graph }) {
  const state = useData(() => knowledgeCall("GetEntity", { id }), [id])
  const [dialog, setDialog] = useState(null)
  const [mergeWith, setMergeWith] = useState(null)
  const [showGone, setShowGone] = useState(false)
  return html`<${Loading} state=${state}>${e => {
    if (e.id !== id) {
      go("entities", e.id)
      return null
    }   // followed a merge redirect
    const send = body => knowledgeCall("EditEntity", { id: e.id, ...body })
    const patch = (body, done) => act(() => send(body), done)
    // The names on screen can be older than the last change, so each change starts from those the service has.
    const names = (change, done) => act(async () => send({ aliases: change((await knowledgeCall("GetEntity", { id: e.id })).aliases) }), done)
    const live = e.facts.filter(f => f.state === "committed" || f.state === "pending"), gone = e.facts.length - live.length
    const groups = new Map()
    for (const f of showGone ? e.facts : live) {
      const out = f.subject && f.subject.id === e.id
      const key = f.property.id + (out ? ">" : "<")
      if (!groups.has(key)) groups.set(key, { label: f.property.label, out, id: f.property.id, facts: [] })
      groups.get(key).facts.push(f)
    }
    const line = new Set(e.class_path.map(c => c.id))
    const props = graph.properties.filter(p => line.has(p.domain))
    return html`<div>
      <${PageHead} back=${[["Entities", href("entities")], ...e.class_path.map(c => [c.label, href("ontology", c.id)])]} title=${html`<${Editable} value=${e.name} may=${can("curate")} onSave=${v => patch({ name: v }, `Renamed to “${v}”. The old name still resolves here.`)}/> <${Lock} on=${e.locked}/>`} meta=${html`<div class="row mt2"><${StatusPicker} kind="entity" id=${e.id} status=${e.review}/>
            <${ClassSelect} classes=${graph.classes} value=${e.class_id} any=${null} may=${can("curate")} onChange=${v => act(() => knowledgeCall("RetypeEntities", { ids: [e.id], class_id: v }), "Changed the class")}/>
            <span class="faint small">${e.origin === "agent" ? "Found by the agents" : "Added by a person"}${e.reviewed_by ? `, last reviewed by ${named(e.reviewed_by)} ${when(e.reviewed_at)}` : ""}</span></div>
          <div class="mt2"><${Aliases} list=${e.aliases} may=${can("curate")} onAdd=${a => names(all => [...all, a], `“${a}” now resolves to this entity`)} onRemove=${a => names(all => all.filter(x => x !== a), `Removed “${a}”`)}/></div>`}>
      <${WatchButton} kind="entity" id=${e.id} label=${e.name}/>
        <a class="btn" href=${href("graph", null, { focus: e.id })}>Show in graph</a>
        ${can("sources.upload") && html`<button class="btn" onClick=${() => setDialog("fact")}>Add fact</button>`}
        ${can("curate") && html`<button class="btn" onClick=${() => setDialog("merge")}>Merge with another</button>`}<//>
      ${e.status === "waiting" && html`<p class="panel notice">This is not on the fixed list of its class, so its facts do not count yet. Accept it to put it on the list, or merge it with the one that it is another name for.</p>`}
      ${e.status === "rejected" && html`<p class="panel notice">This entity was rejected. It is kept for the record and left out of exports. Change its status to bring it back.</p>`}
      <${EntityAlerts} entityId=${e.id}/>
      <${SummaryPanel} entityId=${e.id}/>
      <${EntityTimeline} entityId=${e.id}/>
      <div class="two">
        <div>
          ${groups.size === 0 && html`<${Empty} title="No facts yet" inside>Nothing has been extracted about this entity. Add a fact, or wait for the next run.<//>`}
          ${[...groups.values()].sort((a, b) => b.out - a.out || a.label.localeCompare(b.label)).map(g => html`<div class="group">
            <h3><a href=${href("ontology", g.id)}>${g.label}</a><small>${g.out ? "" : "pointing here"}</small></h3>
            <div>${g.facts.map(f => html`<${FactBody} key=${f.id} f=${f} properties=${graph.properties}/>`)}</div></div>`)}
          ${gone > 0 && html`<p class="mt3"><button class="link" onClick=${() => setShowGone(!showGone)}>${showGone ? "Hide" : "Show"} ${plural(gone, "replaced or rejected fact")}</button></p>`}
        </div>
        <div class="side">
          <section><h3>Assigned to</h3><${AssignControl} kind="entity" id=${e.id}/></section>
          <section><h3>Discussion</h3><${Discussion} kind="entity" id=${e.id} key=${e.id}/></section>
          <section><${Ego} e=${e}/></section>
          ${e.missing.length > 0 && html`<section aria-label="Not known yet"><h3>Not known yet</h3><p class="help">Most others of its class have these.</p>
            ${e.missing.map(m => html`<div class="row line" key=${m.id}><a class="name grow" href=${href("ontology", m.id)}>${m.label}</a><span class="dim small num">${m.have} of ${m.of}</span>
              ${can("sources.upload") && html`<button class="btn sm" onClick=${() => setDialog(m.id)}>Add</button>`}</div>`)}</section>`}
          ${e.possible_duplicates.length > 0 && html`<section><h3>Could be the same as</h3>
            ${e.possible_duplicates.map(d => html`<div class="row line"><a class="name grow" href=${href("entities", d.id)}>${d.name}</a><span class="dim small">${d.class}</span>
              ${can("curate") && html`<button class="btn sm" onClick=${() => setMergeWith(d)}>Merge</button>
              <button class="btn sm quiet" onClick=${() => act(() => knowledgeCall("KeepEntitiesApart", { a: e.id, b: d.id }), "Noted. The agents will keep these two apart.")}>Different</button>`}</div>`)}</section>`}
          <section><h3>Mentioned in ${plural(e.documents.length, "source")}</h3>
            ${e.documents.slice(0, 12).map(d => html`<a class="row line" href=${href("sources", d.id, { entity: e.id })}>
              <span class="grow name">${d.title}</span><span class="dim small num">${d.mentions}×</span></a>`)}
            ${e.documents.length > 12 && html`<p class="help mt1">and ${e.documents.length - 12} more</p>`}</section>
          <${ThemesOf} entityId=${e.id}/>
          <section><h3>Automations</h3><a class="link" href=${href("automations", null, { tab: "why", entity: e.id })}>Which rules started for this, and why not the others</a></section>
          <${AgentActions} entityId=${e.id}/>
          ${e.merged_from.length > 0 && html`<section><h3>Merged in</h3><p class="dim">${e.merged_from.map(m => m.name).join(", ")}</p></section>`}
          <section><h3>History</h3><div class="feed">${e.history.slice(0, 12).map(h => html`<div><time>${when(h.at)}</time><span><span class=${h.author_kind === "human" ? "human-dot" : "agent-dot"}></span>${h.text} <span class="faint">by ${doer(h.author, h.author_kind)}</span></span></div>`)}</div></section>
        </div>
      </div>
      ${dialog === "fact" && html`<${AddFact} subject=${e} properties=${props} onClose=${() => setDialog(null)}/>`}
      ${e.missing.some(m => m.id === dialog) && html`<${AddFact} subject=${e} properties=${graph.properties.filter(p => p.id === dialog)} onClose=${() => setDialog(null)}/>`}
      ${dialog === "merge" && html`<${Modal} title=${`Merge “${e.name}” with another entity`} onClose=${() => setDialog(null)}>
        <p>Find the entity that is the same real-world thing.</p><${EntityPicker} autofocus onPick=${o => {
          if (o.id !== e.id) {
            setDialog(null)
            setMergeWith(o)
          }
        }}/>
        <div class="row"><button class="btn quiet" onClick=${() => setDialog(null)}>Cancel</button></div><//>`}
      ${mergeWith && html`<${MergeDialog} rows=${[{ id: e.id, name: e.name, class: e.class, facts: live.length }, { ...mergeWith, facts: mergeWith.facts }]} onClose=${() => setMergeWith(null)}
        onDone=${keep => {
          setMergeWith(null)
          go("entities", keep)
        }}/>`}
    </div>` }}<//>`
}
