// Models: the providers that models are asked at, each with its own key and limits, and the models it may use with their
// settings. The operator registers some for everybody in argus.yaml, and a workspace adds its own here. Also which model
// does which step, and how much the workspace may ask in a minute. Every button here is one call of the LLM Gateway.
import { html, useState, act, af, useData, Modal, Loading, Empty, ModelPick, plural, when, named, dollars, settingsCall, gatewayCall as call } from "./ui.js"
import { PageHead, askFirst } from "./parts.js"
import { can, useTeam } from "./team.js"

// What each model step does, for people.
export const STEP = { extract: "Reading a text", cluster: "Grouping names", canon_types: "Sorting kinds of things", canon_preds: "Sorting relations", define: "Writing a definition", same_concept: "Comparing two classes or properties",
  choose_parent: "Choosing a parent class", taxonomy: "Arranging classes", questions: "Asking what a text answers", repair: "Finding a better property", curate: "Editing the ontology on request", contradict: "Comparing two facts", summarize: "Writing a summary", answer: "Answering a question", reflect: "Reflecting on a question", weigh: "Judging groups and themes", theme_report: "Writing about a theme", document: "Writing a document",
  rerank: "Ordering what a search found", verify: "Checking a fact against its text", grade: "Grading an answer", ask_model: "Answering in an automation", investigate: "Investigating in an automation",
  name_topics: "Naming clusters", read_pattern: "Naming the fields of a pattern", explain_cluster: "Explaining a cluster", check_clusters: "Checking clusters", regroup_clusters: "Grouping clusters by a wish", report_clusters: "Reporting what changed",
  draft_labels: "Proposing labels", label_documents: "Labelling documents", subjects: "Changing a taxonomy", file_documents: "Filing documents" }

const KINDS = {
  anthropic: ["Anthropic", "https://api.anthropic.com"], openai: ["OpenAI, or a server that speaks as it does", "https://api.openai.com/v1"],
  openrouter: ["OpenRouter", "https://openrouter.ai/api/v1"], http: ["Your own server, with JSON over HTTP", "https://"], plugin: ["Plug-in", "https://"],
}
const SIZES = { fast: "Small jobs", strong: "Hard decisions", judge: "Grading" }
const EFFORTS = ["low", "medium", "high", "xhigh", "max"]
const FEATURES = { FEATURE_TOOLS: "calls tools", FEATURE_IMAGES: "reads images", FEATURE_STRUCTURED_OUTPUT: "answers in a form", FEATURE_REASONING: "thinks first" }
const number = n => Number(n).toLocaleString("en")
const howMany = l => [l.requests_per_minute && `${number(l.requests_per_minute)} requests`, l.tokens_per_minute && `${number(l.tokens_per_minute)} tokens`].filter(Boolean).join(" and ")
const nameOf = m => m.name || m.id
const real = d => (d.providers || []).filter(p => p.name !== "hash")

// ---- the providers --------------------------------------------------------------------------------------------------
function ModelRow({ m }) {
  return html`<tr><td><b>${nameOf(m)}</b>${m.name && m.name !== m.id && html` <span class="faint small">${m.id}</span>`}<div class="dim small">${m.description}</div>
      ${m.features?.length > 0 && html`<div class="faint small">It ${m.features.map(f => FEATURES[f]).join(", ")}</div>`}</td>
    <td>${m.embeds ? "Vectors" : (m.stands_for || []).map(s => SIZES[s]).join(", ")}</td><td>${m.effort === "none" ? "Takes none" : m.effort || "By step"}</td>
    <td class="r num">${m.context_tokens ? number(m.context_tokens) : ""}</td><td class="r num">${m.answer_tokens ? number(m.answer_tokens) : ""}</td>
    <td class="r num nowrap">${m.input_usd || m.output_usd ? `${dollars(m.input_usd)} / ${dollars(m.output_usd)}` : ""}</td><td>${howMany(m)}</td></tr>`
}

function Provider({ p, may, onChange }) {
  const remove = async () => await askFirst(`Remove ${p.name}?`, "Its key is deleted, and its models can no longer be asked.", "Remove the provider") && act(() => call("DeleteProvider", { name: p.name }), `Removed ${p.name}`)
  return html`<section class="panel" data-provider=${p.name}><header><h2>${p.name}</h2><span class="tag">${(KINDS[p.kind] || [p.kind || "Brought by the host"])[0]}</span>${!p.own && html`<span class="tag" title="Registered by whoever runs Argus">For all workspaces</span>`}
      <span class="grow"></span>${p.own && may && html`<button class="btn sm" onClick=${onChange}>Change</button><button class="btn sm quiet" onClick=${remove}>Remove</button>`}</header>
    <p class="help md-about">${[p.url, p.has_key ? "With a key" : "Without a key", howMany(p) && `${howMany(p)} a minute`, p.changed_at && `Changed ${when(p.changed_at)}${p.changed_by ? ` by ${named(p.changed_by)}` : ""}`].filter(Boolean).join(". ")}.</p>
    ${p.models?.length > 0 && html`<div class="md-scroll"><table class="list"><thead><tr><th>Model</th><th>Standard for</th><th>Effort</th><th class="r">Fits into a call</th><th class="r">Longest answer</th><th class="r">Price in / out</th><th>A minute</th></tr></thead>
      <tbody>${p.models.map(m => html`<${ModelRow} key=${nameOf(m)} m=${m}/>`)}</tbody></table></div>`}</section>`
}

// ---- the form -------------------------------------------------------------------------------------------------------
const NUMBERS = ["requests_per_minute", "tokens_per_minute", "answer_tokens", "context_tokens", "input_usd", "output_usd", "cached_usd", "long_prompt_times"]
const optionsText = o => Object.entries(o || {}).map(([k, v]) => `${k}=${v}`).join(", ")
const optionsOf = text => Object.fromEntries(text.split(",").map(x => x.split("=").map(s => s.trim())).filter(([k, v]) => k && v))

// A registration with its numbers as text for the fields, and back.
const typed = x => ({ ...x, ...Object.fromEntries(NUMBERS.map(k => [k, x[k] || ""])) })
const numbers = x => ({ ...x, ...Object.fromEntries(NUMBERS.filter(k => k in x).map(k => [k, Number(x[k]) || 0])) })
const toForm = p => ({ ...typed(p), models: (p.models || []).map(m => ({ ...typed(m), temperature: m.temperature ?? "", optionText: optionsText(m.options) })) })
const fromForm = f => ({ name: f.name, kind: f.kind, url: f.url, max_tokens_field: f.max_tokens_field, requests_per_minute: Number(f.requests_per_minute) || 0, tokens_per_minute: Number(f.tokens_per_minute) || 0,
  models: f.models.map(({ optionText, temperature, ...m }) => ({ ...numbers(m), options: optionsOf(optionText), ...(temperature === "" ? {} : { temperature: Number(temperature) }) })) })

const Checks = ({ label, of, value, onChange }) => html`<div class="row small" role="group" aria-label=${label}><span class="dim">${label}</span>${Object.entries(of).map(([k, name]) => html`<label class="row"><input type="checkbox" checked=${value.includes(k)}
  onChange=${e => onChange(e.target.checked ? [...value, k] : value.filter(x => x !== k))}/> ${name}</label>`)}</div>`

function ModelForm({ m, onChange, onRemove }) {
  const put = k => e => onChange({ ...m, [k]: e.target.value })
  const amount = (k, label, placeholder, step = "1") => html`<label>${label}<input class="field" type="number" min="0" step=${step} placeholder=${placeholder} value=${m[k]} onInput=${put(k)}/></label>`
  return html`<fieldset class="md-model" data-testid="model"><div class="cols"><label>Id, as the provider calls it<input class="field" required maxlength="500" value=${m.id} onInput=${put("id")}/></label>
      <label>Name here<input class="field" maxlength="500" placeholder=${m.id || "The id"} value=${m.name || ""} onInput=${put("name")}/></label>
      <label>Effort<select class="field" value=${m.effort || ""} onChange=${put("effort")}><option value="">What each step asks for</option>${EFFORTS.map(x => html`<option value=${x}>${x}</option>`)}<option value="none">It takes none</option></select></label></div>
    <${Checks} label="Standard for" of=${SIZES} value=${m.stands_for || []} onChange=${stands_for => onChange({ ...m, stands_for })}/>
    <details class="more"><summary>Limits, prices and more</summary><div class="stack"><div class="cols">${amount("requests_per_minute", "Requests a minute", "No limit")}${amount("tokens_per_minute", "Tokens a minute", "No limit")}
        ${amount("answer_tokens", "Longest answer, in tokens", "Not known")}${amount("context_tokens", "Fits into a call, in tokens", "Not known")}
        ${amount("input_usd", "$ for a million tokens in", "Not known", "any")}${amount("output_usd", "$ for a million tokens out", "Not known", "any")}${amount("cached_usd", "$ for a million tokens from the cache", "A tenth", "any")}
        ${amount("long_prompt_times", "Times the price over 100,000 tokens", "1", "any")}${amount("temperature", "Temperature", "What each step asks for", "any")}
        <label>Options of the provider<input class="field" placeholder="strict=false" value=${m.optionText} onInput=${put("optionText")}/></label></div>
      <label>What it is good for<input class="field" maxlength="500" value=${m.description || ""} onInput=${put("description")}/></label>
      <${Checks} label="What it can do" of=${FEATURES} value=${m.features || []} onChange=${features => onChange({ ...m, features })}/></div></details>
    <button type="button" class="btn sm quiet start" onClick=${onRemove}>Remove this model</button></fieldset>`
}

function ProviderDialog({ p, noKeys, onClose }) {
  const isNew = !p.name, [f, set] = useState(() => toForm(p)), [key, setKey] = useState(""), [busy, setBusy] = useState(false)
  const put = k => e => set({ ...f, [k]: e.target.value })
  const [, address] = KINDS[f.kind], optional = f.kind === "anthropic" || f.kind === "plugin", moved = p.has_key && !key && (f.url !== p.url || f.kind !== p.kind)
  const save = async e => {
    e.preventDefault()
    setBusy(true)
    if (await act(() => call("PutProvider", { provider: fromForm(f), ...(key ? { key } : {}) }), isNew ? `Added ${f.name}` : `Saved ${f.name}`)) onClose()
    else setBusy(false)
  }
  return html`<${Modal} title=${isNew ? "Add a provider" : `Change ${p.name}`} onClose=${onClose}><form class="editor md-dialog" onSubmit=${save}>
    <div class="cols"><label>Name<input class="field" ref=${isNew ? af : null} required disabled=${!isNew} maxlength="40" pattern="[a-z0-9][a-z0-9._\\-]*" title="Small letters, digits, dots and dashes" placeholder="team-key" value=${f.name} onInput=${put("name")}/></label>
      <label>Kind<select class="field" value=${f.kind} onChange=${put("kind")}>${Object.entries(KINDS).map(([k, [name]]) => html`<option value=${k}>${name}</option>`)}</select></label></div>
    <label>Address<input class="field" type="url" required=${address === "https://"} placeholder=${address} value=${f.url || ""} onInput=${put("url")}/></label>
    <label>Key<input class="field" type="password" autocomplete="off" disabled=${!!noKeys} placeholder=${p.has_key && !moved ? "The one you gave stays" : ""} value=${key} onInput=${e => setKey(e.target.value)}/>
      <span class="help">${noKeys ? `Argus cannot keep a key here: ${noKeys}. Until the operator repairs that, add only a provider that needs no key.` : moved ? "The key you gave does not go to another address. Type it again." : "Stored encrypted. Nobody can read it back."}</span></label>
    <div class="cols"><label>Requests a minute<input class="field" type="number" min="0" placeholder="No limit" value=${f.requests_per_minute} onInput=${put("requests_per_minute")}/></label>
      <label>Tokens a minute<input class="field" type="number" min="0" placeholder="No limit" value=${f.tokens_per_minute} onInput=${put("tokens_per_minute")}/></label>
      ${f.kind === "openai" && html`<label>Field for the longest answer<input class="field" placeholder="max_tokens" value=${f.max_tokens_field || ""} onInput=${put("max_tokens_field")}/></label>`}</div>
    <h3>Models it may use</h3>
    ${f.models.map((m, i) => html`<${ModelForm} key=${i} m=${m} onChange=${x => set({ ...f, models: f.models.map((y, j) => j === i ? x : y) })} onRemove=${() => set({ ...f, models: f.models.filter((_, j) => j !== i) })}/>`)}
    ${!f.models.length && html`<p class="help">${f.kind === "anthropic" ? "Without any, all current Claude models are added, with their prices." : f.kind === "plugin" ? "Without any, the plug-in says which it has." : "Add at least one."}</p>`}
    <button type="button" class="btn sm start" onClick=${() => set({ ...f, models: [...f.models, { ...typed({}), id: "", temperature: "", optionText: "" }] })}>Add a model</button>
    <div class="row"><button class="btn primary" disabled=${busy || (!f.models.length && !optional)}>${isNew ? "Add the provider" : "Save"}</button><button type="button" class="btn quiet" onClick=${onClose}>Cancel</button></div></form><//>`
}

// ---- how much the workspace may ask ---------------------------------------------------------------------------------
const ofWorkspace = s => s.reach === "REACH_WORKSPACE" && !s.fixed
const what = l => l.model ? `${l.model}${l.provider ? ` on ${l.provider}` : ""}` : l.provider ? `all models on ${l.provider}` : "all models"
const whose = s => s.reach === "REACH_EVERYBODY" ? "all workspaces together" : s.reach === "REACH_WORKSPACE" ? "each workspace" : "this namespace"

async function loadLimits() {
  const [limits, about] = await Promise.all([call("Limits"), call("Providers")]), all = real(about)
  return { models: [...new Set(all.flatMap(p => (p.models || []).flatMap(m => [nameOf(m), m.id])))].sort(), limits: limits.limits || [], pauses: limits.pauses || [], providers: all.map(p => p.name) }
}

function LimitRow({ row, providers, onChange, onRemove }) {
  const set = k => e => onChange({ ...row, [k]: e.target.value })
  return html`<div class="cols" data-testid="limit"><label>Provider<select class="field" value=${row.provider} onChange=${set("provider")}>
      <option value="">All</option>${[...new Set([...providers, row.provider])].filter(Boolean).map(p => html`<option value=${p}>${p}</option>`)}</select></label>
    <label>Model<input class="field" placeholder="All" value=${row.model} onInput=${set("model")}/></label>
    <label>Requests a minute<input class="field" type="number" min="1" max="2000000000" placeholder="No limit" value=${row.requests_per_minute} onInput=${set("requests_per_minute")}/></label>
    <label>Tokens a minute<input class="field" type="number" min="1" max="2000000000" placeholder="No limit" value=${row.tokens_per_minute} onInput=${set("tokens_per_minute")}/></label>
    <button type="button" class="btn sm quiet start" onClick=${onRemove}>Remove</button></div>`
}

const blank = { provider: "", model: "", requests_per_minute: "", tokens_per_minute: "" }

function LimitsForm({ data, onClose }) {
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
    <div class="editor">${rows.map((r, i) => html`<${LimitRow} key=${i} row=${r} providers=${data.providers} onChange=${x => setRows(rows.map((y, j) => j === i ? x : y))} onRemove=${() => setRows(rows.filter((_, j) => j !== i))}/>`)}
      <button type="button" class="btn sm start" onClick=${() => setRows([...rows, blank])}>Add a limit</button></div>
    ${others.length > 0 && html`<p class="help mt3">Also in force: ${others.map(s => `${howMany(s.limit)} for ${what(s.limit)}, ${whose(s)}`).join(". ")}.</p>`}
    ${data.pauses.map(p => html`<p class="help mt3">${p.model} on ${p.provider} pauses for ${Math.ceil(p.seconds)} seconds, because the provider got too many calls.</p>`)}
    ${doubt && html`<p class="err mt3" role="alert">No model here is called ${doubt}, so the limit would hold for nothing. The models are ${data.models.join(", ")}. Save again to keep it all the same.</p>`}
    <div class="row mt3"><button class="btn primary">Save</button><button type="button" class="btn quiet" onClick=${onClose}>Cancel</button></div></form>`
}

function LimitsDialog({ onClose }) {
  const state = useData(loadLimits, [])
  return html`<${Modal} title="Limits of this workspace" onClose=${onClose}><${Loading} state=${state}>${() => html`<${LimitsForm} data=${state.data} onClose=${onClose}/>`}<//><//>`
}

// ---- the screen -----------------------------------------------------------------------------------------------------
// Which model does which step in this namespace, for all of its people and for what runs by itself.
const loadSteps = () => Promise.all([call("Models"), settingsCall("Effective")]).then(([d, now]) => ({ steps: d.steps, off: !!now.settings?.llm?.off }))
// Turns models off or on for the whole namespace. Off, everything goes by the rules, and nothing is sent to a provider.
const turn = off => act(() => settingsCall("Put", { merge: true, settings: { llm: { off } } }), off ? "Models are off in this namespace" : "Models are on in this namespace")

function Steps({ may }) {
  const state = useData(loadSteps, []), { steps: all = [], off } = state.data || {}
  if (!all.length) return null
  const steps = Object.keys(STEP).map(name => all.find(s => s.step === name)).filter(s => s?.standard)
  return html`<section class="panel" id="steps"><header><h2>Which model does what</h2><span class="grow"></span>
      ${may && (off ? html`<button class="btn sm primary" onClick=${() => turn(false)}>Turn models on</button>` : html`<button class="btn sm quiet" onClick=${() => turn(true)}>Turn models off</button>`)}</header>
    ${off ? html`<p class="help guide-lede">Models are off in this namespace, as in every sample. Argus works by its rules here, and no provider is asked. ${may ? "Once they are on, questions and other work that you give to a model cost money." : "Somebody who may manage the settings can turn them on."}</p>`
    : !steps.length ? html`<p class="help guide-lede">No model takes a step here. ${all.find(s => s.why_none)?.why_none}</p>`
    : html`<p class="help guide-lede">This holds for everybody in the namespace, and for what runs by itself, such as reading a new file. On the screens that ask a model you can choose another one for yourself.</p>
    <div class="body model-steps">${steps.map(s => s.choices.length > 1 ? html`<${ModelPick} key=${s.step} saved steps=${[s.step]} label=${STEP[s.step]}/>` : html`<p><span>${STEP[s.step]}</span><span class="dim">${s.standard.model}</span></p>`)}</div>`}</section>`
}

export function ModelsView() {
  const state = useData(() => call("Providers"), []), [open, setOpen] = useState(null), close = () => setOpen(null)
  useTeam()
  const may = can("settings.manage"), add = html`<button class="btn primary" onClick=${() => setOpen({ kind: "anthropic" })}>Add a provider</button>`
  return html`<div><${PageHead} title="Models" lede="Who can be asked, with which key and which models. Add as many of one company as you have keys.">
      ${may && html`<button class="btn" onClick=${() => setOpen("limits")}>Limits of this workspace</button> ${add}`}<//>
    <${Loading} state=${state}>${d => html`<div class="stack g4">
      ${real(d).map(p => html`<${Provider} key=${p.name} p=${p} may=${may} onChange=${() => setOpen(p)}/>`)}
      ${!real(d).length && html`<${Empty} title="No model can be asked yet">Argus works by its rules without one. ${may ? "Add a provider with your key to let models read, answer and sort." : "Somebody who may manage the settings can add a provider."}<//>`}
      ${real(d).length > 0 && html`<${Steps} may=${may}/>`}</div>`}<//>
    ${open === "limits" ? html`<${LimitsDialog} onClose=${close}/>` : open && html`<${ProviderDialog} p=${open} noKeys=${state.data?.no_keys} onClose=${close}/>`}</div>`
}
