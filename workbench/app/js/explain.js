// What the settings do, on a real question or a real document. Explain a question runs a search and shows what each
// stage let through, with the source of the answer as a line through all of them. Graph walk shows where the walk went.
// Explain a document shows what became of the facts that were read of it. Every search is run again as soon as a knob
// moves, and nothing is changed for anybody else before it is saved.
import { html, useState, useEffect, useData, useBusy, act, can, href, go, goQuietly, plural, when, service, searchCall, askCall, sourceCall, extract, ontologyCall, openSource, factHref, Loading, Empty, short as cut } from "./ui.js"
import { Frame, Says, Sign, Knob, DoneBy, WhichModel, Ladder, ToStandard, KNOBS, NAMES, stage, balance, short, useSettings } from "./pipeline.js"
import { many, useTip } from "./pictures.js"

const testCall = service("argus.answertests.v1.AnswerTestsService")
// As many facts as Ask gives to an answer, moreFacts of internal/answers/ask. How many passages is a setting.
const FACTS = 15
const fold = t => String(t || "").normalize("NFD").replace(/\p{M}/gu, "").toLowerCase().split(/\s+/).join(" ").trim()
const nth = n => `${n}${[, "st", "nd", "rd"][n % 100 > 10 && n % 100 < 14 ? 0 : n % 10] || "th"}`
const ms = t => t == null ? "" : t >= 1000 ? `${(t / 1000).toFixed(1)} s` : `${t < 10 ? t.toFixed(1) : Math.round(t)} ms`

// The questions of the answer tests that name what they look for, as [question, source]. A source is words of a passage,
// or a fact as subject | property | value.
const wanted = c => c.source || (c.facts?.[0] && [c.facts[0].subject, c.facts[0].property, c.facts[0].value].join(" | ")) || ""
const loadQuestions = async () => {
  const { datasets = [] } = await testCall("ListDatasets").catch(() => ({})), lists = await Promise.all(datasets.slice(0, 5).map(d => testCall("ListQuestions", { dataset_id: d.id }).catch(() => ({}))))
  return lists.flatMap(l => l.questions || []).map(q => [q.text, wanted(q.checks || {})]).filter(([, source]) => source).sort(([, a], [, b]) => a.includes(" | ") - b.includes(" | "))
}

// Whether a result is the source that is followed.
const isIt = (r, src) => {
  if (src.startsWith("id:")) return r.id === src.slice(3)
  if (!src.includes(" | ")) return r.kind === "passage" && fold(r.text).includes(fold(src))
  const all = fold(`${r.subject} ${r.property} ${r.object} ${r.text}`)
  return r.kind === "fact" && src.split(" | ").every(p => all.includes(fold(p)))
}
// Searches for each kind by itself, as Ask does, and puts what came out together as one.
const search = async (query, ranking, kinds = ["fact", "passage"]) => {
  const all = await Promise.all(kinds.map(k => searchCall("Search", { query, kinds: [k], limit: 500, trace: true, ranking }))), sum = {}
  for (const { step, took_ms } of all.flatMap(d => d.trace.steps)) sum[step] = (sum[step] || 0) + took_ms
  const [first] = all, trace = { ...first.trace, steps: Object.entries(sum).map(([step, took_ms]) => ({ step, took_ms })), took_ms: all.reduce((n, d) => n + d.trace.took_ms, 0), retrievers: all.flatMap(d => d.trace.retrievers) }
  return { ...first, trace, results: all.flatMap(d => d.results) }
}
// The results of one kind in the order of a stage, and the place of the source among them, from 1, or 0.
const inOrder = (rows, kind, by) => rows.filter(r => r.kind === kind && by(r)).sort((a, b) => by(a) - by(b))
const placeIn = (rows, src) => rows.findIndex(r => isIt(r, src)) + 1
const placeOf = (d, src) => placeIn(d.results.filter(r => r.kind === (d.results.find(x => isIt(x, src))?.kind || "passage")), src)

// The question that is explained, out of the address or the first one of the tests.
function useQuestion(query) {
  const tests = useData(loadQuestions, []), list = tests.data || [], q = query.q || (tests.loading && !tests.data ? "" : list[0]?.[0] || "")
  return { tests: list, ready: !!tests.data, q, src: query.src ?? list.find(([t]) => t === q)?.[1] ?? "" }
}

// The line to type a question, with those of the answer tests to pick from.
function Question({ view, q, tests, main }) {
  const [text, setText] = useState(q)
  useEffect(() => setText(q), [q])
  return html`<form class="find pl-ask" role="search" onSubmit=${e => {
    e.preventDefault()
    go(view, null, { q: text.trim() })
  }}><input class="field" value=${text} aria-label="Question" placeholder="A question to follow through the pipeline" onInput=${e => setText(e.target.value)}/>
    <button class="btn primary" disabled=${!text.trim()}>${main}</button>
    ${tests.length > 0 && html`<select class="field" aria-label="A question of the answer tests" value=${tests.some(([t]) => t === q) ? q : ""} onChange=${e => e.target.value && go(view, null, { q: e.target.value })}><option value="">A question of the tests</option>${tests.map(([t]) => html`<option value=${t}>${t}</option>`)}</select>`}</form>`
}

// ---- the funnel -----------------------------------------------------------------------------------------------------
// Rows of { id, name, sub, a, b, at, labels, time, more }: `a` and `b` are amounts of two kinds, drawn side by side as
// wide as their root, and `at` is how far into its part the source stands, from 0 to 1. `labels` are [side, words].
// `inA` says that the source is of the first kind. The widest row leaves room at its right for what is said there.
const WIDEST = 78
export function Funnel({ rows, inA, label, heads }) {
  const top = Math.max(1, ...rows.map(r => Math.sqrt(r.a + r.b))), all = rows.map(r => {
    const w = Math.max(5, Math.sqrt(r.a + r.b) / top * WIDEST), x = (WIDEST - w) / 2, m = x + w * (r.a + r.b ? r.a / (r.a + r.b) : 0)
    return { x, m, e: x + w, dot: r.at == null ? null : inA ? x + (m - x) * r.at : m + (x + w - m) * r.at }
  })
  const slowest = Math.max(1, ...rows.map(r => r.time || 0)), side = { l: g => ({ left: `${g.x + 1.5}%` }), m: g => g.dot != null && g.dot > g.m && g.dot < (g.m + g.e) / 2 ? { right: `${100 - g.e + 1.5}%` } : { left: `${g.m + 1.5}%` }, out: g => ({ left: `${g.e + 2}%`, maxWidth: `${98 - g.e}%`, whiteSpace: "normal" }), before: g => ({ right: `${100 - g.x + 2}%` }), dot: g => ({ left: `${g.dot + 3}%` }) }
  return html`<div class="pl-scroll"><div class="pl-funnel" role="table" aria-label=${label}><div class="pl-level pl-heads" role="row">${heads.map(h => html`<div role="columnheader">${h}</div>`)}</div>
    ${rows.map((r, i) => {
      const g = all[i], n = all[i + 1], p = all[i - 1]
      return html`<div class="pl-level" role="row" data-level=${r.id} key=${r.id}><div class="pl-what" role="cell">${r.sign && html`<${Sign} id=${r.sign} filled=${r.filled}/>`}<div><b>${r.name}</b><span class="dim small">${r.sub}</span></div></div>
        <div class="pl-pass" role="cell"><svg viewBox="0 0 100 100" preserveAspectRatio="none" aria-hidden="true">
            ${n && html`<path class="a slope" d=${`M${g.x} 50H${g.m}L${n.m} 110H${n.x}Z`}/>${g.e > g.m + .01 && html`<path class="b slope" d=${`M${g.m} 50H${g.e}L${n.e} 110H${n.m}Z`}/>`}`}
            <rect class="a" x=${g.x} y="10" width=${g.m - g.x} height="40"/><rect class="b" x=${g.m} y="10" width=${Math.max(0, g.e - g.m)} height="40"/>
            ${g.dot != null && p?.dot != null && html`<path class="thread under" d=${`M${p.dot} -60C${p.dot} -15 ${g.dot} -5 ${g.dot} 40`}/><path class="thread" d=${`M${p.dot} -60C${p.dot} -15 ${g.dot} -5 ${g.dot} 40`}/>`}</svg>
          ${g.dot != null && html`<i class="pl-dot" style=${{ left: `${g.dot}%` }}></i>`}
          ${r.labels.filter(Boolean).map(([where, words, low]) => html`<span class=${`pl-label ${low === true ? "low" : low || ""}`} style=${side[where](g)}>${words}</span>`)}</div>
        <div role="cell">${r.time != null && html`<span class="num">${ms(r.time)}</span><i class="pl-time"><i style=${{ width: `${r.time / slowest * 100}%` }}></i></i>`}${r.used && html`<span class="dim small">${r.used}</span>`}</div>
        <div class="pl-set" role="cell">${r.more}</div></div>`
    })}</div></div>`
}
const Told = ({ tone = "dim", children }) => html`<p class=${`small ${{ good: "pl-good", bad: "pl-bad" }[tone] || "dim"}`}>${children}</p>`

// ---- explain a question ---------------------------------------------------------------------------------------------
const hitsOf = (d, kind, way) => d.trace.retrievers.find(r => r.kind === kind && r.retriever === way)?.hits || 0
// How much each way of finding brought, in the colours of the three ways.
const Ways = ({ d }) => {
  const rows = [["lexical", "Words", "words"], ["vector", "Meaning", "meaning"], ["graph", "Graph", "graph"]].map(([way, name, tone]) => ({ name, tone, n: hitsOf(d, "facts", way), p: hitsOf(d, "chunks", way) })), most = Math.max(1, ...rows.map(r => r.n + r.p))
  return html`<dl class="pl-ways small">${rows.map(r => html`<dt>${r.name}</dt><dd><i class=${r.tone} style=${{ width: `${(r.n + r.p) / most * 18}%` }}></i>${plural(r.n, "fact")}, ${r.p || "no"} passages</dd>`)}</dl>`
}

// Where the source stands after each stage, for its own kind.
function journey(d, src) {
  const it = src && d.results.find(r => isIt(r, src))
  if (!it) return { kind: src.includes(" | ") ? "fact" : "passage" }
  const kind = it.kind, by = way => inOrder(d.results, kind, r => r.ranks?.[way]), ways = ["lexical", "vector", "graph"].map(w => [w, it.ranks?.[w] || 0]).filter(([, n]) => n).sort((a, b) => a[1] - b[1])
  const joined = inOrder(d.results, kind, r => r.joined), last = d.results.filter(r => r.kind === kind)
  return { it, kind, way: ways[0], ofWay: ways[0] ? by(ways[0][0]).length : 0, joined: placeIn(joined, src), last: placeIn(last, src), n: last.length }
}
const WAY = { lexical: "words", vector: "meaning", graph: "the graph" }

// The stages of a search as rows of the funnel. `w` is the answer, once somebody asked for it.
function levels({ s, d, src, totals, w, busy, write }) {
  const j = journey(d, src), steps = Object.fromEntries(d.trace.steps.map(x => [x.step, x.took_ms])), facts = d.results.filter(r => r.kind === "fact").length, passages = d.results.filter(r => r.kind === "passage").length
  const gives = s.get("ask.passages"), fits = j.kind === "fact" ? FACTS : gives, given = j.last > 0 && j.last <= fits, share = (n, all) => n ? (n - .5) / Math.max(1, all) : null, all = totals || {}
  const counts = [["l", html`<b>${facts}</b>`], ["m", html`<b>${passages}</b>`]], names = d.anchors.map(a => a.name), guesses = d.anchors.filter(a => a.via !== "name").length, cited = w ? w.citations.length : 0
  const best = s.algorithm("reranker")
  return [
    { id: "question", sign: "question", name: "Question", sub: names.length ? `Names ${d.anchors.find(a => a.via === "name")?.name || names[0]}` : "Names nothing that is known", a: all.facts || facts, b: all.chunks || passages, at: .5, time: steps.question,
      labels: [["l", html`<b>${many(all.facts || facts)}</b> facts`], ["m", html`<b>${many(all.chunks || passages)}</b> passages`]], more: html`<${Knob} s=${s} path="search.anchors" slim/>${guesses > 0 && html`<${Told}>${guesses} of the ${names.length} ${guesses === 1 ? "is a guess" : "are guesses"}, such as ${d.anchors.find(a => a.via !== "name").name}.<//>`}` },
    { id: "find", sign: "words", name: "Find", sub: "Words, meaning, graph", a: facts, b: passages, at: j.way ? share(j.way[1], j.ofWay) : null, time: (steps.find || 0) + (steps.graph || 0),
      labels: [...counts, ["out", html`<b>${many(Math.max(0, (all.facts || 0) + (all.chunks || 0) - facts - passages))}</b> left behind`], j.way && ["out", `${nth(j.way[1])} of ${j.ofWay} by ${WAY[j.way[0]]}`, true]], more: html`<${Ways} d=${d}/><${Knob} s=${s} path="search.candidates" slim/>` },
    { id: "rank", sign: "rank", name: "Rank", sub: "Three lists become one", a: facts, b: passages, at: share(j.joined, j.n), time: steps.join, labels: [...counts, j.joined > 0 && ["out", nth(j.joined), true]], more: html`<${Knob} s=${s} path="search.vector_weight" slim/><${Knob} s=${s} path="search.graph_weight" slim/>` },
    { id: "rerank", sign: "rerank", name: "Rerank", sub: NAMES[best?.name] || best?.title, filled: best?.name === "model" && !!s.model("rerank"), a: facts, b: passages, at: share(j.last, j.n), time: steps.rerank, labels: [...counts, j.last > 0 && ["out", nth(j.last), true]],
      more: html`<${DoneBy} s=${s} part=${stage("rerank").by}/>${j.it && html`<${Told} tone=${j.last < j.joined ? "good" : j.last > j.joined ? "bad" : ""}>${j.last === j.joined ? `Leaves the source at place ${j.last}.` : `Moves the source from place ${j.joined} to ${j.last}.`}<//>`}` },
    { id: "given", name: "Given", sub: "To whoever writes the answer", a: Math.min(FACTS, facts), b: Math.min(gives, passages), at: given ? share(j.last, fits) : null,
      labels: [["before", html`<b>${Math.min(FACTS, facts)}</b> facts`], ["out", html`<b>${Math.min(gives, passages)}</b> passages`], j.it && ["out", given ? `The ${nth(j.last)} ${j.kind} is it` : html`<span class="pl-bad">The source is not among them</span>`, true]], more: html`<${Knob} s=${s} path="ask.passages" slim/>` },
    { id: "answer", sign: "answer", name: "Answer", sub: w ? w.writer === "model" ? w.model : "Written by rules" : "Not written yet", filled: s.get("ask.writer") === "model" && !!s.model("answer"), a: w ? w.citations.filter(c => c.kind !== "passage").length : 0, b: w ? w.citations.filter(c => c.kind === "passage").length : 0, at: w && given ? .5 : null, time: w?.stats?.took_ms,
      used: w && w.input_tokens + w.output_tokens > 0 ? `${many(+w.input_tokens + +w.output_tokens)} tokens` : "", labels: w ? [["out", html`<b>${cited}</b> cited`]] : [], more: html`<${DoneBy} s=${s} part=${stage("answer").by} label="Written by"/><button type="button" class="btn sm" disabled=${busy} onClick=${write}>${busy ? "Writing" : w ? "Write it again" : "Write the answer"}</button>` },
  ]
}

// What became of the source, in a sentence.
function fate(s, d, src) {
  const j = journey(d, src), fits = j.kind === "fact" ? FACTS : s.get("ask.passages")
  if (!src) return "Pick the source that holds the answer, here at the side, to see what each stage does with it."
  if (!j.it) return "The source of the answer was not found. Let each way bring more, or look at which words it uses."
  return `The source is ${nth(j.way?.[1] || j.joined)} by ${WAY[j.way?.[0]] || "the lists together"}, ${nth(j.joined)} once the lists are joined and ${nth(j.last)} after the last order. ${j.last <= fits ? "So the answer can use it." : `Only the first ${fits} are given, so the answer cannot use it.`}`
}

// The same search with one setting changed. Each is a search of its own, and none is saved.
const TRIES = [["No reranker", "search.reranker", () => "none"], ["Near first", "search.reranker", () => "near"], ["No repeats", "search.reranker", () => "diverse"], ["Words alone", "search.vector_weight", () => 0], ["Meaning alone", "search.vector_weight", () => 1],
  ["No walk in the graph", "search.anchors", () => 0], ["Graph counts double", "search.graph_weight", v => Math.min(2, v ? v * 2 : .5)], ["Half as many each way", "search.candidates", v => Math.max(1, Math.round(v / 2))], ["Twice as many each way", "search.candidates", v => Math.min(200, v * 2)]]
function Places({ s, q, src, now, fits }) {
  const tries = TRIES.map(([name, path, to]) => ({ name, path, v: to(s.get(path)) })).filter(t => t.v !== s.get(t.path)), key = JSON.stringify([q, src, s.ranking()])
  const state = useData(() => Promise.all(tries.map(t => search(q, s.ranking({ [t.path.slice(7)]: t.v })).then(d => placeOf(d, src)))), [key])
  const rows = [{ name: "As it is", n: now }, ...tries.map((t, i) => ({ ...t, n: state.data && !state.old ? state.data[i] : null }))], most = Math.max(fits * 2, ...rows.map(r => r.n || 0)), x = n => (n - 1) / (most - 1) * 88 + 2
  return html`<ul class="pl-places" aria-busy=${state.loading}>${rows.map(r => html`<li>${r.path ? html`<button type="button" class="link" title="Keep this change, and see all of it" onClick=${() => s.put(r.path, r.v)}>${r.name}</button>` : html`<b>${r.name}</b>`}
      <span class="pl-line"><i class="zone" style=${{ width: `${x(fits) + 3}%` }}></i>${r.n > 0 && html`<i class=${`at ${r.n <= fits ? "good" : "bad"}`} style=${{ left: `${x(r.n)}%` }}></i>`}</span><b class=${`num ${r.n && r.n <= fits ? "pl-good" : "pl-bad"}`}>${r.n == null ? "" : r.n || "Lost"}</b></li>`)}</ul>
    <p class="small dim">Place 1 to ${fits} is given to the answer. Each line is the same search with one setting changed, run just now. Press one to keep it.</p>`
}

// The source that is followed: its words, or a field and the first results to pick it from.
function Followed({ s, q, src, d }) {
  const [text, setText] = useState(""), j = journey(d, src), follow = v => goQuietly("explain", null, { q, src: v }), fits = j.kind === "fact" ? FACTS : s.get("ask.passages")
  const words = !src.startsWith("id:") && !src.includes(" | ") && j.it ? around(j.it.text, src) : null
  return html`<h2>The source of the answer</h2>
    ${j.it ? html`<button type="button" class="quote" title="Read this in its source" onClick=${() => j.kind === "passage" ? openSource(j.it.doc_id, [j.it.start, j.it.end]) : location.assign(factHref(j.it.id))}>${words ? html`“${words[0]}<mark>${words[1]}</mark>${words[2]}”` : `“${cut(j.it.evidence?.[0]?.quote || j.it.text, 220)}”`}<cite>${j.kind === "fact" ? j.it.label : j.it.label}</cite></button>` : src ? html`<p>“${src.startsWith("id:") ? "What you followed" : src}” is not among what was found.</p>` : html`<p class="dim">None is followed yet.</p>`}
    ${src && html`<h3>Its place if you change one thing</h3><${Places} s=${s} q=${q} src=${src} now=${j.last || 0} fits=${Math.max(1, fits)}/>`}
    <h3>Follow another one</h3><form class="row" onSubmit=${e => {
      e.preventDefault()
      follow(text.trim())
      setText("")
    }}><input class="field grow" aria-label="Words of the source" placeholder="Words that the source has" value=${text} onInput=${e => setText(e.target.value)}/><button class="btn" disabled=${!text.trim()}>Follow</button></form>
    <ol class="pl-found">${d.results.filter(r => r.kind === "passage").slice(0, 10).map(r => html`<li class=${src && isIt(r, src) ? "on" : ""}><button type="button" class="link" title=${cut(r.text, 300)} onClick=${() => follow(`id:${r.id}`)}>${cut(r.label, 60)}</button></li>`)}</ol>`
}
// Some words of a passage before and after those that are looked for.
function around(text, words) {
  const flat = text.split(/\s+/).join(" "), at = flat.toLowerCase().indexOf(words.split(/\s+/).join(" ").toLowerCase())
  if (at < 0) return null
  const from = Math.max(0, flat.indexOf(" ", Math.max(0, at - 90))), to = at + words.length, end = flat.lastIndexOf(" ", to + 90)
  return [(from ? "…" : "") + flat.slice(from, at), flat.slice(at, to), flat.slice(to, Math.max(to, end)) + (end < flat.length ? "…" : "")]
}

export function ExplainView({ query }) {
  const { state, s } = useSettings(), { tests, ready, q, src } = useQuestion(query), ranking = s ? JSON.stringify(s.ranking()) : ""
  const found = useData(() => q && s ? search(q, s.ranking()) : Promise.resolve(null), [q, ranking]), totals = useData(() => searchCall("Status").then(d => d.documents, () => null), []).data
  const [w, setW] = useState(null), [busy, run] = useBusy()
  useEffect(() => setW(null), [q])
  const write = () => run(() => act(() => askCall("Ask", { question: q, mode: s.get("ask.writer"), ranking: s.ranking() }))).then(a => a && setW(a))
  const d = found.data
  return html`<${Loading} state=${state}>${() => html`<${Frame} title="Explain a question" lede="What each stage of a search lets through for one question, and what a change of a setting does to it. Nothing changes for anybody else until you save." s=${s} label="The source" side=${d && html`<${Followed} s=${s} q=${q} src=${src} d=${d}/>`}
      actions=${q && html`<a class="btn" href=${href("walk", null, { q })}>See the walk in the graph</a>`}>
    <${Question} view="explain" q=${q} tests=${tests} main="Explain"/>
    ${!q && ready ? html`<${Empty} title="Ask something">Type a question to see how Argus finds the answer.<//>` : html`<${Loading} state=${found}>${() => d && html`<${Says} n=${ms(d.trace.took_ms)} of="for the whole search">${fate(s, d, src)}<//>
      <${Funnel} label="What each stage let through" heads=${["Stage", "What it let through", "Time", "What decides here"]} inA=${journey(d, src).kind === "fact"} rows=${levels({ s, d, src, totals, w, busy, write })}/>${w && html`<div class="pl-answer"><h2>The answer</h2><p>${w.answer.replace(/\*\*|\s*\[\d+\]/g, "")}</p></div>`}
      <p class="pl-key small dim"><span><i class="a"></i>Facts</span><span><i class="b"></i>Passages</span><span><i class="line"></i>The source of the answer</span><span>Searching asks no model unless a stage here is set to one.</span></p>`}<//>`}<//>`}<//>`
}

// ---- the walk through the graph -------------------------------------------------------------------------------------
const TALL = 52, MOST = 12
// The entities that the walk reached in columns by how many links away they are, each close to where it was reached from.
function columns(nodes) {
  const cols = [], more = []
  for (let h = 0; h <= Math.max(...nodes.map(n => n.hops)); h++) {
    const own = nodes.filter(n => n.hops === h), after = new Set(nodes.map(n => n.from)), before = h ? cols[h - 1].map(n => n.id) : []
    own.sort((a, b) => before.indexOf(a.from) - before.indexOf(b.from) || (b.via === "name") - (a.via === "name") || after.has(b.id) - after.has(a.id) || a.name.localeCompare(b.name))
    cols.push(own.filter(n => !h || before.includes(n.from)).slice(0, MOST))
    more.push(own.length - cols[h].length)
  }
  return { cols, more }
}
function Walk({ nodes }) {
  const [tip, box] = useTip(), { cols, more } = columns(nodes), rows = Math.max(...cols.map(c => c.length)), high = rows * TALL + 40, wide = 1000 / cols.length, w = Math.min(210, wide - 50), on = new Set(nodes.map(n => n.from))
  const y = (c, i) => 36 + (rows - cols[c].length) * TALL / 2 + i * TALL, where = id => cols.map((c, k) => [k, c.findIndex(n => n.id === id)]).find(([, i]) => i >= 0)
  return html`<div class="pl-scroll"><div class="pic pl-walk" style=${{ height: `${high + 24}px` }}><svg width="1000" height=${high} viewBox=${`0 0 1000 ${high}`} aria-hidden="true">${cols.slice(1).map((_, k) => html`<path class="gap" d=${`M${(k + 1) * wide - 25} 0V${high}`}/>`)}
      ${cols.flatMap((c, k) => c.map((n, i) => {
        const p = k && where(n.from)
        if (!p) return null
        const x0 = p[0] * wide + w, y0 = y(p[0], p[1]) + 21, x1 = k * wide, y1 = y(k, i) + 21
        return html`<path class=${on.has(n.id) ? "on" : ""} d=${`M${x0} ${y0}C${(x0 + x1) / 2} ${y0} ${(x0 + x1) / 2} ${y1} ${x1} ${y1}`}/>`
      }))}</svg>
    ${cols.map((c, k) => html`<span class="pl-far" style=${{ left: `${k * wide}px` }}><b>${c.length + more[k]}</b> ${k ? `at ${plural(k, "link")}` : "named in the question"}</span>
      ${c.map((n, i) => html`<a class=${`pl-node ${k ? on.has(n.id) ? "on" : "" : n.via === "name" ? "start" : "guess"}`} href=${href("entities", n.id)} style=${{ left: `${k * wide}px`, top: `${y(k, i)}px`, width: `${w}px` }} ...${tip(n.name, k ? n.property : n.via === "name" ? "The question names it" : "It shares the start of a word with the question")}><b>${n.name}</b><span>${k ? n.property : n.via === "name" ? "by its name" : "a guess"}</span></a>`)}
      ${more[k] > 0 && html`<span class="pl-far small" style=${{ left: `${k * wide}px`, top: `${y(k, c.length)}px` }}>and ${more[k]} more</span>`}`)}${box}</div></div>`
}

// How many entities are reached with each number of links. The one that is set is the strong one.
function Reached({ far, hops, onPick }) {
  const sums = far.map((_, i) => far.slice(0, i + 1).reduce((a, b) => a + b, 0)), all = Array.from({ length: 7 }, (_, i) => sums[Math.min(i, sums.length - 1)] || 0), most = Math.max(1, ...all)
  return html`<div class="pl-columns" role="group" aria-label="Entities found by links followed">${all.map((n, i) => html`<button type="button" aria-pressed=${i === hops} title=${`Follow ${i || "no"} links`} onClick=${() => onPick(i)}><b class="num">${n}</b><i style=${{ height: `${Math.max(2, n / most * 64)}px` }}></i><span class="small">${i || "None"}</span></button>`)}</div>`
}

export function WalkView({ query }) {
  const { state, s } = useSettings(), { tests, ready, q } = useQuestion(query), ranking = s ? JSON.stringify(s.ranking()) : ""
  const found = useData(() => q && s ? search(q, s.ranking(), ["fact", "passage", "entity"]) : Promise.resolve(null), [q, ranking]), far = useData(() => q && s ? search(q, s.ranking({ max_hops: 6 }), ["fact"]).then(d => d.trace.walk?.entities || []) : Promise.resolve([]), [q, ranking]), d = found.data, walk = d?.trace.walk
  const paths = stage("graph").knobs, guesses = (walk?.nodes || []).filter(n => !n.hops && n.via !== "name"), led = new Set((walk?.nodes || []).map(n => n.from)), lost = guesses.filter(n => !led.has(n.id)).length
  return html`<${Loading} state=${state}>${() => html`<${Frame} title="Graph walk" lede="Where the walk goes from the names in a question, link by link, and what its list adds to words and meaning." s=${s} label="The walk" actions=${q && html`<a class="btn" href=${href("explain", null, { q })}>Explain the whole question</a>`}
      side=${html`<h2>Graph</h2><p class="dim">How it walks, and what its list is worth</p><h3>The walk</h3><div class="pl-set">${paths.slice(0, 3).map(p => html`<${Knob} s=${s} path=${p} key=${p}/>`)}</div>
        ${far.data?.length > 0 && html`<h3>Entities found, by links followed</h3><${Reached} far=${far.data} hops=${s.get("search.max_hops")} onPick=${n => s.put("search.max_hops", n)}/>`}
        ${d && html`<h3>What each way found</h3><table class="pl-table"><thead><tr><th></th><th>Words</th><th>Meaning</th><th>Graph</th></tr></thead><tbody>${[["Facts", "facts"], ["Entities", "entities"], ["Passages", "chunks"]].map(([name, k]) => html`<tr><th scope="row">${name}</th>${["lexical", "vector", "graph"].map(w => html`<td class="num">${hitsOf(d, k, w)}</td>`)}</tr>`)}</tbody></table>`}
        <h3>What it is used for</h3><div class="pl-set">${paths.slice(3).map(p => html`<${Knob} s=${s} path=${p} key=${p}/>`)}</div>
        <h3>Where “${KNOBS["search.max_hops"].label}” comes from</h3><${Ladder} s=${s} path="search.max_hops"/><div class="row pl-do"><${ToStandard} s=${s} paths=${paths}/></div>`}>
    <${Question} view="walk" q=${q} tests=${tests} main="Walk"/>
    ${!q && ready ? html`<${Empty} title="Ask something">Type a question that names a person, a thing or a place.<//>` : html`<${Loading} state=${found}>${() => d && (walk?.nodes?.length ? html`<${Says} n=${plural(walk.nodes.length, "entity", "entities")} of=${`${walk.entities[0]} start, ${walk.nodes.length - walk.entities[0]} reached`}>The walk brings ${hitsOf(d, "facts", "graph")} of the ${d.trace.candidates.facts} facts that were found, and ${hitsOf(d, "chunks", "graph") || "no"} passages. ${guesses.length > 0 && `${guesses.length} of the names it starts from ${guesses.length === 1 ? "is a guess" : "are guesses"}, which share the start of a word with the question. ${lost === guesses.length ? "They led nowhere." : lost ? `${lost} of them led nowhere.` : ""}`}<//>
        <${Walk} nodes=${walk.nodes}/>` : html`<${Empty} title="There was no walk">The question names nothing that Argus knows, or the walk is turned off. Let it start from more names.<//>`)}<//>`}<//>`}<//>`
}

// ---- explain a document ---------------------------------------------------------------------------------------------
const READERS = { kept: "Answers kept with the sample", heuristic: "Patterns and word lists", model: "A model" }
// The document that is open, or the first of those with the most facts that a reader read.
const firstRead = async list => {
  const most = [...list].sort((a, b) => b.facts - a.facts).slice(0, 6)
  for (const d of most) if ((await extract("GetReading", { document_id: d.id }).catch(() => ({}))).read) return d.id
  return most[0]?.id || ""
}
const loadReading = async id => {
  const [reading, source] = await Promise.all([extract("GetReading", { document_id: id }).catch(() => null), sourceCall("GetSource", { id })])
  return { id, reading, facts: Object.values(source.facts || {}) }
}
const usable = (facts, from) => facts.filter(f => f.confidence >= from).length

// How sure Argus is of the facts of a document. What is left of the limit goes to Review.
function Sure({ facts, from }) {
  const bins = Array.from({ length: 10 }, (_, i) => facts.filter(f => Math.min(9, Math.max(0, Math.floor((f.confidence - .5) * 20 + 1e-6))) === i).length), most = Math.max(1, ...bins)
  return html`<div class="pl-sure" role="img" aria-label=${`${usable(facts, from)} of ${facts.length} facts are sure enough`}><div>${bins.map((n, i) => html`<i class=${.5 + i * .05 + .001 >= from ? "" : "wait"} style=${{ height: `${n ? Math.max(4, n / most * 100) : 0}%` }} title=${`${plural(n, "fact")}, ${50 + i * 5}% to ${55 + i * 5}% sure`}></i>`)}<s style=${{ left: `${(from - .5) * 200}%` }}></s></div><p class="small dim"><span>50% or less</span><span>100% sure</span></p></div>`
}

function readingLevels(s, r) {
  const t = Object.fromEntries((r.steps || []).map(x => [x.step, x.took_ms])), held = r.read - r.not_in_text, fit = held - r.no_place, fresh = fit - r.known
  const gone = (n, words, tone) => n > 0 && ["l", html`<span class=${`pl-gone ${tone}`}><b>${n}</b> ${words}</span>`, "gone"], amount = (n, words) => ["l", html`<b>${n}</b> ${words}`]
  return [
    { id: "extract", sign: "extract", name: "Extract", sub: NAMES[r.reader] || READERS[r.reader] || r.reader, filled: r.reader === "model", a: r.read, b: 0, time: t.read, labels: [amount(r.read, "read")], more: html`<${DoneBy} s=${s} part=${stage("extract").by}/><${Knob} s=${s} path="extraction.readings" slim/>` },
    { id: "verify", sign: "verify", name: "Verify", sub: "Is the quote in the text?", a: held, b: 0, time: t.verify, labels: [amount(held, "hold"), gone(r.not_in_text, "not in the text", "bad")], more: html`<${Told}>A fact without its words in the text goes. This is always on.<//>` },
    { id: "map", sign: "map", name: "Map", sub: "To a class and a property", a: fit, b: 0, time: t.map, labels: [amount(fit, "fit"), gone(r.no_place, "have no class or property", "bad")], more: html`<${Knob} s=${s} path="algorithms.population.params.embed_map" slim/>${r.no_place > 0 && html`<${Told}>The ontology has no place for them yet. <a class="link" href=${href("formed")}>See how it forms</a><//>`}` },
    { id: "tidy", sign: "tidy", name: "Tidy", sub: "What is known already", a: fresh, b: 0, time: t.write, labels: [amount(fresh, "new"), gone(r.known, "known already, now with one more source", "")], more: html`<${Knob} s=${s} path="algorithms.resolution.params.merge_name" slim/>` },
    { id: "usable", name: "Usable", sub: "What a question can use", a: r.usable, b: 0, labels: [amount(r.usable, "usable"), gone(r.waiting, r.waiting === 1 ? "waits for a person" : "wait for a person", "wait"), gone(r.refused, "kept out by a rule", "bad")], more: html`<${Knob} s=${s} path="review.commit_threshold" slim/>${r.flagged > 0 && html`<${Told}>Argus is less sure of ${r.flagged}. They are used, and a person can look at them. <a class="link" href=${href("review")}>Review</a><//>`}` },
  ]
}

const STEPS = [.65, .7, .75, .8, .85, .9, .95]
// What another limit would do to the facts of this document.
const IfMoved = ({ s, facts }) => {
  const now = s.get("review.commit_threshold"), list = [...new Set([...STEPS.filter(v => Math.abs(v - now) < .11), now])].sort()
  return html`<table class="pl-table"><tbody>${list.map(v => html`<tr class=${v === now ? "on" : ""}><th scope="row"><button type="button" class="link" onClick=${() => s.put("review.commit_threshold", v)}>${Math.round(v * 100)}%</button>${v === now ? ", as it is" : ""}</th><td>${usable(facts, v)} sure enough</td><td>${facts.length - usable(facts, v)} for Review</td></tr>`)}</tbody></table>`
}

export function ReadingView({ id }) {
  const { state, s } = useSettings(), list = useData(() => sourceCall("ListSources", { limit: 200 }).then(d => d.items), []), first = useData(() => id || !list.data ? Promise.resolve("") : firstRead(list.data), [id, !list.data]), open = id || first.data
  const found = useData(() => open ? loadReading(open) : Promise.resolve(null), [open]), d = found.data, r = d?.reading, title = list.data?.find(x => x.id === open)?.title
  const from = s?.get("review.commit_threshold"), total = r ? (r.steps || []).reduce((n, x) => n + x.took_ms, 0) : 0
  return html`<${Loading} state=${state}>${() => html`<${Frame} title="Explain a document" lede="What became of everything that was read of one document, from the first look to what a question can use." s=${s} label="How sure" actions=${open && html`<a class="btn primary" href=${href("sources", open)}>Open the document</a>`}
      side=${d && html`<h2>How sure</h2><p class="dim">How sure Argus is of the ${plural(d.facts.length, "fact")} of this document</p><${Sure} facts=${d.facts} from=${from}/><div class="pl-set"><${Knob} s=${s} path="review.commit_threshold"/><${Knob} s=${s} path="review.mode"/></div>
        <h3>If you move it</h3><${IfMoved} s=${s} facts=${d.facts}/><p class="small dim">For what is read from then on. Facts that are there keep their state.</p>
        <h3>Where it comes from</h3><${Ladder} s=${s} path="review.commit_threshold"/><div class="row pl-do"><${ToStandard} s=${s} paths=${["review.commit_threshold", "review.mode"]}/></div>`}>
    <label class="pl-ask find"><span class="sr">Document</span><select class="field" name="document" value=${open} onChange=${e => go("reading", e.target.value)}>${(list.data || []).map(x => html`<option value=${x.id}>${cut(x.title || "Untitled", 90)}, ${plural(x.facts, "fact")}</option>`)}</select></label>
    ${list.data && !list.data.length ? html`<${Empty} title="Nothing was read yet"><p><a class="link" href=${href("sources")}>Add a document</a> to see what Argus makes of it.</p><//>` : html`<${Loading} state=${found}>${() => d && (r?.read ? html`<${Says} n=${ms(total)} of=${`${plural(r.pieces, "piece")} read ${when(r.at)}`}>${title}. ${plural(r.read, "fact")} ${r.read === 1 ? "was" : "were"} read, ${r.read - r.not_in_text - r.no_place - r.known} of them new. ${r.usable} can be used at once, and ${r.waiting || "none"} ${r.waiting === 1 ? "waits" : "wait"} for a person.<//>
        <${Funnel} label="What became of the facts" inA heads=${["Stage", "What it let through", "Time", "What decides here"]} rows=${readingLevels(s, r)}/>
        <p class="small dim pl-key">A change counts for what is read from then on. Nothing is read again by itself.</p>` : html`<${Empty} title=${d.facts.length ? `${plural(d.facts.length, "fact")}, without a reader` : "No facts in it"}>${d.facts.length ? "They come straight from the rows and fields of the file, so there is no reading to explain. Pick a document with text." : r ? "The reader found nothing to write down. Another reader may find more." : "It was not read yet."}<//>`)}<//>`}<//>`}<//>`
}

// ---- from words to ontology -----------------------------------------------------------------------------------------
// A class and those under it, in the order of a tree, each with how deep it is.
const family = (all, parent, deep = 0) => all.filter(c => (c.parent || "") === parent).sort((a, b) => b.instances - a.instances).flatMap(c => [{ ...c, deep }, ...family(all, c.id, deep + 1)])
const LINE = 46
// The words that stand behind a class: its name, its other names, and the examples it was made from.
const wordsOf = c => [...new Set([...c.aliases || [], ...c.examples || []].filter(w => fold(w) !== fold(c.label)))].slice(0, 3)

// Words on the left, classes in the middle as tall as what they have, and properties on the right as thick as their facts.
function Forming({ classes, properties, on, onPick }) {
  const list = family(classes, ""), at = new Map(list.map((c, i) => [c.id, i])), most = Math.max(1, ...list.map(c => c.instances)), facts = Math.max(1, ...properties.map(p => p.facts))
  const props = properties.filter(p => at.has(p.domain)).sort((a, b) => at.get(a.domain) - at.get(b.domain) || b.facts - a.facts), step = Math.max(26, list.length * LINE / Math.max(1, props.length)), high = Math.max(list.length * LINE, props.length * step) + 34
  const y = i => 34 + i * LINE + LINE / 2, py = i => 34 + i * step + step / 2, lit = (c, p) => !on || on === c || on === p?.id || on === p?.range
  return html`<div class="pl-scroll"><div class="pl-forming" style=${{ height: `${high}px` }}><svg width="1000" height=${high} viewBox=${`0 0 1000 ${high}`} aria-hidden="true">
      ${list.map((c, i) => html`<path class=${`word ${lit(c.id) ? "" : "faded"}`} style=${{ strokeWidth: 2 + 12 * Math.sqrt(c.instances / most) }} d=${`M232 ${y(i)}C280 ${y(i)} 290 ${y(i)} ${330 + c.deep * 22} ${y(i)}`}/>`)}
      ${list.filter(c => c.parent && at.has(c.parent)).map(c => html`<path class="kin" d=${`M${330 + c.deep * 22 - 11} ${y(at.get(c.parent)) + 18}V${y(at.get(c.id))}H${330 + c.deep * 22}`}/>`)}
      ${props.map((p, i) => html`<path class=${`prop ${lit(p.domain, p) ? "" : "faded"}`} style=${{ strokeWidth: 1.5 + 12 * Math.sqrt(p.facts / facts) }} d=${`M590 ${y(at.get(p.domain))}C650 ${y(at.get(p.domain))} 660 ${py(i)} 720 ${py(i)}`}/>`)}</svg>
    <b class="pl-head" style=${{ left: 0 }}>Words in the documents</b><b class="pl-head" style=${{ left: "330px" }}>Classes</b><b class="pl-head" style=${{ left: "720px" }}>Properties, with their facts</b>
    ${list.map((c, i) => html`<span class="pl-words small" style=${{ top: `${y(i) - 20}px` }}><b>${c.label}</b>${wordsOf(c).length > 0 && html`<span class="dim">${wordsOf(c).join(", ")}</span>`}</span>
      <button type="button" class=${`pl-class ${c.instances ? "" : "none"}`} aria-pressed=${on === c.id} style=${{ left: `${330 + c.deep * 22}px`, top: `${y(i) - 18}px`, width: `${260 - c.deep * 22}px` }} onClick=${() => onPick(c.id)}><i style=${{ width: `${Math.sqrt(c.instances / most) * 100}%` }}></i><b>${c.label}</b><span class="num">${many(c.instances)}</span></button>`)}
    ${props.map((p, i) => html`<button type="button" class="pl-prop small" aria-pressed=${on === p.id} style=${{ top: `${py(i) - 12}px` }} onClick=${() => onPick(p.id)}><b>${p.label}</b><span class="dim">${p.kind === "object" ? p.range_label || p.range : p.range}</span><span class="num">${many(p.facts)}</span></button>`)}</div></div>`
}

const ORIGIN = { seed: "It was there from the start.", agent: "Argus proposed it from the documents.", discovery: "Argus proposed it from the documents.", human: "A person added it." }
// What is known of the class or the property that is picked.
function Picked({ it, list }) {
  const isClass = "instances" in it, own = isClass ? list.properties.filter(p => p.domain === it.id) : []
  return html`<h2>${it.label}</h2><p class="dim">${it.definition || "It has no definition yet."}</p><p class="small dim">${ORIGIN[it.origin] || ""}</p>
    <table class="pl-table"><tbody>${isClass ? html`<tr><th scope="row">Things of this class</th><td>${many(it.instances)}</td></tr><tr><th scope="row">Properties</th><td>${own.length}</td></tr><tr><th scope="row">Facts about them</th><td>${many(own.reduce((n, p) => n + p.facts, 0))}</td></tr>`
      : html`<tr><th scope="row">Facts</th><td>${many(it.facts)}</td></tr><tr><th scope="row">Of</th><td>${it.domain_label || it.domain}</td></tr><tr><th scope="row">Takes</th><td>${it.cardinality === "one" ? "one value at a time" : "several values"}</td></tr>`}</tbody></table>
    ${it.aliases?.length > 0 && html`<p class="small">Also written as ${it.aliases.join(", ")}.</p>`}<div class="row pl-do"><a class="btn sm" href=${href("ontology", it.id)}>Open it in the ontology</a></div>`
}

// How many classes have as many things behind them as the limit asks for. A class that is there is never taken away.
function Behind({ s, classes }) {
  const path = "evidence.examples", now = s.get(path), counts = [1, 2, 3, 5, 10].concat(now).filter((v, i, a) => a.indexOf(v) === i).sort((a, b) => a - b)
  return html`<table class="pl-table"><tbody>${counts.map(n => html`<tr class=${n === now ? "on" : ""}><th scope="row"><button type="button" class="link" onClick=${() => s.put(path, n)}>${n} or more</button>${n === now ? ", as it is" : ""}</th><td>${plural(classes.filter(c => c.instances >= n).length, "class", "classes")}</td></tr>`)}</tbody></table>
    <p class="small dim">So many of today's classes have that much behind them. A class that is there stays, whatever you set.</p>`
}

export function FormedView({ query }) {
  const { state, s } = useSettings(), g = useData(() => ontologyCall("GetGraph"), []), live = l => l.filter(x => !x.merged_into && x.status !== "deprecated" && x.status !== "retired"), it = g.data && query.on && [...g.data.classes, ...g.data.properties].find(x => x.id === query.on)
  const pick = id => goQuietly("formed", null, { on: id === query.on ? "" : id }), paths = stage("ontology").knobs
  return html`<${Loading} state=${state}>${() => html`<${Loading} state=${g}>${({ classes, properties, version }) => {
    const cs = live(classes), ps = live(properties), empty = cs.filter(c => !c.instances).length, facts = ps.reduce((n, p) => n + p.facts, 0)
    return html`<${Frame} title="From words to ontology" lede="How the words in the documents became classes and properties, and how much has to stand behind one before Argus proposes it." s=${s} label=${it ? it.label : "How it forms"} open=${!!it} onClose=${() => pick("")}
      actions=${html`<a class="btn" href=${href("checkup")}>Checkup</a><a class="btn primary" href=${href("ontology")}>Open the ontology</a>`}
      side=${html`${it ? html`<${Picked} it=${it} list=${g.data}/>` : html`<h2>How it forms</h2><p class="dim">${stage("ontology").told} Pick a class or a property to see what is behind it.</p>`}
        <h3>What has to stand behind it</h3><div class="pl-set">${paths.map(p => html`<${Knob} s=${s} path=${p} key=${p}/>`)}</div><h3>If you move “Things behind a class”</h3><${Behind} s=${s} classes=${cs}/>
        <h3>Who decides close calls</h3><div class="pl-set"><p class="pl-pick"><span>Model</span><span><${WhichModel} s=${s} part=${{ step: "same_concept", path: "", asks: () => true }} bare/></span></p></div><p class="small dim">Without a model the counts alone decide, and two words with the same meaning stay apart.</p>
        <div class="row pl-do"><${ToStandard} s=${s} paths=${paths}/></div>`}>
      <${Says} n=${`Version ${version}`} of=${`${plural(cs.length, "class", "classes")}, ${plural(ps.length, "property", "properties")}`}>${many(facts)} facts stand on ${plural(ps.length, "property", "properties")} of ${plural(cs.length, "class", "classes")}. ${empty ? `${plural(empty, "class has", "classes have")} nothing in ${empty === 1 ? "it" : "them"} yet.` : "Every class has something in it."}<//>
      ${cs.length ? html`<${Forming} classes=${cs} properties=${ps} on=${query.on} onPick=${pick}/><p class="small dim pl-key">A class is as full as the things it has, and a band is as thick as the facts behind it. Lines on the left of a class lead to the class above it.</p>` : html`<${Empty} title="There is no ontology yet">It forms by itself once documents are read.<//>`}<//>`
  }}<//>`}<//>`
}
