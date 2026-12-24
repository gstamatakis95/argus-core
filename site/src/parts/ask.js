// Questions of the sample's tour with the answers argus gave when the site was built.
import { useState } from "preact/hooks"
import { html, rich, shown, story, toNumber } from "./story.js"

// The values of a property over time, as bars.
function Lanes({ lanes }) {
  const bars = lanes.flatMap(l => l.bars)
  const from = Math.min(...bars.map(b => toNumber(b.valid_from)))
  const span = toNumber(story.today) - from
  const width = b => ((b.valid_to ? toNumber(b.valid_to) : from + span) - toNumber(b.valid_from)) / span * 100
  return html`<div class="lanes">${lanes.map(l => html`<div class="lane">${l.bars.map(b => html`<span data-cited=${b.cited} title=${b.value} style=${{ left: `${(toNumber(b.valid_from) - from) / span * 100}%`, width: `calc(${width(b)}% - 3px)` }}>${width(b) > 12 && b.value}</span>`)}</div>`)}
    <div class="ends"><span>${shown(bars[0].valid_from)}</span><span>today</span></div></div>`
}

const paragraphs = text => text.split("\n").map(l => (l.startsWith("- ") ? html`<p class="item">${rich(l.slice(2))}</p>` : html`<p>${rich(l)}</p>`))

export function Ask() {
  const [at, setAt] = useState(0)
  const a = story.answers[at]
  return html`<section class="part ask" aria-label="Questions and answers">
    <div class="questions">${story.answers.map((q, i) => html`<button type="button" aria-pressed=${i === at} onClick=${() => setAt(i)}><small>${q.label}</small>${q.question}</button>`)}</div>
    <div class="answer" aria-live="polite">
      <div class="words">${paragraphs(a.answer)}${a.compare && html`<p class="compare">Today: ${rich(a.compare)}</p>`}</div>
      ${a.lanes.length > 0 && html`<${Lanes} lanes=${a.lanes}/>`}
      <ol>${a.citations.map(c => html`<li value=${c.n}><q>${c.quote}</q><small>${[c.speaker, c.title].filter(Boolean).join(", ")}${c.locked && ". Corrected by a person afterwards."}</small></li>`)}</ol>
    </div>
  </section>`
}
