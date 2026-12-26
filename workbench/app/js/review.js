// Review: the short list of things the agents themselves were unsure about, and the schema changes
// they made. Nothing here blocks anything. It is a to-do list, not a gate.
import { PairRow } from "./merge.js"
import { named, html, useState, api, act, reviewer, useData, Loading, Pager, Status, Conf, Quote, ClassSelect, href, go, plural, when, Empty, setStatus, factHref } from "./ui.js"
import { PageHead, KeysButton, useCursor, useKeys } from "./parts.js"
import { FactBody, Triple } from "./facts.js"
import { DuplicateItem, ContradictionItem } from "./knowledge.js"
import { useTeam, Marks } from "./team.js"
import { ActiveScore, LearnChip, LearnStrip } from "./learn.js"
import { Suggestions } from "./suggestions.js"

const KIND = { assertion: "Low confidence", audit: "Spot checks", conflict: "Conflicting values", violation: "Breaks a rule", retype: "Class in doubt", lock_conflict: "Clashes with your edits", planned_conflict: "Clashes with a planned change",
  duplicate: "Possible duplicates", contradiction: "Possibly out of date" }
const KIND_HELP = {
  assertion: "The agents extracted this but were not sure. It is live, confirm or fix it.",
  audit: "A random sample of confident facts. Your answers teach the service how far to trust its own confidence.",
  conflict: "Two sources disagree about a value that can only have one.",
  violation: "This fact does not fit the ontology as it now stands. When the only trouble is that a relation joins other kinds of things, one fact stands here for all like it. Widen the relation in the ontology and they all fit.",
  retype: "The same name was seen under two classes.",
  lock_conflict: "The agents wanted to change something you locked. Nothing was changed.",
  planned_conflict: "This works today, but not once a change you planned takes effect. The planned change won, and nothing else was changed.",
  duplicate: "Two entities that may be the same thing under two names. Strong matches are merged on their own. These need a person.",
  contradiction: "A newer fact seems to end an older one, but the agents could not act on it themselves.",
}
const decide = (id, action, extra, done) => act(() => api(`/review/items/${id}/decision`, { method: "POST", body: { action, reviewer: reviewer(), ...extra } }), done)

// The main button of the current card stands out, those of the others do not.
const CLS = on => `btn sm ${on ? "primary" : ""}`
const SAID = { accept: "Accepted", reject: "Rejected. The agents will not extract it again.", defer: "Set aside" }
const settle = (it, action) => decide(it.id, action, action === "reject" ? { reason: "not_stated" } : {}, SAID[action])
// A doubt about one fact is a plain yes or no. The others need their own buttons.
const plain = it => it && it.fact && it.kind !== "contradiction"

function Item({ it, graph, on, pick, rowRef }) {
  const [cls, setCls] = useState(it.suggested ? it.suggested.id : "")
  return html`<div class="panel body doubt ${on ? "cur" : ""}" aria-current=${on ? "true" : null} ref=${rowRef} onClick=${pick}>
    <div class="row mb1"><span class="tag flag">${KIND[it.kind] || it.kind}</span><span class="grow"></span>
      <button class="btn sm quiet" title="Take it off this list without deciding" onClick=${() => settle(it, "defer")}>Set aside</button></div>
    ${it.kind === "duplicate" && html`<${DuplicateItem} it=${it} decide=${decide} on=${on}/>`}
    ${it.kind === "contradiction" && html`<${ContradictionItem} it=${it} decide=${decide} on=${on}/>`}
    ${it.fact && it.kind !== "contradiction" && html`<div><${FactBody} f=${it.fact} properties=${graph.properties}/>
      <div class="row mt2"><button class=${CLS(on)} onClick=${() => settle(it, "accept")}>Accept</button>
        <button class="btn sm danger" onClick=${() => settle(it, "reject")}>Reject</button>
        <span class="help">or use Edit to correct it</span></div></div>`}
    ${it.kind === "retype" && it.entity && html`<div><p><a class="name" href=${href("entities", it.entity.id)}>${it.entity.name}</a> is filed as <b>${it.entity.class}</b>${it.suggested ? html`, but it was also described as <b>${it.suggested.label}</b>` : ""}.</p>
      <div class="row mt2"><${ClassSelect} classes=${graph.classes} value=${cls} onChange=${setCls} any="Choose a class"/>
        <button class=${CLS(on)} disabled=${!cls} onClick=${() => decide(it.id, "edit", { edit: { class_id: cls } }, "Changed the class")}>Use this class</button>
        <button class="btn sm" onClick=${() => decide(it.id, "reject", {}, `Kept as ${it.entity.class}`)}>Keep ${it.entity.class}</button></div></div>`}
    ${it.kind === "planned_conflict" && html`<div><p>The agents proposed: <b>${it.text}</b></p><p class="help">${it.payload.error}</p>
      <div class="row mt2"><button class=${CLS(on)} onClick=${() => decide(it.id, "reject", {}, "Kept the planned change. This will not be proposed again.")}>Keep the planned change</button>
        <button class="btn sm" title="Works once the planned change no longer stands in the way" onClick=${() => decide(it.id, "accept", {}, "Applied")}>Try it again</button></div></div>`}
    ${it.kind === "lock_conflict" && html`<div><p>The agents proposed: <b>${it.text}</b></p>
      <div class="row mt2"><button class=${CLS(on)} onClick=${() => decide(it.id, "accept", {}, "Applied")}>Apply it anyway</button>
        <button class="btn sm" onClick=${() => decide(it.id, "reject", {}, "Kept your version. It will not be proposed again.")}>Keep my version</button></div></div>`}
  </div>`
}

function Queue({ query, graph }) {
  const kind = query.kind || "", offset = +(query.offset || 0), limit = 20
  const state = useData(() => api("/ui/queue", { params: { kind, offset, limit } }), [kind, offset])
  const items = state.data ? state.data.items : [], list = useCursor(items.length, "doubt"), it = items[list.cur]
  useKeys([
    ...list.keys,
    [["a"], "Accept", () => plain(it) && settle(it, "accept")],
    [["x"], "Reject", () => plain(it) && settle(it, "reject")],
    [["s"], "Set aside", () => it && settle(it, "defer")],
  ])
  return html`<${Loading} state=${state}>${d => {
    const kinds = d.facets.kind, total = Object.values(kinds).reduce((a, b) => a + b, 0)
    return html`<div>
      <div class="toolbar"><div class="seg"><button aria-pressed=${!kind} onClick=${() => go("review", null, { tab: "doubts" })}>All<span class="n">${total}</span></button>
        ${Object.keys(KIND).filter(k => kinds[k]).map(k => html`<button aria-pressed=${kind === k} onClick=${() => go("review", null, { tab: "doubts", kind: k })}>${KIND[k]}<span class="n">${kinds[k]}</span></button>`)}</div><span class="grow"></span><${KeysButton}/></div>
      ${kind && html`<p class="help mb2">${KIND_HELP[kind]}</p>`}
      ${d.items.length ? html`<div class="stack">${items.map((x, i) => html`<${Item} key=${x.id} it=${x} graph=${graph} on=${i === list.cur} pick=${() => list.set(i)} rowRef=${list.ref(i)}/>`)}</div>`
        : html`<${Empty} title="Nothing needs a look">The agents have no open doubts. You can still browse the facts and correct anything you spot.<//>`}
      <${Pager} total=${d.total} offset=${offset} limit=${limit} noun="item" onChange=${o => go("review", null, { tab: "doubts", kind, offset: o })}/></div>`
  }}<//>`
}

const SET_STATUS = { applied: "Live, not reviewed", partially_reviewed: "Live, partly reviewed", reviewed: "Reviewed", accepted: "Applied", rejected: "Rejected", reverted: "Undone", proposed: "Waiting for a decision", partially_decided: "Partly decided" }
const OP_TAG = { applied: "UNREVIEWED", proposed: "UNREVIEWED", accepted: "ACCEPTED", edited: "REVIEWED", rejected: "REJECTED" }
const REJECT = { not_relevant: "Not relevant to us", duplicate: "Duplicates something else", wrong_type: "Wrong kind of thing", other: "Another reason" }

function ChangeSet({ id, graph }) {
  const state = useData(() => api(`/ui/changesets/${id}`), [id])
  const post = (body, done) => act(() => api(`/changesets/${id}/decisions`, { method: "POST", body: { reviewer: reviewer(), ...body } })
    .then(r => {
      if (r.failed && r.failed.length) throw new Error(r.failed[0].error)
      return r
    }), done)
  const [rename, setRename] = useState(null)
  return html`<${Loading} state=${state}>${cs => {
    const open = ["applied", "partially_reviewed", "proposed", "partially_decided"].includes(cs.status)
    const todo = cs.ops.filter(o => o.status === "applied" || o.status === "proposed")
    return html`<div>
      <div class="row mb2"><div class="grow"><h2>${cs.rationale || cs.kind}${cs.method ? ` with ${cs.method}` : ""}</h2>
        <span class="dim small">${SET_STATUS[cs.status] || cs.status}, by ${named(cs.author)} ${when(cs.created_at)}${cs.version_after ? `, made version ${cs.version_after}` : ""}</span></div>
        ${open && todo.length > 0 && html`<button class="btn primary" onClick=${() => post({ accept_rest: true }, `Accepted the remaining ${plural(todo.length, "change")}`)}>Accept the remaining ${todo.length}</button>`}</div>
      <div class="panel"><table class="list"><thead><tr><th>Change</th><th style="width:38%">Seen in</th><th>Confidence</th><th>Decision</th></tr></thead><tbody>
        ${cs.ops.map(o => {
          const can = open && (o.status === "applied" || o.status === "proposed"), adds = o.op.op === "add_class" || o.op.op === "add_property"
          return html`<tr key=${o.id} class=${o.status === "rejected" || o.status === "skipped" ? "gone" : ""}>
          <td>${o.target_kind ? html`<a class="name" href=${href("ontology", o.target)}>${o.text}</a>` : html`<span class="name">${o.text}</span>`}
            ${o.op.definition && html`<div class="def">${o.op.definition}</div>`}
            ${o.note && html`<div class="help">${o.note}</div>`}
            ${rename === o.id && html`<form class="row mt1" onSubmit=${e => {
              e.preventDefault()
              const v = e.target.elements.label.value.trim()
              if (v) post({ decisions: [{ op_id: o.id, action: "edit", op: { label: v } }] }, `Renamed to “${v}”`).then(() => setRename(null))
            }}>
              <input class="field" name="label" value=${o.op.label} aria-label="New name"/><button class="btn sm primary">Save name</button><button type="button" class="btn sm quiet" onClick=${() => setRename(null)}>Cancel</button></form>`}</td>
          <td>${o.evidence.slice(0, 1).map(ev => html`<${Quote} ev=${ev}/>`)}${o.support > 1 && html`<span class="faint small">seen ${o.support} times</span>`}</td>
          <td><${Conf} value=${o.confidence}/></td>
          <td class="decide">${can ? html`<div class="row g1 oneline"><button class="btn sm" onClick=${() => post({ decisions: [{ op_id: o.id, action: "accept" }] }, "Accepted")}>Accept</button>
              ${adds && html`<button class="btn sm" onClick=${() => setRename(o.id)}>Rename</button>`}
              <select class="field small" style="width:6.5rem" value="" aria-label="Reject" onChange=${e => e.target.value && post({ decisions: [{ op_id: o.id, action: "reject", reason: e.target.value }] }, "Rejected and undone. It will not be proposed again.")}>
                <option value="">Reject</option>${Object.entries(REJECT).map(([k, v]) => html`<option value=${k}>${v}</option>`)}</select></div>`
            : OP_TAG[o.status] ? html`<${Status} status=${OP_TAG[o.status]}/>` : html`<span class="dim small">${o.status}</span>`}</td></tr>`
        })}
      </tbody></table></div></div>`
  }}<//>`
}

function ChangeSets({ id, graph }) {
  const state = useData(() => api("/ui/changesets"), [])
  return html`<${Loading} state=${state}>${list => {
    const sets = list.filter(c => c.kind === "discovery" || c.kind === "curator")
    const cur = id || (sets[0] && sets[0].id)
    if (!sets.length) return html`<${Empty} title="No schema changes yet">When the agents propose classes or properties from new sources, they are applied at once and listed here for you to confirm or correct.<//>`
    return html`<div class="hist"><div class="versions">${sets.map(c => html`<button aria-pressed=${c.id === cur} onClick=${() => go("review", c.id, { tab: "schema" })}>
        <b>${c.version_after ? "v" + c.version_after : "draft"}</b><small>${SET_STATUS[c.status] || c.status}</small><small>${plural(c.op_count, "change")}, ${when(c.created_at)}</small></button>`)}</div>
      <div>${cur && html`<${ChangeSet} id=${cur} graph=${graph} key=${cur}/>`}</div></div>`
  }}<//>`
}

// ---- what to review next: everything unreviewed, ordered by uncertainty, impact and known trouble -------
const NKIND = { fact: "Facts", entity: "Entities", class: "Classes", property: "Properties" }

function Score({ it }) {
  const p = it.parts
  return html`<div class="score" title=${`Score ${it.score} of 100\nUncertainty ${p.uncertainty} (weight 0.45)\nImpact ${p.impact} (weight 0.25)\nRisk ${p.risk} (weight 0.30)`}>
    <b class="num">${it.score}</b><i><u style="width:${45 * p.uncertainty}%" class="s-u"></u><u style="width:${25 * p.impact}%" class="s-i"></u><u style="width:${30 * p.risk}%" class="s-r"></u></i></div>`
}

function NextItem({ it, graph, me, on, pick, rowRef }) {
  const take = () => act(() => api("/ui/team/assign", { method: "POST", body: { items: [{ kind: it.kind, id: it.id }], assignee: me } }), "It is yours")
  const thing = it.entity || it.element
  return html`<div class="panel next ${on ? "cur" : ""}" aria-current=${on ? "true" : null} ref=${rowRef} onClick=${pick}>${it.learn ? html`<${ActiveScore} it=${it}/>` : html`<${Score} it=${it}/>`}
    <div class="slim">
      <div class="row tight-row"><span class="tag class">${it.kind}</span><${LearnChip} it=${it}/>${it.spot && html`<span class="tag spot" title="Drawn at random. Spot checks tell the service how right the facts it does not suspect are.">spot check</span>`}${it.reasons.map(r => html`<span class="tag why">${r}</span>`)}<span class="grow"></span>
        ${it.owner && html`<span class="faint small">owner ${named(it.owner)}</span>`}${thing && html`<${Marks} kind=${it.kind} id=${it.id} label=${thing.name || thing.label}/>`}
        ${me && it.assignee !== me && html`<button class="btn sm quiet" onClick=${take}>Take it</button>`}</div>
      ${it.fact && html`<${FactBody} f=${it.fact} properties=${graph.properties}/>`}
      ${it.entity && html`<div><a class="name" href=${href("entities", it.entity.id)}>${it.entity.name}</a> <a class="tag class" href=${href("ontology", it.entity.class_id)}>${it.entity.class}</a>
        <span class="dim small"> ${plural(it.entity.facts, "fact")}${it.entity.aliases.length ? `, also called ${it.entity.aliases.slice(0, 3).join(", ")}` : ""}</span></div>`}
      ${it.element && html`<div><a class="name" href=${href("ontology", it.element.id)}>${it.element.label}</a> <span class="dim small">${it.element.hint}</span>
        <div class="def">${it.element.definition || html`<span class="faint">No definition yet.</span>`}</div></div>`}
      <div class="row decide-row"><button class=${CLS(on)} onClick=${() => verdict(it, "ACCEPTED")}>Accept</button>
        <button class="btn sm danger" onClick=${() => verdict(it, "REJECTED")}>Reject</button>
        ${thing && html`<a class="btn sm quiet" href=${href(it.entity ? "entities" : "ontology", it.id)}>Open to check or fix</a>`}</div>
    </div></div>`
}
const verdict = (it, review) => setStatus(it.kind, it.id, review, review === "REJECTED" ? "Rejected. The agents will not propose it again." : "Accepted")

const WHY = {
  active: html`Ordered so that a minute of your time removes the most doubt. For a fact the score adds the chance it is wrong, weighed by what depends on it <i class="sw s-u"></i>, what your answer would teach about similar facts <i class="sw s-l"></i>, and known trouble such as a conflict or a single source <i class="sw s-r"></i>.`,
  classic: html`The score adds how unsure the agents were <i class="sw s-u"></i>, how much depends on the item <i class="sw s-i"></i>, and known trouble such as a conflict or a single source <i class="sw s-r"></i>.`,
}

function Next({ query, graph }) {
  const t = useTeam()
  const scope = query.scope || "all", kind = query.kind || "", offset = +(query.offset || 0), limit = 15, order = query.order || ""
  const state = useData(() => api("/ui/team/queue", { params: { scope, kind, offset, limit, order: order || "active" } }), [scope, kind, offset, order, t.me && t.me.name])
  const set = patch => go("review", null, { scope, kind, order, ...patch })
  const me = t.me && t.me.member ? t.me.name : ""
  const items = state.data ? state.data.items : [], list = useCursor(items.length, "item"), it = items[list.cur]
  useKeys([
    ...list.keys,
    [["a"], "Accept", () => it && verdict(it, "ACCEPTED")],
    [["x"], "Reject", () => it && verdict(it, "REJECTED")],
    [["o"], "Open to check or fix", () => { if (it) location.hash = it.fact ? factHref(it.id) : href(it.entity ? "entities" : "ontology", it.id) }],
  ])
  return html`<${Loading} state=${state}>${d => {
    const kinds = d.facets.kind, total = Object.values(kinds).reduce((a, b) => a + b, 0)
    return html`<div>
      <div class="toolbar"><div class="seg" role="group" aria-label="Kind"><button aria-pressed=${!kind} onClick=${() => set({ kind: "" })}>All<span class="n">${total}</span></button>
          ${Object.keys(NKIND).filter(k => kinds[k]).map(k => html`<button aria-pressed=${kind === k} onClick=${() => set({ kind: k })}>${NKIND[k]}<span class="n">${kinds[k]}</span></button>`)}</div>
        <select class="field" aria-label="Whose" value=${scope} onChange=${e => set({ scope: e.target.value })}><option value="all">Everyone's</option><option value="mine">Mine, or in a class I own</option><option value="unassigned">Not assigned</option></select>
        <span class="grow"></span><${KeysButton}/></div>
      ${items.length ? html`<div class="stack">${items.map((x, i) => html`<${NextItem} key=${x.id} it=${x} graph=${graph} me=${me} on=${i === list.cur} pick=${() => list.set(i)} rowRef=${list.ref(i)}/>`)}</div>`
        : html`<${Empty} title=${scope === "mine" ? "Nothing of yours is waiting" : "Everything has been reviewed"}>${scope === "mine" ? "Nothing unreviewed is assigned to you or sits in a class you own. Look at everyone's queue to help out." : "New sources will add to this list."}<//>`}
      <${Pager} total=${d.total} offset=${offset} limit=${limit} noun="item" onChange=${o => set({ offset: o })}/>
      <details class="more"><summary>How this order works</summary><p class="help">${WHY[d.order] || WHY.classic}</p>
        <${LearnStrip} learned=${d.learned} order=${d.order} onOrder=${o => set({ order: o, offset: 0 })}/></details></div>`
  }}<//>`
}

// ---- conflicts: where the data disagrees with itself ---------------------------------------------------
function ValueGroup({ g }) {
  const keep = f => act(() => api("/review/tags/bulk", { method: "POST", body: { items: [{ kind: "fact", id: f.id, review: "ACCEPTED", reviewer: reviewer() },
    ...g.facts.filter(x => x.id !== f.id).map(x => ({ kind: "fact", id: x.id, review: "REJECTED", reviewer: reviewer() }))] } }), "Kept that one and rejected the rest")
  return html`<div class="panel body"><div class="row mb1"><a class="name" href=${href("entities", g.subject.id)}>${g.subject.name}</a><span class="dim">${g.property.label}</span><span class="grow"></span><span class="faint small">${g.why}</span></div>
    ${g.facts.map(f => html`<div class="versus"><div class="slim"><${Triple} f=${f}/><div class="row mt1"><${Conf} value=${f.confidence}/><${Marks} kind="fact" id=${f.id} label=${`${g.subject.name}, ${g.property.label}`}/></div>
        ${(f.evidence || []).slice(0, 1).map(ev => html`<${Quote} ev=${ev} factId=${f.id}/>`)}</div>
      <button class="btn sm" onClick=${() => keep(f)}>Keep this one</button></div>`)}</div>`
}

function Conflicts() {
  const state = useData(() => api("/ui/team/conflicts"), [])
  const merge = (a, b) => act(() => api("/ui/entities/merge", { method: "POST", body: { target: a.id, sources: [b.id], reviewer: reviewer() } }), `Merged “${b.name}” into “${a.name}”`)
  const apart = (a, b) => act(() => api("/ui/entities/not-duplicate", { method: "POST", body: { a: a.id, b: b.id, reviewer: reviewer() } }), "Noted. The agents will keep these two apart.")
  return html`<${Loading} state=${state}>${d => !d.total ? html`<${Empty} title="No conflicts">No value contradicts another, no two entities look like the same thing, and no two classes share a name.<//>` : html`<div class="stack loose">
    ${d.values.length + d.contradictions.length > 0 && html`<section><h2>Facts that cannot all be true <span class="dim num">${d.values.length + d.contradictions.length}</span></h2>
      <p class="help mt1 mb2">Read the sources and keep the right one. The others are rejected and the agents learn from it.</p>
      <div class="stack">${[...d.values, ...d.contradictions].map(g => html`<${ValueGroup} g=${g}/>`)}</div></section>`}
    ${d.duplicates.length > 0 && html`<section><h2>Entities that may be the same thing <span class="dim num">${d.duplicates.length}</span></h2>
      <p class="help mt1 mb2">Merging moves the facts and mentions over and keeps the other name as an alias. Saying they are different stops the agents from merging them later.</p>
      <div class="panel"><table class="list"><tbody>${d.duplicates.map(p => html`<tr><td><a class="name" href=${href("entities", p.a.id)}>${p.a.name}</a> <span class="tag class">${p.a.class}</span></td>
        <td><a class="name" href=${href("entities", p.b.id)}>${p.b.name}</a> <span class="tag class">${p.b.class}</span></td><td class="num dim" title="How alike the names are">${Math.round(p.score * 100)}% alike</td>
        <td class="decide"><button class="btn sm" onClick=${() => merge(p.a, p.b)}>Merge into ${p.a.name.length > 18 ? "the first" : p.a.name}</button> <button class="btn sm quiet" onClick=${() => apart(p.a, p.b)}>Different</button></td></tr>`)}</tbody></table></div></section>`}
    ${d.schema.length > 0 && html`<section><h2>Classes and properties that overlap <span class="dim num">${d.schema.length}</span></h2>
      <p class="help mt1 mb2">Compare them to see what a merge would move. <a class="link" href=${href("merge")}>The merge screen</a> has the merges made so far.</p>
      <div class="panel mg-list">${d.schema.map(p => html`<${PairRow} p=${p} key=${p.a.id + p.b.id}/>`)}</div></section>`}
    ${d.locks.length > 0 && html`<section><h2>Agent changes that clash with a person's edit <span class="dim num">${d.locks.length}</span></h2>
      <p class="help mt1 mb2">Nothing was changed. <a class="link" href=${href("review", null, { tab: "doubts", kind: "lock_conflict" })}>Decide them in the agents' doubts</a>.</p>
      ${d.locks.map(l => html`<div class="row line">${l.text}<span class="faint small">${when(l.at)}</span></div>`)}</section>`}
  </div>`}<//>`
}

// What each tab is for, and what it shows. The tabs themselves are in screens.js.
const TABS = {
  next: ["A to-do list, not a gate. Everything here is live already, and the first item is the one most worth a look.", Next],
  suggestions: ["Facts that agents ask for. They are not in the graph, and only your Accept puts them there.", Suggestions],
  doubts: ["What the agents were unsure about while they read. It is live, and your answer settles it.", Queue],
  conflicts: ["Where the data disagrees with itself. Pick what is right.", Conflicts],
  schema: ["The classes and properties that agents added. They are live, and here you confirm or undo them.", ChangeSets],
}
export function ReviewView({ id, query, graph }) {
  const tab = TABS[query.tab] ? query.tab : id ? "schema" : "next", [lede, Tab] = TABS[tab]
  return html`<div><${PageHead} title="Review" lede=${lede}/><${Tab} id=${id} query=${query} graph=${graph} key=${tab}/></div>`
}
