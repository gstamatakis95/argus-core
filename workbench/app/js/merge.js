// Merging classes and properties: the pairs that may be one, two of them side by side with what the merge would do, and
// the merges made so far, each with an undo. Everything is previewed first, and nothing is saved until Merge is pressed.
import { named, html, useState, useEffect, useRef, useCallback, useOutside, api, act, reviewer, useData, Loading, Status, Lock, href, go, plural, when, toast, timeView } from "./ui.js"
import { can } from "./team.js"

if (!document.querySelector("link[data-merge]")) {
  document.head.appendChild(Object.assign(document.createElement("link"), { rel: "stylesheet", href: "/app/merge.css" })).dataset.merge = "1"
}

export const mergeLink = (source, target) => href("merge", null, { source, target })

// Says that two classes or properties are different, so that nobody is asked about them again.
export const keepApart = (a, b) => act(() => api("/ui/ontology/keep-apart", { method: "POST", body: { a: a.id, b: b.id, reviewer: reviewer() } }),
  `Noted. “${a.label}” and “${b.label}” stay apart. Prompts and guidance has the rule if you change your mind.`)

const undo = (m, force) => act(async () => {
  const r = await api(`/changesets/${m.changeset_id}/revert`, { method: "POST", params: { reviewer: reviewer(), force: force || null } })
  if (r.reverted) return r
  if (confirm(`${plural(r.conflicts.length, "later change")} built on this merge. Undo it anyway? The later changes to the same classes and properties are undone with it.`)) return undo(m, true)
  throw new Error("Nothing was undone.")
}, r => r && r.version ? `Undone. “${m.label}” is back${moved(r.migration)}.` : null)
const amounts = x => x ? [x.retyped && plural(x.retyped, "entity", "entities"), x.repointed && plural(x.repointed, "fact")].filter(Boolean).join(" and ") : ""
const moved = x => amounts(x) && ` with ${amounts(x)}`
const askUndo = m => (m.changes < 2 || confirm(`This merge was saved together with ${plural(m.changes - 1, "other change")}, such as a new name or merged properties. Undo all of it?`)) && undo(m)

// A problem the service found, without its class name and without ids.
const plainly = text => text.replace(/^\w+: /, "").replace(/label '(.+)' already used by \S+/, "“$1” is already the name of something else")

const Arrow = ({ size = 18 }) => html`<svg class="mg-arrow" width=${size} height=${size} viewBox="0 0 18 18" aria-hidden="true"><path d="M2 9h13M10 4l5 5-5 5" fill="none" stroke="currentColor" stroke-width="1.7"/></svg>`

// ---- choosing the two ----------------------------------------------------------------------------
// Type to find a class or a property. `like` narrows the list to what can be merged with that one.
function ElementPicker({ graph, value, like, onPick, label }) {
  const all = [...graph.classes.map(c => ({ ...c, what: "class", uses: c.instances })), ...graph.properties.map(p => ({ ...p, what: p.kind, uses: p.facts, hint: `of ${p.domain_label}` }))]
  const cur = all.find(x => x.id === value), mate = all.find(x => x.id === like)
  const [q, setQ] = useState(cur ? cur.label : ""), [open, setOpen] = useState(false), [at, setAt] = useState(0)
  const ref = useRef()
  const close = useCallback(() => setOpen(false), [])
  useOutside(ref, close)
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
      : html`<span class="empty" style="padding:.5rem">Nothing here can be merged with it under that name.</span>`}</span>`}</span></label>`
}

export function PairRow({ p }) {
  const uses = x => plural(x.uses, p.kind === "class" ? "entity" : "fact", p.kind === "class" ? "entities" : "facts")
  const side = x => html`<div class="mg-el"><a class="name" href=${href("ontology", x.id)}>${x.label}</a> <span class="faint small num">${uses(x)}</span><div class="def">${x.definition || html`<span class="faint">No definition</span>`}</div></div>`
  return html`<article class="mg-pair">${side(p.b)}<${Arrow}/>${side(p.a)}
    <div class="mg-why"><span class="tag">${p.kind === "class" ? "classes" : "properties"}</span> They ${p.reasons.join(", and ")}.</div>
    <div class="mg-do"><a class="btn sm primary" href=${mergeLink(p.b.id, p.a.id)}>Compare</a><button class="btn sm" onClick=${() => keepApart(p.a, p.b)}>Different</button></div></article>`
}

function Start({ query, graph, last }) {
  const state = useData(() => api("/ui/ontology/duplicates"), [])
  const set = patch => go("merge", null, { source: query.source, target: query.target, ...patch })
  const [all, setAll] = useState(false)
  const chosen = query.source && [...graph.classes, ...graph.properties].find(x => x.id === query.source)
  return html`<div>
    <div class="page-head"><div><h1>Merge</h1><p class="lede">Two classes or two properties that mean the same thing become one. You see both side by side and what will move before anything changes, and every merge can be undone.</p></div></div>
    <section class="panel mg-choose" aria-label="Choose two">
      <${ElementPicker} graph=${graph} label="Merge this" value=${query.source} like=${query.target} onPick=${source => set({ source })}/><${Arrow}/>
      <${ElementPicker} graph=${graph} label="Into this" value=${query.target} like=${query.source} onPick=${target => set({ target })} key=${query.source || ""}/></section>
    <${Loading} state=${state}>${d => {
      const mine = chosen ? d.pairs.filter(p => p.a.id === chosen.id || p.b.id === chosen.id) : d.pairs
      const made = all ? d.merged : d.merged.slice(0, 6)
      return html`<div class="stack" style="gap:2rem">
        ${last && d.merged.some(m => m.changeset_id === last.changeset_id) && html`<div class="mg-done" role="status"><span class="grow"><b>“${last.label}” is now part of <a class="link" href=${href("ontology", last.into)}>${last.name}</a>.</b> ${last.text}</span>
          <button class="btn sm" onClick=${() => undo(last)}>Undo</button></div>`}
        <section><h2>${chosen ? `What “${chosen.label}” may be the same as` : "Likely the same"} <span class="dim num">${mine.length || ""}</span></h2>
          ${mine.length ? html`<div class="panel mg-list">${mine.map(p => html`<${PairRow} p=${p} key=${p.a.id + p.b.id}/>`)}</div>`
            : html`<p class="help mg-none">${chosen ? "Nothing looks like it. Choose the other one above if you know better." : "No two classes or properties share a name, hold the same things or say the same facts. Choose two above to compare them anyway."}</p>`}</section>
        ${d.merged.length > 0 && html`<section><h2>Merged so far <span class="dim num">${d.merged.length}</span></h2>
          <div class="panel mg-made">${made.map(m => html`<div key=${m.id}><span class="grow"><a class="name" href=${href("ontology", m.id)}>${m.label}</a> <span class="dim">into</span> <a class="name" href=${href("ontology", m.into.id)}>${m.into.label}</a>
              <span class="faint small"> ${m.kind}, ${m.by_person ? named(m.by) : "Agents"}, ${when(m.at)}</span></span>
            ${m.by_person && m.changeset_id ? html`<button class="btn sm quiet" onClick=${() => askUndo(m)}>Undo</button>` : html`<a class="btn sm quiet" href=${href("history")}>History</a>`}</div>`)}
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
      const d = await api("/ui/team/proposals/draft", { method: "POST", body: { ops: ops() } })
      const bad = d.problems[0] || (d.lines.some(l => !l.applies) ? "one of the changes does not apply" : "")
      if (bad) toast(`Nothing was merged: ${plainly(bad)}`, true)
      else await run()
    } catch (e) { toast(e.message, true) }
    setBusy(false)
  }
  const merge = () => checked(async () => {
    const list = ops()
    const r = await act(() => api("/ontology/ops", { method: "POST", body: { ops: list, reviewer: reviewer(), rationale: `Merged ${s.label} into ${t.label}` } }).then(r => {
      if (r.failed.length) throw new Error(r.failed[0].error.replace(/^\w+: /, ""))
      return r
    }))
    if (!r) return
    const what = amounts(r.migration)
    onDone({ label: s.label, into: t.id, name: name.trim(), changeset_id: r.changeset_id, text: `${what && `${what} moved. `}The ontology is now version ${r.version}.` })
    go("merge")
  })
  const propose = () => checked(async () => {
    const r = await act(() => api("/ui/team/proposals", { method: "POST", body: { title: `Merge ${s.label} into ${t.label}`, rationale: "", ops: ops() } }), "Proposed. Stewards and the owners of what it touches have been told.")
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
      <p class="help">${timeView.active() ? "You are looking at another point in time. Go back to now to merge." : steward ? "You can undo it at any time. What moved goes back." : "A steward applies it once people agree."}</p>
      <div class="mg-act">${steward && html`<button class="btn primary" disabled=${!ready} onClick=${merge}>${busy ? "Merging" : `Merge into “${name.trim() || t.label}”`}</button>`}
        <button class="btn ${steward ? "" : "primary"}" disabled=${!ready} onClick=${propose}>${steward ? "Propose instead" : "Propose this merge"}</button>
        <button class="btn quiet" disabled=${busy} onClick=${apart}>They are different</button></div>`}</aside></div>`
}

export function MergeView({ query, graph }) {
  const [last, setLast] = useState(null)
  const both = query.source && query.target && query.source !== query.target
  const state = useData(() => both ? api("/ui/ontology/merge", { params: { source: query.source, target: query.target } }) : Promise.resolve(null), [query.source, query.target])
  const fresh = state.data && state.data.source.id === query.source && state.data.target.id === query.target
  if (!both) return html`<${Start} query=${query} graph=${graph} last=${last}/>`
  if (state.error && !fresh) return html`<div class="panel empty err"><b>Could not compare these two</b>${state.error.message}<a class="btn" href=${href("merge")}>Choose two others</a></div>`
  if (!fresh) return html`<div class="empty">Loading</div>`
  const v = state.data
  return html`<div><div class="crumbs" style="margin-bottom:.5rem"><a href=${href("merge")}>Merge</a><i>›</i><span>${v.kind === "class" ? "classes" : "properties"}</span></div>
    <div class="page-head"><div><h1>Merge “${v.source.label}” into “${v.target.label}”</h1></div></div>
    <${Compare} v=${v} onDone=${setLast} key=${v.source.id + v.target.id}/></div>`
}
