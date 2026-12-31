// Samples: a ready made namespace to look around in. SampleCard offers one on the empty Overview, SamplesDialog on
// every other screen, and Tour is the bar at the top of a sample: what it is, the next stop of its guided tour, and
// deleting it. A sample of an older version gets the way to the new one instead of the tour. Loading runs in the background on the service, so this only waits for it and opens the result.
import { can, html, useState, useEffect, useRef, bus, go, plural, when, Modal, spaceCall } from "./ui.js"
import { choose, currentNamespace } from "./namespace.js"
import { titleOf } from "./screens.js"

const POLL = 1000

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
function stored() {
  try { return { at: 0, done: [], hidden: false, ...JSON.parse(localStorage.getItem(progressKey()) || "{}") } }
  catch { return { at: 0, done: [], hidden: false } }
}

// What the button of a stop does, and what it says.
function action(step) {
  if (step.ask) return ["Ask it", () => go("ask", null, { q: step.ask })]
  if (step.open) return [`Open ${titleOf(step.open.view) || step.open.view}`, () => go(step.open.view, null, step.open.query)]
  return null
}

function Stop({ tour, at, done, move, finish }) {
  const step = tour[at], act = action(step), last = at === tour.length - 1
  return html`<div class="tour-stop" data-testid="tour-stop">
    <div class="grow"><b class="tour-title">${step.title}</b><span class="dim">${step.text}</span>
      ${step.ask && html`<span class="tour-ask">${step.ask}</span>`}</div>
    <div class="row tour-go">
      ${at > 0 && html`<button class="btn quiet" onClick=${() => move(at - 1)}>Back</button>`}
      ${act && html`<button class="btn ${done.includes(at) ? "" : "primary"}" data-testid="tour-do" onClick=${() => {
        act[1]()
        finish(at)
      }}>${act[0]}</button>`}
      ${!last && html`<button class="btn ${done.includes(at) ? "primary" : ""}" data-testid="tour-next" onClick=${() => move(at + 1)}>Next</button>`}
    </div></div>`
}

// The stops by the part of the tour they are in, each with its place in the whole tour.
function partsOf(tour) {
  const out = new Map()
  tour.forEach((s, i) => out.set(s.part, [...out.get(s.part) || [], i]))
  return [...out]
}

// Which part to look at, and the stops of that one.
function Way({ tour, at, done, move }) {
  const parts = partsOf(tour), here = tour[at].part
  return html`<nav class="tour-way" aria-label="Parts of the tour">
    ${parts.map(([name, stops]) => {
      const seen = stops.filter(i => done.includes(i)).length
      return html`<button key=${name} class="tour-part" data-testid="tour-part" aria-current=${name === here ? "true" : null}
        onClick=${() => move(stops.find(i => !done.includes(i)) ?? stops[0])}>${name} <span class="dim">${seen} of ${stops.length}</span></button>`
    })}
    <ol class="tour-stops" aria-label=${`Stops of ${here}`}>${parts.find(([name]) => name === here)[1].map((i, n) => html`<li key=${i}><button aria-label=${`Stop ${n + 1}: ${tour[i].title}`} title=${tour[i].title}
      aria-current=${i === at ? "step" : null} class=${done.includes(i) ? "done" : ""} onClick=${() => move(i)}>${n + 1}</button></li>`)}</ol></nav>`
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
  const at = cur.old ? 0 : Math.min(p.at, cur.tour.length - 1)
  return html`<section class="tour" ref=${bar} data-testid="tour" aria-label="Sample and guided tour">
    <div class="tour-head">
      <span class="tour-name">Sample</span><b>${cur.title}</b><span class="dim small tour-when">Real documents, loaded ${when(cur.loaded_at)}</span>
      <span class="grow"></span>
      ${!cur.old && html`<button class="btn sm quiet" data-testid="tour-toggle" aria-expanded=${!p.hidden} onClick=${() => save({ hidden: !p.hidden })}>${p.hidden ? "Show the tour" : "Hide the tour"}</button>`}
      ${can("steward") && html`<button class="btn sm quiet danger" data-testid="sample-delete" onClick=${() => bus.emit("sample-delete", cur.title)}>Delete the sample</button>`}
    </div>
    ${cur.old && html`<div class="tour-stop"><div class="grow"><b class="tour-title">This is the sample of an older version</b>
        <span class="dim">Argus has a newer one now, with more in it and a tour. It gets a namespace of its own, and this one stays until somebody deletes it.</span></div>
      <button class="btn primary" onClick=${() => bus.emit("samples")}>See the new sample</button></div>`}
    ${!cur.old && !p.hidden && html`<${Way} tour=${cur.tour} at=${at} done=${p.done} move=${i => save({ at: i })}/>
      <${Stop} tour=${cur.tour} at=${at} done=${p.done} move=${i => save({ at: i })} finish=${i => save({ done: [...new Set([...p.done, i])] })}/>`}
  </section>`
}
