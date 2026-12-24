// What scripts/live.mjs recorded from argus, and the few helpers that the interactive parts share.
import { h } from "preact"
import htm from "htm"
import story from "../../.argus/story.json"

export const html = htm.bind(h)
export { story }

export const shown = day => new Date(`${day}T00:00:00Z`).toLocaleDateString("en-GB", { day: "numeric", month: "short", year: "numeric", timeZone: "UTC" })
export const toNumber = day => Date.parse(`${day}T00:00:00Z`) / 864e5
export const toDay = n => new Date(n * 864e5).toISOString().slice(0, 10)

// The marks of an axis between two days: every year when there are several, else every month, or every third month
// where there is little room.
export function months(from, to) {
  const out = []
  if (toNumber(to) - toNumber(from) > 900) {
    for (let y = Number(from.slice(0, 4)) + 1; y <= Number(to.slice(0, 4)); y++) out.push({ at: toNumber(`${y}-01-01`), name: String(y), third: true })
    return out
  }
  const d = new Date(`${from.slice(0, 7)}-01T00:00:00Z`)
  for (d.setUTCMonth(d.getUTCMonth() + 1); d.getTime() / 864e5 < toNumber(to); d.setUTCMonth(d.getUTCMonth() + 1))
    out.push({ at: d.getTime() / 864e5, name: d.toLocaleDateString("en-GB", { month: "short", timeZone: "UTC" }), third: d.getUTCMonth() % 3 === 0 })
  return out
}

// Text with **bold** words and [1] as numbers of sources.
export const rich = text => text.split(/(\*\*[^*]+\*\*|\[\d+\])/).map(t =>
  t.startsWith("**") ? html`<b>${t.slice(2, -2)}</b>` : /^\[\d+\]$/.test(t) ? html`<sup>${t.slice(1, -1)}</sup>` : t)
