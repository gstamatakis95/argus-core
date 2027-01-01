// Themes: groups of entities that are closely linked by facts, in levels from broad to fine. argus finds them itself and
// finds them again when facts change. This screen shows the themes of a level and what each one says.
import { html, useState, useMemo, useData, knowledgeCall, Loading, Empty, Pager, Quote, href, go, plural, when, can, act, ModelPick, stepsOf } from "./ui.js"
import { PageHead } from "./parts.js"
import { useWidth, useTip, pressed, shade, Shades, fit } from "./pictures.js"

const PER_PAGE = 50
const levelName = (n, all) => all === 1 ? "All themes" : n === 0 ? "Broadest" : n === all - 1 ? "Finest" : `Level ${n}`
const sizes = t => `${plural(t.size, "entity", "entities")}, ${plural(t.facts, "fact")} from ${plural(t.documents, "document")}`

// Puts circles close together around the middle, the large ones first: each goes to the nearest free place on a spiral.
function packed(radii) {
  const placed = []
  for (const r of radii) {
    let x = 0, y = 0
    for (let a = 0; placed.some(c => Math.hypot(c.x - x, c.y - y) < c.r + r + 3); a += .15) {
      x = 3.2 * a * Math.cos(a) * 1.6
      y = 3.2 * a * Math.sin(a)
    }
    placed.push({ x, y, r })
  }
  return placed
}

// Every theme as a circle, as large as its number of entities and as dark as its rating.
export function Circles({ list }) {
  const [frame, width] = useWidth(), [tip, box] = useTip()
  const order = useMemo(() => [...list].sort((a, b) => b.size - a.size), [list])
  const at = useMemo(() => packed(order.map(t => 14 + 9 * Math.sqrt(Math.min(t.size, 400)))), [order])
  const left = Math.min(...at.map(c => c.x - c.r)) - 4, top = Math.min(...at.map(c => c.y - c.r)) - 4
  const w = Math.max(...at.map(c => c.x + c.r)) + 4 - left, h = Math.max(...at.map(c => c.y + c.r)) + 4 - top, scale = Math.min(1, (width || w) / w)
  return html`<div class="pic th-pic" ref=${frame}><svg width=${w * scale} height=${h * scale} viewBox=${`${left} ${top} ${w} ${h}`} role="group" aria-label="The themes as circles">${order.map((t, i) => {
    const c = at[i], words = fit(t.hubs[0].name, 1.8 * c.r)
    return html`<g key=${t.id} class="th-circle" ...${pressed(`${t.title}, ${sizes(t)}`, () => go("themes", t.id))} ...${tip(t.title, sizes(t), `Rating ${t.rating} of 10`)}>
      <circle cx=${c.x} cy=${c.y} r=${c.r} fill=${shade(t.rating / 10)}/>
      ${c.r > 24 && html`<text x=${c.x} y=${c.y} dy=".35em" text-anchor="middle" class=${t.rating > 6.5 ? "on" : ""}>${words}</text>`}</g>`
  })}</svg>${box}</div>
  <${Shades} label="A circle is as large as its number of entities. Colour is the rating:" from="low" to="high"/>`
}

const Row = ({ t }) => html`<li key=${t.id}><div><a class="link" href=${href("themes", t.id)}>${t.title}</a><span class="dim small">${sizes(t)}</span></div>
  <span class="num" title="How much its facts weigh beside those of the largest theme, 0 to 10">${t.rating}</span></li>`

// When the themes were found, and whether facts came in since.
const Found = ({ d }) => html`<p class="small dim">${d.made_at ? `Found ${when(d.made_at)}. ` : ""}${d.current ? "They are up to date with the facts." : "New facts have come in since. They join the themes shortly."}</p>`

function List({ query }) {
  const level = Math.max(0, +query.level || 0), offset = +query.offset || 0
  const state = useData(() => knowledgeCall("ListThemes", { level, offset, limit: PER_PAGE }), [level, offset])
  return html`<${Loading} state=${state}>${d => {
    const levels = d.levels.length, to = q => go("themes", null, { level: level || undefined, ...q })
    return html`<${PageHead} title="Themes" lede="Groups of entities that are closely linked by facts, from broad to fine."/>
      ${!levels ? html`<${Empty} title="No themes yet">A theme needs facts that link entities to each other. Add sources, and argus finds the themes by itself.<//>` : html`<div class="th-all">
        ${levels > 1 && html`<div class="row"><div class="seg" role="group" aria-label="Level">${d.levels.map((n, i) => html`<button type="button" aria-pressed=${i === level} onClick=${() => go("themes", null, { level: i || undefined })}>${levelName(i, levels)} <span class="n">${n}</span></button>`)}</div></div>`}
        <section class="panel body"><${Circles} list=${d.items}/></section>
        <section class="panel"><div class="th-head small dim"><span>${plural(d.total, "theme")} of ${plural(d.entities, "linked entity", "linked entities")}</span><span>Rating</span></div>
          <ul class="th-list">${d.items.map(t => html`<${Row} t=${t}/>`)}</ul></section>
        <${Pager} total=${d.total} offset=${offset} limit=${PER_PAGE} noun="theme" onChange=${o => to({ offset: o || undefined })}/>
        <${Found} d=${d}/></div>`}`
  }}<//>`
}

// One finding with its passages folded away.
function Finding({ f }) {
  const [open, setOpen] = useState(false)
  return html`<li><p class=${f.past ? "dim" : ""}>${f.text}</p>
    <div class="row small">${f.quotes.length > 0 && html`<button class="link" aria-expanded=${open} onClick=${() => setOpen(!open)}>${open ? "Hide the sources" : plural(f.documents, "source")}</button>`}
      <a class="link" href=${href("entities", f.entity_id)}>Open the entity</a></div>
    ${open && html`<div class="inset">${f.quotes.map(q => html`<${Quote} ev=${q} factId=${f.fact_ids[0]}/>`)}${f.documents > f.quotes.length && html`<p class="faint small">and ${plural(f.documents - f.quotes.length, "more document")}</p>`}</div>`}</li>`
}

const Findings = ({ list }) => html`<ol class="th-findings">${list.map(f => html`<${Finding} f=${f}/>`)}</ol>`

// The report that a model wrote, and the button that asks for one. What the facts say by themselves stands below it.
function Report({ t }) {
  const [busy, setBusy] = useState(false), w = t.written
  const write = async () => {
    setBusy(true)
    await act(() => knowledgeCall("WriteThemeReport", { id: t.id }), "The report is written")
    setBusy(false)
  }
  const ask = t.can_write && can("curate")
  if (!w && !ask) return null
  return html`<section class="panel body th-written">
    <div class="row"><h2 class="grow">${w ? w.title : "A report by a model"}</h2>
      ${ask && html`<${ModelPick} bare steps=${stepsOf("WriteThemeReport")}/><button class="btn sm" disabled=${busy} title="A model reads the facts inside this theme. This costs." onClick=${write}>${busy ? "The model is writing" : w ? "Write again" : "Have a model write it"}</button>`}</div>
    ${w ? html`<p>${w.summary}</p><p class="small"><b>Matters ${w.rating} of 10.</b> ${w.why}</p><${Findings} list=${w.findings}/><p class="small faint">Written by ${w.model}, ${when(w.made_at)}. Every finding rests on facts of this theme.</p>`
      : html`<p class="dim">${t.outdated ? "The facts have changed since a model wrote about this theme, so its report is no longer shown." : "A language model can put what the facts say into a title, a summary and findings. Each finding names its facts."}</p>`}</section>`
}

function One({ id }) {
  const state = useData(() => knowledgeCall("GetTheme", { id }), [id]), [all, setAll] = useState(false)
  return html`<${Loading} state=${state}>${t => html`<${PageHead} back=${[["Themes", href("themes")], ...t.above.map(x => [x.title, href("themes", x.id)])]} title=${t.title} lede=${t.summary}>
      <a class="btn" href=${href("graph", null, { focus: t.members[0].id })}>Show in graph</a><//>
    <div class="two"><div class="th-all"><${Report} t=${t}/>
      <section class="panel body"><h2>What it says</h2>${t.findings.length ? html`<${Findings} list=${t.findings}/>` : html`<p class="dim">No fact inside it can be told in a sentence.</p>`}</section>
      ${t.inside.length > 0 && html`<section class="panel body"><h2>The finer themes inside</h2><${Circles} list=${t.inside}/><ul class="th-list">${t.inside.map(x => html`<${Row} t=${x}/>`)}</ul></section>`}</div>
      <div class="th-all"><section><h3>Rating ${t.rating} of 10</h3><p class="dim small">How much its facts weigh beside those of the largest theme. A fact that only hangs one entity on counts little.</p></section>
        ${t.kinds.length > 0 && html`<section><h3>Made of</h3><ul class="th-plain">${t.kinds.map(k => html`<li class="row"><span class="grow">${k.label}</span><span class="num dim">${k.n}</span></li>`)}</ul></section>`}
        <section><h3>${plural(t.size, "entity", "entities")}</h3><ul class="th-plain">${t.members.slice(0, all ? undefined : 15).map(m => html`<li><a class="link" href=${href("entities", m.id)}>${m.name}</a> <span class="faint small">${m.class}</span></li>`)}</ul>
          ${t.members.length > 15 && html`<button class="link small" onClick=${() => setAll(!all)}>${all ? "Show fewer" : `Show ${t.members.length - 15} more`}</button>`}
          ${all && t.size > t.members.length && html`<p class="faint small">These are the most linked ones.</p>`}</section>
        <${Found} d=${t}/></div></div>`}<//>`
}

// The themes that an entity is in, for its page.
export function ThemesOf({ entityId }) {
  const list = useData(() => knowledgeCall("ListThemes", { entity_id: entityId }), [entityId]).data?.items || []
  return list.length > 0 && html`<section><h3>Themes</h3><ul class="th-plain">${list.map(t => html`<li><a class="link" href=${href("themes", t.id)}>${t.title}</a> <span class="faint small">${plural(t.size, "entity", "entities")}</span></li>`)}</ul></section>`
}

export const ThemesView = ({ id, query }) => id ? html`<${One} id=${id}/>` : html`<${List} query=${query}/>`
