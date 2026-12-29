// Clusters: documents that belong together. A topic holds documents about the same thing, and its patterns hold
// documents with the same wording that differ in a few places. The settings change only this view. Pinning a cluster
// keeps it in the graph, where new documents that fit are added to it.
import { html, api, useState, useEffect, useRef, act, reviewer, can, useData, af, Loading, Modal, Pager, href, go, plural, when, Empty, openSource } from "./ui.js"
import { PageHead, askFirst } from "./parts.js"
import { service } from "./service.js"

const call = service("argus.clusters.v1.ClustersService")
const author = () => ({ kind: "AUTHOR_KIND_HUMAN", id: reviewer() })
const PER_PAGE = 50
const FIRST_PATTERNS = 5
const MEASURES = [
  ["spread", "Spread inside", "How far its documents are from its centre on average. Lower is tighter."],
  ["gap", "Gap to the nearest", "How far its centre is from the centre of the nearest other cluster. Higher is further apart."],
  ["separation", "Separation", "From -1 to 1. Near 1 it stands clearly apart, near 0 it touches another cluster."],
]

// The settings of the view as they stand in the address, and as the service takes them.
const viewOf = q => ({ topics: +q.topics || 0, distance: +q.distance || 0, minSize: +q.min || 0, by: { meaning: "BY_MEANING", words: "BY_WORDS" }[q.by] || "BY_UNSPECIFIED" })
const settings = q => ({ topics: q.topics, distance: q.distance, min: q.min, by: q.by })
const number = x => (x || 0).toFixed(2)

function Measure({ name, value }) {
  const width = Math.max(0, Math.min(1, value || 0)) * 100
  return html`<span class="cl-measure"><span class="num">${number(value)}</span><i class=${name} style=${{ width: `${width}%` }}></i></span>`
}

const Measures = ({ of }) => MEASURES.map(([key]) => html`<td class="cl-num"><${Measure} name=${key} value=${of?.[key]}/></td>`)

const wordsOf = t => (t.words || []).join(", ") || "No telling words"
const titleOf = t => t.name || wordsOf(t)

// ---- the settings ---------------------------------------------------------------------------------------------------
// A slider that shows its value while it moves, and changes the view when it is let go.
function Slider({ label, name, value, min, max, step, ends, show, onSet, children }) {
  const [now, setNow] = useState(value)
  useEffect(() => setNow(value), [value])
  return html`<div class="cl-slider"><label><span>${label} <b class="num">${show(now)}</b></span>
      <input type="range" name=${name} min=${min} max=${max} step=${step} value=${now} aria-valuetext=${show(now)} onInput=${e => setNow(+e.target.value)} onChange=${e => onSet(+e.target.value)}/></label>
    <div class="cl-ends small faint"><span>${ends[0]}</span><span>${ends[1]}</span></div>${children}</div>`
}

const howAlike = d => d <= .2 ? "nearly equal" : d <= .45 ? "alike" : d <= .65 ? "roughly alike" : "loosely alike"

// Who names the topics. It is a setting of the namespace, not of the view, because a language model costs money.
function Names({ d }) {
  const [saving, setSaving] = useState(false)
  const choose = async name => {
    setSaving(true)
    await act(() => api("/ui/settings", { method: "PUT", body: { merge: true, settings: { algorithms: { cluster_names: { name } } } } }),
      name === "model" ? "A language model names the topics from now on. The groups stay as they are." : "Topics are named by their telling words again.")
    setSaving(false)
  }
  const now = d.namesOn ? "model" : "words", names = [["words", "Telling words"], ["model", "Language model"]]
  return html`<div class="cl-field"><span>Topics are named by</span>${d.canName && can("settings.manage") ? html`<div class="seg" role="group" aria-label="Topics are named by">${names.map(([key, label]) =>
      html`<button aria-pressed=${now === key} disabled=${saving} onClick=${() => now !== key && choose(key)}>${label}</button>`)}</div>`
    : html`<span class="cl-only">${names.find(([key]) => key === now)[1]}. ${!d.canName && html`<span class="small dim">A language model could give them a name and a sentence.</span>`}</span>`}</div>`
}

function Settings({ d, query, set }) {
  const used = d.view, most = Math.min(100, Math.max(2, d.documents)), suggested = d.suggestedTopics || 1
  return html`<section class="panel body cl-settings" aria-label="Settings">
    <${Slider} label="Topics" name="topics" value=${used.topics || 1} min=${1} max=${most} step=${1} show=${n => n} ends=${["Few, broad", "Many, narrow"]} onSet=${topics => set({ topics })}>
      ${query.topics && +query.topics !== suggested ? html`<button class="link small" onClick=${() => set({ topics: "" })}>Use the suggested ${suggested}</button>` : html`<span class="small dim">The suggested number</span>`}<//>
    <${Slider} label="Texts of one pattern are" name="distance" value=${used.distance} min=${.05} max=${.9} step=${.05} show=${howAlike} ends=${["More patterns", "Fewer patterns"]} onSet=${distance => set({ distance })}/>
    <label class="cl-field">Fewest documents in a pattern<input class="field" type="number" name="min" min="2" max="1000" value=${used.minSize} onChange=${e => set({ min: Math.max(2, Math.min(1000, +e.target.value || 2)) })}/></label>
    <div class="cl-field"><span>Topics come from</span>${d.canReadMeaning ? html`<div class="seg" role="group" aria-label="Topics come from">${[["BY_MEANING", "Meaning", "meaning"], ["BY_WORDS", "Shared words", "words"]].map(([by, label, key]) =>
        html`<button aria-pressed=${used.by === by} onClick=${() => set({ by: key })}>${label}</button>`)}</div>`
      : html`<span class="cl-only">Shared words. <span class="small dim">With an embedding model they also come from meaning.</span></span>`}</div>
    <${Names} d=${d}/></section>`
}

// ---- the list -------------------------------------------------------------------------------------------------------
const Pinned = () => html`<span class="tag open">Pinned</span>`

function Told({ t, topics, query }) {
  const same = t.sameAsId && topics.find(o => o.id === t.sameAsId)
  if (!t.name && !same) return null
  return html`<div class="cl-told">${t.summary && html`<p>${t.summary}</p>`}<p class="small faint">${wordsOf(t)}</p>
    ${same && html`<p class="small">Looks like the same subject as <a class="link" href=${href("clusters", same.id, settings(query))}>${titleOf(same)}</a></p>`}</div>`
}

function TopicRows({ t, topics, query }) {
  const [all, setAll] = useState(false)
  const patterns = t.patterns || [], shown = all ? patterns : patterns.slice(0, FIRST_PATTERNS), more = t.morePatterns || 0
  return html`<tbody>
    <tr class="cl-topic"><th scope="row"><a href=${href("clusters", t.id, settings(query))}>${titleOf(t)}</a> ${t.pinId && html`<${Pinned}/>`}<${Told} t=${t} topics=${topics} query=${query}/></th><td class="r num">${(t.documents || 0).toLocaleString()}</td><${Measures} of=${t.measures}/></tr>
    ${shown.map(p => html`<tr key=${p.id}><td class="cl-pattern"><a href=${href("clusters", p.id, settings(query))}>${p.name}</a> ${p.pinId && html`<${Pinned}/>`}</td><td class="r num">${p.documents.toLocaleString()}</td><${Measures} of=${p.measures}/></tr>`)}
    ${patterns.length > 0 && (patterns.length > FIRST_PATTERNS || t.loose > 0 || more > 0) && html`<tr class="cl-rest"><td colspan="5" class="small dim">
      ${patterns.length > FIRST_PATTERNS && html`<button class="link" aria-expanded=${all} onClick=${() => setAll(!all)}>${all ? "Show fewer patterns" : `Show all ${patterns.length} patterns`}</button>`}
      ${more > 0 && html`<span>${plural(more, "smaller pattern")} not listed</span>`}
      ${t.loose > 0 && html`<span>${plural(t.loose, "document")} in no pattern</span>`}</td></tr>`}</tbody>`
}

function Reading({ r }) {
  if (!r) return null
  return html`<p class="notice panel" role="status">${r.note ? `The embedding model stopped after ${(r.done || 0).toLocaleString()} of ${plural(r.total, "document")}. ${r.note}`
    : `The embedding model has read ${(r.done || 0).toLocaleString()} of ${plural(r.total, "document")}.`} Until it is done, topics come from shared words.</p>`
}

function Naming({ r }) {
  if (!r) return null
  return html`<p class="notice panel" role="status">${r.note ? `The language model stopped after ${r.done || 0} of ${plural(r.total, "topic")}. ${r.note}`
    : `The language model has named ${r.done || 0} of ${plural(r.total, "topic")}.`} The others show their telling words.</p>`
}

const unpin = async p => {
  const sure = await askFirst("Unpin this cluster?", `“${p.name}” leaves the graph, with the facts argus wrote about it. What people wrote or confirmed about it stays.`, "Unpin the cluster")
  return sure && act(() => call("UnpinCluster", { pinId: p.id, author: author() }), r => r.entityKept ? "Unpinned. The entity stays, because people worked on it." : "Unpinned")
}

function Pins({ pins }) {
  return html`<section><h2>Pinned to the graph</h2><ul class="panel cl-pins">${pins.map(p => html`<li key=${p.id}>
    <div><a class="link" href=${href("entities", p.entityId)}>${p.name}</a><span class="small dim">${p.kind === "KIND_TOPIC" ? "Topic" : "Pattern"}, ${plural(p.documents || 0, "document")}${p.added ? `, ${p.added.toLocaleString()} of them added since` : ""}. Pinned by ${p.author?.id || "somebody"} ${when(p.pinnedAt)}</span></div>
    ${can("steward") && html`<button class="btn sm" aria-label=${`Unpin ${p.name}`} onClick=${() => unpin(p)}>Unpin</button>`}</li>`)}</ul></section>`
}

const HowItWorks = () => html`<details class="more"><summary>How to read this</summary><div class="cl-how">
  <p><b>A topic</b> holds documents about the same thing. <b>A pattern</b> inside it holds documents with the same wording, where only a few places differ. Those places are shown as […].</p>
  <dl>${MEASURES.map(([, name, text]) => html`<div><dt>${name}</dt><dd>${text}</dd></div>`)}</dl>
  <p>Patterns are measured by wording and topics by meaning, so compare a topic with topics and a pattern with patterns. A separation of 0.1 is common for good topics.</p></div></details>`

function Summary({ d }) {
  const facts = [[d.documents, "document"], [(d.topics || []).length, "topic"], [d.patterns || 0, "pattern"]].map(([n, one]) => plural(n, one)).join(", ")
  return html`<p class="dim">${facts}. ${d.loose ? `${plural(d.loose, "document")} in no pattern.` : ""} ${d.leftOut ? `${plural(d.leftOut, "more document")} still to be taken in.` : ""}</p>`
}

function Table({ d, query }) {
  return html`<div class="panel cl-scroll"><table class="list cl-table"><thead><tr><th>Topic and its patterns</th><th class="r">Documents</th>${MEASURES.map(([, name, text]) => html`<th title=${text}>${name}</th>`)}</tr></thead>
    ${d.topics.map(t => html`<${TopicRows} key=${t.id} t=${t} topics=${d.topics} query=${query}/>`)}
    <tfoot><tr><th scope="row">Mean of the topics</th><td></td><${Measures} of=${d.topicMeasures}/></tr>${d.patterns > 0 && html`<tr><th scope="row">Mean of the patterns</th><td></td><${Measures} of=${d.patternMeasures}/></tr>`}</tfoot></table></div>`
}

// Asks again while documents are taken in, read or named, less and less often.
function useWhileReading(state) {
  const wait = useRef(2000), d = state.data, going = !!d && (d.leftOut > 0 || [d.reading, d.naming].some(r => r && !r.note))
  useEffect(() => {
    if (!going) {
      wait.current = 2000
      return
    }
    if (state.loading) return
    const t = setTimeout(state.reload, wait.current)
    wait.current = Math.min(wait.current * 1.5, 30000)
    return () => clearTimeout(t)
  }, [going, state.loading])
}

function List({ query }) {
  const state = useData(() => call("GetClusters", { view: viewOf(query) }), [JSON.stringify(settings(query))])
  useWhileReading(state)
  const set = change => go("clusters", null, { ...settings(query), ...change })
  return html`<${PageHead} title="Clusters" lede="Documents that belong together: topics with the same meaning, and patterns with the same wording."/>
    <${Loading} state=${state}>${d => d.documents ? html`<div class="stack loose" aria-busy=${state.loading}>
      <${Settings} d=${d} query=${query} set=${set}/>
      <div><${Reading} r=${d.reading}/><${Naming} r=${d.naming}/><${Summary} d=${d}/><${HowItWorks}/></div>
      <${Table} d=${d} query=${query}/>
      ${d.pins?.length > 0 && html`<${Pins} pins=${d.pins}/>`}</div>`
      : html`<${Empty} title="No documents yet">Clusters show up as soon as there are documents to group.<div class="mt3"><a class="btn primary" href=${href("sources")}>Go to the sources</a></div><//>`}<//>`
}

// ---- one cluster ----------------------------------------------------------------------------------------------------
function PinForm({ c, query, onClose }) {
  const classes = c.classes || []
  const [name, setName] = useState(c.name || ""), [link, setLink] = useState(classes.find(k => k.suggested)?.id || ""), [working, setWorking] = useState(false)
  const save = async e => {
    e.preventDefault()
    setWorking(true)
    const pin = await act(() => call("PinCluster", { view: viewOf(query), id: c.id, name: name.trim(), linkClassId: link, author: author() }), "Pinned. New documents that fit are added.")
    setWorking(false)
    if (pin) onClose()
  }
  return html`<${Modal} title="Pin to the graph" onClose=${onClose}><form class="editor tform" onSubmit=${save}>
    <p>It becomes an entity of the class ${c.kind === "KIND_TOPIC" ? "Topic" : "Pattern"}, with its documents as evidence. New documents that fit are added.</p>
    <label>Name<input class="field" name="name" ref=${af} required maxlength="200" value=${name} onInput=${e => setName(e.target.value)}/></label>
    <label>Link the entities of its documents<select class="field" name="link" value=${link} onChange=${e => setLink(e.target.value)}><option value="">None</option>${classes.map(k => html`<option value=${k.id}>${k.label}, in ${plural(k.documents, "document")}</option>`)}</select>
      <span class="help">Every entity of this class that its documents name is linked to it.</span></label>
    <div class="row end"><button type="button" class="btn" onClick=${onClose}>Cancel</button><button class="btn primary" disabled=${working || !name.trim()}>Pin to the graph</button></div></form><//>`
}

const Differences = ({ list }) => html`<section><h2>Where they differ</h2><div class="panel cl-scroll"><table class="list"><thead><tr><th>Place in the text</th><th class="r">Different values</th><th>Most frequent</th></tr></thead><tbody>${list.map(x => html`<tr>
  <td class="cl-place">${x.before} <mark>[…]</mark> ${x.after}</td><td class="r num">${x.different}</td><td><div class="cl-values">${(x.values || []).map(v => html`<span class="tag">${v.text || "nothing"} <span class="num">× ${v.documents}</span></span>`)}</div></td></tr>`)}</tbody></table></div></section>`

function Documents({ c, offset, set }) {
  return html`<section><h2>Documents</h2><ul class="panel cl-docs">${(c.listed || []).map(d => html`<li key=${d.id}><button type="button" onClick=${() => openSource(d.id)}><b>${d.title || "Untitled"}</b><span class="small faint">${d.date || ""}</span><span class="small dim">${d.line}</span></button></li>`)}</ul>
    ${c.documents > PER_PAGE && html`<${Pager} total=${c.documents} offset=${offset} limit=${PER_PAGE} noun="document" onChange=${set}/>`}</section>`
}

function One({ id, query }) {
  const offset = +query.offset || 0, view = settings(query)
  const state = useData(() => call("GetCluster", { view: viewOf(query), id, limit: PER_PAGE, offset }), [id, JSON.stringify(view), offset])
  const [pinning, setPinning] = useState(false), back = [["Clusters", href("clusters", null, view)]]
  if (state.error?.code === "not_found") return html`<${PageHead} title="This cluster is gone" back=${back}/><${Empty} title="Its documents are grouped in another way now">A cluster is known by one of its documents and the settings of the view.<//>`
  return html`<${Loading} state=${state}>${c => html`<div class="stack loose">
    <${PageHead} title=${c.name} back=${back} meta=${html`<p class="dim mt2">${c.kind === "KIND_TOPIC" ? "Topic" : "Pattern"} of ${plural(c.documents, "document")}</p>${c.summary && html`<p class="cl-summary">${c.summary}</p>`}`}>
      ${c.pinId ? html`<${Pinned}/>` : can("steward") && html`<button class="btn primary" onClick=${() => setPinning(true)}>Pin to the graph</button>`}<//>
    <dl class="panel cl-stats">${MEASURES.map(([key, name, text]) => html`<div><dt>${name}</dt><dd class="num">${number(c.measures?.[key])}</dd><p class="small dim">${text}</p></div>`)}</dl>
    ${c.differences?.length > 0 && html`<${Differences} list=${c.differences}/>`}
    <${Documents} c=${c} offset=${offset} set=${o => go("clusters", id, { ...view, offset: o || "" })}/>
    ${pinning && html`<${PinForm} c=${c} query=${query} onClose=${() => setPinning(false)}/>`}</div>`}<//>`
}

export const ClustersView = ({ id, query }) => id ? html`<${One} key=${id} id=${id} query=${query}/>` : html`<${List} query=${query}/>`
