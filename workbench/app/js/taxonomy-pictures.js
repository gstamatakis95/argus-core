// The pictures of a taxonomy: the whole tree with every subject as tall as its share of the documents, the documents
// of the subjects over time, and which subjects share documents. They only draw what GetTaxonomy says. A click on a
// subject opens it.
import { html, plural } from "./ui.js"

const MOST = 12 // the subjects of one picture
const kidsOf = (t, id) => (t.subjects || []).filter(s => (s.parent_id || "") === id)
const sum = ns => ns.reduce((a, b) => a + b, 0)
const share = x => x > 0 && x < .01 ? "under 1%" : `${Math.round(x * 100)}%`
// One blue, light for little and strong for much. It stays light enough for the text on it.
const tint = x => `--much: ${Math.round(8 + 42 * Math.min(1, Math.max(0, x)))}%`

const EVERY = { EVERY_DAY: "day", EVERY_WEEK: "week", EVERY_MONTH: "month", EVERY_QUARTER: "quarter", EVERY_YEAR: "year" }
const day = d => new Date(`${d}T00:00:00Z`)
const quarter = d => `Q${Math.floor(d.getUTCMonth() / 3) + 1} ${d.getUTCFullYear()}`
function periodName(t, d) {
  const said = o => day(d).toLocaleDateString("en-GB", { timeZone: "UTC", ...o })
  if (t.every === "EVERY_YEAR") return said({ year: "numeric" })
  if (t.every === "EVERY_QUARTER") return quarter(day(d))
  if (t.every === "EVERY_MONTH") return said({ month: "short", year: "numeric" })
  return `${t.every === "EVERY_WEEK" ? "Week of " : ""}${said({ day: "numeric", month: "short", year: "numeric" })}`
}

// ---- the whole tree -------------------------------------------------------------------------------------------------
// How much of a subject came in the last third of the time, compared with all documents: .5 is as much as the others.
function newer(t, s) {
  const from = Math.floor((t.periods?.length || 0) * 2 / 3), of = ns => sum(ns.slice(from)) / Math.max(1, sum(ns))
  const all = (t.periods || []).map((_, i) => sum(kidsOf(t, "").map(k => k.per_period?.[i] || 0)))
  const mine = of(s.per_period || []), usual = of(all)
  return usual ? Math.min(1, mine / usual / 2) : .5
}

function Block({ t, s, all, chosen, to, deep, colour }) {
  const kids = kidsOf(t, s.id).filter(k => k.documents_below), n = s.documents_below || 0, own = Math.max(0, n - sum(kids.map(k => k.documents_below)))
  const said = `${s.label}: ${plural(n, "document")}, ${share(n / all)}`
  return html`<li style=${`flex-grow: ${n}`}><a class="tx-block" style=${`${tint(colour(s))}; ${kids.length ? `flex-basis: ${100 / deep}%` : ""}`} data-leaf=${!kids.length} href=${to(s.id)} title=${said} aria-label=${said} aria-current=${chosen === s.id ? "true" : null}><b>${s.label}</b><span class="num">${n.toLocaleString()}</span></a>
    ${kids.length > 0 && html`<ul>${kids.map(k => html`<${Block} key=${k.id} t=${t} s=${k} all=${all} chosen=${chosen} to=${to} deep=${deep - 1} colour=${colour}/>`)}${own > 0 && html`<li class="tx-own" style=${`flex-grow: ${own}`} title=${`${plural(own, "document")} right under ${s.label}`}></li>`}</ul>`}</li>`
}

export function TreePicture({ t, chosen, to }) {
  const top = kidsOf(t, "").filter(s => s.documents_below), left = (t.documents || 0) - (t.filed || 0), dated = (t.periods?.length || 0) > 2
  if (!top.length) return html`<p class="dim">The picture shows up once documents are filed.</p>`
  const most = Math.max(...top.map(s => s.documents_below)), deep = id => 1 + Math.max(0, ...kidsOf(t, id).map(k => deep(k.id)))
  const colour = dated ? s => newer(t, s) : s => s.documents_below / most
  return html`<ul class="tx-icicle" style=${`--rows: ${(t.subjects || []).filter(s => !kidsOf(t, s.id).length).length}`}>${top.map(s => html`<${Block} key=${s.id} t=${t} s=${s} all=${t.documents} chosen=${chosen} to=${to} deep=${Math.max(...top.map(k => deep(k.id)))} colour=${colour}/>`)}
      ${left > 0 && html`<li style=${`flex-grow: ${left}`}><a class="tx-block tx-none" data-leaf="true" href=${to("none")} title=${`${plural(left, "document")} fit nowhere yet`} aria-current=${chosen === "none" ? "true" : null}><b>Fits nowhere yet</b><span class="num">${left.toLocaleString()}</span></a></li>`}</ul>
    <p class="small dim tx-key"><span>A subject is as tall as its share of the documents. ${dated ? `Colour: how many of them are from ${periodName(t, t.periods[Math.floor(t.periods.length * 2 / 3)])} or later` : "Colour: how many documents it has"}</span><span class="tx-scale" aria-hidden="true">few<i></i>many</span></p>`
}

// ---- beside each other ----------------------------------------------------------------------------------------------
// The subjects that a picture compares: the chosen one with those beside it, or those under it when it is alone.
function beside(t, chosen) {
  const s = (t.subjects || []).find(x => x.id === chosen), up = s?.parent_id || ""
  const all = kidsOf(t, up).filter(x => x.documents_below), above = (t.subjects || []).find(x => x.id === up)
  return { list: all.slice(0, MOST), more: all.length - MOST, where: above ? `under ${above.label}` : "at the top" }
}
const More = ({ n }) => n > 0 && html` The ${n === 1 ? "smallest one is" : `${n} smallest are`} left out.`

export function GrowthPicture({ t, chosen, to }) {
  const { list, more, where } = beside(t, chosen), ps = t.periods || [], every = EVERY[t.every] || "day"
  if (!ps.length || !list.length) return html`<p class="dim">No document says which time it is about.</p>`
  const most = Math.max(1, ...list.flatMap(s => s.per_period || []))
  return html`<div class="tx-growth"><ul>${list.map(s => html`<li key=${s.id}><a href=${to(s.id)} aria-current=${chosen === s.id ? "true" : null}><span>${s.label}</span>
      <span class="tx-bars" role="img" aria-label=${`${plural(s.documents_below, "document")}, the last ${every} ${s.per_period?.at(-1) || 0}`}>${ps.map((d, i) => html`<i title=${`${periodName(t, d)}: ${plural(s.per_period?.[i] || 0, "document")}`}><b style=${`height: ${Math.round((s.per_period?.[i] || 0) / most * 100)}%`}></b></i>`)}</span>
      <span class="num">${s.documents_below.toLocaleString()}</span></a></li>`)}</ul>
    <p class="tx-axis small dim"><span>${periodName(t, ps[0])}</span>${ps.length > 1 && html`<span>${periodName(t, ps.at(-1))}</span>`}</p></div>
    <p class="small dim">The subjects ${where}, one bar for each ${every}. All have the same scale, the tallest bar is ${plural(most, "document")}.<${More} n=${more}/></p>`
}

export function OverlapPicture({ t, chosen, to }) {
  const { list, more, where } = beside(t, chosen), both = new Map((t.overlaps || []).flatMap(o => [[`${o.a} ${o.b}`, o.documents], [`${o.b} ${o.a}`, o.documents]]))
  const none = !list.some(a => list.some(b => both.has(`${a.id} ${b.id}`)))
  if (none) return html`<p class="dim">No document is under two of the subjects ${where}.</p>`
  const most = Math.max(...list.flatMap(a => list.map(b => (both.get(`${a.id} ${b.id}`) || 0) / a.documents_below)))
  return html`<div class="tx-scroll"><table class="tx-grid"><thead><tr><td></td>${list.map(s => html`<th scope="col"><span title=${s.label}>${s.label}</span></th>`)}</tr></thead>
    <tbody>${list.map(a => html`<tr><th scope="row"><a class="link" href=${to(a.id)} aria-current=${chosen === a.id ? "true" : null}>${a.label}</a></th>${list.map(b => {
      const n = both.get(`${a.id} ${b.id}`) || 0
      if (a.id === b.id) return html`<td class="tx-self num">${a.documents_below.toLocaleString()}</td>`
      return html`<td class="num" style=${n ? tint(n / a.documents_below / most) : ""} data-some=${!!n} title=${`${plural(n, "document")} of ${a.label} ${n === 1 ? "is" : "are"} also under ${b.label}`}>${n ? share(n / a.documents_below) : ""}</td>`
    })}</tr>`)}</tbody></table></div>
    <p class="small dim">The subjects ${where}. Read a row from the left: how many of its documents are also under the subject of the column. A lot of overlap both ways means two subjects may be one.<${More} n=${more}/></p>`
}
