// The pictures of the screen Clusters: the map, the growth over time, how alike the topics are, and how they split and
// join when their number changes. What is picked in one of them is picked in all, and stands beside them in detail. The
// pictures ask for small summaries only, so they are as fast with a million documents as with a hundred.
import { html, useData, useState, Loading, href, plural } from "./ui.js"
import { call, viewOf, settings, titleOf, number, MEASURES, given } from "./clusterparts.js"
import { ClusterMap } from "./clustermap.js"
import { Columns, Spark, Rows, Grid, Curve, Flow, STEPS, Share, many } from "./pictures.js"

const usePicture = (method, query, id = "", more = {}) => useData(() => call(method, { view: viewOf(query), id, ...more }), [method, id, JSON.stringify([settings(query), more])])

// ---- the map --------------------------------------------------------------------------------------------------------
function MapOf({ d, query, set, pick }) {
  const inside = query.in || "", state = usePicture("GetClusterMap", query, inside), back = () => set({ in: "" })
  const enter = s => set({ in: s.id, on: s.id })
  const known = inside && find(d, inside), topic = known?.topicId && find(d, known.topicId)
  const path = html`<nav class="cmap-path" aria-label="Where the map is">${inside ? html`<button type="button" class="link" onClick=${back}>All topics</button>
      ${topic && html`<i>›</i><button type="button" class="link" onClick=${() => enter(topic)}>${topic.name}</button>`}<i>›</i><span>${known?.name || "One cluster"}</span>` : html`<span class="dim">Close together means alike. Double-click to look inside.</span>`}</nav>`
  if (state.error?.code === "not_found") return html`<div class="cl-tools">${path}</div><p class="dim">With these settings there is no such cluster. Go back to all topics.</p>`
  return html`<${Loading} state=${state}>${m => html`<${ClusterMap} map=${m} on=${query.on} onPick=${pick} onEnter=${enter} tone=${query.tone} onTone=${tone => set({ tone: tone === "size" ? "" : tone })} path=${path}/>
    ${m.dots?.length === 1 && !m.spots?.length && html`<p class="small dim">All ${many(m.dots[0].documents)} documents have the same wording and differ only in the marked places.</p>`}
    ${m.moreSpots > 0 && html`<p class="small dim">${plural(m.moreSpots, "smaller pattern")} not drawn.</p>`}`}<//>`
}

// ---- over time ------------------------------------------------------------------------------------------------------
const DAY = 24 * 60 * 60 * 1000
const SPANS = [["", "All time"], ["90", "90 days"], ["30", "30 days"], ["7", "7 days"]]
const sinceOf = days => days ? { since: new Date(Math.floor(Date.now() / DAY - +days) * DAY).toISOString() } : {}

export function Growth({ query, id, on, pick, own, set }) {
  const state = usePicture("GetClusterGrowth", query, id, sinceOf(query.days))
  return html`<div class="cl-tools"><div class="seg" role="group" aria-label="Time">${SPANS.map(([days, label]) => html`<button type="button" aria-pressed=${(query.days || "") === days} onClick=${() => set({ days })}>${label}</button>`)}</div>
      ${pick && html`<div class="seg" role="group" aria-label="Height of the rows">${[["", "One scale"], ["own", "Each its own"]].map(([v, label]) => html`<button type="button" aria-pressed=${(own || "") === v} onClick=${() => set({ rows: v })}>${label}</button>`)}</div>`}</div>
    <${Loading} state=${state}>${g => g.starts?.length ? html`<h3>Documents ${id ? "of it" : "of all topics"}, by ${STEPS[g.step]}</h3><${Columns} starts=${g.starts} counts=${numbers(g.documents, g)} step=${g.step} label="Documents over time"/>
      ${g.earlier > 0 && html`<p class="small dim">${plural(g.earlier, "older document")} not drawn.</p>`}
      ${pick && html`<h3>${id ? "Each pattern" : "Each topic"}${own ? ", its highest column as tall as the row" : ", all with one scale"}</h3><${Rows} starts=${g.starts} step=${g.step} own=${!!own} on=${on} onPick=${rowId => pick({ id: rowId })}
        rows=${(g.growth || []).map(r => ({ id: r.id, name: r.name, total: r.documents, counts: numbers(r.came, g) }))}/>`}`
      : html`<p class="dim">No documents in this time.</p>`}<//>`
}

// Zeros at the end of a list may be missing in an answer.
const numbers = (list, g) => g.starts.map((_, i) => list?.[i] || 0)

// ---- how alike ------------------------------------------------------------------------------------------------------
function Alike({ d, query, pick }) {
  const state = usePicture("GetClusterMap", query)
  return html`<${Loading} state=${state}>${m => m.spots?.length > 1 ? html`<p class="small dim cl-text">A dark square means that two topics have much in common. Topics that are alike stand next to each other, so a dark block is a group that could be one topic.</p>
    <${Grid} things=${m.spots.map(s => ({ id: s.id, name: s.name }))} half=${m.spots.flatMap((_, i) => m.spots.slice(i + 1)).map((_, i) => m.apart?.[i] || 0)} on=${query.on} onPick=${id => pick({ id })}/>`
    : html`<p class="dim">There is only one topic, so there is nothing to compare.</p>`}<//>`
}

// ---- the number of topics -------------------------------------------------------------------------------------------
// The levels of a tree of subjects, and how the documents spread from one to the next.
function Levels({ d, query, set }) {
  const state = usePicture("GetClusterLevels", query)
  return html`<${Loading} state=${state}>${l => {
    const levels = l.levels || [], at = levels.findIndex(x => x.level === d.view.level)
    return levels.length > 1 ? html`<h3>From the broadest subjects to the narrowest</h3><p class="small dim cl-text">Each column is a level of the tree, and the bands are the documents. A subject that ends early goes on as itself.</p>
      <${Flow} columns=${levels.map(x => x.groups.map(g => ({ name: g.name, total: g.documents || 0 })))} heads=${levels.map(x => `Level ${x.level}`)} on=${at} onPick=${i => set({ level: levels[i].level, on: "", in: "" })}
        flows=${(l.flows || []).map(f => ({ level: f.level || 0, from: f.from || 0, to: f.to || 0, n: f.documents }))}/>` : html`<p class="dim">The subjects have only one level.</p>`
  }}<//>`
}

function Numbers({ d, query, set }) {
  const state = usePicture("GetClusterLevels", query), now = (d.topics || []).length
  return html`<${Loading} state=${state}>${l => {
    const trials = (l.trials || []).map(t => [t.topics, t.separation || 0]), levels = l.levels || [], at = levels.findIndex(x => x.topics === now)
    return html`${trials.length > 1 && html`<h3>How clearly the topics are apart, for each number of topics</h3>
        <${Curve} points=${trials} mark=${{ [l.suggested]: "Suggested" }} on=${now} onPick=${topics => set({ topics })} label="Separation" tell=${n => plural(n, "topic")}/>`}
      ${levels.length > 1 && html`<h3>How the topics split and join</h3><p class="small dim cl-text">Each column is a number of topics, and the bands are the documents they share. Strong bands are topics that stay together. Many weak ones mean that the number is too high.</p>
        <${Flow} columns=${levels.map(x => x.groups.map(g => ({ name: g.name, total: g.documents || 0 })))} heads=${levels.map(x => plural(x.topics, "topic"))} on=${at} onPick=${i => set({ topics: levels[i].topics })}
          flows=${(l.flows || []).map(f => ({ level: f.level || 0, from: f.from || 0, to: f.to || 0, n: f.documents }))}/>`}
      ${trials.length < 2 && levels.length < 2 && html`<p class="dim">There are too few different documents to compare numbers of topics.</p>`}`
  }}<//>`
}

// ---- what is picked -------------------------------------------------------------------------------------------------
// A cluster of the view by its id.
function find(d, id) {
  for (const t of d.topics || []) {
    if (t.id === id) return { ...t, name: titleOf(t), topic: true }
    const p = (t.patterns || []).find(p => p.id === id)
    if (p) return { ...p, topicId: t.id }
  }
  return null
}

// A measure as a picture: where the cluster is on the scale, among the others of its kind.
export function Scale({ name, value = 0, others = [], low = 0 }) {
  const at = v => `${Math.max(0, Math.min(1, (v - low) / (1 - low))) * 100}%`
  return html`<div class="cl-scale" role="img" aria-label=${`${name} ${number(value)}`}>${others.map(v => html`<i style=${{ left: at(v) }}></i>`)}<b style=${{ left: at(value) }}></b></div>`
}

function Picked({ d, query, set, pick }) {
  const c = query.on && find(d, query.on)
  const growth = useData(() => c ? call("GetClusterGrowth", { view: viewOf(query), id: c.topic ? "" : c.id }) : Promise.resolve({}), [query.on, JSON.stringify(settings(query))])
  const map = useData(() => c?.topic ? call("GetClusterMap", { view: viewOf(query) }) : Promise.resolve({}), [!!c?.topic, JSON.stringify(settings(query))])
  if (!c) return html`<aside class="cl-picked" aria-label="Picked cluster"><h3>Pick a cluster</h3><p class="small dim">Select a circle or a row to see it here in detail. What you pick stays picked in the other pictures.</p></aside>`
  const row = growth.data?.growth?.find(g => g.id === c.id), kin = c.topic ? d.topics : find(d, c.topicId) && d.topics.find(t => t.id === c.topicId).patterns
  return html`<aside class="cl-picked" aria-label="Picked cluster"><span class="small dim">${c.topic ? "Topic" : "Pattern"}</span><h3>${c.name}</h3>
    ${c.summary && html`<p class="small">${c.summary}</p>`}
    <p><b class="num">${many(c.documents)}</b> of ${plural(d.documents, "document")}<${Share} share=${c.documents / d.documents} label=${`${Math.round(c.documents / d.documents * 100)}% of all documents`}/></p>
    ${row && html`<div><span class="small dim">Over time, by ${STEPS[growth.data.step]}</span><${Spark} counts=${numbers(row.came, growth.data)} label="Documents over time"/></div>`}
    <dl>${MEASURES.map(([key, name, text]) => html`<div title=${text}><dt>${name}</dt><dd class="num">${number(c.measures?.[key])}</dd><${Scale} name=${name} value=${c.measures?.[key]} others=${kin.map(k => k.measures?.[key] || 0)} low=${key === "separation" ? -1 : 0}/></div>`)}</dl>
    <p class="small dim">The small lines are the other ${c.topic ? "topics" : "patterns of its topic"}.</p>
    ${c.topic && map.data?.apart && html`<${Nearest} m=${map.data} id=${c.id} pick=${pick}/>`}
    <div class="row">${query.show !== "map" && query.show || query.in !== c.id ? html`<button type="button" class="btn" onClick=${() => set({ show: "", in: c.id })}>Look inside on the map</button>` : null}<a class="btn primary" href=${href("clusters", c.id, settings(query))}>Open the ${c.topic ? "topic" : "pattern"}</a></div></aside>`
}

// The topics that are closest, by their real distance. A map in two directions cannot show all of them as they are.
function Nearest({ m, id, pick }) {
  const n = m.spots.length, a = m.spots.findIndex(s => s.id === id)
  if (a < 0) return null
  const apart = b => m.apart[Math.min(a, b) * (2 * n - Math.min(a, b) - 1) / 2 + Math.abs(a - b) - 1] || 0
  const near = m.spots.map((s, b) => ({ s, b })).filter(x => x.b !== a).map(x => ({ ...x, d: apart(x.b) })).sort((x, y) => x.d - y.d).slice(0, 3)
  return html`<div><span class="small dim">Has the most in common with</span><ul class="cl-near">${near.map(x => html`<li><button type="button" class="link" onClick=${() => pick(x.s)}>${x.s.name}</button><span class="num dim">${number(x.d)} apart</span></li>`)}</ul></div>`
}

// ---- all of them ----------------------------------------------------------------------------------------------------
const PICTURES = [["", "Map"], ["time", "Over time"], ["alike", "How alike"], ["number", "Number of topics"], ["levels", "Levels"]]
// The number of topics is a choice only for those that argus finds, and only a tree has levels.
const fitting = d => PICTURES.filter(([id]) => id === "number" ? !given(d.view) : id !== "levels" || d.view.by === "BY_SUBJECT")

export function Pictures({ d, query, set }) {
  const pick = s => set({ on: s.id === query.on ? "" : s.id }), list = fitting(d), show = list.some(([id]) => id === query.show) ? query.show : "", all = { d, query, set, pick }
  return html`<section class="cl-pictures" aria-label="Pictures"><div class="seg" role="group" aria-label="Picture">${list.map(([id, label]) => html`<button type="button" aria-pressed=${show === id} onClick=${() => set({ show: id })}>${label}</button>`)}</div>
    <div class="panel cl-canvas"><div class="cl-picture">${show === "time" ? html`<${Growth} query=${query} id="" on=${query.on} pick=${pick} own=${query.rows} set=${set}/>` : show === "alike" ? html`<${Alike} ...${all}/>` : show === "number" ? html`<${Numbers} ...${all}/>` : show === "levels" ? html`<${Levels} ...${all}/>` : html`<${MapOf} ...${all}/>`}</div>
      <${Picked} ...${all}/></div></section>`
}

// ---- the pictures of one cluster ------------------------------------------------------------------------------------
// The words of a topic: how many of its documents have each, and with a line how many of all documents do.
export const Words = ({ c }) => html`<section><h2>The words that tell it apart</h2><div class="panel body"><p class="small dim cl-text">The bar is the share of its documents that have the word. The line is the share of all documents. The further the bar goes past the line, the more the word says about this topic.</p>
  <ul class="cl-words">${c.telling.map(w => html`<li><span>${w.text}</span><${Share} share=${w.documents / c.documents} beside=${w.everywhere / c.ofAll} label=${`${w.text}: ${Math.round(w.documents / c.documents * 100)}% here, ${Math.round(w.everywhere / c.ofAll * 100)}% of all`}/><span class="num dim">${Math.round(w.documents / c.documents * 100)}%</span></li>`)}</ul></div></section>`

// The usual document of a pattern, with the places marked where the documents differ.
export function Example({ c }) {
  const [near, setNear] = useState(0)
  const to = n => ({ class: near === n ? "near" : "", onPointerEnter: () => setNear(n), onPointerLeave: () => setNear(0) })
  return html`<section><h2>What changes from document to document</h2><div class="cl-anatomy">
    ${c.example?.length > 0 && html`<div class="panel body"><h3>A usual document</h3><div class="cl-example">${c.example.map(p => p.difference ? html`<mark ...${to(p.difference)}>${p.text}<sup>${p.difference}</sup></mark>` : p.text)}</div></div>`}
    <div class="panel body"><h3>What stands in the marked places</h3><ol class="cl-places">${c.differences.map((x, i) => {
      const all = Math.max(...(x.values || []).map(v => v.documents))
      return html`<li ...${to(i + 1)}><div class="cl-place"><span class="cl-no">${i + 1}</span>${x.before} <mark>[…]</mark> ${x.after}<span class="small dim">${plural(x.different, "different value")}</span></div>
        ${all < 2 ? html`<div class="cl-values">${(x.values || []).map(v => html`<span class="tag">${v.text || "nothing"}</span>`)}<span class="small dim">No value comes twice.</span></div>` : html`<ul class="cl-values-bars">${(x.values || []).map(v => html`<li><span>${v.text || "nothing"}</span><${Share} share=${v.documents / all} label=${plural(v.documents, "document")}/><span class="num dim">${many(v.documents)}</span></li>`)}</ul>`}</li>`
    })}</ol></div></div></section>`
}

// The map and the growth of one cluster.
export function OwnPictures({ c, query, set }) {
  const topic = c.kind === "KIND_TOPIC", map = usePicture("GetClusterMap", query, c.id), pick = s => { location.hash = href("clusters", s.id, settings(query)).slice(1) }
  const m = map.data, several = m && (m.spots?.length || 0) + (m.dots?.length || 0) > 1
  return html`<section><h2>Over time</h2><div class="panel body"><${Growth} query=${query} id=${c.id} pick=${topic ? pick : null} own=${query.rows} set=${set}/></div></section>
    ${several && html`<section><h2>${topic ? "Its patterns" : "Its wordings"}</h2><div class="panel body"><${ClusterMap} map=${m} most=${420} onPick=${pick} onEnter=${pick} path=${html`<span class="dim small">${topic ? "Circles are patterns, and dots are documents in none. Close together means much in common." : "Each dot is a wording, larger when more documents have it. One far from the others may not belong."}</span>`}/></div></section>`}`
}
