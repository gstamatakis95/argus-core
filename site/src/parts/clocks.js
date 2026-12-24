// The two time axes as a map: across is the day in the world, up is the day we looked at our own records. Drag the
// point, or use the two sliders.
import { useState } from "preact/hooks"
import { html, months, shown, story, toDay, toNumber } from "./story.js"

const TITLES = ["A change", "Found out later"]
const LAST = toNumber(story.today)

const holds = (r, world, known) => r.known <= known && (!r.until || known < r.until) && r.from <= world && (!r.to || world < r.to)

export function Clocks() {
  const [which, setWhich] = useState(0)
  const plane = story.planes[which]
  const values = [...new Set(plane.rects.map(r => r.value))]
  const first = toNumber(plane.rects.map(r => r.from).sort()[0]) - 20
  const middle = Math.round((first + LAST) / 2)
  const [point, setPoint] = useState({ world: middle + 30, known: middle - 65 })
  const pct = n => Math.min(100, Math.max(0, ((n - first) / (LAST - first)) * 100))
  const clamp = n => Math.round(Math.min(LAST, Math.max(first, n)))
  const world = clamp(point.world), known = clamp(point.known)
  const found = plane.rects.find(r => holds(r, toDay(world), toDay(known)))
  const drag = e => {
    if (e.type === "pointermove" && !e.buttons) return
    const box = e.currentTarget.getBoundingClientRect()
    if (e.type === "pointerdown") e.currentTarget.setPointerCapture(e.pointerId)
    setPoint({ world: first + (e.clientX - box.left) / box.width * (LAST - first), known: first + (box.bottom - e.clientY) / box.height * (LAST - first) })
  }
  const slider = (key, label) => html`<label><span>${label}</span><b>${shown(toDay(key === "world" ? world : known))}</b>
    <input type="range" min=${first} max=${LAST} value=${key === "world" ? world : known} onInput=${e => setPoint({ world, known, [key]: Number(e.target.value) })}/></label>`
  return html`<section class="part clocks" aria-label="Two kinds of time">
    <div class="tabs">${TITLES.map((t, i) => html`<button type="button" aria-pressed=${i === which} onClick=${() => setWhich(i)}>${t}</button>`)}</div>
    <div class="map-and-words">
      <div class="map">
        <div class="field" onPointerDown=${drag} onPointerMove=${drag}>
          ${plane.rects.map(r => html`<div class="region" title=${r.value} data-tone=${values.indexOf(r.value)} style=${{ left: `${pct(toNumber(r.from))}%`, right: `${100 - pct(r.to ? toNumber(r.to) : LAST)}%`, bottom: `${pct(toNumber(r.known))}%`, top: `${100 - pct(r.until ? toNumber(r.until) : LAST)}%` }}>${pct(r.to ? toNumber(r.to) : LAST) - pct(toNumber(r.from)) > 20 && r.value}</div>`)}
          <i class="across" style=${{ bottom: `${pct(known)}%` }}></i><i class="up" style=${{ left: `${pct(world)}%` }}></i>
          <i class="point" style=${{ left: `${pct(world)}%`, bottom: `${pct(known)}%` }}></i>
        </div>
        <div class="scale">${months(toDay(first), story.today).filter(m => m.third).map(m => html`<span style=${{ left: `${pct(m.at)}%` }}>${m.name}</span>`)}</div>
        <p class="axis">Across: the day in the world. Up: the day of the record.</p>
      </div>
      <div class="words">
        ${slider("world", "True in the world on")}${slider("known", "As we knew it on")}
        <p class="result" aria-live="polite">${found ? html`${plane.subject}, ${plane.label}: <b>${found.value}</b>` : html`${plane.subject}, ${plane.label}: <b>nothing on record</b>`}</p>
      </div>
    </div>
  </section>`
}
