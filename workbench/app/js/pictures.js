// Pictures made of numbers, drawn as SVG: columns over time, one row of them for each of many things, a grid of how
// alike things are, a curve, and how groups flow into each other. They know nothing of what they show, so any screen
// can use them. Amounts are one blue from light to dark. Every mark says its numbers when it is pointed at or focused.
import { html, useState, useEffect, useRef, plural } from "./ui.js"

const DATES = {
  STEP_HOUR: { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" },
  STEP_MONTH: { month: "short", year: "numeric" },
  STEP_YEAR: { year: "numeric" },
}
const stepDay = (at, step) => (step === "STEP_WEEK" ? "Week of " : "") + new Date(at).toLocaleString([], { ...DATES[step] || { day: "numeric", month: "short", year: "numeric" }, timeZone: "UTC" })
export const STEPS = { STEP_HOUR: "hour", STEP_DAY: "day", STEP_WEEK: "week", STEP_MONTH: "month", STEP_YEAR: "year" }
export const many = n => (n || 0).toLocaleString()

// A shade of blue for a share from 0 to 1. The lightest one still stands out from the ground.
export const shade = share => `color-mix(in oklab, var(--blue) ${Math.round(12 + 76 * Math.max(0, Math.min(1, share || 0)))}%, var(--sheet))`

// The words of the scale from light to dark.
export const Shades = ({ from, to, label }) => html`<div class="pic-shades small dim"><span>${label}</span><span>${from}</span><i aria-hidden="true">${[0, .25, .5, .75, 1].map(s => html`<b style=${{ background: shade(s) }}></b>`)}</i><span>${to}</span></div>`

// How wide an element is, kept up to date.
export function useWidth() {
  const ref = useRef(), [width, setWidth] = useState(0)
  useEffect(() => {
    if (!ref.current) return
    const o = new ResizeObserver(([e]) => setWidth(Math.round(e.contentRect.width)))
    o.observe(ref.current)
    return () => o.disconnect()
  }, [])
  return [ref, width]
}

// What is pointed at, next to the pointer. `tip` gives the handlers for a mark, and `box` is drawn in the frame of the
// picture, which has the class pic.
export function useTip() {
  const [at, setAt] = useState(null)
  const show = (e, title, lines) => {
    const frame = e.currentTarget.closest(".pic").getBoundingClientRect(), mark = e.currentTarget.getBoundingClientRect()
    const x = (e.clientX || mark.left + mark.width / 2) - frame.left, y = (e.clientY || mark.top) - frame.top
    setAt({ x, y, title, lines, left: x > frame.width / 2 })
  }
  const tip = (title, ...lines) => ({ onPointerMove: e => show(e, title, lines), onPointerLeave: () => setAt(null), onFocus: e => show(e, title, lines), onBlur: () => setAt(null) })
  const box = at && html`<div class="pic-tip" role="status" style=${{ left: `${at.x}px`, top: `${at.y}px`, transform: `translate(${at.left ? "calc(-100% - 12px)" : "12px"}, -50%)` }}><b>${at.title}</b>${at.lines.filter(Boolean).map(l => html`<span>${l}</span>`)}</div>`
  return [tip, box]
}

// What makes a mark a button for the mouse and for the keyboard.
export const pressed = (label, press) => ({ role: "button", tabindex: 0, "aria-label": label, onClick: press, onKeyDown: e => {
  if (e.key !== "Enter" && e.key !== " ") return
  e.preventDefault()
  press(e)
} })

// A round number at or above another one, for the top of a scale.
function roundUp(n) {
  const by = 10 ** Math.floor(Math.log10(Math.max(1, n)))
  return [1, 2, 3, 4, 5, 6, 8, 10].map(x => x * by).find(x => x >= n)
}

// A few of the steps, for the words below the columns. A week has the longest words.
function marked(count, width, step) {
  const each = Math.max(1, Math.ceil(count / Math.max(1, Math.floor(width / (step === "STEP_WEEK" ? 200 : 125)))))
  return Array.from({ length: Math.ceil(count / each) }, (_, i) => i * each)
}

// ---- columns over time ----------------------------------------------------------------------------------------------
const TOP = 18, BELOW = 24, LEFT = 44

// Columns, one for each step. `starts` are the days and `counts` the numbers.
export function Columns({ starts, counts, step, height = 170, label, noun = "document" }) {
  const [ref, width] = useWidth(), [tip, box] = useTip()
  const most = roundUp(Math.max(1, ...counts)), room = Math.max(0, width - LEFT), wide = room / counts.length, high = height - TOP - BELOW
  return html`<div class="pic" ref=${ref}>${width > 0 && html`<svg width=${width} height=${height} role="img" aria-label=${label}>
      ${[0, .5, 1].map(s => html`<line class="pic-line" x1=${LEFT} x2=${width} y1=${TOP + high * (1 - s)} y2=${TOP + high * (1 - s)}/>${Number.isInteger(most * s) && html`<text class="pic-text" x=${LEFT - 8} y=${TOP + high * (1 - s) + 4} text-anchor="end">${many(most * s)}</text>`}`)}
      ${counts.map((n, i) => {
        const tall = n / most * high, thick = Math.min(24, Math.max(1, wide - 2))
        return html`<g ...${tip(stepDay(starts[i], step), plural(n, noun))}><rect class="pic-room" x=${LEFT + i * wide} y=${TOP} width=${wide} height=${high}/>
          <rect class="pic-bar" x=${LEFT + i * wide + (wide - thick) / 2} y=${TOP + high - tall} width=${thick} height=${tall} rx=${Math.min(3, thick / 3)}/></g>`
      })}
      ${marked(counts.length, room, step).map(i => html`<text class="pic-text" x=${LEFT + (i + .5) * wide} y=${height - 6} text-anchor=${i ? "middle" : "start"}>${stepDay(starts[i], step)}</text>`)}</svg>`}${box}</div>`
}

// Very small columns without words, for a cell of a table.
export function Spark({ counts, most, label }) {
  const top = Math.max(1, most || Math.max(...counts)), wide = 100 / counts.length
  return html`<svg class="pic-spark" viewBox="0 0 100 24" preserveAspectRatio="none" role="img" aria-label=${label}>${counts.map((n, i) => n > 0 && html`<rect class="pic-bar" x=${i * wide} y=${24 - Math.max(1.5, n / top * 24)} width=${Math.max(.6, wide * .8)} height=${Math.max(1.5, n / top * 24)}/>`)}</svg>`
}

// ---- many things over time ------------------------------------------------------------------------------------------
// A row of columns for each thing, all on the same days. With `own`, the highest column of each row is as tall as the
// row, which shows when small things happened. Else all rows have one scale.
export function Rows({ starts, rows, step, own, on, onPick, noun = "document" }) {
  const [ref, width] = useWidth(), [tip, box] = useTip()
  const names = Math.min(280, width * .32), end = 64, room = Math.max(0, width - names - end), wide = room / starts.length, tall = 30
  const all = Math.max(1, ...rows.flatMap(r => r.counts)), height = rows.length * tall + BELOW
  return html`<div class="pic" ref=${ref}>${width > 0 && html`<svg width=${width} height=${height}>
      ${rows.map((r, i) => {
        const most = own ? Math.max(1, ...r.counts) : all, y = i * tall
        return html`<g key=${r.id} class=${`pic-row ${on === r.id ? "on" : ""}`} ...${pressed(`${r.name}, ${plural(r.total, noun)}`, () => onPick(r.id))}>
          <rect class="pic-room" x="0" y=${y} width=${width} height=${tall}/><line class="pic-line" x1="0" x2=${width} y1=${y + tall - .5} y2=${y + tall - .5}/>
          <text class="pic-name" x="6" y=${y + tall / 2 + 5}>${fit(r.name, names - 16)}</text>
          ${r.counts.map((n, k) => html`<g ...${tip(stepDay(starts[k], step), `${plural(n, noun)}`, r.name)}><rect class="pic-room" x=${names + k * wide} y=${y} width=${wide} height=${tall}/>
            ${n > 0 && html`<rect class="pic-bar" x=${names + k * wide + Math.min(1, wide / 6)} y=${y + tall - 1 - Math.max(2, n / most * (tall - 6))} width=${Math.max(1, wide - Math.min(2, wide / 3))} height=${Math.max(2, n / most * (tall - 6))}/>`}</g>`)}
          <text class="pic-text" x=${width - 6} y=${y + tall / 2 + 4} text-anchor="end">${many(r.total)}</text></g>`
      })}
      ${marked(starts.length, room, step).map(i => html`<text class="pic-text" x=${names + (i + .5) * wide} y=${height - 6} text-anchor=${i ? "middle" : "start"}>${stepDay(starts[i], step)}</text>`)}</svg>`}${box}</div>`
}

// Cuts words so that they fit a width, at about seven pixels a letter.
export const fit = (text, width, letter = 7.1) => {
  const most = Math.floor(width / letter)
  return text.length <= most ? text : most < 4 ? "" : `${text.slice(0, most - 1).trimEnd()}…`
}

// ---- how alike things are -------------------------------------------------------------------------------------------
// Puts each thing beside the one that it has the most in common with, starting with the first.
function chain(n, apart) {
  const left = Array.from({ length: n }, (_, i) => i), out = left.splice(0, 1)
  while (left.length) {
    const next = left.reduce((a, b) => apart(out.at(-1), b) < apart(out.at(-1), a) ? b : a)
    out.push(...left.splice(left.indexOf(next), 1))
  }
  return out
}

// A grid with a square for every two things. `half` are the distances above the diagonal, row by row.
export function Grid({ things, half, on, onPick }) {
  const [ref, width] = useWidth(), [tip, box] = useTip(), n = things.length
  const apart = (a, b) => a === b ? 0 : half[Math.min(a, b) * (2 * n - Math.min(a, b) - 1) / 2 + Math.abs(a - b) - 1]
  const order = chain(n, apart), least = Math.min(...half), most = Math.max(...half), span = Math.max(1e-6, most - least)
  const names = Math.min(300, width * .36), size = Math.max(3, Math.min(48, (width - names) / n)), gap = size > 8 ? 2 : .5
  return html`<div class="pic" ref=${ref}>${width > 0 && html`<svg width=${width} height=${n * size + 4}>
      ${order.map((a, i) => html`<g key=${things[a].id} class=${`pic-row ${on === things[a].id ? "on" : ""}`} ...${pressed(things[a].name, () => onPick(things[a].id))}><rect class="pic-room" x="0" y=${i * size} width=${names + n * size} height=${size}/>
        ${size >= 13 && html`<text class="pic-name" x=${names - 8} y=${i * size + size / 2 + 4.5} text-anchor="end">${fit(things[a].name, names - 12)}</text>`}
        ${order.map((b, k) => a === b ? html`<rect class="pic-self" x=${names + k * size} y=${i * size} width=${size - gap} height=${size - gap} rx=${Math.min(3, size / 6)}/>`
          : html`<rect x=${names + k * size} y=${i * size} width=${size - gap} height=${size - gap} rx=${Math.min(3, size / 6)} style=${{ fill: shade((most - apart(a, b)) / span) }} ...${tip(`${apart(a, b).toFixed(2)} apart`, things[a].name, things[b].name)}/>`)}</g>`)}</svg>
    <${Shades} label="How alike" from=${`${most.toFixed(2)} apart`} to=${`${least.toFixed(2)} apart`}/>`}${box}</div>`
}

// ---- a curve --------------------------------------------------------------------------------------------------------
// A line through points [x, y] that can be picked. `mark` names some of them by their x.
export function Curve({ points, mark = {}, on, onPick, label, height = 210, tell }) {
  const [ref, width] = useWidth(), [tip, box] = useTip()
  const xs = points.map(p => p[0]), top = Math.max(...points.map(p => p[1]), .01) * 1.12, low = Math.min(0, ...points.map(p => p[1]))
  const x = v => LEFT + 10 + (v - xs[0]) / Math.max(1, xs.at(-1) - xs[0]) * (width - LEFT - 40), y = v => TOP + (1 - (v - low) / (top - low)) * (height - TOP - BELOW)
  return html`<div class="pic" ref=${ref}>${width > 0 && html`<svg width=${width} height=${height} aria-label=${label}>
      ${[0, .5, 1].map(s => low + s * (top - low)).map(v => html`<line class="pic-line" x1=${LEFT} x2=${width} y1=${y(v)} y2=${y(v)}/><text class="pic-text" x=${LEFT - 8} y=${y(v) + 4} text-anchor="end">${v.toFixed(2)}</text>`)}
      <path class="pic-curve" d=${points.map((p, i) => `${i ? "L" : "M"}${x(p[0])},${y(p[1])}`).join("")}/>
      ${points.map(([a, b], i) => html`<g class=${`pic-point ${on === a ? "on" : ""}`} ...${pressed(tell(a), () => onPick(a))} ...${tip(tell(a), `${label}: ${b.toFixed(2)}`, mark[a])}><circle class="pic-room" cx=${x(a)} cy=${y(b)} r="13"/><circle cx=${x(a)} cy=${y(b)} r=${on === a ? 7 : 4.5}/>
        ${mark[a] && html`<text class="pic-name" x=${x(a)} y=${y(b) - 13} text-anchor=${i === points.length - 1 ? "end" : i ? "middle" : "start"}>${mark[a]}</text>`}</g>
        ${(i === 0 || x(a) - x(points[i - 1][0]) > 14) && html`<text class="pic-text" x=${x(a)} y=${height - 6} text-anchor="middle">${a}</text>`}`)}</svg>`}${box}</div>`
}

// ---- how groups flow into each other --------------------------------------------------------------------------------
// Puts the groups of each column in the order in which they have the fewest crossings with the column before it.
function sortedColumns(columns, flows) {
  const place = columns.map(c => c.map((_, i) => i))
  for (let l = 1; l < columns.length; l++) {
    const at = columns[l].map((_, to) => {
      const own = flows.filter(f => f.level === l - 1 && f.to === to), all = own.reduce((n, f) => n + f.n, 0)
      return own.reduce((s, f) => s + f.n * place[l - 1].indexOf(f.from), 0) / Math.max(1, all)
    })
    place[l].sort((a, b) => at[a] - at[b])
  }
  return place
}

// Works out where the bars and the bands between them are.
function flowLayout(columns, flows, width, height, names) {
  const order = sortedColumns(columns, flows), bar = 12, all = columns[0].reduce((n, g) => n + g.total, 0)
  const gap = Math.min(10, height * .35 / Math.max(...columns.map(c => c.length))), room = height - gap * (Math.max(...columns.map(c => c.length)) - 1)
  const step = (width - names - bar) / Math.max(1, columns.length - 1)
  const bars = columns.map((c, l) => {
    const out = []
    let y = 0
    for (const i of order[l]) {
      out[i] = { x: l * step, y, h: Math.max(1.5, c[i].total / all * room), out: 0, in: 0 }
      y += out[i].h + gap
    }
    return out
  })
  const bands = []
  for (const f of [...flows].sort((a, b) => order[a.level + 1].indexOf(a.to) - order[b.level + 1].indexOf(b.to) || order[a.level].indexOf(a.from) - order[b.level].indexOf(b.from))) {
    const a = bars[f.level][f.from], b = bars[f.level + 1][f.to], h = f.n / all * room
    bands.push({ ...f, x0: a.x + bar, x1: b.x, y0: a.y + a.out, y1: b.y + b.in, h, share: f.n / columns[f.level + 1][f.to].total })
    a.out += h
    b.in += h
  }
  return { bars, bands, bar, step }
}

// Columns of groups with bands between them. A band is as thick as what the two groups share, and stronger the more of
// the group at its end it makes up. `columns` are lists of { name, total }, `flows` are { level, from, to, n }.
export function Flow({ columns, flows, heads, on, onPick, group, onGroup, noun = "document" }) {
  const [ref, width] = useWidth(), [tip, box] = useTip(), [near, setNear] = useState(null)
  const height = Math.max(300, Math.min(760, Math.max(...columns.map(c => c.length)) * 22)), names = Math.min(230, width * .24)
  const f = width > 0 && flowLayout(columns, flows, width, height, names), curve = b => {
    const m = (b.x0 + b.x1) / 2
    return `M${b.x0},${b.y0}C${m},${b.y0} ${m},${b.y1} ${b.x1},${b.y1}V${b.y1 + b.h}C${m},${b.y1 + b.h} ${m},${b.y0 + b.h} ${b.x0},${b.y0 + b.h}Z`
  }
  const held = b => group && (group[0] === b.level && group[1] === b.from || group[0] === b.level + 1 && group[1] === b.to)
  const lit = b => !near || near[0] === b.level && near[1] === b.from || near[0] === b.level + 1 && near[1] === b.to
  return html`<div class="pic" ref=${ref}>${f && html`<div class="pic-heads">${heads.map((h, l) => html`<button type="button" class="link" aria-pressed=${on === l} style=${{ left: `${l * f.step}px` }} onClick=${() => onPick(l)}>${h}</button>`)}</div>
    <svg width=${width} height=${height + 2}>
      ${f.bands.map(b => html`<path class=${`pic-band ${held(b) ? "held" : ""}`} d=${curve(b)} style=${{ opacity: lit(b) ? .12 + .5 * b.share : .05 }} ...${tip(plural(b.n, noun), `${columns[b.level][b.from].name} (${heads[b.level]})`, `${columns[b.level + 1][b.to].name} (${heads[b.level + 1]})`)}/>`)}
      ${f.bars.map((c, l) => c.map((b, i) => {
        const g = columns[l][i], t = tip(g.name, plural(g.total, noun)), wide = l === columns.length - 1 ? names : f.step - f.bar - 14
        return html`<g class=${group?.[0] === l && group[1] === i ? "pic-held" : ""} ...${onGroup ? pressed(`${g.name}, ${heads[l]}`, () => onGroup([l, i])) : {}} onPointerEnter=${() => setNear([l, i])} onPointerLeave=${() => setNear(null)}><rect class=${`pic-bar ${on === l ? "" : "pale"}`} x=${b.x} y=${b.y} width=${f.bar} height=${b.h} rx="2" ...${t}/>
          ${b.h >= 13 && html`<text class="pic-name halo" x=${b.x + f.bar + 6} y=${b.y + b.h / 2 + 4.5}>${fit(g.name, wide)}</text>`}</g>`
      }))}</svg>`}${box}</div>`
}

// ---- words and values -----------------------------------------------------------------------------------------------
// A share of a whole as a bar. `beside` is a second share, drawn as a line across the bar.
export const Share = ({ share, beside, label }) => html`<span class="pic-share" role="img" aria-label=${label} title=${label}><i style=${{ width: `${Math.max(.5, share * 100)}%` }}></i>${beside != null && html`<b style=${{ left: `${beside * 100}%` }}></b>`}</span>`
