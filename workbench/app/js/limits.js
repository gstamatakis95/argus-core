// How much the open workspace may ask of models in a minute. Every button here is one call of the LLM Gateway, which an
// agent makes the same way.
import { html, useState, act, useData, Modal, Loading, plural, gatewayCall as call } from "./ui.js"

const ofWorkspace = s => s.reach === "REACH_WORKSPACE" && !s.fixed
const what = l => l.model ? `${l.model}${l.provider ? ` on ${l.provider}` : ""}` : l.provider ? `all models on ${l.provider}` : "all models"
const number = n => Number(n).toLocaleString("en")
const howMany = l => [l.requests_per_minute && `${number(l.requests_per_minute)} requests`, l.tokens_per_minute && `${number(l.tokens_per_minute)} tokens`].filter(Boolean).join(" and ")
const whose = s => s.reach === "REACH_EVERYBODY" ? "all workspaces together" : s.reach === "REACH_WORKSPACE" ? "each workspace" : "this namespace"

async function load() {
  const [limits, about, offered] = await Promise.all([call("Limits"), call("Providers"), call("Models")])
  const models = [...(about.providers || []).filter(p => p.name !== "hash").flatMap(p => p.models || []), ...offered.steps.flatMap(s => s.choices.flatMap(c => [c.model, c.id]))]
  return { models: [...new Set(models)].filter(Boolean).sort(), limits: limits.limits || [], pauses: limits.pauses || [], providers: (about.providers || []).map(p => p.name).filter(n => n !== "hash") }
}

function Row({ row, providers, onChange, onRemove }) {
  const set = k => e => onChange({ ...row, [k]: e.target.value })
  return html`<div class="cols" data-testid="limit"><label>Provider<select class="field" value=${row.provider} onChange=${set("provider")}>
      <option value="">All</option>${[...new Set([...providers, row.provider])].filter(Boolean).map(p => html`<option value=${p}>${p}</option>`)}</select></label>
    <label>Model<input class="field" placeholder="All" value=${row.model} onInput=${set("model")}/></label>
    <label>Requests a minute<input class="field" type="number" min="1" max="2000000000" placeholder="No limit" value=${row.requests_per_minute} onInput=${set("requests_per_minute")}/></label>
    <label>Tokens a minute<input class="field" type="number" min="1" max="2000000000" placeholder="No limit" value=${row.tokens_per_minute} onInput=${set("tokens_per_minute")}/></label>
    <button type="button" class="btn sm quiet start" onClick=${onRemove}>Remove</button></div>`
}

const blank = { provider: "", model: "", requests_per_minute: "", tokens_per_minute: "" }

function Form({ data, onClose }) {
  const [rows, setRows] = useState(() => data.limits.filter(ofWorkspace).map(s => ({ ...blank, ...s.limit })))
  const [doubt, setDoubt] = useState("")   // a model that nobody here knows, which may still come
  const others = data.limits.filter(s => !ofWorkspace(s))
  const save = async e => {
    e.preventDefault()
    const limits = rows.map(r => ({ provider: r.provider, model: r.model.trim(), requests_per_minute: Number(r.requests_per_minute) || 0, tokens_per_minute: Number(r.tokens_per_minute) || 0 }))
    const strange = data.models.length ? limits.map(l => l.model).filter(m => m && !data.models.includes(m)).join(", ") : ""
    if (strange !== doubt) {
      setDoubt(strange)
      if (strange) return
    }
    if (await act(() => call("SetLimits", { reach: "REACH_WORKSPACE", limits }), limits.length ? `Saved ${plural(limits.length, "limit")}` : "This workspace has no limits of its own now")) onClose()
  }
  return html`<form onSubmit=${save}><p class="help">A call over a limit waits for its turn. Each limit holds next to the others.</p>
    <div class="editor">${rows.map((r, i) => html`<${Row} key=${i} row=${r} providers=${data.providers} onChange=${x => setRows(rows.map((y, j) => j === i ? x : y))} onRemove=${() => setRows(rows.filter((_, j) => j !== i))}/>`)}
      <button type="button" class="btn sm start" onClick=${() => setRows([...rows, blank])}>Add a limit</button></div>
    ${others.length > 0 && html`<p class="help mt3">Also in force: ${others.map(s => `${howMany(s.limit)} for ${what(s.limit)}, ${whose(s)}`).join(". ")}.</p>`}
    ${data.pauses.map(p => html`<p class="help mt3">${p.model} on ${p.provider} pauses for ${Math.ceil(p.seconds)} seconds, because the provider got too many calls.</p>`)}
    ${doubt && html`<p class="err mt3" role="alert">No model here is called ${doubt}, so the limit would hold for nothing. The models are ${data.models.join(", ")}. Save again to keep it all the same.</p>`}
    <div class="row mt3"><button class="btn primary">Save</button><button type="button" class="btn quiet" onClick=${onClose}>Cancel</button></div></form>`
}

export function LimitsDialog({ name, onClose }) {
  const state = useData(load, [])
  return html`<${Modal} title=${`Model limits of ${name}`} onClose=${onClose}><${Loading} state=${state}>${() => html`<${Form} data=${state.data} onClose=${onClose}/>`}<//><//>`
}
