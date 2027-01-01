// Search by words, by meaning and along the links of the graph, in one list with the best first. Every result says what
// found it and how many links away it is. Beside it the controls that say how far to walk and what counts how much. A
// question on Ask has the same ones.
import { html, useState, useEffect, useRef, act, bus, can, Choice, Empty, endOf, factHref, go, href, Loading, openSource, plural, searchCall, settingsCall, Slider, useData, useStop, Waiting } from "./ui.js"
import { PageHead } from "./parts.js"

// ---- how a search finds and orders things ----------------------------------------------------------------------------
// What a ranking can say, and what it says without a word from anybody. All who show it ask once. Beside it stands how
// long a search or a question may take (`timeout_ms`), which the calls take apart from the ranking.
let known = null, limits = {}
bus.on("changed", () => { known = null })
const loadRankings = () => known ||= Promise.all([searchCall("Rankings"), settingsCall("Get")]).then(([d, { settings }]) => {
  limits = { search: d.search_timeout_ms, ask: d.ask_timeout_ms }
  return { ...d, own: settings || {} }
})
const KNOBS = ["reranker", "max_hops", "fan_out", "anchors", "graph_weight", "vector_weight", "keep_near", "candidates"]
const FAN = [1, 5, 10, 25, 50, 100, 250, 1000]
const TIMES = [1, 2, 5, 10, 20, 30, 60, 120, 300, 600]
const NEAR = { none: "nothing", entities: "entities", all: "entities and facts" }
const spell = s => s < 60 ? plural(s, "second") : plural(s / 60, "minute")
const share = v => v === 0 ? "words alone" : v === 1 ? "meaning alone" : v === .5 ? "both the same" : v < .5 ? "more words" : "more meaning"

// How long what runs with these choices may take, and the next longer time. The browser waits a little longer than the
// service works, so that it is the service that says what happened.
const limitOf = (value, part) => value.timeout_ms || limits[part] || 120000
export const patience = (value, part) => limitOf(value, part) + 5000
const longer = (value, part) => 1000 * (TIMES.find(s => s * 1000 > limitOf(value, part)) || TIMES.at(-1))

// Makes a ranking the standard of the namespace. Nothing takes back what the namespace says itself.
async function saveRanking(value, part) {
  const { recipe, timeout_ms, ...knobs } = value || {}, own = { ...recipe && { recipe }, ...timeout_ms && { timeout_ms } }
  if (value) return settingsCall("Put", { merge: true, settings: { search: knobs, [part]: { ...part === "search" && knobs, ...own } } })
  const { settings } = await settingsCall("Get")
  for (const k of KNOBS) delete settings.search?.[k]
  delete settings[part]?.recipe
  delete settings[part]?.timeout_ms
  return settingsCall("Put", { settings })
}

// The controls. `value` has only what differs from the standard, `part` is whose standard that is: search or ask.
export function Tune({ value, set, part }) {
  const { data } = useData(loadRankings, [])
  if (!data) return null
  const named = data.recipes.find(r => r.recipe === value.recipe) || data.recipes.find(r => r.recipe === data[part]), std = { ...named, timeout_ms: limits[part] }, now = { ...std, ...value }
  const put = (k, v) => {
    const next = { ...value, [k]: v }
    if (v === "" || v === (k === "recipe" ? data[part] : std[k])) delete next[k]
    set(next)
  }
  const pick = (k, label, names, title) => html`<label title=${title}><span>${label}</span><select class="field" name=${k} value=${value[k] || ""} onChange=${e => put(k, e.target.value)}>
    <option value="">standard, ${names[k === "recipe" ? data[part] : std[k]]}</option>${Object.entries(names).map(([id, name]) => html`<option value=${id}>${name}</option>`)}</select></label>`
  const same = names => Object.fromEntries(names.map(n => [n, n]))
  const fan = FAN.findLastIndex(n => n <= now.fan_out), own = KNOBS.some(k => data.own.search?.[k] != null) || data.own[part]?.recipe != null || data.own[part]?.timeout_ms != null, any = Object.keys(value).length > 0
  return html`<div class="tune">
    ${pick("recipe", "Recipe", same(data.recipes.map(r => r.recipe)), "A way of searching with a name. It has a value for everything below")}
    <${Slider} label="Links to follow" name="max_hops" min="0" max="6" step="1" value=${now.max_hops} show=${n => n || "none"} ends=${["Only what is named", "Far around it"]} onSet=${v => put("max_hops", v)}/>
    <${Slider} label="Being close counts" name="graph_weight" min="0" max="2" step="0.25" value=${now.graph_weight} show=${n => n ? `× ${n}` : "not at all"} ends=${["Not at all", "More than the text"]} onSet=${v => put("graph_weight", v)}/>
    <${Slider} label="Words or meaning" name="vector_weight" min="0" max="1" step="0.1" value=${now.vector_weight} show=${share} ends=${["Words", "Meaning"]} onSet=${v => put("vector_weight", v)}/>
    <${Slider} label="Most time" name="timeout_ms" min="0" max=${TIMES.length - 1} step="1" value=${Math.max(0, TIMES.findLastIndex(s => s * 1000 <= now.timeout_ms))} show=${i => spell(TIMES[i])} ends=${["Stop early", "Wait long"]} onSet=${i => put("timeout_ms", TIMES[i] * 1000)}/>
    ${now.anchors === 0 && html`<p class="small faint">This search does not walk the graph. Let it start from something below to change that.</p>`}
    <details open=${!now.anchors}><summary>More</summary>
      <${Slider} label="Things to start from" name="anchors" min="0" max="20" step="1" value=${now.anchors} show=${n => n || "none"} ends=${["No walk", "All that are named"]} onSet=${v => put("anchors", v)}/>
      <${Slider} label="Links out of each thing" name="fan_out" min="0" max=${FAN.length - 1} step="1" value=${Math.max(0, fan)} show=${i => FAN[i]} ends=${["Few, fast", "Nearly all"]} onSet=${i => put("fan_out", FAN[i])}/>
      <${Slider} label="Results of each method" name="candidates" min="10" max="200" step="10" value=${now.candidates} show=${n => n} ends=${["Few, fast", "Many"]} onSet=${v => put("candidates", v)}/>
      ${pick("keep_near", "Leave out when far", NEAR, "What the walk did not reach is not shown")}
      ${pick("reranker", "Last order by", same(data.rerankers), "Puts everything that was found in one order")}
    </details>
    <div class="row">${any && html`<button type="button" class="btn sm" onClick=${() => set({})}>Back to the standard</button>`}
      ${any && can("settings.manage") && html`<button type="button" class="btn sm" title="For everybody, every search and every agent in this namespace" onClick=${() => act(() => saveRanking(value, part), "Searches in this namespace work like this from now on").then(r => r && set({}))}>Make this the standard here</button>`}
      ${!any && own && can("settings.manage") && html`<button type="button" class="btn sm" title="This namespace has a standard of its own" onClick=${() => act(() => saveRanking(null, part), "Searches use the standard of Argus again")}>Use the standard of Argus</button>`}</div>
  </div>`
}

// ---- the screen ------------------------------------------------------------------------------------------------------
const KINDS = { "": "everything", entity: "entities", fact: "facts", passage: "passages", document: "documents", term: "the ontology" }
const METHOD = { lexical: "words", vector: "meaning", graph: "closeness" }
const LEADS = { entity: r => href("entities", r.id), fact: r => factHref(r.id), passage: r => href("sources", r.doc_id), document: r => href("sources", r.id) }
const nth = n => `${n}${[, "st", "nd", "rd"][n % 100 > 10 && n % 100 < 14 ? 0 : n % 10] || "th"}`

// Why a result stands where it does: how far it is from what the text names, and its place in the list of each method.
function Why({ x, kind, names }) {
  const far = x.anchor && (x.hops ? `${plural(x.hops, "link")} from ${names[x.anchor] || "what is named"}` : kind === "entity" ? "what you named" : `about ${names[x.anchor] || "what is named"}`)
  return html`<span class="why faint small">${[far, ...Object.entries(x.methods).map(([m, { rank }]) => `${nth(rank)} by ${METHOD[m] || m}`)].filter(Boolean).join(", ")}</span>`
}

function Hit({ r, names }) {
  const text = r.text !== r.label ? r.text : r.evidence?.[0] ? `“${r.evidence[0].quote}”` : ""
  const read = e => {
    if (r.kind !== "passage") return
    e.preventDefault()
    openSource(r.doc_id, [r.start, r.end])
  }
  return html`<li><a href=${(LEADS[r.kind] || (x => href("ontology", x.id)))(r)} onClick=${read}><b>${r.label}</b></a> <span class="tag">${r.kind}</span>
    ${text && html`<p class="small">${text.length > 280 ? text.slice(0, 280) + "…" : text}</p>`}<${Why} x=${r.explain} kind=${r.kind} names=${names}/></li>`
}

export function SearchView({ query }) {
  const q = query.q || "", kind = KINDS[query.kind] ? query.kind : "", [text, setText] = useState(q), [ranking, setRanking] = useState({}), [open, setOpen] = useState(false), input = useRef()
  useEffect(() => setText(q), [q])
  useEffect(() => input.current.focus(), [])
  useData(loadRankings, [])   // the standard says how long to wait
  const [next, stop] = useStop(), { timeout_ms, ...how } = ranking
  const state = useData(() => q ? searchCall("Search", { query: q, ranking: how, ...timeout_ms && { timeout_ms }, limit: 30, ...kind && { kinds: [kind] } }, null, { signal: next(), most: patience(ranking, "search") }) : Promise.resolve({ results: [], anchors: [] }), [q, kind, JSON.stringify(ranking)])
  const n = Object.keys(ranking).length, e = !state.loading && state.error, more = longer(ranking, "search")
  return html`<div class="search-page">
    <${PageHead} title="Search" lede="Finds by words, by meaning and along the links of the graph, and says why each result is there."/>
    <form class="find" role="search" onSubmit=${e => {
      e.preventDefault()
      go("search", null, { q: text.trim(), kind })
    }}>
      <input class="field" ref=${input} value=${text} placeholder="What to look for" aria-label="What to look for" onInput=${e => setText(e.target.value)}/>
      <button class="btn primary" disabled=${!text.trim()}>Search</button>
      <${Choice} label="Show">${Object.entries(KINDS).map(([k, name]) => html`<button type="button" aria-pressed=${k === kind} onClick=${() => go("search", null, { q, kind: k })}>${name}</button>`)}<//>
      <button type="button" class="btn" aria-expanded=${open} aria-controls="search-tune" onClick=${() => setOpen(!open)}>Options${n ? ` (${n})` : ""}</button>
    </form>
    <div class=${open ? "cols" : ""}>
      <div>${q && state.loading && html`<${Waiting} what="Searching" onStop=${stop} key=${q + kind + JSON.stringify(ranking)}/>`}
      <div aria-busy=${state.loading}>${q && e?.code ? html`<${Empty} title=${endOf(e, "The search did not work")} bad>${e.message}<button class="btn sm" onClick=${state.reload}>Try again</button>
        ${e.code === "deadline_exceeded" && more > limitOf(ranking, "search") && html`<button class="btn sm" onClick=${() => setRanking({ ...ranking, timeout_ms: more })}>Give it ${spell(more / 1000)}</button>`}<//>` : q ? html`<${Loading} state=${state}>${d => d.results.length ? html`<ol class="hits">${d.results.map(r => html`<${Hit} r=${r} names=${Object.fromEntries(d.anchors.map(a => [a.id, a.name]))} key=${r.kind + r.id}/>`)}</ol>`
        : html`<${Empty} title=${`Nothing found for “${q}”`}>Try other words, or let the search follow more links under Options.<//>`}<//>` : html`<${Empty} title="Search everything">Name a thing, or say in a few words what you look for.<//>`}</div></div>
      ${open && html`<aside class="panel body" id="search-tune" aria-label="How to search"><${Tune} value=${ranking} set=${setRanking} part="search"/></aside>`}
    </div>
  </div>`
}
