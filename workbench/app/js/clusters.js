// Clusters: documents that belong together. A topic holds documents about the same thing, and its patterns hold
// documents with the same wording that differ in a few places. The settings change only this view. Pinning a cluster
// keeps it in the graph, where new documents that fit are added to it.
import { html, api, useState, useEffect, useRef, act, toast, can, useData, Loading, Pager, href, go, plural, when, Empty, openSource } from "./ui.js"
import { PageHead, askFirst } from "./parts.js"
import { call, author, viewOf, settings, PinForm, MEASURES, number, wordsOf, titleOf, wordOf, given, pinnable, into, outOf, enterable } from "./clusterparts.js"
import { Pictures, Words, Example, OwnPictures, Scale } from "./clusterpictures.js"
import { Spark } from "./pictures.js"
import { NewLabels, Progress } from "./clusterlabels.js"
import { Closer, Explained, FactsOf } from "./clusterhelp.js"

const PER_PAGE = 50
const FIRST_PATTERNS = 5

function Measure({ name, value }) {
  const width = Math.max(0, Math.min(1, value || 0)) * 100
  return html`<span class="cl-measure"><span class="num">${number(value)}</span><i class=${name} style=${{ width: `${width}%` }}></i></span>`
}

const Measures = ({ of }) => MEASURES.map(([key]) => html`<td class="cl-num"><${Measure} name=${key} value=${of?.[key]}/></td>`)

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

// What the topics come from. A source that needs something first says what.
const SOURCES = { BY_SUBJECT: "Subjects", BY_MEANING: "Meaning", BY_WORDS: "Shared words", BY_FIELD: "A field", BY_LABEL: "Labels" }
const CHOICES = { BY_SUBJECT: ["Taxonomy", "subject"], BY_FIELD: ["Field", "value"], BY_LABEL: ["Labelled by", "label"] }
const LACKS = { BY_SUBJECT: { href: href("taxonomies") }, BY_MEANING: { href: "/docs/clusters.html#meaning-or-words", target: "_blank", rel: "noopener" } }

function Sources({ d, set }) {
  const state = useData(() => call("ListClusterSources", {}), []), used = d.view, all = state.data?.sources || []
  const now = all.find(s => s.by === used.by), choices = now?.choices || [], change = more => set({ topics: "", level: "", on: "", in: "", ...more })
  const missing = all.filter(s => s.missing && LACKS[s.by])
  return html`<div class="cl-from"><div class="cl-field"><span>Topics come from</span><div class="seg" role="group" aria-label="Topics come from">${all.filter(s => !s.missing || s.by === used.by).map(s =>
      html`<button type="button" aria-pressed=${used.by === s.by} onClick=${() => change({ by: wordOf(s.by), of: s.choices?.[0]?.of || "" })}>${SOURCES[s.by]}</button>`)}</div></div>
    ${given(used) && html`<label class="cl-field">${CHOICES[used.by][0]}<select class="field" name="of" value=${used.of} onChange=${e => change({ of: e.target.value })}>
      ${!choices.some(c => c.of === used.of) && html`<option value=${used.of}>${d.ofName}</option>`}${choices.map(c => html`<option value=${c.of} title=${c.about}>${c.name}, ${plural(c.groups || 0, CHOICES[used.by][1])}</option>`)}</select></label>`}
    ${d.canName && !used.inside && html`<${NewLabels} onStart=${made => change({ by: "label", of: made.id })}>${used.by === "BY_LABEL" ? "Label by something else" : "Label with a language model"}<//>`}
    <div class="cl-hints small dim">${used.by === "BY_SUBJECT" && html`<span>Each document counts once here: where a person put it, else where it fits best. <a class="link" href=${href("taxonomies", used.of)}>See the taxonomy</a></span>`}
    ${missing.map(s => html`<span>${SOURCES[s.by]}: <a class="link" ...${LACKS[s.by]}>${s.missing.toLowerCase()}</a>.</span>`)}</div></div>`
}

// How many topics there are, or how far down the tree of subjects they are taken from.
function Amount({ d, query, set }) {
  const used = d.view, most = Math.min(100, Math.max(2, d.documents)), suggested = d.suggestedTopics || 1
  if (given(used)) return d.levels > 1 && html`<${Slider} label=${used.by === "BY_LABEL" ? "Labels" : "Subjects"} name="level" value=${Math.min(used.level, d.levels)} min=${1} max=${d.levels} step=${1} show=${n => n === 1 ? "the broadest" : `level ${n}`} ends=${["Broad", "Narrow"]} onSet=${level => set({ level, on: "", in: "" })}/>`
  return html`<${Slider} label="Topics" name="topics" value=${used.topics || 1} min=${1} max=${most} step=${1} show=${n => n} ends=${["Few, broad", "Many, narrow"]} onSet=${topics => set({ topics })}>
      ${query.topics && +query.topics !== suggested ? html`<button class="link small" onClick=${() => set({ topics: "" })}>Use the suggested ${suggested}</button>` : html`<span class="small dim">The suggested number</span>`}<//>`
}

function Settings({ d, query, set }) {
  const used = d.view
  return html`<section class="panel body cl-settings" aria-label="Settings">
    <${Sources} d=${d} set=${set}/>
    <${Amount} d=${d} query=${query} set=${set}/>
    <${Slider} label="Texts of one pattern are" name="distance" value=${used.distance} min=${.05} max=${.9} step=${.05} show=${howAlike} ends=${["More patterns", "Fewer patterns"]} onSet=${distance => set({ distance })}/>
    <label class="cl-field">Fewest documents in a pattern<input class="field" type="number" name="min" min="2" max="1000" value=${used.minSize} onChange=${e => set({ min: Math.max(2, Math.min(1000, +e.target.value || 2)) })}/></label>
    ${!given(used) && html`<${Names} d=${d}/>`}</section>`
}

// Says that only the documents of one group are shown, and leads back.
function Inside({ d, set }) {
  if (!d.view.inside) return null
  return html`<p class="notice panel cl-inside" role="status"><span>Only the ${plural(d.documents || 0, "document")} of <b>${d.insideName}</b>, out of ${(d.allDocuments || 0).toLocaleString()}.</span>
    <button type="button" class="btn sm" onClick=${() => set(outOf(d.view))}>Show all documents</button></p>`
}

// ---- the list -------------------------------------------------------------------------------------------------------
const Pinned = () => html`<span class="tag open">Pinned</span>`

function Told({ t, topics, query }) {
  const same = t.sameAsId && topics.find(o => o.id === t.sameAsId)
  if (!t.name && !same) return null
  return html`<div class="cl-told">${t.summary && html`<p>${t.summary}</p>`}<p class="small faint">${wordsOf(t)}</p>
    ${same && html`<p class="small">Looks like the same subject as <a class="link" href=${href("clusters", same.id, settings(query))}>${titleOf(same)}</a></p>`}</div>`
}

function TopicRows({ t, topics, query, growth, view, set }) {
  const [all, setAll] = useState(false)
  const patterns = t.patterns || [], shown = all ? patterns : patterns.slice(0, FIRST_PATTERNS), more = t.morePatterns || 0
  const grew = growth?.growth?.find(g => g.id === t.id)
  return html`<tbody>
    <tr class="cl-topic"><th scope="row"><a href=${href("clusters", t.id, settings(query))}>${titleOf(t)}</a> ${t.pinId && html`<${Pinned}/>`}${enterable(view, t) && html`<button type="button" class="btn sm quiet" aria-label=${`Look inside ${titleOf(t)}`} onClick=${() => set(into(view, t))}>Look inside</button>`}<${Told} t=${t} topics=${topics} query=${query}/></th><td class="r num">${(t.documents || 0).toLocaleString()}</td><td class="cl-grew">${grew && html`<${Spark} counts=${growth.starts.map((_, i) => grew.came?.[i] || 0)} label="Documents over time"/>`}</td><${Measures} of=${t.measures}/></tr>
    ${shown.map(p => html`<tr key=${p.id}><td class="cl-pattern"><a href=${href("clusters", p.id, settings(query))}>${p.name}</a> ${p.pinId && html`<${Pinned}/>`}</td><td class="r num">${p.documents.toLocaleString()}</td><td></td><${Measures} of=${p.measures}/></tr>`)}
    ${patterns.length > 0 && (patterns.length > FIRST_PATTERNS || t.loose > 0 || more > 0) && html`<tr class="cl-rest"><td colspan="6" class="small dim">
      ${patterns.length > FIRST_PATTERNS && html`<button class="link" aria-expanded=${all} onClick=${() => setAll(!all)}>${all ? "Show fewer patterns" : `Show all ${patterns.length} patterns`}</button>`}
      ${more > 0 && html`<span>${plural(more, "smaller pattern")} not listed</span>`}
      ${t.loose > 0 && html`<span>${plural(t.loose, "document")} in no pattern</span>`}</td></tr>`}</tbody>`
}

function Reading({ r, view }) {
  if (!r) return null
  if (given(view) || view.inside) return html`<p class="notice panel" role="status">Argus has read which group ${(r.done || 0).toLocaleString()} of ${plural(r.total, "document")} are in. The others come as soon as they are read.</p>`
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
    ${p.recordKindId && html`<a class="btn sm" href=${href("records", p.recordKindId)}>See its fields</a>`}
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

function Table({ d, query, set }) {
  const growth = useData(() => call("GetClusterGrowth", { view: viewOf(query) }), [JSON.stringify(settings(query))])
  return html`<div class="panel cl-scroll"><table class="list cl-table"><thead><tr><th>Topic and its patterns</th><th class="r">Documents</th><th>Over time</th>${MEASURES.map(([, name, text]) => html`<th title=${text}>${name}</th>`)}</tr></thead>
    ${d.topics.map(t => html`<${TopicRows} key=${t.id} t=${t} topics=${d.topics} query=${query} growth=${growth.data} view=${d.view} set=${set}/>`)}
    <tfoot><tr><th scope="row">Mean of the topics</th><td></td><td></td><${Measures} of=${d.topicMeasures}/></tr>${d.patterns > 0 && html`<tr><th scope="row">Mean of the patterns</th><td></td><td></td><${Measures} of=${d.patternMeasures}/></tr>`}</tfoot></table></div>`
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

// What of the address is about the pictures and the help, and stays when a setting changes.
const kept = q => ({ look: q.look, show: q.show, on: q.on, in: q.in, tone: q.tone, days: q.days, rows: q.rows })

function List({ query }) {
  const state = useData(() => call("GetClusters", { view: viewOf(query) }), [JSON.stringify(settings(query))])
  useWhileReading(state)
  // A number of topics is one of those that argus finds, so the address then says what they are found by.
  const set = change => go("clusters", null, { ...settings(query), ...kept(query), ...!change.topics || query.by ? {} : { by: wordOf(state.data?.view.by) }, ...change })
  return html`<${PageHead} title="Clusters" lede="Documents that belong together: topics about the same thing, and patterns with the same wording."/>
    <${Loading} state=${state}>${d => d.documents || d.allDocuments ? html`<div class="stack loose" aria-busy=${state.loading}>
      <${Settings} d=${d} query=${query} set=${set}/>
      <div><${Inside} d=${d} set=${set}/><${Reading} r=${d.reading} view=${d.view}/>${d.view.by === "BY_LABEL" && html`<${Progress} id=${d.view.of} onMove=${state.reload} onGone=${() => set({ by: "", of: "", level: "", on: "", in: "" })}/>`}<${Naming} r=${d.naming}/><${Summary} d=${d}/><${HowItWorks}/></div>
      ${d.topics?.length > 0 && html`<${Pictures} d=${d} query=${query} set=${set}/>
      <${Closer} d=${d} query=${query} set=${set}/>
      <${Table} d=${d} query=${query} set=${set}/>`}
      ${d.pins?.length > 0 && html`<${Pins} pins=${d.pins}/>`}</div>`
      : html`<${Empty} title="No documents yet">Clusters show up as soon as there are documents to group.<div class="mt3"><a class="btn primary" href=${href("sources")}>Go to the sources</a></div><//>`}<//>`
}

// ---- one cluster ----------------------------------------------------------------------------------------------------
// Takes a document out of the pinned cluster, or puts it back.
const move = (c, d, out, said) => act(() => call("ChangePin", { pinId: c.pinId, [out ? "leaveOutIds" : "putBackIds"]: [d.id], author: author() }), "").then(r => {
  if (r) toast(said || (out ? "Taken out of the pinned cluster" : "Put back"), false, said ? undefined : () => move(c, d, !out, "Undone"))
})

function Row({ c, d }) {
  const name = d.title || "Untitled"
  return html`<li><button type="button" class="cl-doc" onClick=${() => openSource(d.id)}><b>${name}</b><span class="small faint">${d.date || ""}</span><span class="small dim">${d.line}</span></button>
    ${d.leftOut && html`<span class="tag">Taken out</span>`}
    ${can("steward") && (d.leftOut ? html`<button class="btn sm" aria-label=${`Put ${name} back`} onClick=${() => move(c, d, false)}>Put it back</button>`
      : d.pinned && html`<button class="btn sm quiet" aria-label=${`${name} does not belong here`} onClick=${() => move(c, d, true)}>Does not belong</button>`)}</li>`
}

function Documents({ c, offset, set }) {
  return html`<section><h2>Documents</h2><ul class="panel cl-docs">${(c.listed || []).map(d => html`<${Row} key=${d.id} c=${c} d=${d}/>`)}</ul>
    ${c.documents > PER_PAGE && html`<${Pager} total=${c.documents} offset=${offset} limit=${PER_PAGE} noun="document" onChange=${set}/>`}</section>`
}

function One({ id, query }) {
  const offset = +query.offset || 0, view = settings(query)
  const state = useData(() => call("GetCluster", { view: viewOf(query), id, limit: PER_PAGE, offset }), [id, JSON.stringify(view), offset])
  const [pinning, setPinning] = useState(false), back = [["Clusters", href("clusters", null, view)]]
  if (state.error?.code === "not_found") return html`<${PageHead} title="This cluster is gone" back=${back}/><${Empty} title="Its documents are grouped in another way now">A cluster is known by one of its documents and the settings of the view.<//>`
  return html`<${Loading} state=${state}>${c => html`<div class="stack loose">
    <${PageHead} title=${c.name} back=${back} meta=${html`<p class="dim mt2">${c.kind === "KIND_TOPIC" ? "Topic" : "Pattern"} of ${plural(c.documents, "document")}</p>${c.summary && html`<p class="cl-summary">${c.summary}</p>`}`}>
      ${c.pinId ? html`<${Pinned}/>` : can("steward") && pinnable(c.view, c.kind) && html`<button class="btn primary" onClick=${() => setPinning(true)}>Pin to the graph</button>`}
      ${c.kind === "KIND_TOPIC" && enterable(c.view, c) && html`<a class="btn" href=${href("clusters", null, { ...view, ...into(c.view, c) })}>Look inside</a>`}<//>
    <dl class="panel cl-stats">${MEASURES.map(([key, name, text]) => html`<div><dt>${name}</dt><dd class="num">${number(c.measures?.[key])}</dd><${Scale} name=${name} value=${c.measures?.[key]} low=${key === "separation" ? -1 : 0}/><p class="small dim">${text}</p></div>`)}</dl>
    <${Explained} c=${c} query=${query}/>
    <${OwnPictures} c=${c} query=${query} set=${change => go("clusters", id, { ...view, days: query.days, rows: query.rows, ...change })}/>
    ${c.telling?.length > 0 && html`<${Words} c=${c}/>`}
    ${c.differences?.length > 0 && html`<${Example} c=${c}/><${FactsOf} c=${c} onPin=${() => setPinning(true)}/>`}
    <${Documents} c=${c} offset=${offset} set=${o => go("clusters", id, { ...view, offset: o || "" })}/>
    ${pinning && html`<${PinForm} c=${c} query=${query} onClose=${() => setPinning(false)}/>`}</div>`}<//>`
}

export const ClustersView = ({ id, query }) => id ? html`<${One} key=${id} id=${id} query=${query}/>` : html`<${List} query=${query}/>`
