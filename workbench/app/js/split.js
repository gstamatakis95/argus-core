// Splitting, the reverse of merging: a class or a property that covers two things becomes several, and a part of the
// ontology moves into a namespace of its own. What would move is shown first, and nothing is saved until Split is pressed.
import { html, useState, useEffect, useData, useBusy, useLast, act, amounts, opInWords, fitNote, timeView, Loading, Empty, Skeleton, ClassSelect, href, go, plural, toast, ontologyCall, teamCall } from "./ui.js"
import { PageHead } from "./parts.js"
import { can } from "./team.js"
import { choose, slug } from "./namespace.js"
import { ElementPicker, Fate, revert } from "./merge.js"

// `filled` starts with the two groups that the checkup found.
export const splitLink = (source, filled) => href("split", source, filled ? { from: "checkup" } : null)

const shownFirst = 25
const Later = "You are looking at another point in time. Go back to now to split."

function Start({ graph }) {
  return html`<div>
    <${PageHead} title="Split" lede="What covers two things becomes two. You see where everything goes before anything changes."/>
    <div class="sp-start">
      <section class="panel body"><h2>One class or property</h2>
        <p>One name stands for two different things, such as “person” for employers and employees. Its entities or facts are shared out between the parts.</p>
        <${ElementPicker} graph=${graph} label="Split this" onPick=${source => go("split", source)}/></section>
      <section class="panel body"><h2>A part of the ontology</h2>
        <p>Some classes belong together and apart from the rest. They move into a namespace of their own, with their entities, facts, evidence and documents.</p>
        <div><a class="btn" href=${href("split", "part")}>Choose the classes</a></div></section></div></div>`
}

// ---- one class or property --------------------------------------------------------------------------------------------
const blank = key => ({ key, label: "", definition: "", domain: "", range: "" })

function PartCard({ part, n, isClass, el, graph, onChange, onRemove }) {
  return html`<section class="panel sp-part" aria-label=${`Part ${n}`}>
    <div class="row"><h2 class="grow">Part ${n}</h2>${onRemove && html`<button class="btn sm quiet" onClick=${onRemove}>Remove part ${n}</button>`}</div>
    <label>Name<input class="field" value=${part.label} placeholder=${isClass ? `One kind of ${el.label}` : "What this part says"} onInput=${e => onChange({ label: e.target.value })}/></label>
    <label>Meaning<textarea class="field" value=${part.definition} placeholder="Say what this means in one sentence" onInput=${e => onChange({ definition: e.target.value })}></textarea></label>
    ${!isClass && html`<label>Belongs to<${ClassSelect} classes=${graph.classes} value=${part.domain || el.domain} any=${null} onChange=${domain => onChange({ domain })}/></label>
      ${el.kind === "object" && html`<label>Points to<${ClassSelect} classes=${graph.classes} value=${part.range || el.range} any=${null} onChange=${range => onChange({ range })}/></label>`}`}</section>`
}

// A list in which each row is given to one of the parts.
function Sharing({ title, help, rows, parts, value, other, onPick, children }) {
  const [all, setAll] = useState(false), [q, setQ] = useState("")
  const hits = rows.filter(r => !q || r.name.toLowerCase().includes(q.toLowerCase()))
  return html`<section class="panel sp-share" aria-label=${title}><div class="row"><h2 class="grow">${title} <span class="dim num">${rows.filter(r => !r.second).length.toLocaleString()}</span></h2>
      ${rows.length > shownFirst && html`<input class="field" type="search" aria-label=${`Find in ${title.toLowerCase()}`} placeholder="Find" value=${q} onInput=${e => setQ(e.target.value)}/>`}${children}</div>
    <p class="help">${help}</p>
    <table class="list"><tbody>${hits.slice(0, all ? hits.length : shownFirst).map(r => html`<tr key=${r.id + (r.second ? " to" : "")}><td class="long"><b>${r.name}</b><small>${r.note}</small></td>
      <td class="r"><select class="field" aria-label=${r.second ? `What ${r.name} points to` : `Where ${r.name} goes`} value=${value(r)} onChange=${e => onPick([r.id], e.target.value, r)}>
        <option value="">${r.other || other}</option>${parts.map((p, i) => html`<option value=${p.key}>${p.label.trim() || `Part ${i + 1}`}</option>`)}</select></td></tr>`)}</tbody></table>
    ${hits.length > shownFirst && !all && html`<button class="link small" onClick=${() => setAll(true)}>Show all ${hits.length.toLocaleString()}</button>`}
    ${!hits.length && html`<${Empty} inside cls="tight">${q ? `Nothing matches “${q}”.` : "Nothing is filed here yet."}<//>`}</section>`
}

// Gives each thing that a group of the checkup holds the key of the part that it starts in.
const startIn = (groups, what) => Object.fromEntries((groups || []).flatMap((g, i) => g[what].map(id => [id, "ab"[i]])))

function SplitOne({ page, graph, groups }) {
  const el = page.element, isClass = page.kind === "class", steward = can("steward")
  const [parts, setParts] = useState([blank("a"), blank("b")]), [keep, setKeep] = useState(false), [rest, setRest] = useState("")
  const [takes, setTakes] = useState(startIn(groups, "takes")), [points, setPoints] = useState({}), [members, setMembers] = useState(startIn(groups, "members"))
  const [plan, setPlan] = useState(null), [busy, run] = useBusy(), last = useLast()
  const nameOf = p => p.label.trim() || `Part ${parts.indexOf(p) + 1}`
  const given = (all, key) => Object.keys(all).filter(id => all[id] === key)
  // The split as the service takes it. For a look, a part has the id of its place on the screen, and a name if it has none.
  const op = look => ({ op: "split", source: el.id, keep_source: keep, into: parts.map(p => ({ ...look && { id: `split-${p.key}` },
    label: p.label.trim() || (look ? `${el.label}, ${nameOf(p).toLowerCase()}` : ""), definition: p.definition.trim(), rest: rest === p.key,
    ...!isClass && p.domain && { domain: p.domain }, ...!isClass && p.range && { range: p.range },
    takes: given(takes, p.key), pointed_to: given(points, p.key), members: given(members, p.key) })) })
  const wanted = JSON.stringify(op(true))
  useEffect(() => {
    const t = setTimeout(() => last(ontologyCall("PlanSplit", { op: JSON.parse(wanted) }).catch(e => ({ problem: e.message, items: [], total: 0, count: {} })), setPlan), 300)
    return () => clearTimeout(t)
  }, [wanted])
  const set = (key, patch) => setParts(all => all.map(p => p.key === key ? { ...p, ...patch } : p))
  const remove = key => {
    setParts(all => all.filter(p => p.key !== key))
    if (rest === key) setRest("")
    for (const change of [setTakes, setPoints, setMembers]) change(all => Object.fromEntries(Object.entries(all).filter(([, k]) => k !== key)))
  }
  const give = change => (ids, key) => change(all => ({ ...all, ...Object.fromEntries(ids.map(id => [id, key])) }))
  const noun = n => isClass ? plural(n, "entity", "entities") : plural(n, "fact")
  const items = plan?.items || [], keyOf = id => (id || "").replace(/^split-/, "")
  const hints = items.filter(x => x.part && !members[x.id])
  // A property that nobody takes goes to the class above. When there is none, somebody has to say where it goes.
  const above = page.ancestors?.at(-1), stay = keep && `Stays with ${el.label}`
  const below = isClass ? [...page.children.map(c => ({ id: c.id, name: c.label, note: `a kind of ${el.label}`, other: stay || `Goes with ${nameOf(parts[0])}` })),
    ...page.properties.filter(p => !p.inherited).flatMap(p => {
      const loop = p.kind === "object" && p.domain === el.id && p.range === el.id, first = { id: p.id, name: p.label,
        note: p.incoming ? `property from ${p.domain_label}` : loop ? "property, the one who has it" : `property, holds ${p.range_label}`, other: stay || (above ? `Goes to ${above.label}` : "Choose a part"), open: !keep && !above }
      // A property from the class to itself has two ends, such as who works and for whom, and each can be another part.
      return loop ? [first, { id: p.id, second: true, name: p.label, note: "property, the one it points to", other: keep ? `Any ${el.label}` : above ? `Any ${above.label}` : "The same part" }] : [first]
    })] : []
  const lost = below.filter(r => r.open && !takes[r.id])
  const stays = keep ? `Stays in ${el.label}` : isClass ? "Ask me in Review" : "Where it fits best"
  const unnamed = parts.some(p => !p.label.trim())
  const problem = lost.length ? `${lost.length === 1 ? `“${lost[0].name}” needs` : `${lost.length} properties need`} a part, because nothing is above “${el.label}”.` : plan?.problem && opInWords(plan.problem)
  const ready = !busy && plan && !problem && !unnamed && !timeView.active()
  const goes = where => (plan?.count || {})[where] || 0
  // Tries the split on a copy first, so that a name that is taken stops it before anything is saved.
  const split = () => run(async () => {
    const r = await act(() => ontologyCall("EditOntology", { ops: [op()], rationale: `Split ${el.label} into ${parts.map(nameOf).join(" and ")}` }).then(r => {
      if (r.failed.length) throw new Error(opInWords(r.failed[0].error))
      return r
    }))
    if (!r) return
    const what = amounts(r.migration)
    keepDone({ title: `“${el.label}” is split into ${parts.map(p => `“${p.label.trim()}”`).join(" and ")}.`, id: r.changeset_id,
      text: `${what && `${what} moved. `}${r.migration?.queued ? `${noun(r.migration.queued)} wait in Review. ` : ""}The ontology is now version ${r.version}. ${fitNote(r)}`,
      names: parts.map(p => p.label.trim()) })
    go("split")
  })
  const propose = () => run(async () => {
    const r = await act(() => teamCall("Propose", { title: `Split ${el.label} into ${parts.map(nameOf).join(" and ")}`, ops: [op()] }), "Proposed. Editors and the owners of what it touches have been told.")
    if (r) go("proposals", r.id)
  })
  return html`<div class="mg-main"><div class="stack loose">
      <div class="sp-parts">${parts.map((p, i) => html`<${PartCard} key=${p.key} part=${p} n=${i + 1} isClass=${isClass} el=${el} graph=${graph} onChange=${patch => set(p.key, patch)}
        onRemove=${parts.length > (keep ? 1 : 2) ? () => remove(p.key) : null}/>`)}</div>
      <div><button class="btn sm" onClick=${() => setParts(all => [...all, blank(`p${Date.now()}`)])}>Add a part</button></div>
      ${below.length > 0 && html`<${Sharing} title="Properties and kinds" rows=${below} parts=${parts} value=${r => (r.second ? points : takes)[r.id] || ""} onPick=${(ids, key, r) => give(r.second ? setPoints : setTakes)(ids, key)}
        help=${keep ? "The parts are kinds of it, so what stays is theirs too." : "Say which part each one belongs to."}>
          ${lost.length > 0 && parts.map(p => html`<button class="btn sm" key=${p.key} onClick=${() => give(setTakes)(lost.map(r => r.id), p.key)}>The rest to ${nameOf(p)}</button>`)}<//>`}
      ${plan ? html`<${Sharing} title=${isClass ? "Entities" : "Facts"} parts=${parts} value=${r => members[r.id] || keyOf(r.goes === "ask" ? "" : r.goes)} onPick=${give(setMembers)}
          rows=${items.map(x => ({ id: x.id, name: x.name, goes: x.goes, note: x.part ? `Looks like ${nameOf(parts.find(p => p.key === keyOf(x.part)) || parts[0])}: ${x.why}` : "" }))}
          other=${stays} help=${`${hints.length ? `argus has an idea for ${hints.length.toLocaleString()} of them, from the names, the properties and what the facts say.` : "Choose where each one goes, or let the rest go to one part."}${plan.total > items.length ? ` The first ${items.length.toLocaleString()} of ${plan.total.toLocaleString()} are listed.` : ""}`}>
          ${hints.length > 0 && html`<button class="btn sm" onClick=${() => setMembers(all => ({ ...all, ...Object.fromEntries(hints.map(x => [x.id, keyOf(x.part)])) }))}>Take all suggestions</button>`}<//>` : html`<${Skeleton}/>`}</div>
    <aside class="panel mg-side" aria-label="After the split"><h2>After the split</h2>
      <div class="sp-field"><span>What becomes of “${el.label}”</span><div class="seg" role="group" aria-label="The old one"><button aria-pressed=${!keep} onClick=${() => {
          setKeep(false)
          setParts(all => all.length > 1 ? all : [...all, blank("b")])
        }}>It goes away</button><button aria-pressed=${keep} onClick=${() => setKeep(true)}>It stays</button></div>
        <small>${keep ? isClass ? "The parts become kinds of it." : "The parts stand beside it." : "It is kept in the history, and the agents will not propose it again."}</small></div>
      <label>Everything else goes to<select class="field" value=${rest} onChange=${e => setRest(e.target.value)}><option value="">${stays}</option>${parts.map(p => html`<option value=${p.key}>${nameOf(p)}</option>`)}</select></label>
      <ul class="mg-what">${parts.map(p => html`<li><b>${noun(goes(`split-${p.key}`))}</b> ${goes(`split-${p.key}`) === 1 ? "goes" : "go"} to “${nameOf(p)}”.</li>`)}
        ${goes("ask") > 0 && html`<li><b>${noun(goes("ask"))}</b> ${goes("ask") === 1 ? "waits" : "wait"} in Review, with what argus suggests.</li>`}
        ${goes("") > 0 && html`<li><b>${noun(goes(""))}</b> ${goes("") === 1 ? "stays" : "stay"} in “${el.label}”.</li>`}</ul>
      ${problem && html`<div class="mg-mind" role="alert"><h3>This does not work yet</h3><p>${problem}</p></div>`}
      <p class="help">${timeView.active() ? Later : unnamed ? "Give each part a name first." : steward ? "You can undo it at any time. What moved goes back." : "An editor applies it once people agree."}</p>
      <div class="mg-act">${steward && html`<button class="btn primary" disabled=${!ready} onClick=${split}>${busy ? "Splitting" : `Split into ${parts.length}`}</button>`}
        <button class="btn ${steward ? "" : "primary"}" disabled=${!ready} onClick=${propose}>${steward ? "Propose instead" : "Propose this split"}</button></div></aside></div>`
}

// ---- a part of the ontology ------------------------------------------------------------------------------------------
// The classes in the order of the tree, each with how deep it is.
function tree(classes) {
  const kids = {}, out = []
  for (const c of classes) (kids[classes.some(p => p.id === c.parent) ? c.parent : ""] ||= []).push(c)
  const walk = (at, deep, above) => (kids[at] || []).sort((a, b) => a.label.localeCompare(b.label)).forEach(c => {
    out.push({ ...c, deep, above })
    walk(c.id, deep + 1, [...above, c.id])
  })
  walk("", 0, [])
  return out
}

function PartView({ graph }) {
  const [picked, setPicked] = useState([]), [title, setTitle] = useState(""), [keep, setKeep] = useState(false), [busy, run] = useBusy()
  const list = tree(graph.classes.filter(c => c.status === "accepted")), on = c => picked.includes(c.id), within = c => c.above.some(id => picked.includes(id))
  const state = useData(() => picked.length ? ontologyCall("PlanOntologySplit", { classes: picked }) : Promise.resolve(null), [picked.join()])
  const plan = picked.length && !state.old ? state.data : null, into = slug(title), steward = can("steward")
  const toggle = c => setPicked(all => on(c) ? all.filter(id => id !== c.id) : [...all.filter(id => !list.find(x => x.id === id)?.above.includes(c.id)), c.id])
  const split = () => run(async () => {
    const r = await act(() => ontologyCall("SplitOntology", { classes: picked, into, title: title.trim(), keep }))
    if (!r) return
    keepDone({ title: keep ? `The part is copied into ${title.trim()}.` : `The part moved into ${title.trim()}.`, id: r.changeset_id, open: r.namespace.name, name: r.namespace.title,
      text: `It has ${plural(r.copied.knowledge.entities, "entity", "entities")}, ${plural(r.copied.knowledge.facts, "fact")} and ${plural(r.copied.documents, "document")}. ${keep ? "Nothing changed here." : "Undo brings the part back here and leaves the new namespace as it is."}`, names: [] })
    go("split")
  })
  const goes = plan ? plan.goes : [], count = kind => goes.filter(x => x.kind === kind).length
  return html`<div class="mg-main"><section class="panel sp-share" aria-label="The classes"><h2>Which classes go</h2>
      <p class="help">A class takes everything below it along, with its properties, entities and facts.</p>
      <ul class="sp-tree">${list.map(c => html`<li key=${c.id} style=${`--deep: ${c.deep}`}><label><input type="checkbox" checked=${on(c) || within(c)} disabled=${within(c)} onChange=${() => toggle(c)}/>
        <span>${c.label}</span> <span class="faint small num">${plural(c.instances, "entity", "entities")}</span></label></li>`)}</ul></section>
    <aside class="panel mg-side" aria-label="After the split"><h2>After the split</h2>
      <label>Name of the new namespace<input class="field" value=${title} placeholder="for example: Product usage" onInput=${e => setTitle(e.target.value)}/></label>
      ${into && into !== title.trim() && html`<p class="help">In addresses it is called ${into}.</p>`}
      <div class="sp-field"><span>What happens here</span><div class="seg" role="group" aria-label="What happens here"><button aria-pressed=${!keep} onClick=${() => setKeep(false)}>The part leaves</button><button aria-pressed=${keep} onClick=${() => setKeep(true)}>It stays too</button></div>
        <small>${keep ? "The new namespace gets a copy, and the two change apart." : "The part is taken out of this namespace once the new one has all of it."}</small></div>
      ${!picked.length ? html`<p>Choose the classes that go.</p>` : state.error ? html`<${Empty} inside bad title="This cannot be split off">${state.error.message}<//>` : !plan ? html`<${Skeleton}/>` : html`
        <ul class="mg-what"><li><b>${plural(count("class"), "class", "classes")}</b> and <b>${plural(count("property"), "property", "properties")}</b> go: ${goes.slice(0, 8).map(x => x.label).join(", ")}${goes.length > 8 ? ` and ${goes.length - 8} more` : ""}.</li>
          <li><b>${plural(plan.entities, "entity", "entities")}</b> and <b>${plural(plan.facts, "fact")}</b> go with them, with what proves them.</li>
          <li><b>${plural(plan.documents, "document")}</b> they were read from ${plan.documents === 1 ? "is" : "are"} copied, and not read again.</li></ul>
        ${plan.both.length > 0 && html`<div class="mg-mind"><h3>On both sides afterwards</h3><ul>${plan.both.map(x => html`<li><b>${x.label}</b> <span class="dim">${x.why}</span></li>`)}</ul></div>`}`}
      <p class="help">${timeView.active() ? Later : "The new namespace gets the settings and the roles of this one."}</p>
      <div class="mg-act">${steward ? html`<button class="btn primary" disabled=${busy || !plan || !into || timeView.active()} onClick=${split}>${busy ? "Splitting" : keep ? "Copy the part" : "Split it off"}</button>` : html`<p class="help">You can look at it. To split needs the right to edit the ontology.</p>`}</div></aside></div>`
}

// What the last split did, until the page is left.
let done = null
const keepDone = d => { done = d }

function Done({ d, graph }) {
  const made = [...graph.classes, ...graph.properties].filter(x => x.status === "accepted" && d.names.includes(x.label))
  return html`<${Fate} title=${d.title} text=${d.text}>
    ${made.map(x => html`<a class="btn sm" key=${x.id} href=${href("ontology", x.id)}>Open ${x.label}</a>`)}
    ${d.open && html`<button class="btn sm primary" onClick=${() => choose(d.open)}>Open ${d.name}</button>`}
    ${d.id && can("steward") && html`<button class="btn sm" onClick=${async () => { if (await revert({ changeset_id: d.id, label: d.title })) go("split", null, { undone: "1" }) }}>Undo</button>`}<//>`
}

export function SplitView({ id, query, graph }) {
  const source = id && id !== "part" ? id : ""
  const state = useData(() => source ? ontologyCall("GetPage", { id: source }) : Promise.resolve(null), [source])
  const found = useData(() => source && query.from === "checkup" ? ontologyCall("Checkup") : Promise.resolve({ items: [] }), [source, query.from])
  useEffect(() => () => { done = null }, [])
  if (id === "part") return html`<div><${PageHead} title="Split off a part" back=${[["Split", href("split")]]} lede="It gets a namespace of its own, which you can merge back at any time."/><${PartView} graph=${graph}/></div>`
  if (!source) return html`<div>${done && !query.undone && html`<${Done} d=${done} graph=${graph}/>`}<${Start} graph=${graph}/></div>`
  return html`<${Loading} state=${state}>${page => !page || page.element.id !== source || found.old || !found.data && !found.error ? html`<${Skeleton}/>` : html`<div>
    <${PageHead} title=${`Split “${page.element.label}”`} back=${[["Split", href("split")]]}/>
    ${page.element.status !== "accepted" ? html`<${Empty} title="It is retired">Only what is in use can be split.<a class="btn" href=${href("split")}>Choose another</a><//>` : html`<${SplitOne} page=${page} graph=${graph} groups=${(found.data?.items || []).find(p => p.id === source && p.kind === "two_kinds")?.parts} key=${source}/>`}</div>`}<//>`
}
