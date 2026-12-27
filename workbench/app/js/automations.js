// Automations: rules that react to changes of the graph. The list with what needs a person, one rule as a form or as its
// file, the trial on changes that happened, runs with their steps, and the apps that rules may reach. The file is what
// is kept (an Open Workflow file). The form writes it, and shows it as long as it says nothing a form cannot show.
import { named, html, useState, useEffect, useRef, api, act, useData, af, bus, Loading, Modal, EntityPicker, href, go, plural, when, Empty, can } from "./ui.js"
import { PageHead, askFirst } from "./parts.js"
import { KINDS, STATES, RUNS, allOf, startsWhen, changeText, words, toText, toValue, conditionOf, writeCondition, OPERATORS, waitText, valuesFor, plainly, upper } from "./automation-words.js"

const AT = "/ui/automations"
const Chip = ({ of, s }) => html`<span class="au-chip ${(of[s] || ["", s])[0]}">${(of[s] || ["", s])[1]}</span>`
const titleOf = (catalog, tool) => {
  const a = catalog.actions.find(x => x.name === tool)
  return a ? a.title : tool.startsWith("mcp ") ? `Call ${tool.split(" ")[2]}` : tool
}
const mayManage = () => can("rules.manage")
const useCatalog = () => useData(() => api(AT + "/catalog"), [])

// ---- the list -------------------------------------------------------------------------------------------------------
const BACK = [["Automations", href("automations")]]
const TABS = [["", "Rules"], ["runs", "Runs"], ["connections", "Connections"], ["why", "Why did it start?"]]

function ListView({ query }) {
  const rules = useData(() => api(AT), []), catalog = useCatalog(), tab = query.tab || ""
  const asks = (rules.data?.items || []).reduce((n, r) => n + r.asks, 0)
  return html`<div class="autos">
    <${PageHead} title="Automations" lede="When something changes in the graph, argus can write a message, ask a model, or send an agent to look into it. You say when and what in a rule.">
      ${mayManage() && html`<a class="btn primary" href=${href("automations", "new")}>New rule</a>`}<//>
    <div class="toolbar"><div class="seg" role="group" aria-label="Show">${TABS.map(([k, label]) => html`<button aria-pressed=${tab === k} onClick=${() => go("automations", null, { tab: k })}>${label}${k === "runs" && asks > 0 ? html`<span class="n">${asks} for you</span>` : null}</button>`)}</div></div>
    ${tab === "runs" ? html`<${Runs} query=${query} rules=${rules.data?.items} catalog=${catalog}/>` : tab === "connections" ? html`<${Connections}/>` : tab === "why" ? html`<${Why} entity=${query.entity}/>`
      : html`<${Loading} state=${rules}>${d => html`<${Loading} state=${catalog}>${c => html`<${Rules} items=${d.items} catalog=${c}/>`}<//>`}<//>`}
  </div>`
}

function Rules({ items, catalog }) {
  if (!items.length && !mayManage()) return html`<${Empty} title="No rules yet">Somebody who may manage automations can write one.<//>`
  if (!items.length) return html`<${Empty} title="No rules yet">Start from an example, such as a message when something gets a new owner. A rule does nothing until you publish it, and you can try it on past changes first.
    <p class="mt2"><a class="btn" href=${href("automations", "new")}>Choose an example</a></p><//>`
  return html`<ul class="panel au-list">${items.map(r => html`<li key=${r.id} data-id=${r.id}><div class="row"><a class="name" href=${href("automations", r.id)}>${r.title || r.id}</a><${Chip} of=${STATES} s=${r.state}/>
      ${r.changed && r.state !== "draft" && html`<span class="tag">changes not published</span>`}<span class="grow"></span>
      ${r.asks > 0 && html`<a class="tag flag" href=${href("automations", r.id, { tab: "runs", state: "asks" })}>${plural(r.asks, "run")} ${r.asks === 1 ? "needs" : "need"} you</a>`}
      ${r.failed > 0 && html`<a class="tag negated" href=${href("automations", r.id, { tab: "runs", state: "failed" })}>${r.failed} failed</a>`}
      <a class="small dim" href=${href("automations", r.id, { tab: "runs" })}>${plural(r.runs, "run")}</a></div>
    <p class="dim">${r.problems.length ? html`<span class="err">${plural(r.problems.length, "thing")} to fix before it can be published.</span>` : html`${startsWhen(r.shape.on)}${r.shape.tools?.length ? html` <span class="au-then">Then:</span> ${r.shape.tools.map(t => titleOf(catalog, t).toLowerCase()).join(", ")}.` : ""}`}</p>
    ${r.note && r.state === "paused" && html`<p class="small err">Paused: ${r.note}</p>`}</li>`)}</ul>`
}

// ---- a new rule -----------------------------------------------------------------------------------------------------
const BLANK = { name: "", title: "", summary: "", kinds: ["argus.fact.replaced"], class: "", property: "", when: "", steps: [{ name: "note", tool: "log:1.0.0@default", with: { text: '${ "\\(.subject.name) changed" }' } }] }

function NewView() {
  const catalog = useCatalog(), [from, setFrom] = useState(null)
  if (from) return html`<${Editor} start=${from} catalog=${catalog.data}/>`
  const pick = async body => setFrom(await api(AT + "/check", { method: "POST", body }))
  return html`<div class="autos"><${PageHead} title="New rule" back=${BACK} lede="Start from an example and change it, or from an empty rule."/>
    <${Loading} state=${catalog}>${c => html`<div class="au-examples">${c.examples.map(x => html`<button class="panel" onClick=${() => pick({ source: x.source })}><b>${x.title}</b><span class="dim">${x.summary}</span></button>`)}
      <button class="panel" onClick=${() => pick({ form: BLANK })}><b>An empty rule</b><span class="dim">Say yourself what it waits for and what follows.</span></button></div>`}<//></div>`
}

// ---- one rule -------------------------------------------------------------------------------------------------------
function RuleView({ id, query }) {
  const rule = useData(() => api(`${AT}/rules/${id}`), [id]), catalog = useCatalog()
  const start = useData(async () => {
    if (!mayManage()) return null
    const r = await api(`${AT}/rules/${id}`)
    return api(AT + "/check", { method: "POST", body: { source: r.changed ? r.draft : r.source } })
  }, [id])
  const tab = query.tab || ""
  return html`<${Loading} state=${rule}>${r => html`<${Loading} state=${catalog}>${c => tab === "" && mayManage() ? html`<${Loading} state=${start}>${s => html`<${Editor} key=${r.id} rule=${r} start=${s} catalog=${c}/>`}<//>`
    : html`<div class="autos"><${RuleHead} rule=${r} tab=${tab}/>${tab === "runs" ? html`<${Runs} query=${{ ...query, rule: r.id }} rules=${[r]} catalog=${catalog} one=${r.id}/>` : tab === "history" ? html`<${History} rule=${r}/>` : html`<${ReadOnly} rule=${r} catalog=${c}/>`}</div>`}<//>`}<//>`
}

// A rule for those who may not change it: what it does in words, and its file.
function ReadOnly({ rule, catalog }) {
  const source = rule.source || rule.draft
  return html`<section class="panel"><div class="body stack"><p>${startsWhen(rule.shape.on)}${rule.shape.tools?.length ? ` Then: ${rule.shape.tools.map(t => titleOf(catalog, t).toLowerCase()).join(", ")}.` : ""}</p>
    ${!rule.source && html`<p class="small dim">A draft. It does nothing until somebody publishes it.</p>`}<pre class="au-src">${source}</pre></div></section>`
}

function RuleHead({ rule, tab, children }) {
  const remove = async () => { if (await askFirst(`Delete “${rule.title || rule.id}”?`, "It stops at once. Its runs stay for the record.", "Delete the rule") && await act(() => api(`${AT}/rules/${rule.id}`, { method: "DELETE" }), "Rule deleted")) go("automations") }
  return html`<${PageHead} title=${rule.title || rule.id} back=${BACK} meta=${html`<div class="row mt1"><${Chip} of=${STATES} s=${rule.state}/><span class="small dim">${rule.version ? `Version ${rule.version}. ` : ""}Changed ${when(rule.updated_at)} by ${rule.updated_by}.</span></div>`}>
      ${children}
      ${mayManage() && rule.state === "live" && html`<button class="btn" onClick=${() => act(() => api(`${AT}/rules/${rule.id}/pause`, { method: "POST", body: {} }), "Paused. Runs on their way are held until you publish it again.")}>Pause</button>`}
      ${mayManage() && html`<button class="btn danger" onClick=${remove}>Delete</button>`}<//>
    ${rule.note && rule.state === "paused" && html`<p class="panel au-note err">argus paused this rule. ${rule.note}</p>`}
    <div class="toolbar"><div class="seg" role="group" aria-label="Show">${[["", "Rule"], ["runs", "Runs"], ["history", "History"]].map(([k, l]) => html`<button aria-pressed=${tab === k} onClick=${() => go("automations", rule.id, { tab: k })}>${l}</button>`)}</div></div>`
}

// The editor keeps the file. Changing the form asks the service to write the file, changing the file asks it for the form.
function Editor({ rule, start, catalog }) {
  const [src, setSrc] = useState(start.source), [form, setForm] = useState(start.form), [problems, setProblems] = useState(start.problems)
  const [asText, setAsText] = useState(!start.form), [saved, setSaved] = useState(rule ? start.source : null), [busy, setBusy] = useState(false), [publish, setPublish] = useState(false)
  const turn = useRef(0), timer = useRef(), seen = useRef(rule?.updated_at)
  const check = (body, wait = 350) => {
    const n = ++turn.current
    setBusy(true)
    clearTimeout(timer.current)
    timer.current = setTimeout(async () => {
      try {
        const r = await api(AT + "/check", { method: "POST", body })
        if (n !== turn.current) return
        setProblems(r.problems)
        if (body.form) setSrc(r.source)
        else setForm(r.form)
      } catch (e) { if (n === turn.current) setProblems([{ line: 1, path: "", message: e.message }]) } finally { if (n === turn.current) setBusy(false) }
    }, wait)
  }
  const edit = patch => {
    const f = { ...form, ...patch }
    setForm(f)
    check({ form: f })
  }
  const type = v => {
    setSrc(v)
    check({ source: v })
  }
  const dirty = src !== saved
  useEffect(() => {
    if (!rule || start.source === saved || dirty) return   // another version came back, or someone else saved
    setSrc(start.source)
    setSaved(start.source)
    setForm(start.form)
    setProblems(start.problems)
    setAsText(!start.form)
  }, [start.source])
  useEffect(() => { if (rule && (rule.changed ? rule.draft : rule.source) === saved) seen.current = rule.updated_at }, [rule?.updated_at, saved])   // a pause changes no text
  const save = async () => {
    const r = await act(() => rule ? api(`${AT}/rules/${rule.id}`, { method: "PUT", body: { source: src, seen: seen.current } }) : api(AT + "/rules", { method: "POST", body: { source: src } }), rule ? "Saved. It takes effect when you publish it." : "Saved as a draft")
    if (r) {
      seen.current = r.updated_at
      setSaved(src)
      if (!rule) go("automations", r.id)
    }
    return r
  }
  const named = !!(form ? form.name : true)
  const buttons = html`<button class="btn" disabled=${busy || !dirty || !named} onClick=${save}>${rule ? "Save" : "Save draft"}</button>
    ${rule && html`<button class="btn primary" disabled=${busy || problems.length > 0 || (!dirty && !rule.changed && rule.state === "live")} title=${problems.length ? "Fix what is listed first" : null} onClick=${() => setPublish(true)}>Publish</button>`}`
  return html`<div class="autos">
    ${rule ? html`<${RuleHead} rule=${rule} tab="">${buttons}<//>` : html`<${PageHead} title="New rule" back=${BACK}>${buttons}<//>`}
    <div class="au-edit"><div class="stack">
      <div class="row"><div class="seg" role="group" aria-label="Edit as"><button aria-pressed=${!asText} disabled=${!form} title=${form ? null : "This rule says more than the form can show, or its text has a mistake"} onClick=${() => setAsText(false)}>Form</button><button aria-pressed=${asText} onClick=${() => setAsText(true)}>File</button></div>
        <span class="small dim">${asText && !form ? "Only the file shows all of this rule." : asText ? "An Open Workflow file, version 1.1.0." : ""}</span><span class="grow"></span><span class="small dim" role="status">${busy ? "Checking" : problems.length ? "" : "No mistakes found"}</span></div>
      ${asText || !form ? html`<${FileEditor} src=${src} problems=${problems} onInput=${type}/>` : html`<${RuleForm} f=${form} edit=${edit} catalog=${catalog} problems=${problems} isNew=${!rule}/>`}
    </div><${Trial} src=${src} ready=${!busy && !problems.length} catalog=${catalog}/></div>
    ${publish && html`<${PublishDialog} rule=${rule} seen=${seen} save=${dirty ? save : null} onClose=${() => setPublish(false)}/>`}</div>`
}

function PublishDialog({ rule, seen, save, onClose }) {
  const [now, setNow] = useState(false), [drop, setDrop] = useState(false)
  const ok = async () => {
    if (save && !await save()) return
    if (await act(() => api(`${AT}/rules/${rule.id}/publish`, { method: "POST", body: { now, drop, seen: seen.current } }), r => r.started ? `Live. It started ${plural(r.started, "time")} for what the graph holds.` : "Live. It starts with the next change that fits.")) onClose()
  }
  return html`<${Modal} title="Publish this rule" onClose=${onClose}><p>From now on it starts with every change that fits.</p>
    <label class="row"><input type="checkbox" name="now" checked=${now} onChange=${e => setNow(e.target.checked)}/> Also start it once for what the graph holds already</label>
    <p class="help">Only what fits the rule counts, and each fact starts it once. Try the rule first to see how many that could be.</p>
    ${rule.held > 0 && html`<div class="stack au-held" role="radiogroup" aria-label="Held runs"><p>${plural(rule.held, "run")} ${rule.held === 1 ? "was" : "were"} held while it was paused.</p>
      <label class="row"><input type="radio" name="held" checked=${!drop} onChange=${() => setDrop(false)}/> Go on with ${rule.held === 1 ? "it" : "them"}, where the change is still true</label>
      <label class="row"><input type="radio" name="held" checked=${drop} onChange=${() => setDrop(true)}/> End ${rule.held === 1 ? "it" : "them"}, nothing more happens</label></div>`}
    <div class="row"><button class="btn primary" onClick=${ok}>Publish</button><button class="btn quiet" onClick=${onClose}>Cancel</button></div><//>`
}

// ---- the file -------------------------------------------------------------------------------------------------------
function FileEditor({ src, problems, onInput }) {
  const area = useRef(), lines = src.split("\n")
  const show = n => {
    const from = lines.slice(0, n - 1).join("\n").length + (n > 1 ? 1 : 0), el = area.current
    el.focus()
    el.setSelectionRange(from, from + (lines[n - 1] || "").length)
  }
  const bad = new Set(problems.map(p => p.line))
  const keys = e => {
    if (e.key !== "Tab" || e.shiftKey) return
    e.preventDefault()
    const el = e.target, at = el.selectionStart
    el.setRangeText("  ", at, el.selectionEnd, "end")
    onInput(el.value)
  }
  return html`<div class="stack"><div class="au-file"><pre aria-hidden="true">${lines.map((_, i) => html`<i class=${bad.has(i + 1) ? "bad" : ""}>${i + 1}</i>`)}</pre>
      <textarea ref=${area} name="source" aria-label="The rule as a file" spellcheck="false" wrap="off" rows=${lines.length + 1} value=${src} onKeyDown=${keys} onInput=${e => onInput(e.target.value)}></textarea></div>
    ${problems.length > 0 && html`<ul class="au-problems">${problems.map(p => html`<li><button class="link" onClick=${() => show(p.line)}>Line ${p.line}</button> ${upper(p.message)}</li>`)}</ul>`}</div>`
}

// ---- the form -------------------------------------------------------------------------------------------------------
const slug = s => s.toLowerCase().normalize("NFKD").replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "").slice(0, 63)
const Wrong = ({ list }) => list.length ? html`<ul class="au-problems">${list.map(p => html`<li>${upper(p.message)}</li>`)}</ul>` : null

function RuleForm({ f, edit, catalog, problems, isNew }) {
  const at = p => {
    const m = /^\/do\/(\d+)(\/|$)/.exec(p.path)
    return m ? +m[1] : p.path.startsWith("/schedule") ? "when" : "top"
  }
  const [own, setOwn] = useState(!isNew || (!!f.name && f.name !== slug(f.title)))
  const title = v => edit(own ? { title: v } : { title: v, name: slug(v) })
  const steps = (i, s) => edit({ steps: f.steps.map((x, k) => k === i ? s : x) })
  const move = (i, d) => {
    const l = f.steps.slice()
    l.splice(i + d, 0, l.splice(i, 1)[0])
    edit({ steps: l })
  }
  const props = catalog.properties.filter(p => !f.class || !p.domain || p.domain === f.class || p.id === f.property), property = catalog.properties.find(p => p.id === f.property)
  const entity = f.kinds.every(k => k === "argus.entity.added")
  const add = s => edit({ steps: [...f.steps, s] })
  const fresh = base => {
    let n = base, i = 2
    while (f.steps.some(s => s.name === n)) n = `${base}${i++}`
    return n
  }
  return html`<div class="stack au-form"><${Wrong} list=${problems.filter(p => at(p) === "top" && f.name)}/>
    <section class="panel"><div class="body editor"><label>What it is for<input class="field" name="title" ref=${isNew ? af : null} value=${f.title} placeholder="Tell the team when a service gets a new owner" onInput=${e => title(e.target.value)}/></label>
      <div class="cols"><label>Short name, for the log<input class="field" name="name" value=${f.name} disabled=${!isNew} onInput=${e => {
        setOwn(true)
        edit({ name: e.target.value })
      }}/></label><label>Note for others<input class="field" name="summary" value=${f.summary} onInput=${e => edit({ summary: e.target.value })}/></label></div></div></section>
    <section class="panel"><header><h2>When</h2></header><div class="body editor">
      <div class="au-kinds" role="group" aria-label="What happens">${KINDS.map(([k, label, help]) => html`<label title=${help}><input type="checkbox" checked=${f.kinds.includes(k)} onChange=${e => edit({ kinds: allOf(e.target.checked ? [...f.kinds, k] : f.kinds.filter(x => x !== k)) })}/><span>${label}</span></label>`)}</div>
      <div class="cols"><label>Of a<select class="field" name="class" value=${f.class} onChange=${e => edit({ class: e.target.value })}><option value="">Thing of any class</option>${withOwn(catalog.classes, f.class).map(c => html`<option value=${c}>${words(c)}</option>`)}</select></label>
        ${!entity && html`<label>Property<select class="field" name="property" value=${f.property} onChange=${e => edit({ property: e.target.value })}><option value="">Any property</option>${withOwn(props.map(p => p.id), f.property).map(p => html`<option value=${p}>${words(p)}</option>`)}</select></label>`}</div>
      <${Condition} f=${f} property=${property} edit=${edit}/>
      <${Wrong} list=${problems.filter(p => at(p) === "when")}/></div></section>
    ${f.steps.map((s, i) => html`<${StepCard} key=${i} s=${s} i=${i} f=${f} last=${i === f.steps.length - 1} property=${property} catalog=${catalog} set=${x => steps(i, x)} move=${d => move(i, d)} remove=${() => edit({ steps: f.steps.filter((_, k) => k !== i) })} problems=${problems.filter(p => at(p) === i)}/>`)}
    <div class="row"><button class="btn" onClick=${() => add({ name: fresh("tell"), tool: "log:1.0.0@default", with: { text: "" } })}>Add an action</button><button class="btn" onClick=${() => add({ name: fresh("pause"), wait: "PT5M", with: {} })}>Add a wait</button></div></div>`
}
const withOwn = (list, v) => v && !list.includes(v) ? [...list, v] : list

// A condition is one comparison, or an expression that a person writes.
function Condition({ f, property, edit }) {
  const c = conditionOf(f.when), [own, setOwn] = useState(!!f.when && !c)
  const op = own ? "own" : c ? c.op : "", list = property?.words || []
  const pick = v => {
    setOwn(v === "own")
    if (v === "") edit({ when: "" })
    else if (v !== "own") edit({ when: writeCondition(v, c ? c.value : "", property) })
  }
  const sides = f.kinds.some(k => ["argus.fact.ended", "argus.fact.withdrawn"].includes(k)) ? "before" : f.kinds.includes("argus.fact.added") ? "after" : "both"
  const ops = OPERATORS.filter(o => (sides === "both" || o.side === sides) && (!o.number || !property || ["number", "money"].includes(property.value)))
  return html`<div class="cols"><label>Only when<select class="field" name="only" value=${op} onChange=${e => pick(e.target.value)}><option value="">Always</option>${property && ops.map(o => html`<option value=${o.op}>${o.label}</option>`)}<option value="own">A condition I write</option></select></label>
    ${own ? html`<label>Condition, in jq<input class="field mono" name="when" value=${f.when} placeholder=".after.value > 100" onInput=${e => edit({ when: e.target.value })}/></label>`
      : c && html`<label>Value${list.length ? html`<select class="field" name="value" value=${c.value} onChange=${e => edit({ when: writeCondition(c.op, e.target.value, property) })}><option value="">Choose one</option>${withOwn(list, c.value).map(w => html`<option value=${w}>${w}</option>`)}</select>` : html`<input class="field" name="value" value=${c.value} onInput=${e => edit({ when: writeCondition(c.op, e.target.value, property) })}/>`}</label>`}</div>`
}

const UNITS = [["S", "seconds", "PT"], ["M", "minutes", "PT"], ["H", "hours", "PT"], ["D", "days", "P"]]
function WaitField({ value, set }) {
  const m = /^P(T?)(\d+)([SMHD])$/.exec(value || ""), known = m && UNITS.find(u => u[0] === m[3] && u[2] === "P" + m[1])
  const [own, setOwn] = useState(!known)
  if (own || !known) return html`<div class="cols"><label>Wait, as a duration or an expression<input class="field mono" name="wait" value=${value} onInput=${e => set(e.target.value)}/></label>${known && html`<button class="link" onClick=${() => setOwn(false)}>Use numbers</button>`}</div>`
  const put = (n, u) => set(u[2] + Math.max(0, Math.round(+n) || 0) + u[0])
  return html`<div class="row"><input class="field" style="width:5.625rem" type="number" min="0" name="wait" aria-label="How long" value=${m[2]} onInput=${e => put(e.target.value, known)}/>
    <select class="field" name="unit" aria-label="Unit" value=${known[1]} onChange=${e => put(m[2], UNITS.find(u => u[1] === e.target.value))}>${UNITS.map(u => html`<option value=${u[1]}>${u[1]}</option>`)}</select>
    <button class="link small" onClick=${() => setOwn(true)}>Work it out from the change</button></div>`
}

const LABEL = { text: "Text", data: "Data to send along", to: "Web hook", channel: "Channel", thread: "Answer in the thread", question: "Question", entity: "Thing", property: "Property" }
const READS = { "graph-facts:1.0.0@default": "facts", "graph-incoming:1.0.0@default": "incoming", "ask-model:1.0.0@default": "answer", "investigate:1.0.0@default": "report" }

function StepCard({ s, i, f, last, property, catalog, set, move, remove, problems }) {
  const action = catalog.actions.find(a => a.name === s.tool), wait = !s.tool, [more, setMore] = useState(!!s.if)
  const values = valuesFor(f, i, property)
  const choose = name => {
    const a = catalog.actions.find(x => x.name === name), w = {}
    for (const x of a.input) if (s.with?.[x.name] !== undefined) w[x.name] = s.with[x.name]
    else if (x.required) w[x.name] = x.name === "entity" ? "${ .subject.id }" : x.kind === "true or false" ? false : ""
    else if (x.name === "data" && /ask-model|investigate/.test(name)) w.data = "${ . }"
    set({ ...s, tool: name, with: w, keep: READS[name] || "" })
  }
  const put = (k, v) => {
    const w = { ...s.with }
    if (v === "" && !action?.input.find(x => x.name === k)?.required) delete w[k]
    else w[k] = v
    set({ ...s, with: w })
  }
  return html`<section class="panel au-step" data-step=${s.name}><header><h2>${i === 0 ? "Then" : "And then"}</h2>${wait ? html`<span>wait</span>` : html`<select class="field" name="tool" aria-label="What to do" value=${s.tool} onChange=${e => choose(e.target.value)}>${!action && html`<option value=${s.tool}>${s.tool}, which is not connected</option>`}${catalog.actions.map(a => html`<option value=${a.name}>${a.title}</option>`)}</select>`}
      <span class="grow"></span><button class="btn sm quiet" aria-label="Move up" disabled=${i === 0} onClick=${() => move(-1)}>↑</button><button class="btn sm quiet" aria-label="Move down" disabled=${last} onClick=${() => move(1)}>↓</button><button class="btn sm quiet" onClick=${remove}>Remove</button></header>
    <div class="body editor">${wait ? html`<${WaitField} value=${s.wait} set=${v => set({ ...s, wait: v })}/><span class="help">When the wait is over the rule looks again. If the change is not true any more, it ends there.</span>` : html`
      ${action && html`<p class="small dim">${action.about}${action.repeatable ? "" : " After a lost connection it asks you before it tries again, so nothing is sent twice."}</p>`}
      ${(action?.input || []).slice().sort((a, b) => b.required - a.required).map(x => html`<${StepField} key=${x.name} x=${x} value=${s.with?.[x.name]} values=${values} catalog=${catalog} put=${v => put(x.name, v)}/>`)}
      ${(more || s.if || s.keep) ? html`<div class="cols"><label>Only when, in jq<input class="field mono" name="if" value=${s.if || ""} placeholder=".answer.unsure" onInput=${e => set({ ...s, if: e.target.value })}/></label>
        <label>Keep the answer as<input class="field mono" name="keep" value=${s.keep || ""} onInput=${e => set({ ...s, keep: e.target.value.replace(/\W/g, "") })}/></label></div>` : html`<div><button class="link small" onClick=${() => setMore(true)}>Add a condition, or keep the answer for later steps</button></div>`}`}
      <${Wrong} list=${problems}/></div></section>`
}

function StepField({ x, value, values, catalog, put }) {
  const label = LABEL[x.name] || words(x.name), list = x.words || [], none = list.length === 1 && list[0].startsWith("("), box = useRef()
  if (none) return html`<p class="small">${label}: nothing is connected yet. <a class="link" href=${href("automations", null, { tab: "connections" })}>Connect one</a></p>`
  if (x.kind === "true or false") return html`<label class="row"><input type="checkbox" checked=${value === true} onChange=${e => put(e.target.checked)}/> ${label}</label>`
  if (list.length && !String(value ?? "").startsWith("${")) return html`<label>${label}<select class="field" name=${x.name} value=${value || ""} onChange=${e => put(e.target.value)}><option value="">${x.required ? "Choose one" : "Any"}</option>${withOwn(list, value).map(w => html`<option value=${w}>${x.name === "property" ? words(w) : w}</option>`)}</select></label>`
  const text = toText(value), long = ["text", "question"].includes(x.name)
  const type = v => put(["a number", "a whole number"].includes(x.kind) && v.trim() !== "" && !isNaN(v) ? +v : toValue(v))
  const insert = v => {
    const el = box.current, at = el.selectionStart ?? text.length, add = `{${v}}`
    type(text.slice(0, at) + add + text.slice(el.selectionEnd ?? at))
    requestAnimationFrame(() => {
      el.focus()
      el.setSelectionRange(at + add.length, at + add.length)
    })
  }
  const field = long ? html`<textarea class="field" rows="2" ref=${box} name=${x.name} value=${text} onInput=${e => type(e.target.value)}></textarea>` : html`<input class="field" ref=${box} name=${x.name} value=${text} onInput=${e => type(e.target.value)}/>`
  return html`<div class="stack g1"><label>${label}${x.required ? "" : ", if you like"}${field}</label>
    ${values.length > 0 && x.name !== "channel" && html`<div class="au-insert"><span class="small faint">Put in</span>${values.map(([v, name]) => html`<button class="chip" title=${v} onClick=${() => insert(v)}>${name}</button>`)}</div>`}</div>`
}

// ---- trying it ------------------------------------------------------------------------------------------------------
function Trial({ src, ready, catalog }) {
  const [entity, setEntity] = useState(null), [res, setRes] = useState(null), [busy, setBusy] = useState(false), [of, setOf] = useState("")
  const run = async () => {
    setBusy(true)
    try {
      setRes(await api(AT + "/try", { method: "POST", body: { source: src, entity: entity?.id || "" } }))
      setOf(src)
    } catch (e) { bus.emit("toast", { text: e.message, bad: true, id: Math.random() }) }
    setBusy(false)
  }
  return html`<aside class="panel au-trial"><header><h2>Try it</h2></header><div class="body stack"><p class="small dim">Plays the rule on changes that happened. Waits are skipped and nothing is sent.</p>
    <${EntityPicker} value=${entity} onPick=${setEntity} placeholder="On every change, or find one thing"/>
    <div class="row"><button class="btn" disabled=${!ready || busy} onClick=${run}>${busy ? "Trying" : "Try on past changes"}</button>${entity && html`<button class="link small" onClick=${() => setEntity(null)}>On every change</button>`}${!ready && html`<span class="small dim">Fix the mistakes first.</span>`}</div>
    ${res && html`<div class=${of === src ? "stack" : "stack au-old"}><p><b>${res.started ? `It would have started ${plural(res.started, "time")}` : "It would not have started"}</b><span class="dim"> in the last ${plural(res.looked, "change")}.${of === src ? "" : " The rule has changed since."}</span></p>
      ${res.plays.map(p => html`<details><summary>${changeText(p.event)} <span class="faint small">${when(p.at)}</span></summary><${Steps} steps=${p.steps} catalog=${catalog} trial=${true}/>${p.fault && html`<p class="err small">${p.fault.title}. ${p.fault.detail || ""}</p>`}</details>`)}
      ${res.misses.length > 0 && html`<details><summary class="dim">Changes that do not start it</summary><ul class="au-misses">${res.misses.map(m => html`<li>${changeText(m.event)}<span class="small dim">${plainly(m.why)}</span></li>`)}</ul></details>`}</div>`}</div></aside>`
}

// ---- runs -----------------------------------------------------------------------------------------------------------
const STEP = { done: "Done", failed: "Failed", started: "Not known whether it was carried out", waiting: "Waiting" }
const pretty = v => typeof v === "string" ? v : JSON.stringify(v, null, 2)

function Steps({ steps, catalog, trial }) {
  if (!steps.length) return html`<p class="small dim">No step yet.</p>`
  return html`<ol class="au-steps">${steps.map(s => html`<li><div class="row"><b>${s.tool ? titleOf(catalog, s.tool) : "Wait"}</b><span class="small dim">${s.tool ? trial && s.status === "done" ? "Not sent in a trial" : STEP[s.status] || s.status : trial ? waitText(s, true) : waitText(s)}</span></div>
    ${s.with != null && Object.entries(s.with).map(([k, v]) => html`<div class="au-kv"><span>${LABEL[k] || words(k)}</span><div class="pre">${pretty(v)}</div></div>`)}
    ${s.output != null && s.tool && !(trial && !/graph-/.test(s.tool)) && html`<div class="au-kv"><span>Answer</span><div class="pre">${pretty(s.output)}</div></div>`}
    ${s.fault && html`<p class="err small">${s.fault.title}. ${s.fault.detail || ""}</p>`}</li>`)}</ol>`
}

const PAGE = 50

// The first pages of the runs, one after the other. A list that loads again keeps the older runs somebody asked for.
async function loadRuns(params, pages) {
  const items = []
  for (let i = 0; i < pages && items.length === i * PAGE; i++) {
    items.push(...(await api(AT + "/runs", { params: { ...params, limit: PAGE, before: items.at(-1)?.id } })).items)
  }
  return items
}

function Runs({ query, rules, catalog, one }) {
  const state = query.state || "", [pages, setPages] = useState(1)
  useEffect(() => setPages(1), [query.rule, state])
  const runs = useData(() => loadRuns({ rule: query.rule, state }, pages), [query.rule, state, pages])
  const items = runs.data || [], moving = items.some(r => r.state === "waiting" && new Date(r.due) <= new Date())
  useEffect(() => {
    if (!moving || runs.loading) return
    const t = setTimeout(runs.reload, 2000)
    return () => clearTimeout(t)
  }, [moving, runs.loading])
  const set = s => go("automations", one || null, { tab: "runs", state: s, rule: one ? "" : query.rule })
  const name = id => (rules || []).find(r => r.id === id)?.title || id
  return html`<div class="toolbar"><div class="seg" role="group" aria-label="Which runs">${[["", "All"], ["asks", "Need you"], ["failed", "Failed"], ["waiting", "Waiting"], ["held", "Held"], ["finished", "Done"]].map(([k, l]) => html`<button aria-pressed=${state === k} onClick=${() => set(k)}>${l}</button>`)}</div></div>
    <${Loading} state=${runs}>${() => html`<${Loading} state=${catalog}>${c => !items.length ? html`<${Empty} title=${`No runs${state ? " like this" : " yet"}`}>${state ? "" : "A run appears here each time a change starts a rule."}<//>`
      : html`<ul class="panel au-runs">${items.map(r => html`<${RunRow} key=${r.id} r=${r} title=${one ? null : name(r.rule)} catalog=${c}/>`)}</ul>${items.length === pages * PAGE && html`<p><button class="btn" onClick=${() => setPages(pages + 1)}>Show older runs</button></p>`}`}<//>`}<//>`
}

function RunRow({ r, title, catalog }) {
  const [open, setOpen] = useState(r.state === "asks")
  return html`<li data-id=${r.id} data-state=${r.state}><button class="au-run" aria-expanded=${open} onClick=${() => setOpen(!open)}><${Chip} of=${RUNS} s=${r.state}/><span class="grow">${title && html`<b>${title}: </b>`}${changeText(r.event)}</span>
      <span class="small dim">${r.state === "waiting" && new Date(r.due) > new Date() ? `goes on ${new Date(r.due).toLocaleString([], { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" })}` : when(r.created_at)}</span></button>
    ${open && html`<${RunBody} r=${r} catalog=${catalog}/>`}</li>`
}

function RunBody({ r, catalog }) {
  const state = useData(() => api(`${AT}/runs/${r.id}`), [r.id, r.state])
  const answer = (a, done) => act(() => api(`${AT}/runs/${r.id}/answer`, { method: "POST", body: { answer: a } }), done)
  const S = RUNS[r.state] || ["", r.state, ""], may = mayManage()
  return html`<div class="au-body stack">${S[2] && html`<p class="small dim">${S[2]}</p>`}
    ${r.fault && html`<p class="err">${r.fault.title}. ${r.fault.detail || ""}</p>`}
    <${Loading} state=${state}>${d => html`<${Steps} steps=${d.steps} catalog=${catalog}/>`}<//>
    <div class="row">${may && r.state === "asks" && html`<button class="btn primary" onClick=${() => answer("sent", "The run goes on with the next step")}>It was carried out, go on</button><button class="btn" onClick=${() => answer("again", "It is tried again")}>It was not, try again</button>`}
      ${may && r.state === "failed" && r.step !== "/schedule/on" && html`<button class="btn" onClick=${() => answer("again", "It is tried again")}>Try again</button>`}
      ${may && ["asks", "waiting", "held"].includes(r.state) && html`<button class="btn quiet" onClick=${() => answer("stop", "The run was stopped")}>Stop this run</button>`}
      <span class="grow"></span>${r.event?.subject?.id && html`<a class="link small" href=${href("entities", r.event.subject.id)}>Open ${r.about}</a>`}<span class="small faint">version ${r.version}</span></div></div>`
}

// ---- history of a rule ----------------------------------------------------------------------------------------------
const DID = { created: "created it", saved: "changed it", published: "published it", paused: "paused it", restored: "brought back an earlier version", deleted: "deleted it", answered: "answered a run" }

function History({ rule }) {
  const state = useData(() => api(`${AT}/rules/${rule.id}/history`), [rule.id]), [open, setOpen] = useState(null)
  const restore = async v => { if (await act(() => api(`${AT}/rules/${rule.id}/restore`, { method: "POST", body: { version: v } }), `Version ${v} is back as a draft. Publish it to make it count.`)) go("automations", rule.id) }
  return html`<${Loading} state=${state}>${d => html`<div class="au-hist"><section><h2>Versions</h2>${d.versions.length ? html`<ul class="panel au-runs">${d.versions.map(v => html`<li><div class="au-run"><b>Version ${v.version}</b>${v.version === rule.version && html`<span class="tag">the published one</span>`}<span class="grow small dim">${when(v.at)}, ${v.by}</span>
        <button class="btn sm quiet" aria-expanded=${open === v.version} onClick=${() => setOpen(open === v.version ? null : v.version)}>${open === v.version ? "Hide" : "Show"}</button>${mayManage() && (v.version !== rule.version || rule.changed) && html`<button class="btn sm" onClick=${() => restore(v.version)}>Bring back</button>`}</div>
        ${open === v.version && html`<pre class="au-src">${v.source}</pre>`}</li>`)}</ul>` : html`<p class="dim">It was never published.</p>`}</section>
    <section><h2>What happened</h2><div class="feed">${d.entries.map(e => html`<div><time>${when(e.at)}</time><span>${named(e.by)} ${DID[e.kind] || e.kind}${e.detail ? html`<span class="dim">: ${e.detail}</span>` : ""}</span></div>`)}</div></section></div>`}<//>`
}

// ---- why a rule did or did not start --------------------------------------------------------------------------------
function Why({ entity }) {
  const thing = useData(() => entity ? api(`/ui/entities/${entity}`) : Promise.resolve({}), [entity])
  const state = useData(() => entity ? api(AT + "/why", { params: { entity } }) : Promise.resolve({ items: null }), [entity])
  return html`<div class="stack"><div style="width:26rem"><${EntityPicker} value=${thing.data?.id ? { id: thing.data.id, name: thing.data.name } : null} onPick=${e => go("automations", null, { tab: "why", entity: e.id })} placeholder="Find a thing to see its last changes"/></div>
    <${Loading} state=${state}>${d => !d.items ? html`<p class="dim">Choose a thing. For each of its last changes you see which live rules started, and why the others did not.</p>` : !d.items.length ? html`<p class="dim">Nothing changed here yet.</p>`
      : html`<ul class="panel au-runs">${d.items.map(x => html`<li><div class="au-run"><span class="grow">${changeText(x.event)}</span><span class="small dim">${when(x.at)}</span></div>
          <ul class="au-why">${x.rules.length ? x.rules.map(r => html`<li><span class="au-chip ${r.starts ? "good" : ""}">${r.starts ? "Fits" : "Does not fit"}</span><a class="name" href=${href("automations", r.rule)}>${r.title || r.rule}</a><span class="small dim">${r.starts ? "" : plainly(r.why)}</span></li>`) : html`<li class="small dim">No rule is live.</li>`}</ul></li>`)}</ul>`}<//></div>`
}

// ---- connections ----------------------------------------------------------------------------------------------------
const SORT = { slack: ["Slack", "Rules post messages as your Slack app."], webhook: ["Web hook", "Rules send data to an address of yours."], mcp: ["MCP server", "Rules call the tools you choose."] }

function Connections() {
  const state = useData(() => api(AT + "/connections"), []), [edit, setEdit] = useState(null), may = can("settings.manage")
  const remove = async c => await askFirst(`Disconnect ${c.name}?`, "Rules that use it fail until it is connected again.", "Disconnect") && act(() => api(`${AT}/connections/${c.name}`, { method: "DELETE" }), `Disconnected ${c.name}`)
  return html`<${Loading} state=${state}>${d => html`<div class="stack"><p class="dim">What rules may reach outside argus. Keys are stored encrypted, and nobody can read them back.</p>
      ${d.items.length > 0 && html`<ul class="panel au-list">${d.items.map(c => html`<li data-name=${c.name}><div class="row"><b>${c.name}</b><span class="tag">${(SORT[c.kind] || [c.kind])[0]}</span><span class="small dim grow">${c.url}</span>${may && html`<button class="btn sm" onClick=${() => setEdit(c)}>Change</button><button class="btn sm quiet" onClick=${() => remove(c)}>Disconnect</button>`}</div>
        <p class="small dim">${c.kind === "mcp" ? `${plural(c.tools.length, "tool")}: ${c.tools.map(t => t.name).join(", ")}. ` : ""}${c.used_by.length ? `Used by ${c.used_by.join(", ")}.` : "No live rule uses it."} Connected ${when(c.at)} by ${named(c.by)}.</p></li>`)}</ul>`}
      ${!may && !d.items.length && html`<${Empty} title="Nothing is connected">Somebody who may manage the settings can connect Slack, a web hook or an MCP server.<//>`}
      ${may && html`<div class="au-examples">${Object.entries(SORT).filter(([k]) => k !== "slack" || !d.items.some(c => c.kind === "slack")).map(([k, [name, about]]) => html`<button class="panel" onClick=${() => setEdit({ kind: k, isNew: true })}><b>Connect ${k === "slack" ? "Slack" : k === "mcp" ? "an MCP server" : "a web hook"}</b><span class="dim">${about}</span></button>`)}</div>`}
      ${edit && html`<${ConnectionDialog} c=${edit} onClose=${() => setEdit(null)}/>`}</div>`}<//>`
}

function ConnectionDialog({ c, onClose }) {
  const [f, set] = useState({ name: c.name || (c.kind === "slack" ? "slack" : ""), url: c.url?.endsWith("/…") ? "" : c.url || "", secret: "" }), [tools, setTools] = useState(null), [busy, setBusy] = useState(false)
  const masked = !c.isNew && c.url.endsWith("/…")   // the rest can be a key, so nobody can read it back
  const [on, setOn] = useState(Object.fromEntries((c.tools || []).map(t => [t.name, t.repeatable])))
  const body = () => ({ name: f.name, kind: c.kind, url: f.url, tools: on, ...(f.secret ? { secret: f.secret } : {}) })
  const input = k => e => set({ ...f, [k]: e.target.value })
  const look = async () => {
    setBusy(true)
    const r = await act(() => api(AT + "/connections/tools", { method: "POST", body: body() }))
    if (r) setTools(r.items)
    setBusy(false)
  }
  const save = async e => {
    e.preventDefault()
    setBusy(true)
    if (await act(() => api(`${AT}/connections/${encodeURIComponent(f.name)}`, { method: "PUT", body: body() }), c.isNew ? `Connected ${f.name}` : `Saved ${f.name}`)) onClose()
    else setBusy(false)
  }
  const pick = (n, yes) => {
    const o = { ...on }
    if (yes) o[n] = false
    else delete o[n]
    setOn(o)
  }
  return html`<${Modal} title=${c.isNew ? `Connect ${c.kind === "slack" ? "Slack" : c.kind === "mcp" ? "an MCP server" : "a web hook"}` : `Change ${c.name}`} onClose=${onClose}><form class="editor au-dialog" onSubmit=${save}>
    ${c.kind !== "slack" && html`<label>Name, as rules call it<input class="field" name="name" ref=${c.isNew ? af : null} required disabled=${!c.isNew} pattern="[a-z0-9]([a-z0-9\\-]*[a-z0-9])?" title="Small letters, digits and dashes" value=${f.name} placeholder=${c.kind === "mcp" ? "tickets" : "pager"} onInput=${input("name")}/></label>
      <label>Address<input class="field" name="url" type=${masked ? "text" : "url"} required=${!masked} value=${f.url} placeholder=${masked ? `${c.url} stays, or type another one` : "https://"} onInput=${input("url")}/></label>`}
    <label>${c.kind === "slack" ? "Bot token of your Slack app" : "Key, sent as a bearer token"}${c.kind === "slack" ? "" : ", if it needs one"}<input class="field" name="secret" type="password" autocomplete="off" required=${c.kind === "slack" && c.isNew} value=${f.secret} placeholder=${c.secret ? "The one you gave stays" : c.kind === "slack" ? "xoxb-" : ""} onInput=${input("secret")}/>
      ${c.kind === "slack" && html`<span class="help">The app needs the right chat:write, and it has to be in the channel.</span>`}</label>
    ${c.kind === "mcp" && html`<div class="stack"><div class="row"><button type="button" class="btn" disabled=${busy || !f.url || !f.name} onClick=${look}>Show its tools</button><span class="small dim">${plural(Object.keys(on).length, "tool")} chosen</span></div>
      ${tools && html`<ul class="au-tools">${tools.map(t => html`<li><label class="row"><input type="checkbox" name="tool" value=${t.name} checked=${t.name in on} onChange=${e => pick(t.name, e.target.checked)}/><b>${t.name}</b></label><span class="small dim">${t.about}</span>
        ${t.name in on && html`<label class="row small"><input type="checkbox" checked=${on[t.name]} onChange=${e => setOn({ ...on, [t.name]: e.target.checked })}/> Calling it twice does no harm, so try again without asking me</label>`}</li>`)}</ul>`}</div>`}
    <div class="row"><button class="btn primary" disabled=${busy || (c.kind === "mcp" && !Object.keys(on).length)}>${c.isNew ? "Connect" : "Save"}</button><button type="button" class="btn quiet" onClick=${onClose}>Cancel</button></div></form><//>`
}

export function AutomationsView({ id, query }) {
  if (id === "new" && !mayManage()) return html`<div class="autos"><${PageHead} title="New rule" back=${BACK}/><${Empty} title="You may read rules, not write them">Ask an admin for a role that may manage automations.<//></div>`
  return id === "new" ? html`<${NewView}/>` : id ? html`<${RuleView} key=${id} id=${id} query=${query}/>` : html`<${ListView} query=${query}/>`
}
