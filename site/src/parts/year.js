// One customer over a year: what was said on the left, what argus knows from it on the right. The two sides are joined
// by the marked words. Press a fact to see its sentence, or a sentence to see its facts.
import { useEffect, useMemo, useState } from "preact/hooks"
import { html, months, shown, story, toDay, toNumber } from "./story.js"

const { company, sources, facts } = story.year
const FIRST = toNumber(sources[0].date) - 6
const LAST = toNumber(story.today)
const ORDER = ["subscribes to", "seat count", "account manager", "renewal date", "uses"]
// Where the reader comes in: the day argus read the source that says the most.
const START = toNumber(facts.find(f => f.source === [...sources].sort((a, b) => b.marks.length - a.marks.length)[0].id).learned)
const place = day => `${((day - FIRST) / (LAST - FIRST)) * 100}%`

// The facts that were on record on a day: a value holds until the one that replaced it had been learned as well.
function known(day) {
  const learned = facts.filter(f => f.learned <= day)
  return learned.filter(f => !f.to || day < f.to || !learned.some(o => o.property === f.property && o.from === f.to))
}

// The day a source was read: the day of its facts, which is the one after it was written.
const read = s => facts.find(f => f.source === s.id).learned

// One line of a source, with its marked words.
function Line({ text, start, marks, lit, pick }) {
  const out = []
  let at = 0
  for (const m of marks.filter(m => m.start < start + text.length && m.end > start)) {
    const from = Math.max(0, m.start - start), to = Math.min(text.length, m.end - start)
    out.push(text.slice(at, from), html`<button type="button" class="mark" aria-pressed=${m.facts.includes(lit)} onClick=${() => pick(m.facts[0])}>${text.slice(from, to)}</button>`)
    at = to
  }
  return html`${out}${text.slice(at)}`
}

// A row of a table, marked as a whole.
function Row({ cells, mark, lit, pick }) {
  return html`<tr class=${mark ? "mark" : ""} data-lit=${mark && mark.facts.includes(lit)} onClick=${mark && (() => pick(mark.facts[0]))}>${cells.map(c => html`<td>${c}</td>`)}</tr>`
}

function Source({ source, lit, pick }) {
  const rows = []
  const table = []
  let start = 0
  for (const text of source.body.trimEnd().split("\n")) {
    const here = start
    start += text.length + 1
    if (text.startsWith("# ")) continue
    if (text.startsWith("|")) {
      if (!text.startsWith("| ---")) table.push(html`<${Row} cells=${text.split("|").slice(1, -1).map(c => c.trim())} mark=${source.marks.find(m => m.start === here)} lit=${lit} pick=${pick}/>`)
      continue
    }
    const who = source.call && /^[^:]+(?=: )/.exec(text)
    const skip = who ? who[0].length + 2 : 0
    rows.push(html`<p>${who && html`<b>${who[0]}</b>`}<span><${Line} text=${text.slice(skip)} start=${here + skip} marks=${source.marks} lit=${lit} pick=${pick}/></span></p>`)
  }
  return html`<div class=${source.call ? "said call" : "said"}>${rows}${table.length > 0 && html`<div class="wide-table"><table>${table}</table></div>`}</div>`
}

function Fact({ fact, fresh, lit, pick }) {
  return html`<button type="button" class="fact" data-fresh=${fresh} aria-pressed=${fact.id === lit} onClick=${() => pick(fact.id)}>
    <b>${fact.value}</b><small>since ${shown(fact.from)}</small></button>`
}

export function Year() {
  const [day, setDay] = useState(START)
  const [lit, setLit] = useState(null)
  const [playing, setPlaying] = useState(false)
  const today = toDay(day)
  const reached = sources.filter(s => read(s) <= today)
  const latest = reached[reached.length - 1]
  const record = useMemo(() => known(today), [today])
  const chosen = record.find(f => f.id === lit)
  const source = chosen ? sources.find(s => s.id === chosen.source) : latest

  useEffect(() => {
    if (!playing) return undefined
    const next = sources.find(s => read(s) > today)
    if (!next) {
      setPlaying(false)
      return undefined
    }
    const t = setTimeout(() => setDay(toNumber(read(next))), day === FIRST ? 500 : 2600)
    return () => clearTimeout(t)
  }, [playing, day])

  const move = n => {
    setPlaying(false)
    setLit(null)
    setDay(n)
  }
  const play = () => {
    if (playing) setPlaying(false)
    else {
      setLit(null)
      if (!sources.some(s => read(s) > today)) setDay(FIRST)
      setPlaying(true)
    }
  }

  return html`<section class="part year" aria-label="A year with one customer">
    <header>
      <h3>A year with ${company}</h3>
      <button type="button" class="small-button" onClick=${play}>${playing ? "Stop" : "Play the year"}</button>
      <div class="ruler">
        ${months(toDay(FIRST), story.today).map(m => html`<span class=${m.third ? "month third" : "month"} style=${{ left: place(m.at) }}>${m.name}</span>`)}
        <div class="line"><i style=${{ width: place(day) }}></i></div>
        <input type="range" min=${FIRST} max=${LAST} value=${day} aria-label="Day" aria-valuetext=${shown(today)} onInput=${e => move(Number(e.target.value))}/>
        ${sources.map(s => html`<button type="button" class="stop" style=${{ left: place(toNumber(read(s))) }} aria-label=${`${shown(read(s))}: ${s.title}`} title=${s.title} data-now=${s === latest} onClick=${() => move(toNumber(read(s)))}></button>`)}
      </div>
    </header>
    <div class="sides">
      <div class="heard">
        ${source ? html`<h4>${source.title}</h4><p class="when">${source.call ? "Call" : "Page"}, ${shown(source.date)}</p><${Source} source=${source} lit=${chosen && chosen.id} pick=${setLit}/>`
          : html`<h4>Nothing yet</h4><p class="when">The first source arrives on ${shown(sources[0].date)}.</p>`}
      </div>
      <div class="kept">
        <h4>What Argus knows</h4><p class="when">on ${shown(today)}</p>
        ${record.length > 0 && html`<dl>${ORDER.filter(p => record.some(f => f.property === p)).map(p => html`<div><dt>${p}</dt>
          <dd>${record.filter(f => f.property === p).map(f => html`<${Fact} key=${f.id} fact=${f} fresh=${source && f.source === source.id} lit=${chosen && chosen.id} pick=${setLit}/>`)}</dd></div>`)}</dl>`}
      </div>
    </div>
    <p class="hint">Press a fact to see the sentence it came from.</p>
  </section>`
}
