// Two sources that disagree. The reader decides, as a person does in the workbench.
import { useState } from "preact/hooks"
import { html, story } from "./story.js"

const { subject, property, sides } = story.dispute

export function Dispute() {
  const [kept, keep] = useState(null)
  return html`<section class="part dispute" aria-label="Two sources that disagree">
    <h3>When was the second try to launch ${subject}?</h3>
    <div class="claims">${sides.map((s, i) => html`<div class="claim" data-state=${kept === null ? "open" : kept === i ? "kept" : "dropped"}>
      <q>${s.quote}</q><p>${[s.speaker, s.title].filter(Boolean).join(", ")}</p>
      ${kept === null ? html`<button type="button" class="small-button" onClick=${() => keep(i)}>Keep ${s.value}</button>` : html`<strong>${kept === i ? "Kept" : "Rejected, still in the history"}</strong>`}</div>`)}</div>
    <div class="verdict" aria-live="polite">${kept === null ? html`<p>NASA published both days. Pick the right one.</p>`
      : html`<p><b>${subject}'s ${property} is ${sides[kept].value}.</b> You decided, so no agent can change it.</p><button type="button" class="plain-button" onClick=${() => keep(null)}>Undo</button>`}</div>
  </section>`
}
