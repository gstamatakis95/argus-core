// Merging classes and properties: the pairs that may be one, two of them side by side with what the merge would do, and
// the merges made so far, each with an undo. Everything is previewed first, and nothing is saved until Merge is pressed.
import { named, opInWords, html, useState, useEffect, useRef, useOutside, useBusy, act, amounts, undoneBy, fitNote, useData, Loading, Status, Lock, href, go, plural, when, toast, timeView, Empty, Skeleton, namespace, ontologyCall, reviewCall, spaceCall, teamCall } from "./ui.js"
import { PageHead, askFirst } from "./parts.js"
import { can } from "./team.js"

export const mergeLink = (source, target) => href("merge", null, { source, target })

// Says that two classes or properties are different, so that nobody is asked about them again.
const keepApart = (a, b) => act(() => ontologyCall("KeepApart", { a: a.id, b: b.id }),
  `Noted. “${a.label}” and “${b.label}” stay apart. Prompts and guidance has the rule if you change your mind.`)

// Takes back a merge or a split that is one change of the ontology.
export const revert = (m, force) => act(async () => {
  const r = await ontologyCall("RevertChange", { id: m.changeset_id, force })
  if (r.reverted) return r
  if (await askFirst("Undo it with what came after?", `${plural(r.conflicts.length, "later change")} built on this one. The later changes to the same classes and properties are undone with it.`, "Undo them all")) return revert(m, true)
  throw new Error("Nothing was undone.")
}, r => r && r.version ? m.back || `Undone. “${m.label}” is back${moved(r.migration)}.` : null)
const moved = x => amounts(x) && ` with ${amounts(x)}`
const askUndo = async m => (m.changes < 2 || await askFirst("Undo all of it?", `This merge was saved together with ${plural(m.changes - 1, "other change")}, such as a new name or merged properties.`, "Undo it all")) && revert(m)

const Arrow = ({ size = 18 }) => html`<svg class="mg-arrow" width=${size} height=${size} viewBox="0 0 18 18" aria-hidden="true"><path d="M2 9h13M10 4l5 5-5 5" fill="none" stroke="currentColor" stroke-width="1.7"/></svg>`

// ---- choosing the two ----------------------------------------------------------------------------
// Type to find a class or a property. `like` narrows the list to what can be merged with that one.
export function ElementPicker({ graph, value, like, onPick, label }) {
  const all = [...graph.classes.map(c => ({ ...c, what: "class", uses: c.instances })), ...graph.properties.map(p => ({ ...p, what: p.kind, uses: p.facts, hint: `of ${p.domain_label}` }))]
  const cur = all.find(x => x.id === value), mate = all.find(x => x.id === like)
  const [q, setQ] = useState(cur ? cur.label : ""), [open, setOpen] = useState(false), [at, setAt] = useState(0)
  const ref = useRef()
  const close = () => setOpen(false)
  useOutside(ref, open, close)
  useEffect(() => { setQ(cur ? cur.label : "") }, [value])
  const words = cur && q === cur.label ? "" : q.trim().toLowerCase()
  const own = x => words !== "" && x.label.toLowerCase().includes(words)
  const hits = all.filter(x => x.status === "accepted" && x.id !== like && (!mate || x.what === mate.what) && (!words || [x.label, ...x.aliases].some(n => n.toLowerCase().includes(words))))
    .sort((a, b) => own(b) - own(a) || (a.what !== "class") - (b.what !== "class") || a.label.localeCompare(b.label)).slice(0, 40)
  const pick = x => {
    setOpen(false)
    setQ(x.label)
    onPick(x.id)
  }
  const keys = e => {
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault()
      setOpen(true)
      setAt(n => Math.max(0, Math.min(hits.length - 1, n + (e.key === "ArrowDown" ? 1 : -1))))
    } else if (e.key === "Enter" && open && hits[at]) pick(hits[at])
    else if (e.key === "Escape") setOpen(false)
  }
  return html`<label class="mg-pick"><span>${label}</span><span class="picker" ref=${ref}>
    <input class="field" value=${q} placeholder="Find a class or property" role="combobox" aria-expanded=${open} onFocus=${e => {
      e.target.select()
      setAt(0)
      setOpen(true)
    }} onInput=${e => {
      setQ(e.target.value)
      setAt(0)
      setOpen(true)
    }} onKeyDown=${keys}/>
    ${open && html`<span class="results">${hits.length ? hits.map((x, i) => html`<a href="#" key=${x.id} aria-selected=${i === at} onClick=${e => {
      e.preventDefault()
      pick(x)
    }}><b>${x.label}</b><span class="hint">${x.what === "class" ? "class" : `property ${x.hint}`}${x.aliases.length ? `, also ${x.aliases.slice(0, 2).join(", ")}` : ""}</span></a>`)
      : html`<${Empty} inside cls="tight">Nothing here can be merged with it under that name.<//>`}</span>`}</span></label>`
}

// What was just done, with what can be done next.
export const Fate = ({ title, text, children }) => html`<div class="mg-done" role="status"><span class="grow"><b>${title}</b> ${text}</span>${children}</div>`

export function PairRow({ p }) {
  const uses = x => plural(x.uses, p.kind === "class" ? "entity" : "fact", p.kind === "class" ? "entities" : "facts")
  const side = x => html`<div class="mg-el"><a class="name" href=${href("ontology", x.id)}>${x.label}</a> <span class="faint small num">${uses(x)}</span><div class="def">${x.definition || html`<span class="faint">No definition</span>`}</div></div>`
  return html`<article class="mg-pair">${side(p.b)}<${Arrow}/>${side(p.a)}
    <div class="mg-why"><span class="tag">${p.kind === "class" ? "classes" : "properties"}</span> They ${p.reasons.join(", and ")}.</div>
    <div class="mg-do"><a class="btn sm primary" href=${mergeLink(p.b.id, p.a.id)}>Compare</a>${can("steward") && html`<button class="btn sm" onClick=${() => keepApart(p.a, p.b)}>Different</button>`}</div></article>`
}

function Start({ query, graph, last }) {
  const state = useData(() => ontologyCall("ListDuplicates"), [])
  const set = patch => go("merge", null, { source: query.source, target: query.target, ...patch })
  const [all, setAll] = useState(false)
  const chosen = query.source && [...graph.classes, ...graph.properties].find(x => x.id === query.source)
  return html`<div>
    <${PageHead} title="Merge" lede="Two classes or two properties that mean the same thing become one. You see what will move before anything changes.">${can("steward") && html`<a class="btn" href=${href("merge", "ontology")}>Bring in another ontology</a>`}<//>
    <section class="panel mg-choose" aria-label="Choose two">
      <${ElementPicker} graph=${graph} label="Merge this" value=${query.source} like=${query.target} onPick=${source => set({ source })}/><${Arrow}/>
      <${ElementPicker} graph=${graph} label="Into this" value=${query.target} like=${query.source} onPick=${target => set({ target })} key=${query.source || ""}/></section>
    <${Loading} state=${state}>${d => {
      const mine = chosen ? d.pairs.filter(p => p.a.id === chosen.id || p.b.id === chosen.id) : d.pairs
      const made = all ? d.merged : d.merged.slice(0, 6)
      return html`<div class="stack loose">
        ${last && d.merged.some(m => m.changeset_id === last.changeset_id) && html`<div class="mg-done" role="status"><span class="grow"><b>“${last.label}” is now part of <a class="link" href=${href("ontology", last.into)}>${last.name}</a>.</b> ${last.text}</span>
          ${can("steward") && html`<button class="btn sm" onClick=${() => revert(last)}>Undo</button>`}</div>`}
        <section><h2>${chosen ? `What “${chosen.label}” may be the same as` : "Likely the same"} <span class="dim num">${mine.length || ""}</span></h2>
          ${mine.length ? html`<div class="panel mg-list">${mine.map(p => html`<${PairRow} p=${p} key=${p.a.id + p.b.id}/>`)}</div>`
            : html`<p class="help mg-none">${chosen ? "Nothing looks like it. Choose the other one above if you know better." : "No two classes or properties share a name, hold the same things or say the same facts. Choose two above to compare them anyway."}</p>`}</section>
        ${d.merged.length > 0 && html`<section><h2>Merged so far <span class="dim num">${d.merged.length}</span></h2>
          <div class="panel mg-made">${made.map(m => html`<div key=${m.id}><span class="grow"><a class="name" href=${href("ontology", m.id)}>${m.label}</a> <span class="dim">into</span> <a class="name" href=${href("ontology", m.into.id)}>${m.into.label}</a>
              <span class="faint small"> ${m.kind}, ${m.by_person ? named(m.by) : "Agents"}, ${when(m.at)}</span></span>
            ${m.by_person && m.changeset_id && can("steward") ? html`<button class="btn sm quiet" onClick=${() => askUndo(m)}>Undo</button>` : html`<a class="btn sm quiet" href=${href("history")}>History</a>`}</div>`)}
            ${d.merged.length > made.length && html`<div><button class="link" onClick=${() => setAll(true)}>Show all ${d.merged.length}</button></div>`}</div></section>`}</div>`
    }}<//></div>`
}

// ---- the two side by side ------------------------------------------------------------------------
const Names = ({ list, none = "None" }) => list.length ? html`<span class="mg-names">${list.map(x => html`<span class="tag class">${x}</span>`)}</span>` : html`<span class="faint">${none}</span>`

function PropList({ props, shared }) {
  const [all, setAll] = useState(false)
  if (!props.length) return html`<span class="faint">None</span>`
  const list = [...props].sort((a, b) => shared.has(b.id) - shared.has(a.id)).slice(0, all ? props.length : 6)
  return html`<ul class="mg-props">${list.map(p => html`<li key=${p.id} class=${shared.has(p.id) ? "both" : ""}><b>${p.label}</b> <span class="dim small">${p.incoming ? "from" : "to"} ${p.range}, ${plural(p.facts, "fact")}</span></li>`)}
    ${props.length > 6 && !all && html`<li><button class="link small" onClick=${() => setAll(true)}>${props.length - 6} more</button></li>`}</ul>`
}

function Table({ v, name, meaning, onName, onMeaning }) {
  const { source: s, target: t } = v, isClass = v.kind === "class"
  const shared = new Set(v.shared.flatMap(x => [x.source.id, x.target.id]))
  const pick = (on, what, use) => html`<button class="mg-use" aria-pressed=${on} onClick=${use}>${on ? "Kept" : what}</button>`
  const row = (label, cell, extra) => html`<div class="mg-row"><h3>${label}</h3>${[s, t].map((x, i) => html`<div key=${i}>${cell(x)}${extra && extra(x)}</div>`)}</div>`
  return html`<section class="panel mg-table" aria-label="Side by side">
    <div class="mg-row mg-top"><button class="btn sm" title="Keep the other one instead" onClick=${() => go("merge", null, { source: t.id, target: s.id })}>Swap</button>
      ${[s, t].map((x, i) => html`<div key=${i}><span class="mg-fate ${i ? "stays" : "goes"}">${i ? "Stays" : "Goes away"}</span>
        <h2><a href=${href("ontology", x.id)}>${x.label}</a> <${Lock} on=${x.locked}/></h2>
        <span class="row"><${Status} status=${x.review}/>${pick(name === x.label, "Use this name", () => onName(x.label))}</span></div>`)}</div>
    ${row("Meaning", x => html`<p class="def">${x.definition || html`<span class="faint">No definition</span>`}</p>`, x => x.definition && pick(meaning === x.definition, "Use this wording", () => onMeaning(x.definition)))}
    ${row("Also called", x => html`<${Names} list=${x.aliases}/>`)}
    ${isClass ? html`${row("Kind of", x => x.path.length ? x.path.map(p => p.label).join(" › ") : html`<span class="faint">Nothing, top level</span>`)}
      ${(s.children.length > 0 || t.children.length > 0) && row("Kinds", x => html`<${Names} list=${x.children.map(c => c.label)}/>`)}
      ${row("Entities", x => html`<b class="num">${x.uses}</b> <span class="dim">${x.examples.join(", ")}${x.uses > x.examples.length ? " and more" : ""}</span>`)}
      ${row("Properties", x => html`<${PropList} props=${x.properties} shared=${shared}/>`)}`
      : html`${row("Belongs to", x => x.domain)}
        ${row(s.holds === "object" ? "Points to" : "Holds", x => x.range)}
        ${row("How many", x => x.cardinality === "one" ? "One value at a time" : "Many values at once")}
        ${row("Facts", x => html`<b class="num">${x.uses}</b><ul class="mg-props">${x.examples.map(e => html`<li class="dim">${e}</li>`)}</ul>`)}`}</section>`
}

function Outcome({ v, along }) {
  const { source: s, target: t } = v, isClass = v.kind === "class"
  const own = s.properties.filter(p => !v.shared.some(x => x.source.id === p.id && along.has(p.id)))
  const kids = s.children.filter(c => c.id !== t.id)
  const list = xs => xs.length > 4 ? `${xs.slice(0, 3).join(", ")} and ${xs.length - 3} more` : xs.join(", ")
  return html`<ul class="mg-what">
    <li>${v.moves ? html`<b>${isClass ? plural(v.moves, "entity", "entities") : plural(v.moves, "fact")}</b> ${v.moves === 1 ? "moves" : "move"} to “${t.label}”, which then has ${s.uses + t.uses}.` : isClass ? "No entity has to move." : "No fact has to move."}</li>
    ${own.length > 0 && html`<li><b>${plural(own.length, "property", "properties")}</b> ${own.length === 1 ? "comes" : "come"} along: ${list(own.map(p => p.label))}.</li>`}
    ${kids.length > 0 && html`<li><b>${list(kids.map(c => c.label))}</b> ${kids.length === 1 ? "becomes a kind" : "become kinds"} of “${t.label}”.</li>`}
    <li>“${s.label}”${s.aliases.length ? ` and its other names` : ""} still find${s.aliases.length ? "" : "s"} it, in search and when agents read.</li>
    ${v.repeats > 0 && html`<li><b>${plural(v.repeats, "fact")}</b> ${v.repeats === 1 ? "is" : "are"} stated by both. Repeats are joined the next time agents read documents.</li>`}</ul>`
}

function Concerns({ v }) {
  const list = [...v.warnings]
  if (v.clashes) list.push(`${plural(v.clashes, "entity", "entities")} would have two different values where only one is allowed. They show up under Review, Conflicts.`)
  if (v.same_names.length) list.push(`${plural(v.same_names.length, "entity", "entities")} of the same name ${v.same_names.length === 1 ? "is" : "are"} in both: ${v.same_names.slice(0, 4).join(", ")}${v.same_names.length > 4 ? " and more" : ""}. They stay separate entities until you merge them too.`)
  return list.length ? html`<div class="mg-mind"><h3>Before you merge</h3><ul>${list.map(x => html`<li>${x}</li>`)}</ul></div>` : null
}

function Compare({ v, onDone }) {
  const { source: s, target: t } = v
  const [name, setName] = useState(t.label), [meaning, setMeaning] = useState(t.definition || s.definition)
  const [along, setAlong] = useState(new Set(v.shared.filter(x => !x.note).map(x => x.source.id))), [busy, setBusy] = useState(false)
  const steward = can("steward")
  const toggle = id => setAlong(old => {
    const next = new Set(old)
    if (!next.delete(id)) next.add(id)
    return next
  })
  const ops = () => [{ op: "merge", source: s.id, target: t.id },
    ...v.shared.filter(x => along.has(x.source.id)).map(x => ({ op: "merge", source: x.source.id, target: x.target.id })),
    ...(name.trim() !== t.label ? [{ op: "rename", target: t.id, label: name.trim() }] : []),
    ...(meaning.trim() !== t.definition ? [{ op: "set_definition", target: t.id, definition: meaning.trim() }] : [])]
  // Tries the whole change on a copy first, so that a name that is taken stops it before anything is saved.
  const checked = async run => {
    setBusy(true)
    try {
      const d = await teamCall("PreviewProposal", { ops: ops() })
      const bad = d.problems[0] || (d.lines.some(l => !l.applies) ? "one of the changes does not apply" : "")
      if (bad) toast(`Nothing was merged: ${opInWords(bad)}`, true)
      else await run()
    } catch (e) { toast(e.message, true) }
    setBusy(false)
  }
  const merge = () => checked(async () => {
    const list = ops()
    const r = await act(() => ontologyCall("EditOntology", { ops: list, rationale: `Merged ${s.label} into ${t.label}` }).then(r => {
      if (r.failed.length) throw new Error(r.failed[0].error.replace(/^\w+: /, ""))
      return r
    }))
    if (!r) return
    const what = amounts(r.migration)
    onDone({ label: s.label, into: t.id, name: name.trim(), changeset_id: r.changeset_id, text: `${what && `${what} moved. `}The ontology is now version ${r.version}. ${fitNote(r)}` })
    go("merge")
  })
  const propose = () => checked(async () => {
    const r = await act(() => teamCall("Propose", { title: `Merge ${s.label} into ${t.label}`, ops: ops() }), "Proposed. Editors and the owners of what it touches have been told.")
    if (r) go("proposals", r.id)
  })
  const apart = async () => { if (await keepApart(s, t)) go("merge") }
  const ready = !busy && !v.problem && name.trim() && !timeView.active()
  return html`<div class="mg-main"><${Table} v=${v} name=${name} meaning=${meaning} onName=${setName} onMeaning=${setMeaning}/>
    <aside class="panel mg-side" aria-label="After the merge">${v.problem ? html`<h2>These two cannot be merged</h2><p>${v.problem}</p><a class="btn" href=${href("merge", null, { source: s.id })}>Choose another</a>` : html`
      <h2>After the merge</h2>
      <label>Name<input class="field" value=${name} onInput=${e => setName(e.target.value)}/></label>
      <label>Meaning<textarea class="field" value=${meaning} placeholder="Say what this means in one sentence" onInput=${e => setMeaning(e.target.value)}></textarea></label>
      <${Outcome} v=${v} along=${along}/>
      ${v.shared.length > 0 && html`<fieldset><legend>Both have these. Merge them too?</legend>${v.shared.map(x => html`<label class="mg-along" key=${x.source.id}><input type="checkbox" checked=${along.has(x.source.id)} onChange=${() => toggle(x.source.id)}/>
        <span>${x.source.label}${x.source.label !== x.target.label ? html` <span class="dim">into</span> ${x.target.label}` : ""}<small>${x.note || `${plural(x.source.facts, "fact")} and ${plural(x.target.facts, "fact")}`}</small></span></label>`)}</fieldset>`}
      <${Concerns} v=${v}/>
      <p class="help">${timeView.active() ? "You are looking at another point in time. Go back to now to merge." : steward ? "You can undo it at any time. What moved goes back." : "An editor applies it once people agree."}</p>
      <div class="mg-act">${steward && html`<button class="btn primary" disabled=${!ready} onClick=${merge}>${busy ? "Merging" : `Merge into “${name.trim() || t.label}”`}</button>`}
        <button class="btn ${steward ? "" : "primary"}" disabled=${!ready} onClick=${propose}>${steward ? "Propose instead" : "Propose this merge"}</button>
        ${steward && html`<button class="btn quiet" disabled=${busy} onClick=${apart}>They are different</button>`}</div>`}</aside></div>`
}

// ---- another ontology ----------------------------------------------------------------------------
const FATES = { same: "Same as", new: "New here", leave: "Left out" }

function MatchRow({ m, graph, onPick }) {
  const isClass = m.kind === "class", here = (isClass ? graph.classes : graph.properties).filter(x => x.status === "accepted")
  const count = isClass ? plural(m.entities, "entity", "entities") : plural(m.facts, "fact")
  return html`<tr><td class="long"><b>${m.label}</b> <span class="faint small">${m.kind}${m.of ? `, ${m.of}` : ""}</span><small>${count}</small></td>
    <td><select class="field" aria-label=${`What becomes of ${m.label}`} value=${m.do === "same" ? m.here : m.do} onChange=${e => onPick(m.id, e.target.value)}>
      <option value="new">${FATES.new}</option><option value="leave">${FATES.leave}</option>
      <optgroup label=${FATES.same}>${here.sort((a, b) => a.label.localeCompare(b.label)).map(x => html`<option value=${x.id}>${FATES.same} ${x.label}${isClass ? "" : ` of ${x.domain_label}`}</option>`)}</optgroup></select></td>
    <td class="long small">${m.why}${m.renamed && html` <span class="dim">It is called “${m.renamed}” here.</span>`}
      ${m.do === "new" && m.like && html`<div class="mg-like">Looks like “${m.like_label}”. <button class="link" onClick=${() => onPick(m.id, m.like)}>They are the same</button></div>`}
      ${m.warnings.map(w => html`<div class="mg-warn">${w}</div>`)}</td></tr>`
}

function BringIn({ query, graph }) {
  const spaces = useData(() => spaceCall("List"), [])
  const [file, setFile] = useState(null), [schemaOnly, setSchemaOnly] = useState(false), [choices, setChoices] = useState({}), [show, setShow] = useState("look")
  const [busy, run] = useBusy(), [done, setDone] = useState(null)
  const from = file ? { file: file.text, name: file.name } : query.from ? { namespace: query.from } : null
  const body = () => ({ from, schema_only: schemaOnly, choices: Object.entries(choices).map(([id, as]) => ({ id, as })) })
  const state = useData(() => from && !done ? ontologyCall("CompareOntologies", body()) : Promise.resolve(null), [query.from, file, schemaOnly, JSON.stringify(choices), done])
  const start = next => {
    setChoices({})
    setDone(null)
    setFile(next)
  }
  const load = async e => {
    const f = e.target.files[0]
    e.target.value = ""
    if (!f) return
    go("merge", "ontology")
    start({ name: f.name, text: await f.text() })
  }
  const merge = () => run(async () => {
    const r = await act(() => ontologyCall("MergeOntology", body()))
    if (r) setDone({ r, change: undoneBy(r) })
  })
  const back = async () => {
    if (await act(() => reviewCall("UndoAgentChange", { id: done.change }), "Undone. Everything it brought in is gone again.")) setDone(null)
  }
  const others = (spaces.data?.namespaces || []).filter(n => n.name !== (namespace || spaces.data.current) && (!n.state || n.state === "ready"))
  const name = file ? file.name : others.find(n => n.name === query.from)?.title || query.from
  const said = r => `${plural(r.matches.filter(m => m.do === "new").length, "class or property", "classes and properties")}, ${plural(r.knowledge.entities, "entity", "entities")}, ${plural(r.knowledge.facts, "fact")} and ${plural(r.documents, "document")} came in.`
  return html`<div><${PageHead} title="Bring in another ontology" back=${[["Merge", href("merge")]]} lede="Everything of another namespace comes here, or the classes and properties of a file. What is the same becomes one, and the other namespace stays as it is."/>
    <section class="panel mg-from" aria-label="Where it is"><label>From a namespace<select class="field" value=${file ? "" : query.from || ""} onChange=${e => {
        start(null)
        go("merge", "ontology", { from: e.target.value })
      }}><option value="">${others.length ? "Choose one" : "There is no other namespace"}</option>${others.map(n => html`<option value=${n.name}>${n.title}</option>`)}</select></label>
      <span class="dim">or</span><label class="btn rs-file">Choose a file<input type="file" aria-label="Choose a file" accept=".ttl,.owl,.rdf,.xml,.n3,.nt,.json" onChange=${load}/></label>
      <span class="help">${file ? file.name : "OWL as Turtle or RDF/XML, or the JSON that argus exports"}</span></section>
    ${done && html`<${Fate} title=${`${name} is part of this namespace now.`} text=${`${said(done.r)} ${fitNote(done.r)}`}><a class="btn sm" href=${href("ontology")}>Open the map</a>
      ${done.change && html`<button class="btn sm" onClick=${back}>Undo</button>`}<//>`}
    ${from && !done && html`<${Loading} state=${state}>${d => d ? html`<${Matches} d=${d} name=${name} graph=${graph} show=${show} setShow=${setShow} file=${!!file} schemaOnly=${schemaOnly} setSchemaOnly=${setSchemaOnly}
      onPick=${(id, as) => setChoices(all => ({ ...all, [id]: as }))} busy=${busy} old=${state.old} onMerge=${merge}/>` : html`<${Skeleton}/>`}<//>`}</div>`
}

function Matches({ d, name, graph, show, setShow, file, schemaOnly, setSchemaOnly, onPick, busy, old, onMerge }) {
  const look = m => m.do === "new" && !!m.like && !m.chosen || m.warnings.length > 0 || !!m.renamed
  const lists = { look: d.matches.filter(look), new: d.matches.filter(m => m.do === "new"), same: d.matches.filter(m => m.do === "same"), all: d.matches }
  const at = show === "look" && !lists.look.length ? "all" : show, k = d.knowledge, nothing = !lists.new.length && !k.entities && !k.facts && !k.evidence && !d.documents
  return html`<div class="mg-main"><section class="panel sp-share" aria-label="Class by class"><div class="toolbar"><div class="seg" role="group" aria-label="Which ones">${[["look", "To look at"], ["new", "New"], ["same", "The same"], ["all", "All"]].map(([v, label]) => html`<button aria-pressed=${at === v} disabled=${!lists[v].length} onClick=${() => setShow(v)}>${label} <span class="n">${lists[v].length}</span></button>`)}</div></div>
      <table class="list"><thead><tr><th>In ${name}</th><th>Here</th><th>Why</th></tr></thead><tbody>${lists[at].map(m => html`<${MatchRow} key=${m.id} m=${m} graph=${graph} onPick=${onPick}/>`)}</tbody></table></section>
    <aside class="panel mg-side" aria-label="After the merge"><h2>After the merge</h2>
      ${!file && html`<fieldset><label class="mg-along"><input type="checkbox" checked=${schemaOnly} onChange=${e => setSchemaOnly(e.target.checked)}/><span>Only the classes and properties<small>Entities, facts and documents stay there.</small></span></label></fieldset>`}
      <ul class="mg-what"><li><b>${plural(lists.new.length, "class or property", "classes and properties")}</b> ${lists.new.length === 1 ? "is" : "are"} new here, ${lists.same.length} ${lists.same.length === 1 ? "is" : "are"} here already.</li>
        ${!file && !schemaOnly && html`<li><b>${plural(k.entities, "entity", "entities")}</b> ${k.entities === 1 ? "comes" : "come"} in. ${k.joined > 0 && `${k.joined.toLocaleString()} of the same name and class ${k.joined === 1 ? "is" : "are"} here already.`}</li>
          <li><b>${plural(k.facts, "fact")}</b> ${k.facts === 1 ? "comes" : "come"} in. ${k.repeated > 0 && `${k.repeated.toLocaleString()} ${k.repeated === 1 ? "is" : "are"} known here and ${k.repeated === 1 ? "gains" : "gain"} what proves ${k.repeated === 1 ? "it" : "them"} there.`}</li>
          <li><b>${plural(d.documents, "document")}</b> ${d.documents === 1 ? "comes" : "come"} along and ${d.documents === 1 ? "is" : "are"} not read again.</li>`}
        ${k.left_out > 0 && html`<li><b>${k.left_out.toLocaleString()}</b> entities and facts have no class or property here and stay out.</li>`}</ul>
      ${d.notes.length > 0 && html`<div class="mg-mind"><h3>Good to know</h3><ul>${d.notes.map(n => html`<li>${n}</li>`)}</ul></div>`}
      <p class="help">${timeView.active() ? "You are looking at another point in time. Go back to now to merge." : nothing ? "Nothing would come in." : "You can undo it at any time. Everything it brought in goes out again."}</p>
      <div class="mg-act"><button class="btn primary" disabled=${busy || old || nothing || timeView.active()} onClick=${onMerge}>${busy ? "Merging" : `Merge ${name} in`}</button></div></aside></div>`
}

export function MergeView({ id, query, graph }) {
  const [last, setLast] = useState(null)
  const both = query.source && query.target && query.source !== query.target
  const state = useData(() => both ? ontologyCall("CompareElements", { source: query.source, target: query.target }) : Promise.resolve(null), [query.source, query.target])
  const fresh = state.data && state.data.source.id === query.source && state.data.target.id === query.target
  if (id === "ontology" && !can("steward")) return html`<${Empty} title="Only editors can bring in an ontology">It needs the right to edit the ontology.<a class="btn" href=${href("merge")}>Back to Merge</a><//>`
  if (id === "ontology") return html`<${BringIn} query=${query} graph=${graph}/>`
  if (!both) return html`<${Start} query=${query} graph=${graph} last=${last}/>`
  if (state.error && !fresh) return html`<${Empty} title="Could not compare these two" bad>${state.error.message}<a class="btn" href=${href("merge")}>Choose two others</a><//>`
  if (!fresh) return html`<${Skeleton}/>`
  const v = state.data
  return html`<div><div class="crumbs mb2"><a href=${href("merge")}>Merge</a><i>›</i><span>${v.kind === "class" ? "classes" : "properties"}</span></div>
    <${PageHead} title=${`Merge “${v.source.label}” into “${v.target.label}”`}/>
    <${Compare} v=${v} onDone=${setLast} key=${v.source.id + v.target.id}/></div>`
}
