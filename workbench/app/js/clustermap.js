// The map of the clusters. Topics are circles as large as the number of their documents, and those with much in common
// are close together. Inside are their patterns. The map zooms with the wheel, by dragging and with its buttons, and
// names show up as there is room for them. Looking inside a topic places its patterns and single documents, and looking
// inside a pattern places its wordings.
import { html, useState, useRef, useEffect, plural, openSource } from "./ui.js"
import { useWidth, useTip, pressed, shade, Shades, many } from "./pictures.js"

const FULL = .44       // the share of the picture that the circles cover
const INSIDE = .36     // the share of a circle that the circles in it cover
const DOWN = .17       // how far the circles inside move down, to leave room for the name
const LEAST = 7

// Moves circles until none lies on another one, close to where they want to be. `hold` keeps each in the picture.
function settle(all, hold) {
  for (let round = 0; round < 240; round++) {
    let moved = false
    const pull = .03 * Math.max(0, 1 - round / 140)   // weaker with time, so that no overlap is left at the end
    for (const c of all) {
      c.x += (c.tx - c.x) * pull
      c.y += (c.ty - c.y) * pull
    }
    for (let i = 0; i < all.length; i++) for (let j = i + 1; j < all.length; j++) {
      const a = all[i], b = all[j]
      let dx = b.x - a.x, dy = b.y - a.y
      const need = a.r + b.r + a.gap, d = Math.hypot(dx, dy)
      if (d >= need) continue
      if (d < 1e-6) {
        dx = Math.cos(i * 7 + j)
        dy = Math.sin(i * 7 + j)
      }
      const l = Math.hypot(dx, dy), push = (need - d) / l, part = b.r * b.r / (a.r * a.r + b.r * b.r)
      a.x -= dx * push * part
      a.y -= dy * push * part
      b.x += dx * push * (1 - part)
      b.y += dy * push * (1 - part)
      moved = true
    }
    all.forEach(hold)
    if (!moved && round > 60) break
  }
  return all
}

// How many pixels one part of distance is, so that all places fit a frame.
function scaleOf(list, w, h) {
  const xs = list.map(s => s.x || 0), ys = list.map(s => s.y || 0), wide = Math.max(...xs) - Math.min(...xs), high = Math.max(...ys) - Math.min(...ys)
  const by = Math.min(w / Math.max(wide, 1e-6), h / Math.max(high, 1e-6)), k = Number.isFinite(by) && by < 1e5 ? by : 0
  const mx = (Math.max(...xs) + Math.min(...xs)) / 2, my = (Math.max(...ys) + Math.min(...ys)) / 2
  return s => [((s.x || 0) - mx) * k, ((s.y || 0) - my) * k]
}

const within = (w, h) => c => {
  c.x = Math.max(c.r - w / 2, Math.min(w / 2 - c.r, c.x))
  c.y = Math.max(c.r - h / 2, Math.min(h / 2 - c.r, c.y))
}

const circle = (s, r, [tx, ty], gap) => ({ s, r, x: tx, y: ty, tx, ty, gap })

// The circles of a map in a frame around the middle, each with those inside it, and the dots.
function layout(map, w, h) {
  const spots = map.spots || [], dots = map.dots || [], everything = [...spots, ...dots]
  if (!everything.length) return { circles: [], dots: [] }
  const total = spots.reduce((n, s) => n + s.documents, 0) + dots.length, size = n => Math.sqrt(n / total * FULL * w * h / Math.PI)
  const most = Math.min(w, h) * .4, to = scaleOf(everything, w * .8, h * .8)
  const circles = spots.map(s => circle(s, Math.max(LEAST, Math.min(most, size(s.documents))), to(s), 6))
  const dotMost = Math.max(1, ...dots.map(d => d.documents))
  const points = dots.map(d => circle(d, 4 + 9 * Math.sqrt((d.documents - 1) / dotMost), to(d), 2))
  settle([...circles, ...points], within(w - 8, h - 8))
  for (const c of circles) {
    const own = c.s.patterns || [], all = c.s.documents
    const near = own.length ? scaleOf(own, c.r, c.r) : null
    c.inner = settle(own.map(p => circle(p, Math.max(1, c.r * Math.sqrt(INSIDE * p.documents / all)), near(p), Math.min(2, c.r / 40))), x => {
      const d = Math.hypot(x.x, x.y), room = c.r * .8 - x.r
      if (d > room) {
        x.x *= Math.max(0, room) / d
        x.y *= Math.max(0, room) / d
      }
    })
  }
  return { circles, dots: points }
}

// What the shade of a circle can say.
const SHADES = [
  ["size", "Nothing", null],
  ["apart", "How clearly apart", s => Math.max(0, s.measures?.separation || 0), "0, touching others", "1, clearly apart"],
  ["new", "Came in the last 7 days", s => (s.lately || 0) / s.documents, "none", "all of its documents"],
]

// Words in two lines of at most so many letters.
function twoLines(words, letters) {
  if (words.length <= letters) return [words]
  const cut = words.lastIndexOf(" ", letters)
  if (cut <= 0) return [short(words, letters)]
  return [words.slice(0, cut), short(words.slice(cut + 1), letters)]
}

const short = (words, letters) => words.length <= letters ? words : `${words.slice(0, Math.max(1, letters - 1)).replace(/[\s,.[]+$/, "")}…`

// The words in a circle, or at its top when other circles are in it. A line is no wider than the circle is there.
function Label({ c, k, high }) {
  const r = c.r * k, down = high ? Math.min(r * .3, 34) : r, half = Math.max(0, r - down) + 16
  const letters = Math.floor(2 * Math.sqrt(Math.max(0, r * r - half * half)) * .96 / (high ? 7.3 : 6.7)), lines = twoLines(c.s.name, letters)
  if (letters < 6) return null
  return html`<text class=${`cmap-name halo ${high ? "strong" : ""}`} style=${{ fontSize: `${13 / k}px`, strokeWidth: 3.5 / k }} text-anchor="middle">${lines.map((l, i) => html`<tspan x=${c.x} y=${c.y - c.r + (down + (i - (lines.length - 1) / 2) * 16 + 4) / k}>${l}</tspan>`)}</text>`
}

function Circle({ c, k, tone, on, tip, onPick, onEnter }) {
  const s = c.s, fill = tone ? { fill: shade(tone(s)) } : null, lines = x => [plural(x.documents, "document"), x.lately ? `${many(x.lately)} came in the last 7 days` : "", `Separation ${(x.measures?.separation || 0).toFixed(2)}`]
  const large = c.r * k, inner = c.inner?.length > 0
  return html`<g><g class=${`cmap-topic ${on === s.id ? "on" : ""} ${inner ? "" : "leaf"}`} ...${tip(s.name, ...lines(s))} ...${pressed(`${s.name}, ${plural(s.documents, "document")}`, () => onPick(s))} onDblClick=${() => onEnter(s)}>
      <circle cx=${c.x} cy=${c.y} r=${c.r} style=${fill}/></g>
    ${(c.inner || []).filter(p => p.r * k > 1.5).map(p => {
      const o = { ...p, x: c.x + p.x, y: c.y + p.y + c.r * DOWN }
      return html`<g class=${`cmap-pattern ${on === p.s.id ? "on" : ""}`} ...${tip(p.s.name, ...lines(p.s))} ...${pressed(`${p.s.name}, ${plural(p.s.documents, "document")}`, () => onPick(p.s))} onDblClick=${() => onEnter(p.s)}>
        <circle cx=${o.x} cy=${o.y} r=${o.r} style=${tone ? { fill: shade(tone(p.s)) } : null}/>${p.r * k > 30 && html`<${Label} c=${o} k=${k}/>`}</g>`
    })}
    ${(large > 40 || !inner && large > 26) && html`<${Label} c=${c} k=${k} high=${inner}/>`}</g>`
}

const HOME = { k: 1, x: 0, y: 0 }

// Zooming and dragging. Gives where the picture stands, what the frame listens to, and a way to zoom.
function useZoom(ref, width, height, key) {
  const [view, setView] = useState(HOME), drag = useRef(null)
  useEffect(() => setView(HOME), [key])
  const zoom = (by, px = 0, py = 0) => setView(v => {
    const k = Math.max(1, Math.min(24, v.k * by)), f = k / v.k
    return k === 1 ? HOME : { k, x: px - (px - v.x) * f, y: py - (py - v.y) * f }
  })
  useEffect(() => {
    const el = ref.current
    if (!el) return
    // The page still scrolls over the map. Only with a key held, or pinching, does the wheel zoom.
    const wheel = e => {
      if (!e.ctrlKey && !e.metaKey) return
      e.preventDefault()
      const r = el.getBoundingClientRect()
      zoom(Math.exp(-e.deltaY * .004), e.clientX - r.left - r.width / 2, e.clientY - r.top - r.height / 2)
    }
    el.addEventListener("wheel", wheel, { passive: false })
    return () => el.removeEventListener("wheel", wheel)
  }, [width > 0])
  const listen = {
    onPointerDown: e => { drag.current = { x: e.clientX - view.x, y: e.clientY - view.y, far: false } },
    onPointerMove: e => {
      const d = drag.current
      if (!d || !e.buttons) return
      const x = e.clientX - d.x, y = e.clientY - d.y
      d.far = d.far || Math.hypot(x - view.x, y - view.y) > 3
      if (d.far) setView(v => ({ ...v, x, y }))
    },
    // A press that moved the map picks nothing.
    onClickCapture: e => {
      if (drag.current?.far) e.stopPropagation()
      drag.current = null
    },
  }
  return [view, listen, zoom]
}

export function ClusterMap({ map, on, onPick, onEnter, tone = "size", onTone, path, most = 680 }) {
  const [ref, width] = useWidth(), [tip, box] = useTip(), svg = useRef()
  const height = Math.round(Math.max(340, Math.min(most, width * .62))), key = `${width} ${JSON.stringify([map.spots?.map(s => s.id), map.dots?.length])}`
  const [view, listen, zoom] = useZoom(svg, width, height, key), kept = useRef({})
  if (width > 0 && kept.current.key !== key) kept.current = { key, all: layout(map, width, height) }
  const all = kept.current.all, shown = SHADES.find(([id]) => id === tone) || SHADES[0]
  return html`<div class="cmap"><div class="cl-tools cmap-bar">${path}<span class="grow"></span>
      ${onTone && html`<label class="row g1 small">Shade shows<select class="field" name="tone" value=${shown[0]} onChange=${e => onTone(e.target.value)}>${SHADES.map(([id, label]) => html`<option value=${id}>${label}</option>`)}</select></label>`}
      <div class="seg" role="group" aria-label="Zoom"><button type="button" aria-label="Zoom in" onClick=${() => zoom(1.6)}>+</button><button type="button" aria-label="Zoom out" onClick=${() => zoom(1 / 1.6)}>−</button><button type="button" onClick=${() => zoom(0)}>Whole map</button></div></div>
    <div class="pic cmap-frame" ref=${ref}>${all && html`<svg ref=${svg} width=${width} height=${height} ...${listen}><g transform=${`translate(${width / 2 + view.x} ${height / 2 + view.y}) scale(${view.k})`}>
      ${all.circles.map(c => html`<${Circle} key=${c.s.id} c=${c} k=${view.k} tone=${shown[2]} on=${on} tip=${tip} onPick=${onPick} onEnter=${onEnter}/>`)}
      ${all.dots.map(d => html`<g class="cmap-dot" key=${d.s.id} ...${tip(d.s.title || "Untitled", d.s.documents > 1 ? `${plural(d.s.documents, "document")} with this wording` : "", `${(d.s.far || 0).toFixed(2)} from the middle`)} ...${pressed(d.s.title || "Untitled", () => openSource(d.s.id))}><circle cx=${d.x} cy=${d.y} r=${d.r / Math.sqrt(view.k)}/></g>`)}</g></svg>`}${box}</div>
    ${shown[2] && html`<${Shades} label=${shown[1]} from=${shown[3]} to=${shown[4]}/>`}</div>`
}
