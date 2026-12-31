// Suggested by agents: the facts agents ask for and the wrong answers they report, over MCP or the Ask API. Nothing here
// is in the graph. A person's Accept puts it there, and Reject keeps it out for good unless a person changes their mind.
import { named, html, Choice, useState, af, act, useData, Loading, Pager, Quote, href, go, plural, when, Empty, can, once, reviewCall } from "./ui.js"
import { KeysButton, useCursor, useKeys } from "./parts.js"
import { Triple } from "./facts.js"
import { SaveAsTest } from "./tests.js"

const KIND = { add: "New fact", correct: "Wrong fact", end: "No longer true", remove: "Wrong fact", answer: "Wrong answer" }
const STATE = { open: "Waiting", accepted: "Accepted", rejected: "Rejected" }
const ACCEPT_HELP = {
  add: "adds the fact and locks it",
  correct: "replaces the value and locks it",
  end: "ends the fact on that day",
  remove: "takes the fact out of the graph",
  answer: "changes no fact, it only closes the report",
}
const DONE = {
  add: "Accepted. The fact is in the graph now.", correct: "Accepted. The fact has the new value.",
  end: "Accepted. The fact has an end date now.", remove: "Accepted. The fact is out of the graph.", answer: "Report closed",
}
const EMPTY = {
  open: ["No suggestions are waiting", "An agent connected over MCP can call suggest_fact or report_wrong_answer. What it sends waits here until you accept or reject it."],
  accepted: ["Nothing accepted yet", "Suggestions you accept are listed here with the fact that came of them."],
  rejected: ["Nothing rejected", "Suggestions you reject are listed here. An agent that sends one again is told that it was rejected."],
}

// One end of a proposed statement. An entity the graph does not have yet has no page to link to.
const End = ({ e }) => e.new
  ? html`<span class="name">${e.name}</span> <span class="tag flag" title="Accepting adds this entity too">new ${e.class}</span>`
  : html`<a class="name" href=${href("entities", e.id)}>${e.name}</a>`

const Dates = ({ f }) => f.valid_from || f.valid_to ? html` <span class="faint small">${f.valid_from ? "since " + f.valid_from.slice(0, 10) : ""}${f.valid_to ? " until " + f.valid_to.slice(0, 10) : ""}</span>` : null

const Proposed = ({ p }) => html`<span class="triple">
  <${End} e=${p.subject}/> <a class="p" href=${href("ontology", p.property.id)} title="Open this property">${p.property.label}</a>
  ${" "}${p.object ? html`<${End} e=${p.object}/>` : html`<span class="v">${String(p.value ?? "")}</span>`}
  ${p.assertion_status !== "asserted" && html` <span class=${`tag ${p.assertion_status}`} title=${p.assertion_status === "negated" ? "The agent says this is not so" : "The agent does not say this as a fact"}>${p.assertion_status}</span>`}<${Dates} f=${p}/></span>`

const Line = ({ label, children }) => html`<div class="sg-line"><span class="faint small">${label}</span><div>${children}</div></div>`

// What the suggestion says, and what it would change.
function Statement({ s }) {
  const old = s.fact && html`<${Triple} f=${s.fact}/>`
  if (s.kind === "add") return html`<div><${Line} label="Add"><${Proposed} p=${s.proposed}/><//>
    ${s.replaces.map(f => html`<${Line} label="In place of"><div class="triple"><${Triple} f=${f}/><${Dates} f=${f}/></div><//>`)}
    ${s.followed_by && html`<${Line} label="Until"><div class="triple"><${Triple} f=${s.followed_by}/><${Dates} f=${s.followed_by}/></div><//>`}</div>`
  if (s.kind === "correct") return html`<div><${Line} label="Now">${old}<//><${Line} label="Change to"><${Proposed} p=${s.proposed}/><//></div>`
  if (s.kind === "end") return html`<div><${Line} label="Now">${old}<//><${Line} label="Ended on"><b>${s.ended_on}</b><//></div>`
  if (s.kind === "remove") return html`<${Line} label="Remove">${old}<//>`
  return html`<div>${s.question && html`<${Line} label="Asked">${s.question}<//>`}${s.answer && html`<${Line} label="Answered">${s.answer}<//>`}</div>`
}

// The quote, as a link into its source only when the words were found there.
function Proof({ s }) {
  const ev = s.evidence
  return html`${ev && (ev.checked ? html`<${Quote} ev=${ev}/>`
      : html`<div class="quote sg-plain">“${ev.quote}”<cite>Not checked. The agent did not name a source here that holds these words.</cite></div>`)}
    ${s.source && html`<div class="faint small sg-source">The agent points to: ${s.source}</div>`}
    ${!ev && !s.source && html`<div class="faint small sg-source">The agent gave no quote or source.</div>`}`
}

const send = (s, action, note = "") => act(() => reviewCall("DecideSuggestion", { id: s.id, action, note }),
  action === "accept" ? DONE[s.kind] : s.kind === "answer" ? "Report dismissed" : "Rejected. No fact was changed.")

function Suggestion({ s, on, pick, rowRef }) {
  const [note, setNote] = useState(null), [keep, setKeep] = useState(false)
  const report = s.kind === "answer", open = s.status === "open", result = s.result_id && s.status === "accepted" && s.kind !== "remove"
  return html`<article class="panel sg ${on ? "cur" : ""}" ref=${rowRef} onClick=${pick} data-id=${s.id} aria-label=${`${KIND[s.kind]} from ${s.agent}`}>
    <div class="row sg-head"><span class="tag flag">${KIND[s.kind]}</span><span class="small">from <b>${s.agent}</b></span>
      ${s.times > 1 && html`<span class="tag why">sent ${s.times} times</span>`}<span class="grow"></span><span class="faint small">${when(s.created_at)}</span></div>
    <${Statement} s=${s}/>
    <${Line} label="Why">${s.why}<//>
    <${Proof} s=${s}/>
    ${!open && html`<p class="small dim sg-decided">${STATE[s.status]} by ${named(s.decided_by)} ${when(s.decided_at)}${s.note ? html`: “${s.note}”` : ""}</p>`}
    ${s.status !== "accepted" && can("curate") && html`<div class="row sg-decide">
      <button class="btn sm ${open && on ? "primary" : ""}" title=${`Accepting ${ACCEPT_HELP[s.kind]}`} onClick=${() => send(s, "accept", note || "")}>${report ? "Handled" : open ? "Accept" : "Accept after all"}</button>
      ${open && html`<button class="btn sm danger" onClick=${() => send(s, "reject", note || "")}>${report ? "Dismiss" : "Reject"}</button>`}
      ${note === null ? html`<button class="btn sm quiet" onClick=${() => setNote("")}>Add a note</button>`
        : html`<input class="field grow" ref=${af} value=${note} placeholder="A note the agent can read" aria-label="Note" onInput=${e => setNote(e.target.value)}/>`}
      ${note === null && html`<span class="help">${report ? "Closing it" : "Accepting"} ${ACCEPT_HELP[s.kind]}.</span>`}</div>`}
    ${report && s.status === "accepted" && s.question && can("curate") && html`<p class="small"><button class="link" onClick=${() => setKeep(true)}>Save as test</button> <span class="dim">so you see whether argus gets it right from now on</span></p>`}
    ${keep && html`<${SaveAsTest} question=${s.question} answer=${s.answer || ""} onClose=${() => setKeep(false)}/>`}
    ${result && s.proposed && !s.proposed.subject.new && html`<p class="small"><a class="link" href=${href("entities", s.proposed.subject.id)}>Open ${s.proposed.subject.name}</a></p>`}
  </article>`
}

export function Suggestions({ query }) {
  const state = STATE[query.state] ? query.state : "open", offset = +(query.offset || 0), limit = 20
  const page = useData(() => reviewCall("ListSuggestions", { state, offset, limit }), [state, offset])
  const items = page.data ? page.data.items : [], list = useCursor(items.length, "suggestion"), s = items[list.cur]
  useKeys([...list.keys, ...can("curate") ? [[["a"], "Accept", () => s && s.status !== "accepted" && once(s, "answered") && send(s, "accept")],
    [["x"], "Reject", () => s && s.status === "open" && once(s, "answered") && send(s, "reject")]] : []])
  const show = patch => go("review", null, { tab: "suggestions", state, ...patch })
  return html`<${Loading} state=${page}>${d => html`<div>
    <div class="toolbar"><${Choice} label="State">${Object.entries(STATE).map(([k, l]) => html`<button aria-pressed=${state === k} onClick=${() => show({ state: k })}>${l}<span class="n">${d.counts[k] || 0}</span></button>`)}<//>
      <span class="help">${state === "open" && d.total ? `${plural(d.total, "suggestion")} not in the graph yet. You decide.` : ""}</span><span class="grow"></span><${KeysButton}/></div>
    ${d.items.length ? html`<div class="stack">${d.items.map((s, i) => html`<${Suggestion} key=${s.id} s=${s} on=${i === list.cur} pick=${() => list.set(i)} rowRef=${list.ref(i)}/>`)}</div>`
      : html`<${Empty} title=${EMPTY[state][0]}>${EMPTY[state][1]}<//>`}
    <${Pager} total=${d.total} offset=${offset} limit=${limit} noun="suggestion" onChange=${o => show({ offset: o })}/></div>`}<//>`
}
