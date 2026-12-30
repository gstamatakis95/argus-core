// Overview: what exists, how much of it a person has looked at, and what to do next.
import { SampleCard } from "./samples.js"
import { can, useTeam } from "./team.js"
import { PageHead } from "./parts.js"
import { named, html, useState, act, useData, Loading, Status, STATUSES, STATUS_LABEL, href, plural, when, toast, setAlgorithm, extract, ontologyCall, benchCall, ModelPick, modelOf, stepsOf } from "./ui.js"

function Progress({ label, counts, to }) {
  const total = STATUSES.reduce((a, s) => a + (counts[s] || 0), 0) || 1
  const done = (counts.REVIEWED || 0) + (counts.ACCEPTED || 0) + (counts.REJECTED || 0)
  return html`<a class="name" href=${to()}>${label}</a>
    <div class="bar" role="img" aria-label="${label}: ${STATUSES.map(s => `${counts[s] || 0} ${STATUS_LABEL[s].toLowerCase()}`).join(", ")}">
      ${STATUSES.map(s => counts[s] ? html`<a class=${s} style="flex:${counts[s]}" href=${to(s)} title="${counts[s]} ${STATUS_LABEL[s].toLowerCase()}"></a>` : null)}</div>
    <span class="num dim small">${Math.round(100 * done / total)}% looked at</span>`
}

// How the agents find the ontology in this namespace. The choice is a setting, and the next run uses it.
function Method({ discovery, busy }) {
  useTeam()
  const [saving, setSaving] = useState(false)
  const title = m => m.title + (m.experimental ? " (experimental)" : "")
  const choose = async m => {
    setSaving(true)
    await act(() => setAlgorithm("discovery", m.name), `The next run uses ${m.title}. Nothing has changed in the ontology yet.`)
    setSaving(false)
  }
  const may = can("settings.manage"), last = discovery.last
  return html`<fieldset class="methods" data-testid="methods" disabled=${!may || saving || busy}><legend>How to find classes and properties</legend>
    ${discovery.methods.map(m => html`<label key=${m.name}><input type="radio" name="method" value=${m.name} checked=${m.name === discovery.chosen} onChange=${() => choose(m)} aria-label=${title(m)}/>
      <span><b>${m.title}</b>${m.experimental && html` <span class="tag flag">experimental</span>`}<span class="help">${m.doc}</span></span></label>`)}
    ${!may && html`<p class="help">People who manage the settings can change this.</p>`}
    ${last && html`<p class="help" data-testid="method-last">Last search for classes: ${last.method ? `${last.method}, ` : ""}${last.status}, ${when(last.at)}</p>`}</fieldset>`
}

// The steps of a search for classes, without the one that reads the texts first.
const CLASSES = stepsOf("StartDiscovery").slice(1)
const withModel = r => modelOf(r) ? `, with ${modelOf(r)}` : ""

function Runs({ summary }) {
  const [busy, setBusy] = useState("")
  const run = async (kind, method, body, say) => {
    setBusy(kind)
    const r = await act(() => extract(method, body).then(r => {
      if (r.state !== "done") throw new Error((r.error || "The run failed").split("\n")[0])
      return r
    }), say)
    setBusy("")
    return r
  }
  const validate = async () => {
    setBusy("validate")
    const v = await act(() => ontologyCall("CheckOntology"))
    setBusy("")
    if (v) toast(v.total ? `${plural(v.total, "problem")} found: ${Object.entries(v.counts).filter(([, n]) => n).map(([k, n]) => `${n} ${k.replace(/_/g, " ")}`).join(", ")}` : "Everything is consistent. No problems found.", !!v.total)
  }
  return html`<div class="stack"><div class="row">
      <button class="btn" disabled=${!!busy} onClick=${() => run("population", "StartPopulation", { only_new: true }, r => `Read the new sources: ${plural(r.facts_written, "fact")} recorded, ${r.facts_flagged} flagged for a look${withModel(r)}`)}>${busy === "population" ? "Reading sources" : "Extract facts from new sources"}</button>
      <button class="btn" disabled=${!!busy} onClick=${() => run("discovery", "StartDiscovery", {}, r => r.registry_changeset_id ? `Discovery made ${plural(r.statements_applied, "schema change")}. They are live, see Review${withModel(r)}.` : "Discovery found nothing new to add")}>${busy === "discovery" ? "Looking for new classes" : "Look for new classes and properties"}</button>
      <button class="btn" disabled=${!!busy} onClick=${validate}>${busy === "validate" ? "Checking" : "Check consistency"}</button></div>
    ${summary.backend === "model" && html`<${ModelPick} steps=${stepsOf("StartPopulation")} label="Model that reads sources"/><${ModelPick} steps=${CLASSES} label="Model that looks for classes"/>`}
    <p class="help">Results are live as soon as a run finishes${summary.review_mode === "gated" ? " (this deployment holds low-confidence items for review first)" : ""}. Whatever you have reviewed or locked is left alone.</p>
    <details class="more"><summary>How the agents work</summary><${Method} discovery=${summary.discovery} busy=${!!busy}/><p class="help">Runs use the “${summary.backend}” backend.</p></details>
    ${summary.runs.length > 0 && html`<div class="small dim">Last run: ${({ discovery: "discovery", upload: "a file was added" }[summary.runs[0].kind] || "extraction")}, ${summary.runs[0].status}, ${when(summary.runs[0].finished_at || summary.runs[0].started_at)}</div>`}</div>`
}

// The kinds of open items: doubts about one fact, which the queue puts first, and questions that need a choice.
const DOUBT = { assertion: "low confidence", audit: "spot checks", conflict: "conflicting values" }
const ASK = { duplicate: "possible duplicates", contradiction: "possibly out of date", retype: "class in doubt", violation: "rule breaks", lock_conflict: "clashes with your edits", planned_conflict: "clashes with a planned change" }

// What waits for a person, the most useful first.
function Waiting({ s }) {
  const open = names => Object.keys(names).filter(k => s.open_items[k]), sum = kinds => kinds.reduce((n, k) => n + s.open_items[k], 0)
  const doubts = open(DOUBT), asks = open(ASK), entities = s.review.entities.UNREVIEWED || 0
  if (!doubts.length && !asks.length && !s.changesets_to_review.length && !entities && !s.suggestions) return html`<p class="help">Nothing is waiting. New sources will add to this list.</p>`
  return html`<div class="todo">
    ${s.suggestions > 0 && html`<a href=${href("review", null, { tab: "suggestions" })}><b>${s.suggestions}</b><span>facts that agents ask for<small>they are not in the graph until you accept them</small></span></a>`}
    ${asks.length > 0 && html`<a href=${href("review", null, { tab: "conflicts" })}><b>${sum(asks)}</b><span>waiting for your answer<small>${asks.map(k => `${s.open_items[k]} ${ASK[k]}`).join(", ")}</small></span></a>`}
    ${doubts.length > 0 && html`<a href=${href("review", null, { kind: "fact" })}><b>${sum(doubts)}</b><span>facts the agents were unsure about<small>${doubts.map(k => `${s.open_items[k]} ${DOUBT[k]}`).join(", ")}</small></span></a>`}
    ${s.changesets_to_review.map(cs => html`<a href=${href("review", cs.id, { tab: "schema" })}><b>v${cs.version_after || "?"}</b><span>schema changes that nobody has confirmed<small>${cs.rationale}${cs.method ? ` with ${cs.method}` : ""}, ${when(cs.created_at)}</small></span></a>`)}
    ${entities > 0 && html`<a href=${href("entities", null, { review: "UNREVIEWED", sort: "facts" })}><b>${entities}</b><span>entities not yet reviewed<small>start with the ones that carry the most facts</small></span></a>`}
  </div>`
}

function Changes({ recent }) {
  if (!recent.length) return html`<p class="help">No one has corrected anything yet. Accepts, edits, merges and rejects show up here.</p>`
  return html`<div class="feed">${recent.map(g => html`<div><time>${when(g.at)}</time><span><b>${named(g.author)}</b> ${g.entries[0].text.charAt(0).toLowerCase() + g.entries[0].text.slice(1)}${g.count > 1 ? ` and ${g.count - 1} more` : ""}</span></div>`)}</div>
    <a class="link small" href=${href("history", null, { tab: "log", people: "1" })}>See the full log</a>`
}

// Before the first source: how to begin.
const Begin = () => html`<div><${PageHead} title="Nothing has been read yet" lede="Drop files on this window to begin. PDF, Word, slides, spreadsheets, Markdown, text, web pages and call transcripts are read as soon as they land."/>
  <${SampleCard}/></div>`

export function OverviewView() {
  const state = useData(() => benchCall("GetOverview"), [])
  return html`<${Loading} state=${state}>${s => {
    const c = s.counts, r = s.review, facts = (c.assertions.committed || 0) + (c.assertions.pending || 0), unread = r.facts.UNREVIEWED || 0
    if (!c.documents) return html`<div class="stack loose"><${Begin}/><section><h2>Run the agents</h2><${Runs} summary=${s}/></section></div>`
    return html`<div>
      <${PageHead} title=${html`<a href=${href("facts")}>${plural(facts, "fact")}</a> about <a href=${href("entities")}>${plural(c.entities, "entity", "entities")}</a>, read from <a href=${href("sources")}>${plural(c.documents, "source")}</a>`}
        lede=${`All of it is available now, in the API and the exports. ${unread ? `${plural(unread, "fact")} ${unread === 1 ? "has" : "have"} not been looked at by a person yet.` : "A person has looked at every fact."}`}>
        <a class="btn primary" href=${href("review")}>Start reviewing</a><//>
      <div class="ov">
        <div class="stack loose">
          <section><h2>Worth a look</h2><${Waiting} s=${s}/></section>
          <section><h2>How much has been reviewed</h2>
            <div class="progress">
              <${Progress} label="Facts" counts=${r.facts} to=${s => href("facts", null, s ? { review: s } : null)}/>
              <${Progress} label="Entities" counts=${r.entities} to=${s => href("entities", null, s ? { review: s } : null)}/>
              <${Progress} label="Classes" counts=${r.classes} to=${() => href("ontology")}/>
              <${Progress} label="Properties" counts=${r.properties} to=${() => href("ontology")}/>
            </div>
            <div class="legend">${STATUSES.map(st => html`<${Status} status=${st}/>`)}</div></section>
        </div>
        <div class="stack loose">
          <section><h2>Run the agents</h2><${Runs} summary=${s}/></section>
          <section><h2>Recent changes by people</h2><${Changes} recent=${s.recent}/></section>
        </div>
      </div></div>`
  }}<//>`
}
