// Samples: a ready made namespace to look around in. SampleCard offers one on the empty Overview, SamplesDialog on
// every other screen, and Tour is the bar at the top of a sample: what it is, the next stop of its guided tour, and
// deleting it. A sample of an older version gets the way to the new one instead of the tour. Loading runs in the
// background on the service, so this only waits for it and opens the result.
import { can, html, useState, useEffect, useRef, bus, go, plural, when, Modal, service, spaceCall, knowledgeCall, ontologyCall, sourceCall } from "./ui.js"
import { choose, currentNamespace } from "./namespace.js"
import { titleOf } from "./screens.js"

const POLL = 1000
const taxonomyCall = service("argus.taxonomies.v1.TaxonomiesService")

// What there is to load, asked again while something is loading. opening is the sample to open once it is ready.
function useSamples() {
  const [data, setData] = useState(null)
  const [opening, setOpening] = useState("")
  const [err, setErr] = useState("")
  const read = () => spaceCall("ListSamples").then(setData, e => setErr(e.message))
  useEffect(() => { read() }, [])
  useEffect(() => {
    if (!data) return
    const mine = data.samples.find(s => s.id === opening)
    if (mine && mine.state === "ready") return choose(mine.namespace)
    if (mine && mine.state === "failed") {
      setErr(mine.error || "The sample could not be loaded.")
      return setOpening("")
    }
    if (!data.samples.some(s => s.state === "loading")) return
    const again = setTimeout(() => spaceCall("ListSamples").then(setData, () => setData(d => ({ ...d }))), POLL)
    return () => clearTimeout(again)
  }, [data, opening])
  const load = async s => {
    setErr("")
    setOpening(s.id)
    if (s.state === "ready" || s.state === "loading") return
    try { setData(await spaceCall("LoadSample", { id: s.id })) }
    catch (e) {
      setErr(e.message || "The sample could not be loaded.")
      setOpening("")
    }
  }
  return { data, opening, err, load }
}

function SampleList() {
  const { data, opening, err, load } = useSamples()
  if (!data) return err ? html`<p class="ns-bad" role="alert">${err}</p>` : null
  return html`${data.samples.map(s => html`<div class="sample" data-testid="sample-card" data-state=${s.state || "new"} key=${s.id}>
      <div class="grow"><h3>${s.title}</h3><p>${s.summary}</p><p class="dim small">${s.about}</p></div>
      ${s.namespace && s.namespace === currentNamespace() ? html`<span class="dim small">You are in it</span>`
        : s.state !== "ready" && !can("steward") ? html`<span class="dim small">Somebody who may edit the ontology can load it</span>`
        : html`<button class="btn primary" data-testid="sample-load" disabled=${opening === s.id || s.state === "loading"} onClick=${() => load(s)}>
          ${opening === s.id || s.state === "loading" ? `Reading ${plural(s.sources, "source")}` : s.state === "ready" ? "Open the sample" : "Explore this sample"}</button>`}
    </div>`)}
    ${err && html`<p class="ns-bad" role="alert">${err}</p>`}`
}

// The offer on the empty Overview.
export function SampleCard() {
  return html`<section class="samples" aria-label="Samples">
    <h2>Or look around in a sample first</h2>
    <p class="help">It has a namespace of its own, needs no model, and one click deletes it again.</p>
    <${SampleList}/></section>`
}

// The dialogs, outside the bars at the top so that they lie over them: what to explore, and deleting the current one.
export function SamplesDialog() {
  const [open, setOpen] = useState(false)
  const [deleting, setDeleting] = useState("")
  useEffect(() => bus.on("samples", () => setOpen(true)), [])
  useEffect(() => bus.on("sample-delete", setDeleting), [])
  if (deleting) return html`<${DeleteDialog} title=${deleting} onClose=${() => setDeleting("")}/>`
  if (!open) return null
  return html`<${Modal} title="Explore a sample" onClose=${() => setOpen(false)}>
    <p class="small">A sample gets a namespace of its own, so it never mixes with your data. It needs no model, and one click deletes it again.</p>
    <${SampleList}/>
    <div class="row"><span class="grow"></span><button class="btn" onClick=${() => setOpen(false)}>Close</button></div><//>`
}

function DeleteDialog({ title, onClose }) {
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState("")
  const remove = async () => {
    setBusy(true)
    try { await spaceCall("RemoveSample") }
    catch (e) {
      setErr(e.message || "The sample could not be deleted.")
      return setBusy(false)
    }
    localStorage.removeItem(progressKey())
    choose("default")
  }
  return html`<${Modal} title="Delete this sample?" onClose=${onClose}>
    <p>${title} is deleted with everything in it, also the files you added and the changes you made here. Your other namespaces stay as they are, and you can load the sample again.</p>
    ${err && html`<p class="ns-bad" role="alert">${err}</p>`}
    <div class="row"><span class="grow"></span><button class="btn" onClick=${onClose}>Keep it</button>
      <button class="btn danger" data-testid="sample-delete-yes" disabled=${busy} onClick=${remove}>${busy ? "Deleting" : "Delete the sample"}</button></div><//>`
}

const progressKey = () => `argus.tour.${currentNamespace()}`
// Where somebody is in the tour, by the titles of the stops. all is the tour of every feature, else it is the highlights.
function stored() {
  const none = { at: "", done: [], hidden: false, all: false }
  try { return { ...none, ...JSON.parse(localStorage.getItem(progressKey()) || "{}") } }
  catch { return none }
}

const elements = () => ontologyCall("GetGraph").then(d => [...d.classes, ...d.properties].map(x => ({ id: x.id, name: x.label })))
// The ids of things by their names, for the screens that are opened on something.
const LISTS = {
  entities: name => knowledgeCall("ListEntities", { q: name }).then(d => d.items),
  sources: name => sourceCall("ListSources", { q: name }).then(d => d.items),
  ontology: elements,
  split: elements,
  taxonomies: () => taxonomyCall("ListTaxonomies").then(d => d.taxonomies),
}
const idOf = async (view, name) => ((await (LISTS[view] || LISTS.entities)(name)) || []).find(x => (x.name || x.title) === name)?.id

// Scrolls to a part of a screen as soon as it is there.
function lookAt(label, tries = 40) {
  const part = document.querySelector(`main [aria-label="${label}"]`)
  if (part) part.scrollIntoView()
  else if (tries) setTimeout(() => lookAt(label, tries - 1), 150)
}

// Opens the screen of a stop. A thing that was renamed or deleted since is left out, so the screen opens without it.
async function visit({ view, things = [], query, look_at }) {
  const ids = (await Promise.all(things.map(name => idOf(view, name).catch(() => "")))).filter(Boolean)
  if (view === "graph") go(view, null, { ...query, focus: ids.join(",") })
  else go(view, ids[0], query)
  if (look_at) lookAt(look_at)
}

// What the button of a stop does, and what it says.
function action(step) {
  if (step.ask) return ["Ask it", () => go("ask", null, { q: step.ask })]
  if (step.open) return [`Open ${titleOf(step.open.view) || step.open.view}`, () => visit(step.open)]
  return null
}

function Stop({ tour, at, done, move, finish, more }) {
  const step = tour[at], act = action(step), last = at === tour.length - 1, seen = done.includes(step.title)
  return html`<div class="tour-stop" data-testid="tour-stop">
    <div class="grow"><b class="tour-title">${step.title}</b><span class="dim">${step.text}</span>
      ${step.ask && html`<span class="tour-ask">${step.ask}</span>`}</div>
    <div class="row tour-go">
      ${at > 0 && html`<button class="btn quiet" onClick=${() => move(at - 1)}>Back</button>`}
      ${act && html`<button class="btn ${seen ? "" : "primary"}" data-testid="tour-do" onClick=${() => {
        act[1]()
        finish(step.title)
      }}>${act[0]}</button>`}
      ${!last && html`<button class="btn ${seen ? "primary" : ""}" data-testid="tour-next" onClick=${() => move(at + 1)}>Next</button>`}
      ${last && more && html`<button class="btn ${seen ? "primary" : ""}" data-testid="tour-more" onClick=${more}>See every feature</button>`}
    </div></div>`
}

// The stops by the part of the tour they are in, each with its place in the whole tour.
function partsOf(tour) {
  const out = new Map()
  tour.forEach((s, i) => out.set(s.part, [...out.get(s.part) || [], i]))
  return [...out]
}

// Which part to look at, and the stops of that one. The highlights are one part.
function Way({ tour, at, done, move, all }) {
  const parts = all ? partsOf(tour) : [["Highlights", tour.map((_, i) => i)]], [here, now] = parts.find(([, stops]) => stops.includes(at))
  const seen = i => done.includes(tour[i].title)
  return html`<nav class="tour-way" aria-label="Parts of the tour">
    ${all && parts.map(([name, stops]) => html`<button key=${name} class="tour-part" data-testid="tour-part" aria-current=${name === here ? "true" : null}
        onClick=${() => move(stops.find(i => !seen(i)) ?? stops[0])}>${name} <span class="dim">${stops.filter(seen).length} of ${stops.length}</span></button>`)}
    <ol class="tour-stops" aria-label=${`Stops of ${here}`}>${now.map((i, n) => html`<li key=${i}><button aria-label=${`Stop ${n + 1}: ${tour[i].title}`} title=${tour[i].title}
      aria-current=${i === at ? "step" : null} class=${seen(i) ? "done" : ""} onClick=${() => move(i)}>${n + 1}</button></li>`)}</ol></nav>`
}

// The bar at the top of a sample.
export function Tour() {
  const [cur, setCur] = useState(null)
  const [p, setP] = useState(stored)
  const bar = useRef()
  useEffect(() => { spaceCall("ListSamples").then(d => setCur(d.current), () => {}) }, [])
  useEffect(() => {   // what sticks to the top of a screen sticks below the bar
    if (!bar.current) return
    const root = document.documentElement.style, watch = new ResizeObserver(() => root.setProperty("--tour", `${getComputedStyle(bar.current.parentElement).position === "sticky" ? bar.current.offsetHeight : 0}px`))
    watch.observe(bar.current)
    return () => {
      watch.disconnect()
      root.removeProperty("--tour")
    }
  }, [!cur])
  if (!cur) return null
  const save = next => {
    const v = { ...p, ...next }
    localStorage.setItem(progressKey(), JSON.stringify(v))
    setP(v)
  }
  // a sample of an older version comes without a tour
  const stops = cur.tour || [], short = stops.filter(s => s.highlight), all = p.all || !short.length, tour = all ? stops : short
  const at = Math.max(0, tour.findIndex(s => s.title === p.at)), move = i => save({ at: tour[i].title }), touring = !cur.old && !p.hidden
  // from the highlights the long tour goes on at the first stop that is still new
  const everything = () => save({ all: true, at: stops.find(s => !p.done.includes(s.title))?.title || "" })
  return html`<section class="tour" ref=${bar} data-testid="tour" aria-label="Sample and guided tour">
    <div class="tour-head">
      <span class="tour-name">Sample</span><b>${cur.title}</b><span class="dim small tour-when">Real documents, loaded ${when(cur.loaded_at)}</span>
      <span class="grow"></span>
      ${touring && short.length > 0 && html`<div class="seg" role="group" aria-label="How long the tour is" data-testid="tour-length">
        <button aria-pressed=${!all} onClick=${() => save({ all: false })}>Highlights</button>
        <button aria-pressed=${all} onClick=${everything}>Every feature</button></div>`}
      ${!cur.old && html`<button class="btn sm quiet" data-testid="tour-toggle" aria-expanded=${!p.hidden} onClick=${() => save({ hidden: !p.hidden })}>${p.hidden ? "Show the tour" : "Hide the tour"}</button>`}
      ${can("steward") && html`<button class="btn sm quiet danger" data-testid="sample-delete" onClick=${() => bus.emit("sample-delete", cur.title)}>Delete the sample</button>`}
    </div>
    ${cur.old && html`<div class="tour-stop"><div class="grow"><b class="tour-title">This is the sample of an older version</b>
        <span class="dim">Argus has a newer one now, with more in it and a tour. It gets a namespace of its own, and this one stays until somebody deletes it.</span></div>
      <button class="btn primary" onClick=${() => bus.emit("samples")}>See the new sample</button></div>`}
    ${touring && html`<${Way} tour=${tour} at=${at} done=${p.done} move=${move} all=${all}/>
      <${Stop} tour=${tour} at=${at} done=${p.done} move=${move} more=${!all && everything} finish=${title => save({ done: [...new Set([...p.done, title])] })}/>`}
  </section>`
}
