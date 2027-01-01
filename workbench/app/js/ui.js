// Shared pieces: the API client, tiny stores, and the components every screen uses.
import { html, useState, useEffect, useLayoutEffect, useRef, useCallback } from "../vendor/htm-preact.js"
export { html, useState, useEffect, useRef, useCallback }
export { useMemo, useErrorBoundary, render } from "../vendor/htm-preact.js"

// ---- API ---------------------------------------------------------------------------------
export const reviewer = () => localStorage.getItem("argus.reviewer") || "reviewer"
export const setReviewer = v => {
  localStorage.setItem("argus.reviewer", v.trim() || "reviewer")
  bus.emit("identity")
}
const token = () => sessionStorage.getItem("argus.token") || ""
export const setToken = v => {
  signed = ""
  sessionStorage.setItem("argus.token", v)
}
// Forgets what this tab kept about the graph it showed: the conversation, the point in time and the uploads. For the
// next person, and for another graph.
export const forget = () => ["argus.ask", "argus.time", "argus.uploads"].forEach(k => sessionStorage.removeItem(k))
// Who the service takes this tab for: "session" when somebody signed in, and "name" where nobody does and the reader says
// it. Until GetMe has told, a tab with a token sends no name, so it never sends the one of who sat here before.
let signed = ""
const saysName = () => signed ? signed === "name" : !token()
// Notes what GetMe told. Says true when the name was missing from the requests so far.
export const learnIdentity = me => {
  const said = saysName()
  signed = me.mode === "members" ? "session" : "name"
  return saysName() && !said
}
// Whether the sign-in is missing or has ended. Then nothing is asked of the service until somebody signs in.
let ended = false
export const tryAgain = () => { ended = false }

// What the screens show, each with what the clock of the service said when it was loaded. The time goes with every
// write, so that the service can refuse to save over what another person changed in the meantime. When two parts of a
// screen show the thing that is written, the older one counts. What only a search or a poll loaded does not.
const shown = new Set(), loadedAt = new WeakMap()
let clock = ""
const seenOf = write => {
  const ids = write.match(/\b(?!add_|set_)[a-z]{3}_\w+/g) || []
  return shown.size && [...shown].filter(s => s.data && ids.some(id => JSON.stringify(s.data).includes(id))).map(s => s.at).sort()[0] || clock
}
// What an address or a cookie says. One that is not encoded well is taken as it is.
export const decoded = text => { try { return decodeURIComponent(text) } catch { return text } }
// The workspace of this tab, empty for the one the service takes by itself. A new tab opens the one that was chosen last,
// and a tab that loads again stays in its own.
export const chosenLast = () => localStorage.getItem("argus.tenant") || ""
let tenant = sessionStorage.getItem("argus.tenant") ?? chosenLast()
export const setTenant = v => {
  tenant = v
  sessionStorage.setItem("argus.tenant", v)
  localStorage.setItem("argus.tenant", v)
}
export const chosenTenant = () => tenant
// The namespace this page was opened in. The cookie belongs to all tabs, so another tab may have changed it since. When
// that one went to another workspace, the cookie is about a namespace there, and this tab keeps the one it had.
// A page that was just moved out of a namespace that is gone is in the default one, whatever the cookie says.
export const GONE = "argus.gone"
export const cookieNamespace = () => decoded((document.cookie.match(/(?:^|; )argus_ns=([^;]*)/) || [])[1] || "default")
export const namespace = sessionStorage.getItem(GONE) ? "default" : tenant !== chosenLast() && sessionStorage.getItem("argus.namespace") || cookieNamespace()
sessionStorage.setItem("argus.tenant", tenant)
sessionStorage.setItem("argus.namespace", namespace)
export const baseHeaders = () => {
  const h = { "x-argus-namespace": namespace, "x-argus-only-there": "1" }   // a screen makes no namespace by writing
  if (saysName()) h["x-argus-actor"] = encodeURIComponent(reviewer())
  if (token()) h.authorization = "Bearer " + token()
  if (tenant) h["x-argus-tenant"] = tenant
  return h
}

// The point in time every screen looks at: a day in the world and a moment of our knowledge. Empty means now.
export const timeView = {
  get() { try { return JSON.parse(sessionStorage.getItem("argus.time") || "{}") } catch { return {} } },
  active() {
    const t = this.get()
    return !!(t.valid_at || t.tx_at)
  },
  set(v) {
    const t = {}
    if (v.valid_at) t.valid_at = v.valid_at
    if (v.tx_at) t.tx_at = v.tx_at
    sessionStorage.setItem("argus.time", JSON.stringify(t))
    bus.emit("time")
    bus.emit("changed")
  },
}
// The change behind an answer, when the service kept what it takes to undo it.
const undoOf = new WeakMap()
// The id that undoes a change, by the answer to it. Empty when it cannot be undone.
export const undoneBy = r => undoOf.get(r) || ""
// The models behind an answer, by the step each took, and their names in words.
const modelsOf = new WeakMap()
export const modelOf = data => [...new Set(Object.values(modelsOf.get(data) || {}))].join(" and ")
// What is said to somebody who changes something while the clock is set to another time.
export const PAST = "You are looking at another point in time. Go back to now (the clock in the top bar) to make changes."

// What the service refuses, without its ids and the names of its fields. The address of a provider that does not answer
// is for whoever manages the settings.
const WORDS = [
  [/\b(cls|prp)_\w+ is deprecated/, "it was retired in the meantime"],
  [/There is no subject sbj_\w+ in this taxonomy/i, "This subject is not in the taxonomy any more. Somebody may have removed it"],
  [/^not found: 'doc_\w+'$/, "This source was removed."],
  [/^not found: '\w+'$/, "This is not here any more. Somebody may have removed it."],
  [/valid_from must be before valid_to/, "The first day has to be before the last one"],
]
export const inWords = text => {
  const said = WORDS.reduce((t, [from, to]) => t.replace(from, to), text)
  return can("settings.manage") ? said : said.replace(/((?:the|The) (?:language |embedding )?model did not answer)[^]*$/, "$1. Try again later, or ask somebody who manages the settings")
}
// The same for one change of the ontology, which starts with the kind of the error.
export const opInWords = text => inWords(text.replace(/^\w+: /, ""))

// Whether the service said that the namespace of this page was deleted, or is not there, which ends everything in it.
// Then the page moves to another one (namespace.js), with a word about it.
export function noticeGone(said) {
  const of = `the namespace ${namespace} `, how = String(said).startsWith(of) && /^(was|is being) deleted|^is not here/.exec(String(said).slice(of.length))
  if (how) bus.emit("gone", how[0] === "is not here" ? `There is no namespace ${namespace} here.` : `The namespace ${namespace} was deleted.`)
  return !!how
}

// Why a request came to nothing: somebody stopped it, or no answer came in the time it had, or the service is away.
const unanswered = (signal, late) => signal?.aborted ? Object.assign(new Error("You stopped it before there was an answer."), { code: "canceled" })
  : late?.aborted ? Object.assign(new Error("The service did not answer in time."), { code: "deadline_exceeded" }) : new Error("The service did not answer. Check that it is still running.")
// How an error is named above its message.
export const endOf = (error, other) => ({ canceled: "Stopped", deadline_exceeded: "Time ran out" })[error.code] || other

// A request to the service. `reads` says that it changes nothing. `signal` stops it, and so does the end of `most`, in
// milliseconds. The service stops its work then too.
async function api(url, { body, force, reads, headers: more, signal, most }) {
  if (ended) throw new Error("Sign in again to go on.")
  const sent = JSON.stringify(body)
  const headers = { "content-type": "application/json", ...baseHeaders(), ...more }
  if (!reads) {
    headers["x-argus-seen"] = seenOf(url + sent)
    headers["x-argus-undo"] = "1"
  }
  if (force) headers["x-argus-force"] = "1"
  const late = most && AbortSignal.timeout(most), stops = [signal, late].filter(Boolean)
  let res, text
  try {
    res = await fetch(url, { method: "POST", headers, body: sent, ...stops.length && { signal: AbortSignal.any(stops) } })
    text = await res.text()
  } catch {
    throw unanswered(signal, late)
  }
  const now = reads && res.ok && res.headers.get("x-argus-now")
  if (now) clock = now
  let data
  try { data = JSON.parse(text) } catch { data = text }
  if (!res.ok) {
    data = data || {}
    if (res.status === 401 && !ended) {
      ended = true
      bus.emit("auth")
    }
    const gone = noticeGone(data.message)
    const conflict = data.conflict || JSON.parse(decodeURIComponent(res.headers.get("x-argus-conflict") || "null"))
    if (res.status === 409 && conflict && !force)   // someone else got there first: let the person decide
      return new Promise((resolve, reject) => bus.emit("conflict", { conflict,
        retry: () => api(url, { body, force: true, reads, headers: more }).then(resolve, reject),
        cancel: () => {
          bus.emit("changed")
          reject(new Error(""))
        } }))
    if (res.status === 403 && more?.["argus-settings"]) forgetPicks()   // the next try goes to the standard model
    const d = data.detail || data.message
    throw Object.assign(new Error(typeof d === "string" ? inWords(d) : Array.isArray(d) ? d.map(x => x.msg).join(", ") : `Request failed (${res.status})`), { code: data.code, gone })
  }
  const change = res.headers.get("x-argus-undo")
  if (change && data && typeof data === "object") undoOf.set(data, change)
  if (now && data && typeof data === "object") loadedAt.set(data, now)
  const models = res.headers.get("x-argus-models")
  if (models && data && typeof data === "object") modelsOf.set(data, Object.fromEntries(new URLSearchParams(models.replaceAll(",", "&"))))
  return data
}

// ---- the services of argus over their protobuf contracts ----------------------------------
// Every field has the name it has in proto/, also when it is zero. One that is optional is left out when it is not set.
// The calls that change something. A preview of a change does not, and neither does a query in SPARQL.
const WRITES = /^(Accept|Add|Answer|Apply|AskFor|Assign|Bulk|Calibrate|Cancel|Change|Clone|Correct|Create|Decide|Delete|Done|Edit|Extend|Finish|Import|Keep|Load|Mark|Merge|Pause|Pin|Place|Propose|Publish|Pulse|Put|Read|Refresh|Release|Remove|Resolve|Restore|Retype|Revert|Run(?!Sparql)|Save|Scan|Set|Split|Start|Sync|Tag|Take|Undo|Unpin|Unwatch|Update|Vote|Watch(?!ing)|Write)/

// The steps that the models of a call take, for the calls that a person waits for. ModelPick chooses the model of a step.
const DISCOVER = ["extract", "canon_types", "canon_preds", "taxonomy", "same_concept", "choose_parent", "define"]
const STEPS_OF = { Ask: ["answer", "reflect", "weigh"], CreateDraft: ["curate"], RefreshSummary: ["summarize"], WriteThemeReport: ["theme_report"], AskForChanges: ["subjects"], StartPopulation: ["extract"], StartDiscovery: DISCOVER,
  GetClusterNews: ["report_clusters"], CheckClusters: ["check_clusters"], RegroupClusters: ["regroup_clusters"], ExplainCluster: ["explain_cluster"], ReadPattern: ["read_pattern"],
  StartLabelling: ["label_documents", "draft_labels"], ChangeLabelling: ["label_documents"] }
export const stepsOf = method => STEPS_OF[method]

// The models that the person here chose for the steps, in this workspace and namespace. Each is a provider and a model.
const picksKey = () => `argus.models ${tenant} ${namespace}`
const picks = () => { try { return JSON.parse(localStorage.getItem(picksKey()) || "{}") } catch { return {} } }
const setPicks = all => {
  localStorage.setItem(picksKey(), JSON.stringify(all))
  bus.emit("models")
}
const forgetPicks = () => setPicks({})
// A header that says what was chosen for the steps of a call, and nothing when that is the standard.
const picked = method => {
  const steps = Object.fromEntries(Object.entries(picks()).filter(([step]) => STEPS_OF[method]?.includes(step)))
  return Object.keys(steps).length ? { "argus-settings": JSON.stringify({ llm: { models: { steps } } }) } : null
}

// The calls of a service. With `past` its reads answer for the point in time that the screens look at. With `present` it
// is about now whatever they look at, so its changes are never refused. `at` is a point in time of the caller's own, and
// `how` what stops a call (api).
export const service = (name, { past, present } = {}) => async (method, body = {}, at, how) => {
  const reads = !WRITES.test(method) || !!body.preview || !!body.dry_run, t = at || past && timeView.get() || {}
  if (!reads && !present && timeView.active()) throw new Error(PAST)
  const headers = { ...t.valid_at && { "x-valid-at": t.valid_at }, ...t.tx_at && { "x-tx-at": t.tx_at }, ...picked(method) }
  return api(`/${name}/${method}`, { body, reads, headers, ...how })
}

// The settings of the namespace, a change of the algorithm of a stage, questions, and the namespaces.
export const gatewayCall = service("argus.llmgateway.v1.LLMGatewayService", { present: true })
export const settingsCall = service("argus.settings.v1.SettingsService")
export const setAlgorithm = (stage, name) => settingsCall("Put", { merge: true, settings: { algorithms: { [stage]: { name } } } })
export const askCall = service("argus.ask.v1.AskService", { past: true })
export const searchCall = service("argus.search.v1.SearchService", { past: true })
export const spaceCall = service("argus.namespaces.v1.NamespacesService", { present: true })
export const accessCall = service("argus.access.v1.AccessService", { present: true })
export const extract = service("argus.extraction.v1.ExtractionService")
export const sourceCall = service("argus.knowledge.v1.SourcesService", { past: true })
export const knowledgeCall = service("argus.knowledge.v1.KnowledgeService", { past: true })
export const historyCall = service("argus.knowledge.v1.HistoryService")
export const ontologyCall = service("argus.registry.v1.OntologyService", { past: true })
export const reviewCall = service("argus.review.v1.ReviewService", { past: true })
export const teamCall = service("argus.review.v1.TeamService", { present: true })
export const benchCall = service("argus.workbench.v1.WorkbenchService", { past: true })

// The rows of a list, which were loaded when the list was.
export const rows = async call => {
  const list = await call
  if (loadedAt.has(list)) loadedAt.set(list.items, loadedAt.get(list))
  return list.items
}

// Fetch a file with the same credentials as every other call, as it was at the point in time that the screens look at.
export async function exported(path, params) {
  const q = new URLSearchParams(Object.entries({ ...timeView.get(), ...params }).filter(([, v]) => v !== "" && v != null))
  const res = await fetch(q.size ? `${path}?${q}` : path, { headers: baseHeaders() })
  if (!res.ok) {
    noticeGone((await res.json().catch(() => ({}))).detail)
    throw new Error(`The export failed (${res.status})`)
  }
  return res
}
// Fetch a file and hand it to the browser as a download.
export async function download(path, params) {
  try {
    const res = await exported(path, params)
    const name = (/filename="([^"]+)"/.exec(res.headers.get("content-disposition") || "") || [])[1] || "export"
    save(name, await res.blob())
  } catch (e) { toast(e.message, true) }
}

// Hand a text or a blob to the browser as a download.
export function save(name, content, type) {
  const a = Object.assign(document.createElement("a"), { href: URL.createObjectURL(new Blob([content], { type: type || content.type })), download: name })
  document.body.appendChild(a)
  a.click()
  a.remove()
  setTimeout(() => URL.revokeObjectURL(a.href), 2000)
  toast(`Downloaded ${name}`)
}

// The names that a sample made up, which GetMe tells. They are on what the sample says they did and in no list.
let samples = new Set()
export const setSamples = names => { samples = new Set(names || []) }
export const isSample = name => samples.has(name)
// A name in a sentence, marked when a sample made it up.
export const named = name => name && isSample(name) ? `${name} (sample)` : name
// Who did something: a person by name, an agent by name with whom it works for, and argus's own steps as the agents.
let agents = {}
export const setAgents = byName => { agents = byName || {} }
export const doer = (name, kind) => kind === "human" ? named(name) : agents[name] || (kind === "agent" ? "the agents" : named(name))

// What the person who is here may do, by the short names of GetMe (curate, steward, admin) or by the action.
// Until the service has told, everything is offered.
let rights = null
export const setRights = me => { rights = new Set([...Object.keys(me.can).filter(k => me.can[k]), ...me.rights]) }
export const can = what => !rights || rights.has(what)
// Changing the status of a class or a property changes the ontology.
export const mayReview = kind => can(kind === "class" || kind === "property" ? "steward" : "curate")

// What was last asked for on a row. A row is a new one after each reload, so a key that is pressed twice asks once.
// In a queue any answer counts as "answered": the next key must not change it while the row is still on the screen.
const askedOf = new WeakMap()
export const once = (row, what) => (askedOf.get(row) || row.review) !== what && !!askedOf.set(row, what)

// What a change of the ontology moved: entities to another class, facts to another property.
export const amounts = x => x ? [x.retyped && plural(x.retyped, "entity", "entities"), x.repointed && plural(x.repointed, "fact")].filter(Boolean).join(" and ") : ""

// What a change broke, told after what it did. The service counts it when the ontology changed or entities were merged.
export const fitNote = r => {
  const x = (r && (r.revalidation || (r.result && r.result.revalidation))) || {}, s = n => n === 1 ? "s" : ""
  const out = []
  if (x.held) out.push(`${plural(x.held, "fact")} no longer fit${s(x.held)} and wait${s(x.held)} in Review.`)
  if (x.confirmed) out.push(`${plural(x.confirmed, "fact")} that a person confirmed no longer fit${s(x.confirmed)}. Check consistency on the Overview lists them.`)
  if (x.disagree) out.push(`${plural(x.disagree, "group")} of facts cannot all be true, see Review, Conflicts.`)
  return out.join(" ")
}

// Run a write, say what happened, offer to undo it when that can be done, and tell every open view to reload.
// They reload after a refusal too, so that a select goes back to what is so.
export async function act(fn, done) {
  try {
    const r = await fn()
    const change = r && undoOf.get(r)
    const note = fitNote(r), said = typeof done === "function" ? done(r) : done
    if (said) toast(note ? `${said.replace(/([^.])$/, "$1.")} ${note}` : said, false, change && (() => act(() => reviewCall("UndoAgentChange", { id: change }), "Undone")))
    bus.emit("changed")
    return r
  } catch (e) {
    if (e.message) {
      toast(e.message, true)
      bus.emit("changed")
    }
    return undefined
  }
}

// ---- event bus, toasts, routing ----------------------------------------------------------
export const bus = {
  subs: {},
  on(ev, fn) {
    (this.subs[ev] ||= new Set()).add(fn)
    return () => this.subs[ev].delete(fn)
  },
  emit(ev, arg) { (this.subs[ev] || []).forEach(fn => fn(arg)) },
}
export const toast = (text, bad = false, undo) => bus.emit("toast", { text, bad, undo, id: Math.random() })
export const openSource = (docId, span, factId) => bus.emit("source", { docId, span, factId })

function parseHash() {
  const raw = location.hash.replace(/^#\/?/, "")
  const [path, qs] = raw.split("?")
  const parts = path.split("/").filter(Boolean).map(decoded)
  return { view: parts[0] || "overview", id: parts[1] || null, query: Object.fromEntries(new URLSearchParams(qs || "")) }
}
export function href(view, id, query) {
  const q = new URLSearchParams(Object.entries(query || {}).filter(([, v]) => v !== "" && v != null)).toString()
  return `#/${view}${id ? "/" + encodeURIComponent(id) : ""}${q ? "?" + q : ""}`
}
export const go = (view, id, query) => { location.hash = href(view, id, query) }
// The same without a step for the Back button, for a setting that is moved many times.
export const goQuietly = (view, id, query) => location.replace(href(view, id, query))
// The page of one fact.
export const factHref = id => `#/item/fact/${id}`
export function useRoute() {
  const [r, set] = useState(parseHash())
  useEffect(() => {
    const f = () => set(parseHash())
    addEventListener("hashchange", f)
    f()   // the address may have changed since the first drawing
    return () => removeEventListener("hashchange", f)
  }, [])
  return r
}

// Load data for a view, reloads when deps change or after any write. When that fails, what was there stays only if it
// is still what was asked for.
export function useData(fn, deps) {
  const [state, set] = useState({ data: null, error: null, loading: true })
  const seq = useRef(0), held = useRef({})
  const load = useCallback(() => {
    const n = ++seq.current
    set(s => ({ ...s, loading: true }))
    fn().then(data => {
      if (n !== seq.current) return
      Object.assign(held.current, { data, at: loadedAt.get(data) || clock })
      set({ data, of: load, error: null, loading: false })
    }, error => n === seq.current && set(s => ({ data: s.of === load ? s.data : null, of: load, error, loading: false })))
  }, deps)
  useEffect(load, [load])
  useEffect(() => bus.on("changed", load), [load])
  useEffect(() => {
    shown.add(held.current)
    return () => shown.delete(held.current)
  }, [])
  // old: what is shown is still the answer for the settings before.
  return { ...state, reload: load, old: !!state.data && state.of !== load }
}

// Loads again and again while the service works on what is shown (`going`), less and less often. After any change it is
// soon again.
export function useWhile(state, going, first = 1000, most = 30000) {
  const wait = useRef(first)
  useEffect(() => bus.on("changed", () => { wait.current = first }), [])
  useEffect(() => {
    if (!going) {
      wait.current = first
      return
    }
    if (state.loading) return
    const t = setTimeout(state.reload, wait.current)
    wait.current = Math.min(wait.current * 1.5, most)
    return () => clearTimeout(t)
  }, [going, state.loading])
}

// For a button that must not do its work twice: `[busy, run]`, where `run` does nothing while the last one goes on.
export function useBusy() {
  const [busy, setBusy] = useState(false), on = useRef(false)
  const run = async fn => {
    if (on.current) return
    on.current = true
    setBusy(true)
    try {
      return await fn()
    } finally {
      on.current = false
      setBusy(false)
    }
  }
  return [busy, run]
}

// For what is asked again and again, such as a search while somebody types: `last(request, done)` hands on the answer
// only while no other request came after it, and `last()` drops the one that is on its way. `failed` gets its error.
export function useLast() {
  const n = useRef(0)
  return useCallback((request, done, failed) => {
    const mine = ++n.current
    if (request) request.then(x => mine === n.current && done(x), e => mine === n.current && failed?.(e))
  }, [])
}

// For work that nobody may want to wait for: `next()` is the signal of a new request and stops the one before, `stop()`
// stops the one under way. Leaving the screen does too.
export function useStop() {
  const now = useRef(null)
  const stop = useCallback(() => now.current?.abort(), [])
  const next = useCallback(() => {
    stop()
    now.current = new AbortController()
    return now.current.signal
  }, [])
  useEffect(() => stop, [])
  return [next, stop]
}

// Closes the thing that was opened last when Escape is pressed. It listens from the moment the thing is in the page, not
// after the next paint, because a dialog may take the place of another one while the key is pressed.
const opened = []
document.addEventListener("keydown", e => {
  if (e.key === "Escape" && opened.length) opened[opened.length - 1].current(e)
})
export function useEscape(open, close) {
  const now = useRef()
  now.current = close
  useLayoutEffect(() => {
    if (!open) return
    opened.push(now)
    return () => { opened.splice(opened.indexOf(now), 1) }
  }, [open])
}

// Closes a menu or a list of results that is open, on a click beside it and on Escape.
export function useOutside(ref, open, close) {
  useEscape(open, close)
  useEffect(() => {
    if (!open) return
    const f = e => { if (ref.current && !ref.current.contains(e.target)) close() }
    document.addEventListener("mousedown", f)
    return () => document.removeEventListener("mousedown", f)
  }, [open])
}

// For `ref`: the field that has the focus when it appears. It is called before a dialog is in the page, hence the wait.
export const af = el => {
  if (!el || el.dataset.af) return
  el.dataset.af = 1
  queueMicrotask(() => {
    el.focus()
    if (el.select) el.select()
  })
}

// ---- formatting ---------------------------------------------------------------------------
export const STATUSES = ["UNREVIEWED", "REVIEWED", "ACCEPTED", "REJECTED"]
export const STATUS_LABEL = { UNREVIEWED: "Unreviewed", REVIEWED: "Reviewed", ACCEPTED: "Accepted", REJECTED: "Rejected" }
const STATUS_HELP = {
  UNREVIEWED: "Nobody has looked at this yet. Agents may still change it.",
  REVIEWED: "A person changed or created this. Locked against agent changes.",
  ACCEPTED: "A person confirmed this as it is. Locked against agent changes.",
  REJECTED: "Wrong. Kept for the record, taken out of the live view, not proposed again.",
}
export const plural = (n, one, many) => `${n.toLocaleString()} ${n === 1 ? one : many || one + "s"}`
export function when(iso) {
  if (!iso) return ""
  const d = new Date(iso), now = new Date()
  const mins = Math.round((now - d) / 60000)
  if (mins < 1) return "just now"
  if (mins < 60) return `${mins} min ago`
  if (d.toDateString() === now.toDateString()) return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })
  return d.toLocaleDateString([], { day: "numeric", month: "short" }) + " " + d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })
}
// A long text cut at the end of a line or two. The whole of it belongs in a title.
export const short = (text, most = 160) => String(text ?? "").length > most ? String(text).slice(0, most - 1).trimEnd() + "…" : String(text ?? "")
// What a model cost.
export const cost = v => v > 0 && v < 0.0001 ? "less than $0.0001" : `$${(v || 0).toFixed(v && v < 0.01 ? 4 : 2)}`
export const factValue = f => f.object ? f.object.name : String(f.value ?? "")

// ---- small components ----------------------------------------------------------------------
export function Glyph({ status, size = 13 }) {
  const r = size / 2 - 1.2, c = size / 2
  return html`<svg width=${size} height=${size} viewBox="0 0 ${size} ${size}" aria-hidden="true">
    ${status === "UNREVIEWED" && html`<circle cx=${c} cy=${c} r=${r} fill="none" stroke="currentColor" stroke-width="1.6" stroke-dasharray="2.4 2"/>`}
    ${status === "REVIEWED" && html`<g><circle cx=${c} cy=${c} r=${r} fill="none" stroke="currentColor" stroke-width="1.6"/><path d="M${c} ${c - r}a${r} ${r} 0 0 1 0 ${2 * r}z" fill="currentColor"/></g>`}
    ${status === "ACCEPTED" && html`<circle cx=${c} cy=${c} r=${r + .6} fill="currentColor"/>`}
    ${status === "REJECTED" && html`<g><circle cx=${c} cy=${c} r=${r} fill="none" stroke="currentColor" stroke-width="1.6"/><path d="M${c - r * .7} ${c + r * .7}L${c + r * .7} ${c - r * .7}" stroke="currentColor" stroke-width="1.6"/></g>`}
  </svg>`
}
export const Status = ({ status, label = true }) => html`<span class="st ${status}" title=${STATUS_HELP[status]}><${Glyph} status=${status}/>${label && STATUS_LABEL[status]}</span>`

export function Menu({ button, children, left, cls = "" }) {
  const [open, setOpen] = useState(false)
  const ref = useRef()
  useOutside(ref, open, () => setOpen(false))
  // The entry that was chosen goes away, so its button has the focus next, and a dialog gives it back there.
  const chosen = e => e.target.closest("[role=menuitem]") && ref.current.querySelector("button").focus()
  return html`<span class="menu-wrap" ref=${ref}>
    ${button(open, () => setOpen(o => !o))}
    ${open && html`<div class="menu ${left ? "left" : ""} ${cls}" role="menu" onClickCapture=${chosen} onClick=${() => setOpen(false)}>${children}</div>`}
  </span>`
}

// Gives one fact, entity, class or property a review status.
export const setStatus = (kind, id, review, done) => act(() => reviewCall("Tag", { kind, id, review }), done || `Marked ${STATUS_LABEL[review].toLowerCase()}`)

// The status of one thing, and the control that changes it.
export function StatusPicker({ kind, id, status }) {
  if (!mayReview(kind)) return html`<${Status} status=${status}/>`
  return html`<${Menu} button=${(open, toggle) => html`<button class="st st-btn ${status}" aria-haspopup="menu" aria-expanded=${open} onClick=${e => {
    e.stopPropagation()
    toggle()
  }}
      title="Change review status"><${Glyph} status=${status}/>${STATUS_LABEL[status]}</button>`}>
    ${STATUSES.map(s => html`<button role="menuitem" class="st ${s}" onClick=${() => s !== status && setStatus(kind, id, s)}>
      <${Glyph} status=${s}/><b>${STATUS_LABEL[s]}${s === status ? " (now)" : ""}</b><small>${STATUS_HELP[s]}</small></button>`)}
  <//>`
}

export const Lock = ({ on }) => on ? html`<span class="lock" title="Locked: agents cannot change this"><svg width="12" height="13" viewBox="0 0 12 13"><rect x="1.5" y="5.5" width="9" height="6.5" rx="1.2" fill="currentColor"/><path d="M3.5 5.5V4a2.5 2.5 0 0 1 5 0v1.5" fill="none" stroke="currentColor" stroke-width="1.5"/></svg></span>` : null

export function Conf({ value }) {
  if (value == null) return null
  return html`<span class="conf ${value < 0.75 ? "low" : ""}" title="How sure the agents were"><i><b style="width:${Math.round(value * 100)}%"></b></i>${value.toFixed(2)}</span>`
}

// What a screen or a part of one says when it has nothing to show: what is missing, and how it gets here. `inside` is
// for one that sits in a panel already, `bad` for something that went wrong.
export const Empty = ({ title, inside, bad, cls = "", children }) => html`<div class="${inside ? "" : "panel"} empty ${bad ? "err" : ""} ${cls}">${title && html`<b>${title}</b>`}${children}</div>`

// Grey lines where the content will be. They wait a moment, so that a quick answer does not flash.
export const Skeleton = ({ children = "Loading" }) => html`<div class="skeleton" role="status"><span class="sr">${children}</span><i></i><i></i><i></i></div>`

// What takes longer than a second says so, and can be stopped.
export function Waiting({ what, onStop }) {
  const [n, setN] = useState(0)
  useEffect(() => {
    const t = setInterval(() => setN(x => x + 1), 1000)
    return () => clearInterval(t)
  }, [])
  return n > 0 && html`<p class="waiting small faint"><span>${what}, ${plural(n, "second")} so far</span><button type="button" class="btn sm" onClick=${onStop}>Stop</button></p>`
}

export function Loading({ state, children }) {
  if (state.error && !state.data) return html`<${Empty} title="Could not load this" bad>${state.error.message}<button class="btn sm" onClick=${state.reload}>Try again</button><//>`
  if (!state.data) return html`<${Skeleton}/>`
  return html`${state.error && html`<p class="notice err" role="alert">This may be out of date, it could not be loaded again. ${state.error.message} <button class="btn sm" onClick=${state.reload}>Try again</button></p>`}${children(state.data)}`
}

// `offset` comes from the address, where anybody can type anything. One that leads nowhere goes to the nearest page.
export function Pager({ total, offset, limit, onChange, noun = "row", nouns }) {
  const last = Math.max(0, Math.ceil(total / limit) - 1) * limit, at = Math.min(last, Math.max(0, Math.floor(offset) || 0))
  useEffect(() => { if (total && at !== offset) onChange(at) }, [total, offset])
  if (!total) return null
  return html`<div class="pager"><span class="num">${at + 1} to ${Math.min(total, at + limit)} of ${plural(total, noun, nouns)}</span>
    <button class="btn sm" disabled=${at === 0} onClick=${() => onChange(Math.max(0, at - limit))}>Previous</button>
    <button class="btn sm" disabled=${at + limit >= total} onClick=${() => onChange(at + limit)}>Next</button></div>`
}

const flat = children => [children].flat(Infinity).filter(Boolean)
export const Caret = () => html`<svg class="caret" width="10" height="10" viewBox="0 0 10 10" aria-hidden="true"><path d="M2 3.5l3 3 3-3" fill="none" stroke="currentColor" stroke-width="1.6"/></svg>`

// One choice of several, folded into a button that says what is chosen. The children are the buttons to choose from, the
// chosen ones with `aria-pressed`. With `many` it stays open for the next one, and `none` stands for no choice at all.
// `bare` leaves out the label, where what is chosen says enough by itself.
export function Choice({ label, bare, many, none, children }) {
  const [open, setOpen] = useState(false), ref = useRef()
  useOutside(ref, open, () => setOpen(false))
  const chosen = flat(children).filter(b => b.props["aria-pressed"])
  const pick = e => {
    if (many || !e.target.closest("button")) return
    setOpen(false)
    ref.current.querySelector("button").focus()
  }
  return html`<div class="choice" role="group" aria-label=${label} ref=${ref}>
    <button type="button" class="now" aria-expanded=${open} onClick=${() => setOpen(!open)}>${!bare && html`<span class="dim">${label}</span>`}${chosen.length ? chosen.map(b => html`<span class="is">${b.props.children}</span>`) : html`<span class="is">${none}</span>`}<${Caret}/></button>
    ${open && html`<div class="options" onClick=${pick}>${children}</div>`}</div>`
}

// A slider that shows its value while it moves, and changes the view when it is let go.
export function Slider({ label, name, value, min, max, step, ends, show, onSet, children }) {
  const [now, setNow] = useState(value)
  useEffect(() => setNow(value), [value])
  return html`<div class="slider"><label><span>${label} <b class="num">${show(now)}</b></span>
      <input type="range" name=${name} min=${min} max=${max} step=${step} value=${now} aria-valuetext=${show(now)} onInput=${e => setNow(+e.target.value)} onChange=${e => onSet(+e.target.value)}/></label>
    <div class="ends small faint"><span>${ends[0]}</span><span>${ends[1]}</span></div>${children}</div>`
}

export function StatusFilter({ value, counts = {}, onChange }) {
  const on = new Set((value || "").split(",").filter(Boolean))
  const toggle = s => {
    on.has(s) ? on.delete(s) : on.add(s)
    onChange(STATUSES.filter(x => on.has(x)).join(","))
  }
  return html`<${Choice} label="Status" none="Any" many>
    ${STATUSES.map(s => html`<button aria-pressed=${on.has(s)} onClick=${() => toggle(s)} title=${STATUS_HELP[s]}>
      <span class="st ${s}"><${Glyph} status=${s}/></span>${STATUS_LABEL[s]}<span class="n">${(counts[s] || 0).toLocaleString()}</span></button>`)}<//>`
}

// A dialog takes the focus, keeps it while it is open, and gives it back. What this returns goes on its box.
const FOCUSABLE = "a[href], button:not([disabled]), input:not([disabled]), select, textarea, summary, [tabindex='0']"
function useDialog(onClose) {
  const box = useRef(), [before] = useState(document.activeElement)
  useEscape(true, onClose)
  useEffect(() => {
    if (!box.current.contains(document.activeElement)) box.current.focus()
    return () => before && before.isConnected && before.focus()
  }, [])
  const stay = e => {
    if (e.key !== "Tab") return
    const all = [...box.current.querySelectorAll(FOCUSABLE)].filter(el => el.offsetParent), first = all[0], last = all[all.length - 1]
    if (!first || document.activeElement !== (e.shiftKey ? first : last)) return
    e.preventDefault()
    const to = e.shiftKey ? last : first
    to.focus()
  }
  return { ref: box, role: "dialog", "aria-modal": "true", tabindex: "-1", onKeyDown: stay }
}

export function Modal({ title, onClose, children }) {
  return html`<div><div class="modal-back" onClick=${onClose}></div><div class="modal" aria-label=${title} ...${useDialog(onClose)}>
    <h2>${title}</h2>${children}</div></div>`
}

// A dialog at the side, over the screen it belongs to.
export function Drawer({ label, onClose, cls = "", children }) {
  return html`<div><div class="drawer-back" onClick=${onClose}></div>
    <aside class="drawer ${cls}" aria-label=${label} ...${useDialog(onClose)}>${children}</aside></div>`
}

// Type to find an entity. `classId` narrows the list to that class and its subclasses.
export function EntityPicker({ value, onPick, classId, placeholder = "Find an entity", autofocus }) {
  const [q, setQ] = useState(value ? value.name : "")
  const [rows, setRows] = useState(null)
  const ref = useRef(), last = useLast()
  const close = () => {
    last()
    setRows(null)
  }
  useOutside(ref, !!rows, close)
  useEffect(() => { setQ(value ? value.name : "") }, [value && value.id])
  const search = text => {
    setQ(text)
    if (!text.trim()) return close()
    last(knowledgeCall("ListEntities", { q: text, class_id: classId, limit: 8 }).catch(() => ({ items: [] })), r => setRows(r.items.filter(e => e.status === "active")))
  }
  return html`<span class="picker block" ref=${ref}>
    <input class="field wide" value=${q} placeholder=${placeholder} ref=${autofocus ? af : null} onInput=${e => search(e.target.value)} onFocus=${e => e.target.select()}/>
    ${rows && html`<div class="results">${rows.length ? rows.map(e => html`<a href="#" onClick=${ev => {
      ev.preventDefault()
      close()
      setQ(e.name)
      onPick(e)
    }}>
      <b>${e.name}</b><span class="hint">${e.class}${e.aliases.length ? ", also " + e.aliases.slice(0, 2).join(", ") : ""}</span></a>`)
      : html`<${Empty} inside cls="tight">No entity matches “${q}”.<//>`}</div>`}
  </span>`
}

export function ClassSelect({ classes, value, onChange, any = "Any class", cls = "field", may = true }) {
  // indent by depth so the hierarchy reads in a flat select
  const kids = {}
  classes.filter(c => c.status === "accepted").forEach(c => (kids[c.parent || ""] ||= []).push(c))
  const out = []
  const walk = (p, d) => (kids[p] || []).sort((a, b) => a.label.localeCompare(b.label)).forEach(c => {
    out.push([c, d])
    walk(c.id, d + 1)
  })
  walk("", 0)
  return html`<select class=${cls} value=${value || ""} disabled=${!may} onChange=${e => onChange(e.target.value)} aria-label="Class">
    ${any !== null && html`<option value="">${any}</option>`}
    ${out.map(([c, d]) => html`<option value=${c.id}>${" ".repeat(d)}${c.label}</option>`)}</select>`
}

// Text that turns into an input when clicked, for those who may change it. The two have keys, so that a click on Cancel
// does not go on to the text that takes its place and open it again.
export function Editable({ value, onSave, multiline, placeholder, cls = "", may = true }) {
  const [editing, setEditing] = useState(false)
  const [v, setV] = useState(value)
  const closed = useRef(false), saved = useRef()
  // What somebody is typing stays when the text changes meanwhile. They hear of it, unless the change is their own.
  useEffect(() => {
    if (!editing) setV(value)
    else if (value !== saved.current) toast(`Somebody changed this to “${value}” while you were typing. Yours replaces it when you save.`, true)
  }, [value])
  if (!may) return html`<span class=${cls}>${value || html`<span class="faint">${placeholder}</span>`}</span>`
  if (!editing) return html`<span key="text" class="editable ${cls}" tabindex="0" role="button" title="Click to edit"
    onClick=${() => {
      closed.current = false
      setEditing(true)
    }} onKeyDown=${e => {
      if (e.key === "Enter") {
        closed.current = false
        setEditing(true)
      }
    }}>${value || html`<span class="faint">${placeholder}</span>`}</span>`
  const done = save => {
    if (closed.current) return
    closed.current = true
    setEditing(false)
    if (save && v.trim() && v.trim() !== (value || "")) {
      saved.current = v.trim()
      onSave(saved.current)
    } else setV(value)
  }
  const keys = e => {
    if (e.key === "Escape") done(false)
    if (e.key === "Enter" && (!multiline || e.metaKey || e.ctrlKey)) {
      e.preventDefault()
      done(true)
    }
  }
  return multiline
    ? html`<span key="input" class="stack"><textarea class="field ${cls}" ref=${af} value=${v} onInput=${e => setV(e.target.value)} onKeyDown=${keys}></textarea>
        <span class="row"><button class="btn sm primary" onClick=${() => done(true)}>Save</button><button class="btn sm quiet" onClick=${() => done(false)}>Cancel</button></span></span>`
    : html`<input class="field ${cls} wide" ref=${af} value=${v} onInput=${e => setV(e.target.value)} onKeyDown=${keys} onBlur=${() => done(true)}/>`
}

export function Aliases({ list, onAdd, onRemove, may = true, placeholder = "Add another name" }) {
  const [v, setV] = useState("")
  const add = () => {
    if (v.trim()) {
      onAdd(v.trim())
      setV("")
    }
  }
  return html`<div class="row g1">
    ${list.map(a => html`<span class="chip">${a}${may && html`<button aria-label="Remove ${a}" onClick=${() => onRemove(a)}>×</button>`}</span>`)}
    ${may && html`<input class="field tight" style="width:9.375rem" placeholder=${placeholder} aria-label=${placeholder} value=${v} onInput=${e => setV(e.target.value)}
      onKeyDown=${e => e.key === "Enter" && add()} onBlur=${add}/>`}</div>`
}

export const Quote = ({ ev, factId }) => html`<button class="quote" onClick=${e => {
  e.stopPropagation()
  openSource(ev.doc_id, [ev.start, ev.end], factId)
}} title="Read this in its source">
  ${ev.context && html`<span class="faint small block prewrap mb1">${ev.context}</span>`}“${ev.quote}”<cite>${ev.speaker ? ev.speaker + ", " : ""}${ev.doc_title || "source"}</cite></button>`

// ---- which model does it ------------------------------------------------------------------------------------------------
const isModel = (c, spec) => !!spec && c.provider === spec.provider && [c.model, c.id].includes(spec.model)

// What the LLM Gateway offers for each step, and what this namespace has set. A choice of the person here that is no
// longer on offer goes. All the pickers of a screen ask once.
let offered = null
bus.on("changed", () => { offered = null })
const loadOffered = () => offered ||= Promise.all([gatewayCall("Models"), settingsCall("Get")])
  .then(([d, own]) => {
    const steps = Object.fromEntries(d.steps.map(s => [s.step, s])), all = Object.entries(picks()), good = all.filter(([step, spec]) => steps[step]?.choices.some(c => isModel(c, spec)))
    if (good.length < all.length) setPicks(Object.fromEntries(good))
    return { steps, own: own.settings?.llm?.models?.steps || {} }
  }, () => ({ steps: {}, own: {} }))
export const dollars = n => `$${n.toFixed(2).replace(".00", "")}`
const choiceText = ({ model, provider, about: m = {} }, all) => `${model}${all.some(o => o.provider !== provider) ? ` on ${provider}` : ""}${m.input_usd || m.output_usd ? `, ${dollars(m.input_usd)} in, ${dollars(m.output_usd)} out` : ""}`
// What is known of a model, for the text over the list.
const known = m => m && [m.description, m.context_tokens && `${m.context_tokens.toLocaleString("en")} tokens fit into a call`, m.answer_tokens && `the longest answer has ${m.answer_tokens.toLocaleString("en")}`].filter(Boolean).join(", ")

// Sets a model for steps of the whole namespace. Without one they go back to the standard.
async function saveModels(steps, choice, own) {
  if (choice) return settingsCall("Put", { merge: true, settings: { llm: { models: { steps: Object.fromEntries(steps.map(s => [s, { ...own[s], ...choice }])) } } } })
  const { settings } = await settingsCall("Get")
  steps.forEach(s => delete settings.llm.models.steps[s])
  return settingsCall("Put", { settings })
}

// Lets a person choose the model for `steps`, which one call takes together, out of what the LLM Gateway offers. The
// choice is that of the person, and goes with each call of STEPS_OF. With `saved` it is a setting of the namespace, for
// work that nobody waits for. With `onChange` the form around it keeps it. It shows nothing when there is no choice.
export function ModelPick({ steps, label = "Model", bare, saved, value, onChange }) {
  const { data } = useData(loadOffered, []), [, redraw] = useState(0)
  useEffect(() => bus.on("models", () => redraw(n => n + 1)), [])
  const [first, ...rest] = steps.map(s => data?.steps[s] || { choices: [] })
  const choices = first.choices.filter(c => rest.every(s => s.choices.some(o => o.provider === c.provider && o.model === c.model))), may = !saved || can("settings.manage")
  if (choices.length < 2) return null
  const now = onChange ? value : (saved ? data.own : picks())[steps[0]], at = choices.findIndex(c => isModel(c, now)), gone = at < 0 && onChange && now
  const plain = [first, ...rest].every(s => isModel(s.standard, first.standard)) && (!saved || !now) ? `Standard: ${first.standard.model}` : "Standard"
  const pick = async e => {
    const c = choices[e.target.value], spec = c && { provider: c.provider, model: c.model }
    if (onChange) return onChange(spec)
    if (saved) return act(() => saveModels(steps, spec, data.own), c ? `${c.model} does this from now on` : "The standard model does this again")
    const all = picks()
    steps.forEach(s => spec ? all[s] = spec : delete all[s])
    setPicks(all)
  }
  return html`<label class="model-pick"><span class=${bare ? "sr" : ""}>${label}</span><select class="field" disabled=${!may} value=${gone ? "gone" : at < 0 ? "" : at} onChange=${pick}
      title=${may ? [known((choices[at] || choices[0]).about), "Prices are for a million tokens"].filter(Boolean).join(". ") : "People who manage the settings can change this"}>
    <option value="">${plain}</option>${gone && html`<option value="gone" disabled>${now.model}, no longer on offer</option>`}
    ${choices.map((c, i) => html`<option value=${i}>${choiceText(c, choices)}</option>`)}</select></label>`
}
