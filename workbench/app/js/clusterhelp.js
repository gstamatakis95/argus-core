// Help with clusters: what changed, what may be wrong with the groups, groups by somebody's own words, a cluster summed
// up, and facts from a pattern. All of it is counted and measured without a language model. Where one is set up, each
// part has a second button that asks it. Nothing here moves a document by itself.
import { html, useState, act, can, useData, href, go, plural, openSource, ModelPick, stepsOf } from "./ui.js"
import { askFirst } from "./parts.js"
import { call, author, viewOf, settings, PinSoon, ByModel, AskModel, useAnswer, given, pinnable, into, enterable } from "./clusterparts.js"

const at = (id, query) => href("clusters", id, settings(query))
const Working = ({ state }) => state.failed ? html`<p><button type="button" class="btn" onClick=${() => state.ask(false)}>Try again</button></p>` : html`<p class="dim">Looking at the clusters</p>`

// ---- what changed ---------------------------------------------------------------------------------------------------
const DAY = 24 * 60 * 60 * 1000
const SPANS = [[1, "Last day"], [7, "Last 7 days"], [30, "Last 30 days"]]
const TRENDS = { TREND_NEW: "New", TREND_GROWING: "Growing", TREND_QUIET: "Quiet" }

function News({ d, query }) {
  const [days, setDays] = useState(7), [since, setSince] = useState(() => new Date(Date.now() - 7 * DAY).toISOString())
  const state = useAnswer("GetClusterNews", { view: viewOf(query), since }), n = state.data
  const choose = days => {
    setDays(days)
    setSince(new Date(Date.now() - days * DAY).toISOString())
  }
  return html`<div class="cl-tools"><div class="seg" role="group" aria-label="Since when">${SPANS.map(([v, label]) => html`<button type="button" aria-pressed=${v === days} onClick=${() => choose(v)}>${label}</button>`)}</div>
      <${AskModel} on=${d.can_name} state=${state}>Have a language model report<//></div>
    ${!n ? html`<${Working} state=${state}/>` : html`<p class="cl-text">${n.report} ${n.by_model && html`<${ByModel} of=${n}/>`}</p>
      ${n.news?.length > 0 && html`<div class="cl-scroll"><table class="list"><thead><tr><th>Cluster</th><th>Change</th><th class="r">Came since</th><th class="r">In the time before</th><th class="r">All documents</th></tr></thead>
        <tbody>${n.news.map(x => html`<tr key=${x.id}><td class="cl-place"><a class="link" href=${at(x.id, query)}>${x.name}</a></td><td><span class="tag">${TRENDS[x.trend]}</span></td>
          <td class="r num">${(x.came || 0).toLocaleString()}</td><td class="r num">${(x.came_before || 0).toLocaleString()}</td><td class="r num">${(x.documents || 0).toLocaleString()}</td></tr>`)}</tbody></table></div>`}`}`
}

// ---- what may be wrong ----------------------------------------------------------------------------------------------
const what = x => x.kind === "KIND_TOPIC" ? "topic" : "pattern"

// Takes the misfits out of a pinned cluster.
const leaveOut = x => act(() => call("ChangePin", { pin_id: x.pin_id, leave_out_ids: x.misfits.map(m => m.id), author: author() }), "Taken out of the pinned cluster")

// What can be done about a suggestion, for people who may.
function Follow({ x, d, set, onPin }) {
  const topic = given(d.view) && x.kind === "KIND_TOPIC" && d.topics.find(t => t.id === x.id)
  if (topic) return enterable(d.view, topic) && html`<button type="button" class="btn sm" onClick=${() => set(into(d.view, topic))}>Look inside</button>`
  if (x.advice === "ADVICE_SPLIT") return x.kind === "KIND_TOPIC" ? html`<button type="button" class="btn sm" onClick=${() => set({ topics: (d.view.topics || 1) + 1 })}>Show one topic more</button>`
    : html`<button type="button" class="btn sm" onClick=${() => set({ distance: Math.max(.05, d.view.distance - .1).toFixed(2) })}>Be stricter about patterns</button>`
  if (!can("steward") || !pinnable(d.view, x.kind)) return null
  if (x.advice === "ADVICE_JOIN") return !x.pin_id && html`<button type="button" class="btn sm" onClick=${() => onPin({ id: x.id, extra: { with_ids: [x.other_id] } })}>Pin the two as one</button>`
  return x.pin_id ? html`<button type="button" class="btn sm" onClick=${() => leaveOut(x)}>Take them out of the pin</button>`
    : html`<button type="button" class="btn sm" onClick=${() => onPin({ id: x.id, extra: { without_ids: x.misfits.map(m => m.id) } })}>Pin it without them</button>`
}

function Suggestion({ x, d, query, set, onPin }) {
  const name = html`<a class="link" href=${at(x.id, query)}>${x.name}</a>`
  return html`<li><div class="cl-advice">
    <b>${x.advice === "ADVICE_MISFIT" ? html`${plural(x.misfits?.length || 0, "document")} may not belong to the ${what(x)} ${name}` : x.advice === "ADVICE_SPLIT" ? html`The ${what(x)} ${name} may be more than one`
      : html`The ${what(x)}s ${name} and <a class="link" href=${at(x.other_id, query)}>${x.other_name}</a> may be one`}</b>
    <span class="small dim">${x.why}</span>
    ${x.parts?.length > 0 && html`<ul class="cl-parts">${x.parts.map(p => html`<li>${p}</li>`)}</ul>`}
    ${x.misfits?.length > 0 && html`<div class="cl-values">${x.misfits.map(m => html`<button type="button" class="btn sm quiet" onClick=${() => openSource(m.id)}>${m.title || m.line || "Untitled"}</button>`)}</div>`}</div>
    <${Follow} x=${x} d=${d} set=${set} onPin=${onPin}/></li>`
}

function Check({ d, query, set, onPin }) {
  const state = useAnswer("CheckClusters", { view: viewOf(query) }), c = state.data, list = c?.suggestions || []
  return html`<div class="cl-tools"><${AskModel} on=${d.can_name && list.length > 0} state=${state}>Have a language model look at them<//></div>
    ${!c ? html`<${Working} state=${state}/>` : html`<p class="cl-text">${list.length ? `${plural(list.length, "suggestion")}. Nothing changes until you follow one.` : "Nothing looks wrong. Every document is close to its cluster, and the clusters are apart."}
      ${c.dropped > 0 && ` The model did not agree with ${plural(c.dropped, "more suggestion")}.`} ${c.by_model && html`<${ByModel} of=${c}/>`}</p>
      ${list.length > 0 && html`<ul class="cl-list">${list.map(x => html`<${Suggestion} key=${x.advice + x.id} x=${x} d=${d} query=${query} set=${set} onPin=${onPin}/>`)}</ul>`}`}`
}

// ---- groups by somebody's own words ---------------------------------------------------------------------------------
const Parts = ({ list, query }) => html`<ul class="cl-parts">${list.map(t => html`<li key=${t.id}><a class="link" href=${at(t.id, query)}>${t.name}</a> <span class="faint num">${(t.documents || 0).toLocaleString()}</span></li>`)}</ul>`

function Groups({ d, query, onPin }) {
  const [wish, setWish] = useState(""), body = { view: viewOf(query), wish: wish.trim() }
  const state = useAnswer("RegroupClusters", body, false), r = state.data
  // The topics of the answer are those of its own view, which may have been the suggested one.
  const shown = r && { ...query, topics: given(r.view) ? "" : r.view.topics }
  return html`<form class="cl-tools" onSubmit=${e => {
    e.preventDefault()
    state.ask(false, body)
  }}><input class="field cl-wish" name="wish" maxlength="500" aria-label="How to group the topics" placeholder=${d.can_name ? "payment, network, or: by root cause" : "payment, network, sign-in"} value=${wish} onInput=${e => setWish(e.target.value)}/>
      <button class="btn" disabled=${!!state.busy || !wish.trim()}>Group by these words</button>
      ${wish.trim() && html`<${AskModel} on=${d.can_name} state=${state} onAsk=${() => state.ask(true, body)}>Let a language model group them<//>`}</form>
    <p class="small dim cl-text">Words with commas between them: each makes a group of the topics whose documents have it.${d.can_name ? " A language model takes any wish, such as “by the team that has to act”." : ""}</p>
    ${state.busy ? html`<${Working} state=${state}/>` : r && html`<p class="cl-text">${plural(r.groups?.length || 0, "group")}. ${r.by_model && html`<${ByModel} of=${r}/>`}</p>
      <ul class="cl-list">${(r.groups || []).map(g => html`<li key=${g.name}><div class="cl-advice"><b>${g.name}</b><span class="small dim">${plural(g.documents || 0, "document")}. ${g.summary || ""}</span><${Parts} list=${g.topics || []} query=${shown}/></div>
        ${can("steward") && pinnable(d.view, "KIND_TOPIC") && html`<button type="button" class="btn sm" aria-label=${`Pin the group ${g.name}`} onClick=${() => onPin({ id: g.topics[0].id, name: g.name, view: r.view, extra: { with_ids: g.topics.slice(1).map(t => t.id) } })}>Pin the group</button>`}</li>`)}
        ${r.rest?.length > 0 && html`<li><div class="cl-advice"><b>In no group</b><${Parts} list=${r.rest} query=${shown}/></div></li>`}</ul>`}`
}

// The three of them, one at a time. The one that is open stands in the address.
const TOOLS = [["news", "What changed", News], ["check", "Check the clusters", Check], ["groups", "Group by your words", Groups]]

export function Closer({ d, query, set }) {
  const [pin, setPin] = useState(null), Tool = TOOLS.find(([id]) => id === query.look)?.[2]
  return html`<section class="cl-closer"><div class="cl-tools"><h2>Look closer</h2>${TOOLS.map(([id, label]) => html`<button class="btn" aria-expanded=${query.look === id} onClick=${() => set({ look: query.look === id ? "" : id })}>${label}</button>`)}</div>
    ${Tool && html`<div class="panel body" key=${query.look}><${Tool} d=${d} query=${query} set=${set} onPin=${setPin}/></div>`}
    ${pin && html`<${PinSoon} ...${pin} query=${query} onClose=${() => setPin(null)}/>`}</section>`
}

// ---- one cluster ----------------------------------------------------------------------------------------------------
export function Explained({ c, query }) {
  const state = useAnswer("ExplainCluster", { view: viewOf(query), id: c.id }, false), x = state.data
  return html`<section><div class="cl-tools"><h2>In short</h2>${!x && html`<button class="btn" disabled=${!!state.busy} onClick=${() => state.ask(false)}>Sum it up</button>`}
      <${AskModel} on=${c.can_ask} state=${state}>Have a language model explain it<//></div>
    ${x && html`<div class="panel body cl-explained">
      ${x.by_model && html`<p>${x.about} <${ByModel} of=${x}/></p>${x.cause && html`<p><b>Likely cause.</b> ${x.cause}</p>`}
        ${x.next?.length > 0 && html`<div><b>What to look at next</b><ul>${x.next.map(n => html`<li>${n}</li>`)}</ul></div>`}`}
      <ul>${(x.points || []).map(p => html`<li>${p}</li>`)}</ul>
      ${x.read?.length > 0 && html`<div><span class="small dim">The model read</span><div class="cl-values">${x.read.map(r => html`<button type="button" class="btn sm quiet" onClick=${() => openSource(r.id)}>${r.title || r.line || "Untitled"}</button>`)}</div></div>`}</div>`}</section>`
}

// Facts from a pattern. It has to be pinned first, because its documents are followed from then on.
export function FactsOf({ c, onPin }) {
  const [busy, setBusy] = useState(false), pin = c.pin, kind = pin?.record_kind_id, may = can("steward")
  const read = async (use_model, again) => {
    if (again && !await askFirst("Read this pattern again?", "The fields it has now go, with the facts they gave. What people wrote or confirmed stays.", "Read it again")) return
    setBusy(true)
    const r = await act(() => call("ReadPattern", { pin_id: c.pin_id, use_model, again, author: author() }), "Read. Check the fields, then put them into the graph.")
    setBusy(false)
    if (r) go("records", r.record_kind_id)
  }
  return html`<section><h2>Facts from this pattern</h2><div class="panel body cl-facts">
    <p>${kind ? "This pattern was read. Its fields say what goes to the graph, for all of its documents and for each new one that fits."
      : "argus can read the pattern once, instead of every document. Each place where the documents differ becomes a field with a name. You check the fields, and then they are facts for all of its documents and for each new one that fits."}</p>
    ${!may ? null : !pin ? html`<div class="row"><button class="btn" onClick=${onPin}>Pin it first</button><span class="small dim">A pinned pattern keeps up with new documents.</span></div>`
      : html`<div class="row">${kind ? html`<a class="btn primary" href=${href("records", kind)}>See the fields</a>` : html`<button class="btn primary" disabled=${busy} onClick=${() => read(false, false)}>Read the pattern</button>`}
        ${kind && html`<button class="btn" disabled=${busy} onClick=${() => read(false, true)}>Read it again</button>`}
        ${c.can_ask && html`<button class="btn" disabled=${busy} onClick=${() => read(true, !!kind)}>${busy ? "Reading" : "Let a language model name the fields"}</button><${ModelPick} steps=${stepsOf("ReadPattern")}/>`}</div>`}
    ${may && c.can_ask && pin && html`<p class="small dim">That is one call to the model, however many documents there are.</p>`}</div></section>`
}

// ---- the sources of a fact ------------------------------------------------------------------------------------------
const MOST = 1000

// Says when several sources of a fact follow one pattern, because copies of a message are not as many witnesses.
export function SamePatterns({ evidence }) {
  const ids = [...new Set((evidence || []).map(e => e.doc_id).filter(Boolean))].slice(0, MOST)
  const state = useData(() => ids.length > 1 ? call("FindClusters", { document_ids: ids }) : Promise.resolve({}), [ids.join(" ")])
  const many = (state.data?.patterns || []).filter(p => p.document_ids.length > 1)
  if (!many.length) return null
  return html`<section><h2>Sources that are alike</h2><div class="panel body"><p>Sources with the same wording may be copies of one message, so do not count each of them as a witness of its own.</p>
    <ul class="cl-parts">${many.map(p => html`<li key=${p.id}><a class="link" href=${href("clusters", p.id)}>${p.name}</a> <span class="dim">${p.document_ids.length.toLocaleString()} of ${plural(ids.length, "source")}</span></li>`)}</ul></div></section>`
}
