// How much the open workspace may ask of models in a minute. Every button here is one call of the LLM Gateway, which an
// agent makes the same way.
import { html, useState, api, act, useData, Modal, Loading, plural } from "./ui.js"

const call = (name, body = {}) => api(`/argus.llmgateway.v1.LLMGatewayService/${name}`, { method: "POST", body })
const ofWorkspace = s => s.reach === "REACH_WORKSPACE" && !s.fixed
const what = l => l.model ? `${l.model}${l.provider ? ` on ${l.provider}` : ""}` : l.provider ? `all models on ${l.provider}` : "all models"
const number = n => Number(n).toLocaleString("en")
const howMany = l => [l.requestsPerMinute && `${number(l.requestsPerMinute)} requests`, l.tokensPerMinute && `${number(l.tokensPerMinute)} tokens`].filter(Boolean).join(" and ")
const whose = s => s.reach === "REACH_EVERYBODY" ? "all workspaces together" : s.reach === "REACH_WORKSPACE" ? "each workspace" : "this namespace"

async function load() {
  const [limits, about] = await Promise.all([call("Limits"), call("Providers")])
  return { limits: limits.limits || [], pauses: limits.pauses || [], providers: (about.providers || []).map(p => p.name).filter(n => n !== "hash") }
}

function Row({ row, providers, onChange, onRemove }) {
  const set = k => e => onChange({ ...row, [k]: e.target.value })
  return html`<div class="cols" data-testid="limit"><label>Provider<select class="field" value=${row.provider} onChange=${set("provider")}>
      <option value="">All</option>${[...new Set([...providers, row.provider])].filter(Boolean).map(p => html`<option value=${p}>${p}</option>`)}</select></label>
    <label>Model<input class="field" placeholder="All" value=${row.model} onInput=${set("model")}/></label>
    <label>Requests a minute<input class="field" type="number" min="1" max="2000000000" placeholder="No limit" value=${row.requestsPerMinute} onInput=${set("requestsPerMinute")}/></label>
    <label>Tokens a minute<input class="field" type="number" min="1" max="2000000000" placeholder="No limit" value=${row.tokensPerMinute} onInput=${set("tokensPerMinute")}/></label>
    <button type="button" class="btn sm quiet" style="align-self:end;justify-self:start" onClick=${onRemove}>Remove</button></div>`
}

const blank = { provider: "", model: "", requestsPerMinute: "", tokensPerMinute: "" }

function Form({ data, onClose }) {
  const [rows, setRows] = useState(() => data.limits.filter(ofWorkspace).map(s => ({ ...blank, ...s.limit })))
  const others = data.limits.filter(s => !ofWorkspace(s))
  const save = async e => {
    e.preventDefault()
    const limits = rows.map(r => ({ provider: r.provider, model: r.model.trim(), requestsPerMinute: Number(r.requestsPerMinute) || 0, tokensPerMinute: Number(r.tokensPerMinute) || 0 }))
    if (await act(() => call("SetLimits", { reach: "REACH_WORKSPACE", limits }), limits.length ? `Saved ${plural(limits.length, "limit")}` : "This workspace has no limits of its own now")) onClose()
  }
  return html`<form onSubmit=${save}><p class="help">A call over a limit waits for its turn. Each limit holds next to the others.</p>
    <div class="editor">${rows.map((r, i) => html`<${Row} key=${i} row=${r} providers=${data.providers} onChange=${x => setRows(rows.map((y, j) => j === i ? x : y))} onRemove=${() => setRows(rows.filter((_, j) => j !== i))}/>`)}
      <button type="button" class="btn sm" style="justify-self:start" onClick=${() => setRows([...rows, blank])}>Add a limit</button></div>
    ${others.length > 0 && html`<p class="help" style="margin-top:.75rem">Also in force: ${others.map(s => `${howMany(s.limit)} for ${what(s.limit)}, ${whose(s)}`).join(". ")}.</p>`}
    ${data.pauses.map(p => html`<p class="help" style="margin-top:.75rem">${p.model} on ${p.provider} pauses for ${Math.ceil(p.seconds)} seconds, because the provider got too many calls.</p>`)}
    <div class="row" style="margin-top:.75rem"><button class="btn primary">Save</button><button type="button" class="btn quiet" onClick=${onClose}>Cancel</button></div></form>`
}

export function LimitsDialog({ name, onClose }) {
  const state = useData(load, [])
  return html`<${Modal} title=${`Model limits of ${name}`} onClose=${onClose}><${Loading} state=${state}>${() => html`<${Form} data=${state.data} onClose=${onClose}/>`}<//><//>`
}
