// Reasoner: ask what follows from the ontology, the added statements and the graph, and read the proof. Four tabs:
// a question, the statements people added, the SHACL check, and the import of an OWL document. Every change is shown
// with its consequences before it is written.
import { html, useState, useEffect, useRef, api, act, reviewer, useData, useOutside, Loading, Modal, toast, href, go, plural, when, timeView, Empty, Skeleton, factHref } from "./ui.js"
import { PageHead } from "./parts.js"
import { service } from "./service.js"

const instant = v => v && (v.length === 10 ? `${v}T00:00:00Z` : v)

// The reasoner is called over its protobuf contract, as JSON. Questions carry the point in time the workbench looks at.
const ask = service("argus.reasoner.v1.ReasonerService")
async function call(method, body = {}, { write } = {}) {
  const t = timeView.get()
  if (timeView.active()) {
    if (write) throw new Error("You are looking at another point in time. Go back to now (the clock in the top bar) to make changes.")
    body = { ...body, at: { valid_at: instant(t.valid_at), known_at: instant(t.tx_at) } }
  }
  return ask(method, body)
}
const author = () => ({ kind: "AUTHOR_KIND_HUMAN", id: reviewer() })

// ---- a question: subject, relation, object ------------------------------------------------------------------------
const FIXED = [["is_a", "is a"], ["part_of", "is part of"]]
const named = id => ({ named: id })

function statementOf(q, kind) {
  if (q.r === "same") return { equivalent_classes: { items: [named(q.s), named(q.o)] } }
  if (q.r === "apart") return { disjoint_classes: { items: [named(q.s), named(q.o)] } }
  if (q.r !== "is_a") return { part_of: { part: q.s, whole: q.o, relation: q.r === "part_of" ? "" : q.r } }
  return kind === "TERM_KIND_INDIVIDUAL" ? { class_assertion: { individual: q.s, class: named(q.o) } }
    : { sub_class_of: { sub: named(q.s), sup: named(q.o) } }
}

// Type a class, an entity or a name of your own.
function NameInput({ label, value, shown, graph, entities = true, onPick, onEnter }) {
  const [text, setText] = useState(shown || value || ""), [rows, setRows] = useState(null), [cur, setCur] = useState(-1)
  const ref = useRef(), seq = useRef(0)
  useOutside(ref, !!rows, () => setRows(null))
  useEffect(() => setText(shown || value || ""), [value, shown])
  const type = async v => {
    setText(v)
    setCur(-1)
    onPick(v.trim(), "")
    const n = ++seq.current, key = v.trim().toLowerCase()
    if (!key) return setRows(null)
    const own = graph.classes.filter(c => c.status === "accepted" && [c.label, ...c.aliases].some(a => a.toLowerCase().includes(key))).slice(0, 7)
      .map(c => ({ id: c.id, name: c.label, hint: "class" }))
    setRows(own)
    if (!entities) return
    const r = await api("/ui/entities", { params: { q: v, limit: 6 } }).catch(() => ({ items: [] }))
    if (n === seq.current) setRows([...own, ...r.items.filter(e => e.status === "active").map(e => ({ id: e.id, name: e.name, hint: e.class }))])
  }
  const pick = r => {
    seq.current++
    setRows(null)
    setText(r.name)
    onPick(r.id, r.name)
  }
  const keys = e => {
    if (e.key === "Escape") return setRows(null)
    if (e.key === "Enter") {
      e.preventDefault()
      if (rows?.[cur]) pick(rows[cur])
      else {
        seq.current++
        setRows(null)
        onEnter?.()
      }
    }
    const step = { ArrowDown: 1, ArrowUp: -1 }[e.key]
    if (step && rows && rows.length) {
      e.preventDefault()
      setCur(c => Math.max(0, Math.min(rows.length - 1, c + step)))
    }
  }
  return html`<span class="picker rs-name" ref=${ref}><input class="field" aria-label=${label} placeholder=${label} value=${text} autocomplete="off"
      onInput=${e => type(e.target.value)} onKeyDown=${keys}/>
    ${rows && rows.length > 0 && html`<div class="results">${rows.map((r, i) => html`<a href="#" key=${r.id} aria-selected=${i === cur} onClick=${e => {
      e.preventDefault()
      pick(r)
    }}>
      <b>${r.name}</b><span class="hint">${r.hint}</span></a>`)}</div>`}</span>`
}

function Builder({ q, setQ, graph, onSubmit, submit, extra = [], busy }) {
  const relations = graph.properties.filter(p => p.kind === "object" && p.status === "accepted")
  const ready = q.s && q.o
  const send = () => ready && !busy && onSubmit()
  return html`<form class="rs-builder" onSubmit=${e => {
    e.preventDefault()
    send()
  }}>
    <${NameInput} label="A class or an entity" value=${q.s} shown=${q.sl} graph=${graph} onPick=${(s, sl) => setQ({ ...q, s, sl })} onEnter=${send}/>
    <select class="field" aria-label="Relation" value=${q.r} onChange=${e => setQ({ ...q, r: e.target.value })}>
      ${[...FIXED, ...extra].map(([v, l]) => html`<option value=${v}>${l}</option>`)}
      ${relations.length > 0 && html`<optgroup label="Relations of the ontology">${relations.map(p => html`<option value=${p.id}>${p.label} (${p.domain_label || "anything"})</option>`)}</optgroup>`}</select>
    <${NameInput} label=${q.r === "is_a" ? "A class" : "Another class or entity"} value=${q.o} shown=${q.ol} graph=${graph} entities=${q.r !== "is_a"} onPick=${(o, ol) => setQ({ ...q, o, ol })} onEnter=${send}/>
    <button class="btn primary" disabled=${!ready || busy}>${submit}</button></form>`
}

// ---- proofs -------------------------------------------------------------------------------------------------------
// Where a statement was read: the ontology, the graph, an addition, or always there.
function Origin({ id }) {
  const [kind, rest] = id.includes(":") ? [id.slice(0, id.indexOf(":")), id.slice(id.indexOf(":") + 1)] : ["", id]
  if (kind === "registry") return html`<a class="tag class" href=${href("ontology", rest.split("/")[0])}>ontology</a>`
  if (kind === "entity") return html`<a class="tag class" href=${href("entities", rest)}>graph</a>`
  if (kind === "fact") return html`<a class="tag class" href=${factHref(rest)}>fact</a>`
  if (kind === "builtin") return html`<span class="tag" title="Part-whole relations work this way in every namespace">always so</span>`
  return html`<a class="tag open" href=${href("reasoner", "statements")}>added</a>`
}

function Proof({ p, depth = 0 }) {
  const under = p.premises || [], [open, setOpen] = useState(depth < 4)
  return html`<li class=${under.length ? "" : "leaf"}>
    <div class="rs-step">${under.length ? html`<button class="rs-fold" aria-expanded=${open} aria-label=${open ? "Hide the steps below" : "Show the steps below"} onClick=${() => setOpen(!open)}>${open ? "−" : "+"}</button>` : null}
      <b>${p.conclusion}</b>${(p.statement_ids || []).map(id => html`<${Origin} id=${id}/>`)}${p.reason && under.length ? html`<small>${p.reason}</small>` : null}</div>
    ${open && under.length > 0 && html`<ol>${under.map((x, i) => html`<${Proof} p=${x} depth=${depth + 1} key=${i}/>`)}</ol>`}</li>`
}
const ProofTree = ({ proof }) => html`<ol class="rs-proof">${html`<${Proof} p=${proof}/>`}</ol>`
const Rests = ({ list }) => html`<ul class="rs-rests">${list.map(s => html`<li key=${s.id}><span>${s.text}</span><${Origin} id=${s.id}/></li>`)}</ul>`

const VERDICT = { TRUTH_YES: ["yes", "Yes"], TRUTH_NO: ["no", "No"], TRUTH_UNKNOWN: ["unknown", "Not known"] }

// The answer without the verdict, which stands beside it.
const sentence = t => {
  const s = t.replace(/^(Yes: |No\. |Not known: )/, "")
  return s[0].toUpperCase() + s.slice(1)
}

// Everything the screen shows for one question.
async function answerTo(q) {
  const about = await call("Describe", { name: q.s }).catch(e => {
    if (e.code === "not_found") return null
    throw e
  })
  const kind = about ? about.kind : "TERM_KIND_CLASS", statement = statementOf(q, kind)
  const answer = q.r === "is_a" ? await call("IsA", { sub: q.s, sup: q.o })
    : q.r === "part_of" ? await call("IsPartOf", { part: q.s, whole: q.o }) : await call("Ask", { statement })
  const whyNot = answer.truth === "TRUTH_UNKNOWN" ? await call("WhyNot", { statement }) : null
  return { about, statement, answer, whyNot }
}

function Reasons({ statement }) {
  const [state, set] = useState(null)
  useEffect(() => set(null), [JSON.stringify(statement)])
  const load = () => {
    set({ busy: true })
    call("Explain", { statement }).then(set, e => {
      set(null)
      toast(e.message, true)
    })
  }
  if (!state || state.busy) return html`<button class="btn sm" disabled=${!!state} onClick=${load}>${state ? "Looking" : "Find every reason"}</button>`
  const rs = state.reasons || []
  return html`<div class="rs-sec"><h3>${rs.length ? `${plural(rs.length, "independent reason")}${state.complete ? "" : ", and there may be more"}` : "No smaller set of reasons was found"}</h3>
    ${rs.length > 0 && html`<p class="help">Take away one statement of a reason and that reason no longer holds.</p>`}
    <ol class="rs-reasons">${rs.map((r, i) => html`<li key=${i}><${Rests} list=${r.statements}/></li>`)}</ol></div>`
}

function Answer({ data, onAdd }) {
  const { answer: a, whyNot, statement } = data, [cls, word] = VERDICT[a.truth] || VERDICT.TRUTH_UNKNOWN
  const repairs = whyNot ? whyNot.repairs || [] : []
  return html`<section class="panel rs-answer is-${cls}" aria-live="polite">
    <div class="rs-verdict"><b>${word}</b><p>${sentence(a.text)}</p></div>
    ${a.contradictory && html`<p class="rs-warn">The statements contradict each other somewhere, so read this with care. The Statements tab lists the contradictions.</p>`}
    ${a.reading === "whole_has" && html`<p class="help">It holds seen from the whole: each whole has such a part, though not each part need be in one.</p>`}
    ${a.proof && html`<div class="rs-sec"><h3>${cls === "no" ? "What rules it out" : "Proof"}</h3><${ProofTree} proof=${a.proof}/></div>`}
    ${cls === "yes" && a.reading !== "whole_has" && html`<${Reasons} statement=${statement}/>`}
    ${whyNot && html`<div class="rs-sec"><h3>What would make it so</h3>
      ${repairs.length ? html`<p class="help">Any one of these is enough. None of them brings a contradiction.</p>
        <ul class="rs-repairs">${repairs.map((r, i) => html`<li key=${i}><span>${r.add.text}</span>
          <small>${r.side_effects ? `brings ${plural(r.side_effects, "other conclusion")}` : "nothing else follows"}</small>
          <button class="btn sm" disabled=${timeView.active()} onClick=${() => onAdd(r.add)}>Add</button></li>`)}</ul>`
        : html`<p class="help">No single statement would do. Something has to be said about the names first.</p>`}</div>`}
  </section>`
}

function About({ about, onAsk }) {
  const [more, setMore] = useState(false)
  useEffect(() => setMore(false), [about?.name])
  if (!about) return html`<aside class="panel rs-about"><p class="help">Nothing is known about this name yet.</p></aside>`
  const all = about.entailments || [], name = about.label || about.name
  return html`<aside class="panel rs-about" aria-label="What follows about ${name}"><h3>What follows about ${name}</h3>
    ${all.length ? html`<ul>${all.slice(0, more ? all.length : 14).map((e, i) => html`<li key=${i}><button class="plain" title="Show why" onClick=${() => onAsk(e)}>${e.text}</button></li>`)}</ul>
      ${all.length > 14 && !more && html`<button class="btn sm" onClick=${() => setMore(true)}>Show all ${all.length}</button>`}`
      : html`<p class="help">Nothing beyond the name itself.</p>`}</aside>`
}

function Question({ query, graph }) {
  const asked = { s: query.s || "", sl: query.sl || "", r: query.r || "is_a", o: query.o || "", ol: query.ol || "" }
  const key = JSON.stringify(asked), [q, setQ] = useState(asked), [adding, setAdding] = useState(null)
  useEffect(() => setQ(asked), [key])
  const ready = asked.s && asked.o
  const state = useData(() => ready ? answerTo(asked) : Promise.resolve(null), [key])
  const label = id => (graph.classes.find(c => c.id === id) || {}).label || ""
  const ask = e => {
    const r = ["is_a", "instance_of"].includes(e.relation) ? "is_a" : e.relation
    const text = label(e.object) || (e.text.match(/ (?:an?|some) (.+)$/) || [])[1] || ""
    go("reasoner", null, { ...asked, r, o: e.object, ol: text })
  }
  const show = () => key === JSON.stringify(q) ? state.reload() : go("reasoner", null, q)
  return html`<div>
    <div class="panel rs-ask"><${Builder} q=${q} setQ=${setQ} graph=${graph} submit="Ask" busy=${state.loading && ready} onSubmit=${show}/>
      ${!ready && html`<p class="help">Is every account an organization? Is this plan part of that product? The answer comes from rules, with its proof. No model is asked.</p>`}</div>
    ${ready && (state.error ? html`<${Empty} title="That cannot be answered as asked" bad>${state.error.message}<//>`
      : state.data ? html`<div class="rs-two ${state.loading ? "busy" : ""}"><${Answer} data=${state.data} onAdd=${setAdding}/><${About} about=${state.data.about} onAsk=${ask}/></div>`
      : html`<${Skeleton}>Working it out<//>`)}
    ${adding && html`<${Preview} statement=${adding} onClose=${() => setAdding(null)}/>`}
  </div>`
}

// ---- changes ------------------------------------------------------------------------------------------------------
const Conclusions = ({ title, list, cls = "" }) => list?.length ? html`<div class="rs-sec"><h3>${title}</h3>
  <ul class="rs-gained ${cls}">${list.slice(0, 12).map((e, i) => html`<li key=${i}>${e.text}</li>`)}</ul>${list.length > 12 && html`<p class="help">and ${list.length - 12} more</p>`}</div>` : null
const Contradictions = ({ list }) => list?.length ? html`<div class="rs-sec rs-bad"><h3>${plural(list.length, "contradiction")}</h3>
  ${list.slice(0, 20).map((c, i) => html`<details key=${i}><summary>${c.text}</summary>${c.proof && html`<${ProofTree} proof=${c.proof}/>`}</details>`)}</div>` : null

// Rules that do not go together. They stop nothing.
const Warnings = ({ list }) => list?.length ? html`<div class="rs-sec rs-warnings"><h3>${plural(list.length, "warning")}</h3>
  ${list.slice(0, 20).map((w, i) => html`<details key=${i}><summary>${w.text}</summary><ul>${(w.because || []).map(s => html`<li>${s.text}</li>`)}</ul></details>`)}</div>` : null

// What a change would do, before it is written: adding a statement, or taking some away.
function Preview({ statement, retract, onClose, onDone }) {
  const [state, set] = useState(null), [err, setErr] = useState(""), [busy, setBusy] = useState(false)
  const method = retract ? "Retract" : "Assert", body = retract ? { ids: [retract.id], author: author() } : { statements: [statement], author: author() }
  useEffect(() => { call(method, { ...body, dry_run: true }, { write: true }).then(set, e => setErr(e.message)) }, [])
  const bad = state && !retract && (state.contradictions || []).length > 0
  const write = async () => {
    setBusy(true)
    const r = await act(() => call(method, { ...body, ...(bad ? { policy: "POLICY_ACCEPT_ALL" } : {}) }, { write: true }), retract ? "Taken back" : "Added")
    setBusy(false)
    if (r) {
      onClose()
      onDone?.()
    }
  }
  const text = retract ? retract.text : state?.statements ? state.statements[0].text : ""
  return html`<${Modal} title=${retract ? "Take this statement back?" : "Add this statement?"} onClose=${onClose}>
    ${err ? html`<p class="rs-warn">${err}</p>` : !state ? html`<p class="help">Working out what it changes</p>` : html`<div class="rs-preview">
      <p class="rs-said">${text}</p>
      ${(state.new_terms || []).length > 0 && html`<p class="help">New ${state.new_terms.length === 1 ? "name" : "names"}: <b>${state.new_terms.join(", ")}</b>. Check the spelling: nothing else is called that yet.</p>`}
      <${Contradictions} list=${state.contradictions}/><${Warnings} list=${state.warnings}/>
      <${Conclusions} title="Follows from now on" list=${state.gained}/><${Conclusions} title="No longer follows" list=${state.lost} cls="lost"/>
      ${!(state.gained || []).length && !(state.lost || []).length && !bad && html`<p class="help">Nothing else changes.</p>`}</div>`}
    <div class="row mt3"><button class="btn primary" disabled=${!state || busy} onClick=${write}>${retract ? "Take it back" : bad ? "Add it anyway" : "Add"}</button>
      <button class="btn" onClick=${onClose}>Cancel</button></div><//>`
}

const PAGE = 100
function Statements({ graph }) {
  const [q, setQ] = useState({ s: "", r: "part_of", o: "" }), [adding, setAdding] = useState(null), [gone, setGone] = useState(null), [token, setToken] = useState([""])
  const last = token[token.length - 1]
  const state = useData(() => Promise.all([call("ListStatements", { page: { size: PAGE, token: last } }), call("Consistency")]), [last])
  const add = () => call("Describe", { name: q.s }).catch(() => null).then(a => setAdding(statementOf(q, a?.kind)))
  return html`<div>
    <div class="panel rs-ask"><${Builder} q=${q} setQ=${setQ} graph=${graph} submit="Add" busy=${timeView.active()} onSubmit=${add}
      extra=${[["same", "means the same as"], ["apart", "has nothing in common with"]]}/>
      <p class="help">Names do not have to be in the ontology. A statement can be taken back, and what was known before stays readable.</p></div>
    <${Loading} state=${state}>${([l, c]) => html`<div>
      ${(c.contradictions || []).length > 0 && html`<div class="panel rs-pad"><${Contradictions} list=${c.contradictions}/></div>`}
      ${(c.warnings || []).length > 0 && html`<div class="panel rs-pad mb2"><${Warnings} list=${c.warnings}/></div>`}
      ${(l.statements || []).length === 0 ? html`<${Empty} title="No statements yet">Add what the ontology has no place for: what is part of what, a second parent, two names for one thing.<//>`
      : html`<div class="panel"><table class="list"><thead><tr><th>Statement</th><th>Added by</th><th>When</th><th></th></tr></thead><tbody>
        ${l.statements.map(s => {
          const by = s.provenance?.author?.id
          return html`<tr key=${s.id}><td>${s.text}</td><td class="dim">${by || ""}</td><td class="dim num">${when(s.recorded_at)}</td>
            <td class="r"><button class="btn sm danger" disabled=${timeView.active()} onClick=${() => setGone(s)}>Take back</button></td></tr>`
        })}</tbody></table>
        ${(token.length > 1 || l.page?.nextToken) && html`<div class="pager"><button class="btn sm" disabled=${token.length < 2} onClick=${() => setToken(token.slice(0, -1))}>Previous</button>
          <button class="btn sm" disabled=${!l.page?.nextToken} onClick=${() => setToken([...token, l.page.nextToken])}>Next</button></div>`}</div>`}</div>`}<//>
    ${adding && html`<${Preview} statement=${adding} onClose=${() => setAdding(null)} onDone=${() => setQ({ ...q, s: "", sl: "", o: "", ol: "" })}/>`}
    ${gone && html`<${Preview} retract=${gone} onClose=${() => setGone(null)}/>`}</div>`
}

// ---- check --------------------------------------------------------------------------------------------------------
const slug = s => s.trim().replace(/\s+/g, "_")
function Check({ graph }) {
  const cls = graph.classes.find(c => c.status === "accepted" && c.instances > 0 && graph.properties.some(p => p.domain === c.id))
  const prop = cls && graph.properties.find(p => p.domain === cls.id)
  const example = cls ? `# Every ${cls.label} needs: ${prop.label}\n[] a sh:NodeShape ;\n  sh:targetClass ont:${slug(cls.label)} ;\n  sh:property [ sh:path ont:${prop.id} ; sh:minCount 1 ] .` : ""
  const [shapes, setShapes] = useState(""), [stated, setStated] = useState(false), [run, setRun] = useState({ n: 0, shapes: "", stated: false })
  const state = useData(() => call("Validate", { shapes: run.shapes, stated_only: run.stated, limit: 200 }), [run])
  const d = state.data
  return html`<div>
    <div class="panel rs-ask"><p>The graph, with everything that follows from it, is checked against the ontology's own rules. Add shapes of your own to check more.</p>
      <textarea class="field rs-code" aria-label="Your SHACL shapes in Turtle" spellcheck="false" rows=${shapes ? 8 : 3} placeholder="SHACL shapes in Turtle (optional)" value=${shapes} onInput=${e => setShapes(e.target.value)}></textarea>
      <div class="row"><button class="btn primary" disabled=${state.loading} onClick=${() => setRun({ n: run.n + 1, shapes, stated })}>${state.loading ? "Checking" : "Check"}</button>
        ${example && !shapes && html`<button class="btn" onClick=${() => setShapes(example)}>Use an example</button>`}
        <label class="row"><input type="checkbox" checked=${stated} onChange=${e => setStated(e.target.checked)}/> Only what was stated, without reasoning</label></div></div>
    ${state.error ? html`<${Empty} title="The check could not run" bad>${state.error.message}<//>` : d && html`<div class=${state.loading ? "busy" : ""}>
      <div class="rs-verdict small is-${d.conforms ? "yes" : "no"}"><b>${d.conforms ? "All good" : plural(d.total, "problem")}</b>
        <p>${plural(d.shapes || 0, "shape")}, checked ${plural(d.checked || 0, "time")}${d.inferred ? `, with ${plural(d.inferred, "inferred fact")}` : ""}.</p></div>
      ${!d.conforms && html`<div class="panel"><table class="list"><thead><tr><th>Entity</th><th>What is wrong</th><th></th></tr></thead><tbody>
        ${d.results.map((r, i) => html`<tr key=${i}><td><a class="link" href=${href("entities", r.focus)}>${r.focus_label || r.focus}</a></td><td>${r.text}</td>
          <td class="r">${r.after_reasoning && html`<span class="tag spot" title="The stated data alone does not show this">after reasoning</span>`} ${r.severity !== "violation" && html`<span class="tag">${r.severity}</span>`}</td></tr>`)}</tbody></table>
        ${d.total > d.results.length && html`<p class="help rs-pad">The first ${d.results.length} of ${d.total}.</p>`}</div>`}</div>`}
  </div>`
}

// ---- import -------------------------------------------------------------------------------------------------------
const OUTCOME = { IMPORT_OUTCOME_ADDED: "added to the ontology", IMPORT_OUTCOME_MATCHED: "already there", IMPORT_OUTCOME_TERM_ONLY: "known to the reasoner" }
const KIND = { TERM_KIND_CLASS: "class", TERM_KIND_OBJECT_PROPERTY: "relation", TERM_KIND_DATA_PROPERTY: "data property", TERM_KIND_INDIVIDUAL: "individual" }

const Listed = ({ title, count, list, children, open }) => count ? html`<details class="panel rs-listed" open=${open}><summary><b>${title}</b><span class="num">${count.toLocaleString()}</span></summary>
  ${children}${count > list.length && html`<p class="help rs-pad">The first ${list.length} of ${count.toLocaleString()}.</p>`}</details>` : null

function Import() {
  const [doc, setDoc] = useState(null), [plan, setPlan] = useState(null), [busy, setBusy] = useState(false), [err, setErr] = useState("")
  const [paste, setPaste] = useState("")
  const send = (d, dry_run, anyway) => call("Import", { document: d.text, source: d.name, author: author(), dry_run, ...(anyway ? { policy: "POLICY_ACCEPT_ALL" } : {}) }, { write: true })
  const look = async d => {
    setDoc(d)
    setPlan(null)
    setErr("")
    setBusy(true)
    try { setPlan(await send(d, true)) } catch (e) { setErr(e.message) }
    setBusy(false)
  }
  const file = async e => {
    const f = e.target.files[0]
    e.target.value = ""
    if (f) look({ name: f.name, text: await f.text() })
  }
  const bad = plan && (plan.contradictions || []).length > 0
  const write = async () => {
    setBusy(true)
    const r = await act(() => send(doc, false, bad), `Imported ${doc.name}`)
    setBusy(false)
    if (r) setPlan(r)
  }
  const p = plan || {}, nothing = plan && !p.committed && !p.added_count && !p.statement_count
  return html`<div>
    <div class="panel rs-ask"><p>Bring in an ontology written in OWL, as Turtle or RDF/XML. You see what becomes of it before anything is written.</p>
      <div class="row"><label class="btn primary rs-file">Choose a file<input type="file" aria-label="Choose a file" accept=".ttl,.owl,.rdf,.xml,.n3,.nt" onChange=${file}/></label><span class="dim">or paste it</span></div>
      <textarea class="field rs-code" aria-label="An OWL document" spellcheck="false" rows=${paste ? 8 : 2} value=${paste} onInput=${e => setPaste(e.target.value)}></textarea>
      ${paste.trim() && html`<div><button class="btn" disabled=${busy} onClick=${() => look({ name: "pasted text", text: paste })}>Look at it</button></div>`}</div>
    ${err && html`<${Empty} title=${`${doc ? doc.name : "The document"} cannot be imported`} bad>${err}<//>`}
    ${busy && !plan && html`<${Skeleton}>Reading ${doc.name}<//>`}
    ${plan && html`<div class="rs-plan">
      <div class="rs-verdict small is-${bad && !p.committed ? "no" : "yes"}"><b>${p.committed ? "Imported" : bad ? "It contradicts itself, or what is here" : nothing ? "Everything in it is already here" : "Ready to import"}</b>
        <p>${doc.name}: ${plural(p.term_count || 0, "term")}, ${p.added_count || 0} ${p.committed ? "added" : "to add"} to the ontology, ${plural(p.statement_count || 0, "statement")}, ${p.skipped_count || 0} left out${p.annotations ? `, ${plural(p.annotations, "annotation")} not read` : ""}.</p>
        ${!p.committed && !nothing && html`<button class="btn ${bad ? "danger" : "primary"}" disabled=${busy} onClick=${write}>${busy ? "Importing" : bad ? "Import it anyway" : "Import"}</button>`}</div>
      <${Contradictions} list=${p.contradictions}/><${Warnings} list=${p.warnings}/>
      <${Listed} title="Left out" count=${p.skipped_count} list=${p.skipped || []} open=${true}><table class="list"><tbody>${(p.skipped || []).map((x, i) => html`<tr key=${i}><td>${x.text}</td><td class="dim">${x.reason}</td></tr>`)}</tbody></table><//>
      <${Listed} title="Terms" count=${p.term_count} list=${p.terms || []}><table class="list"><tbody>${(p.terms || []).map(x => html`<tr key=${x.iri + x.kind}><td><b>${x.label}</b></td><td class="dim">${KIND[x.kind]}</td><td class="dim">${OUTCOME[x.outcome]}</td><td class="faint small rs-iri">${x.iri}</td></tr>`)}</tbody></table><//>
      <${Listed} title="Statements" count=${p.statement_count} list=${p.statements || []}><table class="list"><tbody>${(p.statements || []).map((x, i) => html`<tr key=${i}><td>${x.text}</td></tr>`)}</tbody></table><//>
    </div>`}</div>`
}

const TABS = [["", "Question"], ["statements", "Statements"], ["check", "Check"], ["import", "Import"]]
export function ReasonerView({ id, query, graph }) {
  const tab = TABS.some(t => t[0] === id) ? id : ""
  return html`<div class="rs">
    <${PageHead} title="Reasoner" lede="What follows from your ontology, the statements you add and the graph, and why.">
      <nav class="seg" aria-label="Reasoner">${TABS.map(([v, l]) => html`<button aria-pressed=${tab === v} onClick=${() => go("reasoner", v)}>${l}</button>`)}</nav><//>
    ${tab === "statements" ? html`<${Statements} graph=${graph}/>` : tab === "check" ? html`<${Check} graph=${graph}/>` : tab === "import" ? html`<${Import}/>`
      : html`<${Question} query=${query} graph=${graph}/>`}</div>`
}
