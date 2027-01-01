// Pipeline: every setting of the namespace as a stage that documents and questions go through. What is changed on these
// screens is kept aside until somebody saves it, so that it can be tried first. Here are also the parts that the other
// screens of the place share: the settings with who set them, a knob for each of them, and the stages.
import { html, useState, useData, useBusy, act, can, href, plural, settingsCall, gatewayCall, searchCall, benchCall, ModelPick, Loading, Caret } from "./ui.js"
import { PageHead, Pane } from "./parts.js"
import { many, useWidth } from "./pictures.js"
import { currentNamespace } from "./namespace.js"

// ---- the settings and who set them ------------------------------------------------------------------------------------
const at = (o, path) => path.split(".").reduce((x, k) => x?.[k], o)
const putAt = (o, path, v) => {
  const keys = path.split("."), last = keys.pop()
  keys.reduce((x, k) => x[k] ||= {}, o)[last] = v
}
// Takes a value away, and an algorithm of which nothing is left.
const dropAt = (o, path) => {
  const keys = path.split("."), last = keys.pop(), from = at(o, keys.join("."))
  if (from) delete from[last]
  const a = keys[0] === "algorithms" && o.algorithms?.[keys[1]]
  if (a && !a.name && !Object.keys(a.params || {}).length) delete o.algorithms[keys[1]]
}

// What was asked of a model this month by step. Those who may not see it see none.
const loadTokens = () => gatewayCall("Tokens").then(d => Object.fromEntries(d.steps.map(s => [s.step, +s.input_tokens + +s.output_tokens])), () => ({}))
const loadModels = () => gatewayCall("Models").then(d => Object.fromEntries(d.steps.map(s => [s.step, s])), () => ({}))
const loadAll = () => Promise.all([settingsCall("Effective"), settingsCall("ListAlgorithms"), searchCall("Rankings"), loadTokens(), loadModels()])
  .then(([eff, { algorithms }, rankings, tokens, models]) => ({ ...eff, algorithms, rankings, tokens, models }))

// The algorithm of these stages is chosen in a setting of its own, which is older than the list of algorithms.
const CHOSEN = { reader: "extraction.backend", contradiction: "knowledge.contradiction", summaries: "knowledge.summaries", reranker: "search.reranker" }
// What is set under search and is no part of a recipe.
const APART = ["embedder", "timeout_ms"]
export const LAYERS = [["default", "Standard"], ["deployment", "File"], ["tenant", "Workspace"], ["namespace", "Namespace"]]
const WHOSE = { deployment: "File", tenant: "Workspace", namespace: "Namespace" }

// The settings as they count here, with what is changed and not saved yet. `draft` has a value by path, and null to go
// back to what would count without this namespace.
class Settings {
  constructor(data, draft, setDraft) {
    Object.assign(this, { data, draft, setDraft, may: can("settings.manage"), changes: Object.keys(draft).length })
  }
  algorithms(stage) { return this.data.algorithms.filter(a => a.stage === stage) }
  // The algorithm that a stage runs.
  algorithm(stage) {
    const name = this.data.settings.algorithms?.[stage]?.name || at(this.data.settings, CHOSEN[stage] || "none")
    return this.algorithms(stage).find(a => a.name === name) || this.algorithms(stage).find(a => a.standard)
  }
  // The recipe of a question, with the settings applied or as Argus has it.
  recipe(list) { return list.find(r => r.recipe === this.get("ask.recipe")) || list[0] }
  standard(path) {
    const [top, stage, kind, key] = path.split(".")
    if (top === "search" && !APART.includes(stage)) return this.recipe(this.data.rankings.plain)[stage]
    if (kind === "params") return this.algorithm(stage)?.params?.[key]
    if (kind === "name") return this.algorithms(stage).find(a => a.standard)?.name
    return at(this.data.layers.default, path)
  }
  // What a path says when this namespace says nothing.
  below(path) { return at(this.data.layers.tenant, path) ?? at(this.data.layers.deployment, path) ?? this.standard(path) }
  saved(path) {
    const [top, key] = path.split(".")
    if (top === "search" && !APART.includes(key) && path.split(".").length === 2) return this.recipe(this.data.rankings.recipes)[key]
    return at(this.data.settings, path) ?? this.standard(path)
  }
  get(path) {
    if (!(path in this.draft)) return this.saved(path)
    return this.draft[path] ?? this.below(path)
  }
  // The layer that set a path, as people call it, and nothing for the standard.
  from(path) { return ["namespace", "tenant", "deployment"].find(l => at(this.data.layers[l], path) !== undefined) }
  put(path, value) {
    const { [path]: was, ...rest } = this.draft
    this.setDraft(JSON.stringify(value) === JSON.stringify(this.saved(path)) ? rest : { ...rest, [path]: value })
  }
  // Back to the standard for what this namespace sets among some paths.
  unset(paths) {
    const next = { ...this.draft }
    for (const p of paths) at(this.data.layers.namespace, p) === undefined ? delete next[p] : next[p] = null
    this.setDraft(next)
  }
  // What a search has to be told so that it works with the changes.
  ranking(more) {
    const own = Object.keys(this.draft).filter(p => p.startsWith("search.") && !APART.includes(p.slice(7))).map(p => [p.slice(7), this.get(p)])
    return { recipe: this.get("ask.recipe"), candidates: this.get("search.candidates"), ...Object.fromEntries(own), ...more }
  }
  // Whether a model takes a step, and which one.
  model(step) {
    const s = this.data.models[step]
    return this.data.llm_steps_off.includes(step) || !s?.choices?.length ? null : this.get(`llm.models.steps.${step}`) || s.standard
  }
  // What is changed and not saved yet, as settings. A change that goes back says what would count then.
  drafted() {
    const out = {}
    for (const path of Object.keys(this.draft)) {
      const stage = Object.keys(CHOSEN).find(k => CHOSEN[k] === path)
      putAt(out, path, this.get(path))
      if (stage && this.data.settings.algorithms?.[stage]?.name) putAt(out, `algorithms.${stage}.name`, this.get(path))
    }
    return out
  }
  async save() {
    const { settings = {} } = await settingsCall("Get")
    for (const [path, v] of Object.entries(this.draft)) {
      const stage = Object.keys(CHOSEN).find(k => CHOSEN[k] === path)
      if (stage) delete settings.algorithms?.[stage]
      v == null ? dropAt(settings, path) : putAt(settings, path, v)
    }
    return settingsCall("Put", { settings })
  }
}

// What is changed and not saved yet by namespace, so that it is still there on the next screen.
const drafts = {}
// The settings for a screen: `state` for Loading, and `s` once they are there.
export function useSettings() {
  const own = currentNamespace(), state = useData(loadAll, []), [draft, show] = useState(drafts[own] || {}), setDraft = d => show(drafts[own] = d)
  return { state, s: state.data && new Settings(state.data, draft, setDraft) }
}

// What is changed and not saved yet, at the bottom of the window.
export function Unsaved({ s }) {
  const [busy, run] = useBusy()
  if (!s.changes) return null
  const save = () => run(() => act(() => s.save(), "Saved. Everybody in this namespace works with it from now on.")).then(r => r && s.setDraft({}))
  return html`<div class="bulk" role="region" aria-label="Changes"><span>${plural(s.changes, "change")} not saved yet</span>
    <button type="button" class="btn sm" disabled=${busy || !s.may} title=${s.may ? "" : "People who manage the settings can save this"} onClick=${save}>Save for this namespace</button>
    <button type="button" class="btn sm" onClick=${() => s.setDraft({})}>Forget</button></div>`
}

// ---- knobs ----------------------------------------------------------------------------------------------------------
const percent = v => `${Math.round(v * 100)}%`, plain = v => many(v), none = v => v || "none"
export const balance = v => v === 0 ? "all words" : v === 1 ? "all meaning" : `${Math.round((1 - v) * 100)} : ${Math.round(v * 100)}`
const TIMES = [1, 2, 5, 10, 20, 30, 60, 120, 300, 600].map(t => t * 1000), clock = t => t < 60000 ? `${t / 1000} s` : `${t / 60000} min`
const ALG = (stage, key) => `algorithms.${stage}.params.${key}`
// Every setting that the screens can move: its name, its range, and how its value reads. `steps` are the values of a
// slider that does not go in equal steps, and `options` those of a list.
export const KNOBS = {
  "extraction.read_new": { label: "Reads by itself", options: { uploads: "Uploads", all: "Everything", none: "Nothing" } },
  "extraction.readings": { label: "Readings that vote", min: 1, max: 9, show: plain },
  "extraction.gleanings": { label: "Second looks", min: 0, max: 5, show: none },
  "evidence.documents": { label: "Documents behind a class", min: 1, max: 10, show: plain },
  "evidence.examples": { label: "Things behind a class", min: 1, max: 10, show: plain },
  "evidence.pairs": { label: "Facts behind a property", min: 1, max: 10, show: plain },
  "evidence.document_share": { label: "Grows with the documents", min: 0, max: .2, step: .01, show: v => v ? percent(v) : "off" },
  [ALG("discovery", "syn_containment")]: { label: "Two words are one from", min: .5, max: 1, step: .05, show: percent },
  "review.commit_threshold": { label: "Sure enough from", min: .5, max: 1, step: .05, show: v => `${percent(v)} sure` },
  "review.mode": { label: "Less sure facts", options: { incremental: "Used, and in Review", gated: "Wait for a person" } },
  [ALG("population", "embed_map")]: { label: "Takes a close class from", min: .5, max: 1, step: .05, show: percent },
  "knowledge.resolution": { label: "Joins names", options: { auto: "By itself", suggest: "After a person agrees", off: "Never" } },
  [ALG("resolution", "merge_name")]: { label: "Joins names alike by", min: .5, max: 1, step: .05, show: percent },
  [ALG("resolution", "merge_context")]: { label: "And that share", min: 0, max: 1, step: .05, show: percent },
  [ALG("resolution", "suggest")]: { label: "Asks a person from a score of", min: .3, max: 1, step: .05, show: v => v.toFixed(2) },
  [ALG("resolution", "max_block")]: { label: "Skips a word in more names than", min: 10, max: 200, step: 10, show: plain },
  [ALG("patterns", "alike")]: { label: "Words that must match", min: .1, max: .9, step: .05, show: percent },
  [ALG("patterns", "varied")]: { label: "Different words that make a gap", min: 2, max: 20, show: plain },
  [ALG("patterns", "words")]: { label: "Words read of each", min: 50, max: 2000, step: 50, show: plain },
  [ALG("themes", "largest")]: { label: "Splits a theme of more than", min: 2, max: 50, show: plain },
  [ALG("themes", "resolution")]: { label: "Smaller themes", min: .2, max: 3, step: .1, show: v => v.toFixed(1) },
  [ALG("themes", "depth")]: { label: "Levels at most", min: 1, max: 12, show: plain },
  [ALG("topics", "restarts")]: { label: "Tries for each number of groups", min: 1, max: 10, show: plain },
  [ALG("topics", "small")]: { label: "Small groups to start from", min: 1, max: 10, show: v => `× ${v}` },
  [ALG("taxonomy_build", "least")]: { label: "Documents in a subject", min: 2, max: 50, show: plain },
  [ALG("taxonomy_build", "widest")]: { label: "Subjects side by side", min: 3, max: 30, show: plain },
  [ALG("taxonomy_build", "split")]: { label: "Divides a subject from", min: 10, max: 300, step: 10, show: v => plural(v, "document") },
  [ALG("taxonomy_filing", "close")]: { label: "Close to the best", min: .5, max: 1, step: .05, show: percent },
  [ALG("taxonomy_filing", "most")]: { label: "Places at most", min: 1, max: 10, show: plain },
  [ALG("taxonomy_upkeep", "unfiled")]: { label: "New subject once this many fit nowhere", min: .01, max: .5, step: .01, show: percent },
  [ALG("taxonomy_upkeep", "crowded")]: { label: "Too crowded from", min: 20, max: 500, step: 10, show: v => plural(v, "document") },
  "ask.recipe": { label: "Recipe" },
  "search.anchors": { label: "Names it starts from", min: 0, max: 20, show: none },
  "search.candidates": { label: "Each way brings", min: 10, max: 200, step: 10, show: plain },
  "search.vector_weight": { label: "Words or meaning", min: 0, max: 1, step: .1, show: balance, two: true },
  "search.max_hops": { label: "Links followed", min: 0, max: 6, show: none },
  "search.fan_out": { label: "Links out of each", steps: [1, 5, 10, 25, 50, 100, 250, 1000], show: plain },
  "search.graph_weight": { label: "Weight of the graph", min: 0, max: 2, step: .25, show: v => v || "none" },
  "search.keep_near": { label: "Leaves out what is far", options: { none: "Nothing", entities: "Entities", all: "Entities and facts" } },
  "ask.passages": { label: "Passages it is given", min: 0, max: 50, show: none },
  "search.timeout_ms": { label: "Most time for a search", steps: TIMES, show: clock },
  "ask.timeout_ms": { label: "Most time for a question", steps: TIMES, show: clock },
}
// How a value of a setting reads, for a table.
export const said = (path, v) => v == null ? "not set" : KNOBS[path]?.options?.[v] || KNOBS[path]?.show?.(v) || NAMES[v] || String(v)
// What algorithms are called on these screens. Any other one has its own title.
export const NAMES = { leiden: "Links", heuristic: "Patterns, no model", llm: "A model", claude: "A model", model: "A model", rules: "Rules", off: "Nobody", template: "Fixed sentences", evidence: "Evidence", mapping: "Mapping", weighted: "Names and facts",
  words: "Words", diverse: "No repeats", near: "Near first", none: "Nothing", service: "A ranking service", kmeans: "Shared words", shared_words: "Shared words", groups: "Groups", topdown: "A model, top down", counts: "Counts", hash: "Spelling, no model" }

// One setting that can be moved. The small line on a slider is the standard. In a table it is `slim`.
export function Knob({ s, path, slim, label }) {
  const k = KNOBS[path], v = s.get(path), moved = path in s.draft, name = label || k.label
  if (v === undefined) return null
  const options = k.options || path === "ask.recipe" && Object.fromEntries(s.data.rankings.recipes.map(r => [r.recipe, r.recipe]))
  if (options) return html`<label class=${`pl-pick ${moved ? "moved" : ""}`}><span>${name}</span><select class="field" name=${path} disabled=${!s.may} value=${v} onChange=${e => s.put(path, e.target.value)}>${Object.entries(options).map(([id, text]) => html`<option value=${id}>${text}</option>`)}</select></label>`
  const place = x => k.steps ? Math.max(0, k.steps.findLastIndex(n => n <= x)) : x, min = k.steps ? 0 : k.min, max = k.steps ? k.steps.length - 1 : k.max
  const where = Math.max(0, Math.min(1, (place(s.standard(path)) - min) / (max - min)))
  return html`<${Turn} key=${v} cls=${`${slim ? "slim" : ""} ${moved ? "moved" : ""} ${k.two ? "two" : ""}`} name=${path} label=${name} value=${place(v)} min=${min} max=${max} step=${k.steps ? 1 : k.step || 1} where=${where} may=${s.may}
    show=${i => k.show(k.steps ? i === place(v) ? v : k.steps[i] : i)} onSet=${i => s.put(path, k.steps ? k.steps[i] : i)}/>`
}

// The slider of a knob, which tells its value while it moves.
function Turn({ cls, name, label, value, min, max, step, where, may, show, onSet }) {
  const [now, setNow] = useState(value)
  return html`<label class=${`pl-knob ${cls}`}><span>${label}</span><b class="num">${show(now)}</b><span class="pl-rail"><s style=${{ left: `calc(.5rem + (100% - 1rem) * ${where})` }}></s>
    <input type="range" name=${name} disabled=${!may} min=${min} max=${max} step=${step} value=${now} aria-valuetext=${show(now)} onInput=${e => setNow(+e.target.value)} onChange=${e => onSet(+e.target.value)}/></span></label>`
}

// Who does a stage: a list of its algorithms. One that asks a model can be picked only where a model can be asked.
export function DoneBy({ s, part, label = "Done by", bare }) {
  const { path, options, step } = part, now = s.get(path), able = !step || !!s.data.models[step]?.choices?.length
  const list = options ? [...new Set([...Object.keys(options), now])] : s.algorithms(part.stage).map(a => a.name), about = id => s.algorithms(part.stage).find(a => a.name === id)
  const asks = id => ["model", "llm", "topdown"].includes(id)
  if (list.length < 2) return bare ? html`<span class="dim">${NAMES[now] || now}</span>` : html`<p class="pl-pick"><span>${label}</span><b>${NAMES[now] || now}</b></p>`
  return html`<label class=${`pl-pick ${path in s.draft ? "moved" : ""}`}><span class=${bare ? "sr" : ""}>${label}</span><select class="field" name=${path} disabled=${!s.may} value=${now} title=${about(now)?.does || ""} onChange=${e => s.put(path, e.target.value)}>
    ${list.map(id => html`<option value=${id} disabled=${asks(id) && !able && id !== now}>${options?.[id] || NAMES[id] || about(id)?.title || id}${asks(id) && !able ? ", none set up" : ""}</option>`)}</select></label>`
}

// The model of a part that asks one.
export function WhichModel({ s, part, bare }) {
  const off = !part.step || !(part.asks ? part.asks(s) : ["model", "llm", "topdown"].includes(s.get(part.path)))
  if (off) return html`<span class="dim">No model</span>`
  const spec = s.model(part.step), path = `llm.models.steps.${part.step}`
  if (!spec) return html`<span class="dim" title=${s.data.models[part.step]?.why_none || ""}>None set up</span>`
  if (s.data.models[part.step].choices.length < 2) return html`<span>${spec.model}</span>`
  return html`<${ModelPick} steps=${[part.step]} bare=${bare} value=${s.get(path)} onChange=${m => s.put(path, m || null)}/>`
}

// What each layer says about a setting, from the standard to this namespace. The last one that says something counts.
export function Ladder({ s, path }) {
  const from = s.from(path) || "default"
  return html`<div class="pl-ladder" role="list">${LAYERS.map(([id, name]) => html`<div role="listitem" class=${id === from ? "on" : ""}><b>${name}</b><span class="dim">${said(path, id === "default" ? s.standard(path) : at(s.data.layers[id], path))}</span></div>`)}</div>`
}

// Buttons of a panel of settings. Saving is at the bottom of the window.
export const ToStandard = ({ s, paths }) => s.may && paths.some(p => s.from(p) === "namespace" && s.draft[p] !== null) &&
  html`<button type="button" class="btn sm" title="Takes away what this namespace says about this" onClick=${() => s.unset(paths)}>Back to the standard</button>`

// ---- the frame of every screen of this place ------------------------------------------------------------------------
// A screen with its settings beside it. On a narrow window a button opens them.
export function Frame({ title, lede, actions, side, label = "Settings", open, onClose, children, s }) {
  const [own, setOwn] = useState(false)
  const shut = () => {
    setOwn(false)
    onClose?.()
  }
  return html`<div class="pl"><${PageHead} title=${title} lede=${lede}>${actions}${side && html`<button type="button" class="btn pl-open" onClick=${() => setOwn(true)}>${label}</button>`}<//>
    <div class=${side ? "beside" : ""}><div class="pl-main">${children}</div>${side && html`<${Pane} label=${label} open=${own || open} onClose=${shut}>${side}<//>`}</div>
    ${s && html`<${Unsaved} s=${s}/>`}</div>`
}

// What a screen says first: a sentence, and a number with its unit.
export const Says = ({ children, n, of }) => html`<div class="pl-says"><p>${children}</p>${n && html`<div><b class="num">${n}</b><span class="dim small">${of}</span></div>`}</div>`

// ---- the stages -----------------------------------------------------------------------------------------------------
const ICONS = { read: "M4 2h6l3 3v9H4zM10 2v3h3M6 8h5M6 11h5", extract: "M3 13l1-3l7-7l2 2l-7 7zM9 5l2 2", verify: "M3 8.5l3.5 3.5L13 4.5", ontology: "M8 3v4M8 7H4v3M8 7h4v3M6.5 1.5h3v2h-3zM2.5 10.5h3v3h-3zM10.5 10.5h3v3h-3z",
  map: "M2 5h9M8 2l3 3l-3 3M14 11H5M8 8l-3 3l3 3", tidy: "M3 3l5 5v6M13 3L8 8", index: "M3 3h10M3 6.5h10M3 10h6M11.5 12.5a2 2 0 1 0-.01 0M13 14l1.5 1.5", question: "M5.5 6a2.5 2.5 0 1 1 3.5 2.3c-.8.4-1 .8-1 1.7M8 13v.2",
  words: "M7 11.5a4.5 4.5 0 1 0-.01 0M10.5 10.5L14 14", meaning: "M3 13L8 3l5 10z", graph: "M3 12.5a1.5 1.5 0 1 0 .01 0M8 4a1.5 1.5 0 1 0 .01 0M13 10a1.5 1.5 0 1 0 .01 0M4 11.5L7.3 6.5M9 6l3 4.3", rank: "M12 3H4l4 5l-4 5h8",
  rerank: "M4 3v10M4 13l-2-2M4 13l2-2M8 4h6M8 8h4.5M8 12h3", answer: "M2 3h12v8H7l-3 3v-3H2z", groups: "M5 7.5a2.8 2.8 0 1 0-.01 0M11.5 7a2 2 0 1 0-.01 0M9 14a2.5 2.5 0 1 0-.01 0", subjects: "M2 3h4M4 3v9h4M4 7.5h4M10 7.5h4M10 12h4", themes: "M4 4l8 2M4 4l2 8M12 6l-6 6M4 2.5a1.5 1.5 0 1 0 .01 0M12 4.5a1.5 1.5 0 1 0 .01 0M6 10.5a1.5 1.5 0 1 0 .01 0", summaries: "M3 3h10M3 6h10M3 9h10M3 12h6" }

// The sign of a stage in a ring, filled where a model works.
export const Sign = ({ id, filled, tone = "" }) => html`<span class=${`pl-sign ${filled ? "filled" : ""} ${tone}`}><svg width="16" height="16" viewBox="0 0 16 16" aria-hidden="true"><path d=${ICONS[id]}/></svg></span>`

const alg = (stage, step, more) => ({ stage, step, path: CHOSEN[stage] || `algorithms.${stage}.name`, ...more })
// The stages in their order. `part` says in whose list a stage is, `by` who does it, `knobs` are its settings with the
// main one first, `steps` are those that a model takes, and `see` is the screen that shows it at work.
export const STAGES = [
  { part: "documents", id: "read", name: "Read", does: "Files into pieces of text", told: "Argus takes a file apart into pieces of text along its headings, tables and paragraphs.", fixed: "By structure", knobs: ["extraction.read_new"], steps: [], see: ["reading", "See what a document brought"] },
  { part: "documents", id: "extract", name: "Extract", does: "Facts out of each piece", told: "Somebody reads each piece and writes down what it says, each fact with the words that say it.", by: alg("reader", "extract", { options: { heuristic: "Patterns", model: "A model" } }), knobs: ["extraction.readings", "extraction.gleanings"], steps: ["extract", "questions"], see: ["reading", "See what a document brought"] },
  { part: "documents", id: "verify", name: "Verify", does: "Is the quote really there?", told: "A fact stays only when its quote is in the text, word for word. That is always on. A model that reads also checks that the quote says so.", fixed: "The quote", words: ["The quote must be in the text", "Always on, cannot be turned off"], knobs: [], steps: ["verify"], asks: s => s.get("extraction.backend") !== "heuristic", see: ["reading", "See what a document brought"] },
  { part: "documents", id: "ontology", name: "Ontology", does: "Classes and properties", told: "Words that come back in several documents become classes and properties. What has too little behind it waits.", by: alg("discovery", ""), knobs: ["evidence.documents", "evidence.examples", "evidence.pairs", "evidence.document_share", ALG("discovery", "syn_containment")], steps: ["canon_types", "canon_preds", "same_concept", "choose_parent", "taxonomy", "define", "cluster"], see: ["formed", "See how the ontology formed"] },
  { part: "documents", id: "map", name: "Map", does: "Facts onto the ontology", told: "Each fact gets the closest class and property. A fact that Argus is less sure of goes to Review.", by: alg("population", ""), knobs: ["review.commit_threshold", "review.mode", ALG("population", "embed_map")], steps: ["repair"], see: ["reading", "See what a document brought"] },
  { part: "documents", id: "tidy", name: "Tidy", does: "Joins repeats, ends old facts", told: "Two names of one thing become one, and a new fact ends the one that it replaces. Every join can be taken back.", by: alg("resolution", ""), also: [alg("contradiction", "contradict", { label: "Ends old facts", options: { rules: "Rules", model: "A model", off: "Nobody" } })], knobs: [ALG("resolution", "merge_name"), ALG("resolution", "merge_context"), ALG("resolution", "suggest"), "knowledge.resolution"], steps: ["contradict"], see: ["same", "See which names are close"] },
  { part: "documents", id: "index", name: "Index", does: "Words and vectors", told: "Everything is kept twice for a search: by its words, and as a vector. Without an embedding model vectors only know spelling.", by: { path: "search.embedder", step: "embed", options: { hash: "Spelling", llm: "A model" } }, words: s => s.get("search.embedder") === "hash" ? ["Vectors by spelling", "A model would add meaning"] : ["Vectors by meaning", "From an embedding model"], knobs: [], steps: ["embed"] },
  { part: "groups", id: "groups", name: "Groups", does: "Documents that are alike", told: "Documents that use the same words come together, and those with the same text count as one wording.", by: alg("topics", ""), also: [alg("cluster_names", "name_topics", { label: "Names them" }), alg("cluster_check", "check_clusters", { label: "Checks them" })], knobs: [ALG("patterns", "alike"), ALG("patterns", "varied"), ALG("patterns", "words"), ALG("topics", "restarts")], steps: ["name_topics", "check_clusters", "explain_cluster", "regroup_clusters", "report_clusters", "read_pattern", "draft_labels", "label_documents"], see: ["grouping", "See the groups"] },
  { part: "groups", id: "subjects", name: "Subjects", does: "A tree to file them under", told: "A tree of subjects is drafted from the groups. New documents are filed in it as they come.", by: alg("taxonomy_build", "subjects"), also: [alg("taxonomy_filing", "file_documents", { label: "Files documents" })], knobs: [ALG("taxonomy_build", "least"), ALG("taxonomy_build", "widest"), ALG("taxonomy_filing", "close"), ALG("taxonomy_filing", "most")], steps: ["subjects", "file_documents"], see: ["subjects", "See the tree"] },
  { part: "groups", id: "themes", name: "Themes", does: "Things that hang together", told: "Things with many links between them form a theme, and large themes hold finer ones. Broad questions are answered from them.", by: alg("themes", ""), knobs: [ALG("themes", "largest"), ALG("themes", "resolution"), ALG("themes", "depth")], steps: ["theme_report"], asks: () => false, see: ["themes", "See the themes"] },
  { part: "questions", id: "question", name: "Question", does: "Names, dates and kinds", told: "Argus looks for names of things, for days and for what kind of answer is wanted. The walk in the graph starts from the names.", fixed: "Rules", knobs: ["search.anchors", "ask.recipe", "search.timeout_ms", "ask.timeout_ms"], steps: [], see: ["explain", "Explain a question"] },
  { part: "questions", id: "words", name: "Words", does: "Finds by full text", told: "Looks for the words of the question, in all their forms.", fixed: "Full text", knobs: ["search.candidates"], steps: [], see: ["explain", "Explain a question"] },
  { part: "questions", id: "meaning", name: "Meaning", does: "Finds by vectors", told: "Looks for what is close to the question, also when it uses other words.", by: { path: "search.embedder", step: "embed", options: { hash: "Spelling", llm: "A model" } }, knobs: ["search.vector_weight"], steps: ["embed"], see: ["explain", "Explain a question"] },
  { part: "questions", id: "graph", name: "Graph", does: "Walks along the links", told: "Starts at the names in the question and follows the links. What it reaches is a list of its own, beside words and meaning.", fixed: "A walk", knobs: ["search.max_hops", "search.fan_out", "search.anchors", "search.graph_weight", "search.keep_near"], steps: [], see: ["walk", "See a walk"] },
  { part: "questions", id: "rank", name: "Rank", does: "Three lists become one", told: "The place in each list counts, not the score, so that no way of finding drowns the others.", fixed: "By place", knobs: ["search.graph_weight", "search.vector_weight"], steps: [], see: ["explain", "Explain a question"] },
  { part: "questions", id: "rerank", name: "Rerank", does: "The best to the top", told: "Reads what was found once more and puts it in its last order. Only the top of that list is given to the answer.", by: alg("reranker", "rerank"), words: s => [(s.algorithm("reranker")?.does || "").split(". ")[0], ""], knobs: [], steps: ["rerank"], see: ["explain", "Explain a question"] },
  { part: "questions", id: "answer", name: "Answer", does: "Writes it, with its sources", told: "Rules make sentences out of the facts. A model reads the passages too and writes in its own words, with a source for each sentence.", by: { path: "ask.writer", step: "answer", options: { rules: "Rules", model: "A model" } }, knobs: ["ask.passages"], steps: ["answer", "reflect", "weigh"], see: ["explain", "Explain a question"] },
]
export const stage = id => STAGES.find(x => x.id === id)
const byOf = x => x.by ? { asks: x.asks, ...x.by } : { step: x.steps[0], asks: x.asks || (() => false) }
// All settings of a stage, and the nearest of those who set one of them.
const pathsOf = x => [...[x.by, ...x.also || []].filter(Boolean).map(b => b.path), ...x.knobs, ...x.steps.map(t => `llm.models.steps.${t}`)]
const setBy = (s, x) => ["namespace", "tenant", "deployment"].find(l => pathsOf(x).some(p => s.from(p) === l))
const works = (s, x) => x.steps.length > 0 && !!s.model(x.steps[0]) && (x.asks ? x.asks(s) : !x.by?.step || ["model", "llm", "topdown"].includes(s.get(x.by.path)))

// ---- the pipe beside the stages -------------------------------------------------------------------------------------
// Each row draws its own piece of the pipe, 96 wide and 100 high, so that rows can have any height.
const V = (x, a = 0, b = 100) => `M${x} ${a}V${b}`
const bend = (x0, y0, x1, y1) => `M${x0} ${y0}C${x0} ${(y0 + y1) / 2} ${x1} ${(y0 + y1) / 2} ${x1} ${y1}`
// How far down the side pipe goes in the rows of what is grouped.
const BESIDE = { groups: 100, subjects: 100, themes: 50 }
const WAYS = { words: 18, meaning: 48, graph: 78 }
// The strands between Extract and Ontology, one for each reading.
const strands = n => n < 2 ? [48] : Array.from({ length: Math.min(n, 5) }, (_, i) => 23 + 50 * i / (Math.min(n, 5) - 1))
function pipeOf(id, readings) {
  if (id === "read") return [["", V(48, 50)]]
  if (id === "extract") return [["", V(48, 0, 50)], ...strands(readings).map(x => ["thin", bend(48, 50, x, 100)])]
  if (id === "verify") return strands(readings).map(x => ["thin", V(x)])
  if (id === "ontology") return [...strands(readings).map(x => ["thin", bend(x, 0, 48, 50)]), ["", V(48, 50)]]
  if (id in BESIDE) return [["", V(18)], ["side", V(58, 0, BESIDE[id])]]
  if (id === "question") return [["", bend(18, 0, 48, 50)], ...Object.entries(WAYS).map(([k, x]) => [k, bend(48, 50, x, 100)])]
  if (id in WAYS) return Object.entries(WAYS).map(([k, x]) => [k, V(x)])
  if (id === "rank") return [...Object.entries(WAYS).map(([k, x]) => [k, bend(x, 0, 48, 50)]), ["", V(48, 50)]]
  return [["", V(48, 0, id === "answer" ? 50 : 100)]]
}
function Pipe({ id, filled, readings }) {
  const x = WAYS[id] || (id in BESIDE ? 58 : 48)
  return html`<div class="pl-pipe"><svg viewBox="0 0 96 100" preserveAspectRatio="none" aria-hidden="true">${pipeOf(id, readings).map(([kind, d]) => html`<path class=${kind} d=${d}/>`)}</svg><i style=${{ left: `${x / .96}%` }}><${Sign} id=${id} filled=${filled} tone=${id in WAYS ? id : ""}/></i></div>`
}

// ---- the screen -----------------------------------------------------------------------------------------------------
function Stage({ s, x, on, most, onPick }) {
  const filled = works(s, x), used = x.steps.reduce((n, t) => n + (s.data.tokens[t] || 0), 0), who = setBy(s, x), words = typeof x.words === "function" ? x.words(s) : x.words
  return html`<div class=${`pl-stage ${on ? "on" : ""}`} data-stage=${x.id} onClick=${onPick}><${Pipe} id=${x.id} filled=${filled} readings=${s.get("extraction.backend") === "heuristic" ? 1 : s.get("extraction.readings")}/>
    <div class="pl-name"><button type="button" aria-pressed=${on} onClick=${onPick}>${x.name}</button><span class="dim small">${x.does}</span></div>
    <div>${x.by ? html`<${DoneBy} s=${s} part=${x.by} bare/>` : html`<span class="dim">${x.fixed}</span>`}</div>
    <div><${WhichModel} s=${s} part=${byOf(x)} bare/></div>
    <div>${words ? html`<span class="small">${words[0]}</span><span class="dim small">${words[1]}</span>` : html`<${Knob} s=${s} path=${x.knobs[0]} slim/>`}</div>
    <div class="pl-used">${used ? html`<i style=${{ width: `${Math.max(4, used / most * 100)}%` }}></i><span class="num">${short(used)}</span>` : html`<span class="dim">None</span>`}</div>
    <div>${who ? html`<span class="tag flag">${WHOSE[who]}</span>` : html`<span class="dim">Standard</span>`}</div></div>`
}
// A number of tokens in a few letters.
export const short = n => n >= 1e6 ? `${(n / 1e6).toFixed(1)} M` : n >= 1e3 ? `${Math.round(n / 1e3)} k` : many(n)

// How far the walk goes, as rings around the names in the question. What lies further out is not reached.
function Rings({ hops }) {
  const rx = k => k * 24 + 6, ry = k => rx(k) * .42, dots = Array.from({ length: 22 }, (_, i) => ({ k: 1 + Math.floor(i * 6 / 22), a: i * 2.4 }))
  const put = d => [160 + rx(d.k) * Math.cos(d.a), 68 + ry(d.k) * Math.sin(d.a)]
  const from = (d, i) => d.k === 1 ? [160, 68] : put(dots.slice(0, i).filter(o => o.k === d.k - 1).sort((a, b) => near(a, d) - near(b, d))[0])
  const near = (a, b) => Math.hypot(...put(a).map((v, i) => v - put(b)[i]))
  return html`<svg class="pl-rings" viewBox="0 0 320 136" role="img" aria-label=${`The walk goes ${plural(hops, "link")} far`}>${[6, 5, 4, 3, 2, 1].map(k => html`<ellipse class=${k <= hops ? "in" : ""} cx="160" cy="68" rx=${rx(k)} ry=${ry(k)}/>`)}
    ${dots.map((d, i) => html`<line class=${d.k <= hops ? "in" : ""} x1=${from(d, i)[0]} y1=${from(d, i)[1]} x2=${put(d)[0]} y2=${put(d)[1]}/>`)}${dots.map(d => html`<circle class=${d.k <= hops ? "in" : ""} cx=${put(d)[0]} cy=${put(d)[1]} r="4"/>`)}<circle class="start" cx="160" cy="68" r="7"/></svg>`
}

// All about the stage that is picked.
function About({ s, x }) {
  const main = x.knobs[0] || x.by?.path, parts = [x.by, ...x.also || []].filter(Boolean)
  return html`<h2>${x.name}</h2><p class="dim">${x.told}</p>
    ${x.id === "graph" && html`<h3>How far it walks from the names</h3><${Rings} hops=${s.get("search.max_hops")}/>`}
    ${parts.length > 0 && html`<h3>Who does it</h3><div class="pl-set">${parts.map((p, i) => html`<${DoneBy} s=${s} part=${p} label=${p.label || "Done by"} key=${i}/>`)}</div><p class="small dim">${parts[0].stage && s.algorithms(parts[0].stage).find(a => a.name === s.get(parts[0].path))?.does}</p>`}
    ${x.knobs.length > 0 && html`<h3>Settings</h3><div class="pl-set">${x.knobs.map(p => html`<${Knob} s=${s} path=${p} key=${p}/>`)}</div>`}
    ${main && html`<h3>Where “${KNOBS[main]?.label || "Done by"}” comes from</h3><${Ladder} s=${s} path=${main}/>`}
    <div class="row pl-do">${x.see && html`<a class="btn sm" href=${href(x.see[0])}>${x.see[1]}</a>`}<${ToStandard} s=${s} paths=${pathsOf(x)}/></div>`
}

const HEADS = ["", "Stage", "Done by", "Model", "Main setting", "Tokens", "Set by"]
const PARTS = [["documents", "Documents"], ["groups", "Groups, subjects and themes"], ["questions", "Questions"]]

// What the stages before filled, and the questions draw from.
const Tank = ({ counts: c }) => html`<div class="pl-tank"><b>The graph</b>${c && html`<span>${plural(c.documents, "document")}</span><span>${plural(c.entities, "entity", "entities")}</span><span>${plural(c.assertions.committed || 0, "fact")}</span>`}<span class="pl-quiet">Everything a question can reach</span></div>`

// What holds for all models together, and how far the namespace is from the standard.
function Around({ s, limits }) {
  const all = (limits?.limits || []).map(l => l.limit).filter(l => !l.provider), l = all[0], changed = STAGES.filter(x => setBy(s, x)).length, off = s.data.settings.llm?.off
  return html`<div class="pl-around"><span>${off ? html`<b>All models are off</b> in this namespace` : Object.values(s.data.models).some(m => m.choices?.length) ? html`<b>${plural(STAGES.filter(x => works(s, x)).length, "stage")}</b> ask a model` : html`<b>No model is set up</b>, rules do everything`}</span>
    ${l && html`<span>At most ${l.requests_per_minute > 0 && html`<b>${many(l.requests_per_minute)}</b> requests `}${l.requests_per_minute > 0 && l.tokens_per_minute > 0 && "and "}${l.tokens_per_minute > 0 && html`<b>${many(l.tokens_per_minute)}</b> tokens `}a minute</span>`}
    <span class="grow"></span><span>${changed ? html`<span class="tag flag">${plural(changed, "stage")}</span> not standard` : "Everything is standard"}</span></div>`
}

export function PipelineView({ query }) {
  const { state, s } = useSettings(), counts = useData(() => benchCall("GetOverview"), []).data?.counts, limits = useData(() => gatewayCall("Limits").catch(() => null), []).data
  const x = stage(query.stage) || stage("graph"), pick = id => () => { location.replace(href("pipeline", null, { stage: id })) }
  return html`<${Loading} state=${state}>${() => {
    const most = Math.max(1, ...STAGES.map(y => y.steps.reduce((n, t) => n + (s.data.tokens[t] || 0), 0)))
    return html`<${Frame} title="Pipeline" lede="Every setting of this namespace, in the order in which documents and questions go through them. Pick a stage to tune it." s=${s} label=${x.name} open=${!!query.stage} onClose=${() => location.replace(href("pipeline"))} side=${html`<${About} s=${s} x=${x} key=${x.id}/>`}
      actions=${html`<a class="btn" href=${href("presets")}>Presets</a><a class="btn primary" href=${href("explain")}>Explain a question</a>`}>
      <${Around} s=${s} limits=${limits}/><div class="pl-stages"><div class="pl-stage pl-heads" aria-hidden="true">${HEADS.map(h => html`<div>${h}</div>`)}</div>
      ${PARTS.map(([part, name]) => html`<section aria-label=${name}>${STAGES.filter(y => y.part === part).map(y => html`<${Stage} key=${y.id} s=${s} x=${y} on=${y === x} most=${most} onPick=${pick(y.id)}/>`)}</section>${part === "documents" && html`<${Tank} counts=${counts}/>`}`)}</div>
      <p class="pl-key small dim"><span><i class="dot filled"></i>A model works here</span><span><i class="dot"></i>Rules, no model</span><span><i class="tick"></i>The standard value</span><span>Tokens are those of this month</span></p><//>`
  }}<//>`
}

// ---- models for each step -------------------------------------------------------------------------------------------
// Who does each kind of work that a model could do, and what happens without one.
const WHO = [
  { id: "extract", name: "Extract", does: "Reads a text, lists its facts", of: "extract", without: "Patterns and word lists read instead. They find names, tables and plain sentences, and miss what is said between the lines." },
  { id: "verify", name: "Verify", does: "Checks a fact against its quote", of: "verify", without: "The quote must still be in the text, word for word. Whether it says what the fact says is not checked." },
  { id: "ontology", name: "Ontology", does: "Joins kinds, builds the tree", of: "ontology", asks: () => true, without: "Counts of examples decide which words become a class. Words that mean the same but look different stay apart." },
  { id: "tidy", name: "Contradict", does: "Does a new fact end an old one?", of: "tidy", part: 1, without: "Words such as “moved from” or “no longer” end a fact. Anything else is left for a person." },
  { id: "summaries", name: "Summaries", does: "Writes about an entity", by: alg("summaries", "summarize", { options: { template: "Fixed sentences", model: "A model", off: "Nobody" } }), steps: ["summarize"], without: "The facts are put into fixed sentences. They read stiffly and leave nothing out." },
  { id: "meaning", name: "Meaning", does: "Turns text into vectors", of: "meaning", without: "Vectors are made from spelling. They find other forms of a word, and no other words for the same." },
  { id: "groups", name: "Groups", does: "Names and explains them", of: "groups", part: 1, without: "A group is called by the words that tell it from the others." },
  { id: "subjects", name: "Subjects", does: "Drafts the tree and files", of: "subjects", without: "The tree comes from groups of documents, and a document goes to the subject whose words it has." },
  { id: "themes", name: "Themes", does: "Writes the report of one", of: "themes", without: "The report is made out of the facts of the theme, each with its source." },
  { id: "rerank", name: "Rerank", does: "Orders what was found", of: "rerank", without: "What holds the rare words of the question, close together, comes first." },
  { id: "answer", name: "Answer", does: "Writes it, with sources", of: "answer", without: "Sentences are made out of the facts, each with its source. Passages are not read." },
].map(w => {
  const x = w.of && stage(w.of), by = w.by || (w.part ? x.also[w.part - 1] : x.by) || null
  return { ...w, by, knobs: w.part || w.id === "verify" ? [] : x?.knobs || [], steps: w.steps || (w.part ? [by.step] : x.steps), asks: w.asks || (w.part ? null : x?.asks) }
})
// The model that works here as [provider, model], and nothing when rules do.
function workerOf(s, w) {
  const on = w.asks ? w.asks(s) : w.by?.step && ["model", "llm", "topdown"].includes(s.get(w.by.path)), m = on && s.model(w.steps[0])
  return m ? [m.provider || "", m.model] : null
}

const ROW = 58, TOP = 34
// Where the boxes of the models and of their providers stand, one under the other.
function boxes(groups, height) {
  const sizes = groups.map(g => Math.max(76, g.length * 26)), free = Math.max(0, height - TOP - sizes.reduce((a, b) => a + b, 0)), gap = Math.min(60, free / Math.max(1, groups.length))
  let y = TOP + Math.max(0, free - gap * (groups.length - 1)) / 2
  return sizes.map(h => {
    const box = { y, h }
    y += h + gap
    return box
  })
}
const rope = (x0, y0, x1, y1) => `M${x0} ${y0}C${(x0 + x1) / 2} ${y0} ${(x0 + x1) / 2} ${y1} ${x1} ${y1}`

// The steps on the left, who does them in the middle, and where that runs on the right. A rope is as thick as its tokens.
function Ropes({ s, on, onPick }) {
  const [ref, width] = useWidth(), rows = WHO.map(w => ({ w, by: workerOf(s, w), used: w.steps.reduce((n, t) => n + (s.data.tokens[t] || 0), 0) }))
  const names = [...new Set(rows.filter(r => r.by).map(r => r.by.join("\n")))], groups = [...names.map(n => rows.filter(r => r.by?.join("\n") === n)), rows.filter(r => !r.by)].filter(g => g.length)
  const height = TOP + WHO.length * ROW, mid = boxes(groups, height), x0 = width * .28, x1 = width * .46, wide = width * .21, x3 = width * .8
  const providers = [...new Set(names.map(n => n.split("\n")[0]))], right = boxes(providers.map(() => [1]), height), most = Math.max(1, ...rows.map(r => r.used)), thick = n => 2 + 14 * n / most
  return html`<div class="pl-scroll"><div class="pl-ropes" ref=${ref} style=${{ height: `${height}px` }}>${width > 0 && html`<svg width=${width} height=${height} aria-hidden="true">
      ${groups.map((g, i) => g.map((r, k) => html`<path class=${`${r.by ? `m${i % 4}` : ""} ${r.w.id === on ? "on" : ""}`} style=${{ strokeWidth: thick(r.used) }} d=${rope(x0, TOP + rows.indexOf(r) * ROW + ROW / 2, x1, mid[i].y + mid[i].h * (k + .5) / g.length)}/>`))}
      ${names.map((n, i) => html`<path class=${`m${i % 4}`} style=${{ strokeWidth: Math.min(24, thick(groups[i].reduce((a, r) => a + r.used, 0))) }} d=${rope(x1 + wide, mid[i].y + mid[i].h / 2, x3, right[providers.indexOf(n.split("\n")[0])].y + 38)}/>`)}</svg>
    <b class="pl-head" style=${{ left: 0 }}>Step</b><b class="pl-head" style=${{ left: `${x1}px` }}>Done by</b><b class="pl-head" style=${{ left: `${x3}px` }}>Runs at</b>
    ${rows.map((r, i) => html`<button type="button" class="pl-step" aria-pressed=${r.w.id === on} style=${{ top: `${TOP + i * ROW}px`, width: `${x0}px` }} onClick=${() => onPick(r.w.id)}><b>${r.w.name}</b><span class="dim small">${r.w.does}</span></button>`)}
    ${groups.map((g, i) => html`<div class=${`pl-box ${g[0].by ? `m${i % 4}` : "rules"}`} style=${{ left: `${x1}px`, top: `${mid[i].y}px`, width: `${wide}px`, height: `${mid[i].h}px` }}><b>${g[0].by ? g[0].by[1] : "Rules"}</b><span>${g[0].by ? `${short(g.reduce((n, r) => n + r.used, 0))} tokens this month` : "No model is asked"}</span></div>`)}
    ${providers.map((p, i) => html`<div class="pl-box at" style=${{ left: `${x3}px`, top: `${right[i].y}px`, width: `${width - x3}px` }}><b>${p || "The standard"}</b><span class="dim">Provider</span></div>`)}
    ${!providers.length && html`<a class="pl-box none" href=${href("models")} style=${{ left: `${x3}px`, top: `${TOP + 40}px`, width: `${width - x3}px` }}><b>Add a provider</b><span>Then a model can do any of these</span></a>`}`}</div></div>`
}

export function StepsView({ query }) {
  const { state, s } = useSettings(), w = WHO.find(x => x.id === query.step) || WHO[0], [busy, run] = useBusy()
  const off = !!state.data?.settings.llm?.off, turn = () => run(() => act(() => settingsCall("Put", { merge: true, settings: { llm: { off: !off } } }), off ? "Models may work again in this namespace" : "No model is asked in this namespace any more"))
  return html`<${Loading} state=${state}>${() => {
    const asked = WHO.filter(x => workerOf(s, x)).length, used = Object.values(s.data.tokens).reduce((a, b) => a + b, 0), path = `llm.models.steps.${w.steps[0]}`
    return html`<${Frame} title="Models for each step" lede="Which model does which step, what it reads and writes in a month, and what happens without it." s=${s} label=${w.name} open=${!!query.step} onClose=${() => location.replace(href("steps"))}
      actions=${html`<a class="btn" href=${href("models")}>Providers</a>${s.may && html`<button type="button" class="btn primary" disabled=${busy} onClick=${turn}>${off ? "Let models work again" : "Switch all models off"}</button>`}`}
      side=${html`<h2>${w.name}</h2><p class="dim">${w.does}</p>
        <h3>Who does it</h3><div class="pl-set">${w.by && html`<${DoneBy} s=${s} part=${w.by}/>`}<p class="pl-pick"><span>Model</span><span><${WhichModel} s=${s} part=${{ step: w.steps[0], path: w.by?.path || "", asks: w.asks }} bare/></span></p></div>
        ${w.knobs.length > 0 && html`<h3>How carefully</h3><div class="pl-set">${w.knobs.map(p => html`<${Knob} s=${s} path=${p} key=${p}/>`)}</div>`}
        <h3>Without a model</h3><p>${w.without}</p><h3>When the provider refuses</h3><p>Calls wait for as long as the provider asks. Argus does not switch to another model by itself.</p>
        <h3>Where the model comes from</h3><div class="pl-ladder" role="list">${LAYERS.map(([id, name]) => html`<div role="listitem" class=${id === (s.from(path) || "default") ? "on" : ""}><b>${name}</b><span class="dim">${id === "default" ? s.data.models[w.steps[0]]?.standard?.model || "none set up" : at(s.data.layers[id], path)?.model || "not set"}</span></div>`)}</div>
        <div class="row pl-do"><${ToStandard} s=${s} paths=${[path, ...w.by ? [w.by.path] : [], ...w.knobs]}/></div>`}>
      <${Says} n=${used ? short(used) : ""} of="tokens this month">${off ? "All models are off here. Rules do every step." : asked ? `${plural(asked, "step")} ${asked === 1 ? "asks" : "ask"} a model, ${WHO.length - asked} ${WHO.length - asked === 1 ? "works" : "work"} by rules. All of it runs without a model too.` : "No model is set up, so rules do every step. Everything works, with less understanding of what is said between the lines."}<//>
      <${Ropes} s=${s} on=${w.id} onPick=${id => location.replace(href("steps", null, { step: id }))}/><//>`
  }}<//>`
}
