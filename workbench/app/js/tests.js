// Answer tests: datasets of questions with what a right answer looks like. Run one against a namespace, see which
// answers are right, and compare two runs before and after a change. Datasets belong to the workspace, not to one
// namespace, but for that of a sample.
import { inWords, cost, html, Choice, useState, useEffect, act, reviewer, useData, af, Loading, Modal, toast, href, go, plural, when, Empty, can, askCall, spaceCall, service, ModelPick } from "./ui.js"
import { PageHead, askFirst, askText } from "./parts.js"
import { currentNamespace } from "./namespace.js"

const call = service("argus.answertests.v1.AnswerTestsService")
const mayWrite = () => can("curate")
const author = () => ({ kind: "AUTHOR_KIND_HUMAN", id: reviewer() })
const VERDICT = { VERDICT_RIGHT: ["right", "Right"], VERDICT_PARTLY: ["partly", "Partly right"], VERDICT_WRONG: ["wrong", "Wrong"], VERDICT_NOT_GRADED: ["open", "Not graded"] }
const COUNTS = [["VERDICT_RIGHT", "right"], ["VERDICT_PARTLY", "partly"], ["VERDICT_WRONG", "wrong"], ["VERDICT_NOT_GRADED", "not_graded"]]
const CHECK = { answer: "Expected answer", statement: "Must hold", fact: "Must cite", source: "Comes from", unknown: "Should not know", sparql: "Rows of the query" }
const lines = v => v.split("\n").map(x => x.trim()).filter(Boolean)
const running = r => r && r.state === "RUN_STATE_RUNNING"

const Verdict = ({ v }) => html`<span class="vd ${(VERDICT[v] || VERDICT.VERDICT_NOT_GRADED)[0]}">${(VERDICT[v] || VERDICT.VERDICT_NOT_GRADED)[1]}</span>`

// How a run went, as one bar with its numbers in words beside it.
function Score({ run }) {
  const t = run.totals || {}, all = t.questions || 1
  const parts = COUNTS.filter(([, k]) => t[k])
  return html`<div class="tally"><div class="tally-bar" aria-hidden="true">${parts.map(([v, k]) => html`<i class=${VERDICT[v][0]} style=${`width:${100 * t[k] / all}%`}></i>`)}</div>
    <span class="small">${parts.length ? parts.map(([v, k]) => `${t[k]} ${VERDICT[v][1].toLowerCase()}`).join(", ") : "No answers yet"}${running(run) ? `, ${all - (t.done || 0)} to go` : ""}</span></div>`
}

// ---- writing a question ---------------------------------------------------------------------------------------------
const BLANK = { text: "", answer: "", source: "", statements: "", facts: "", unknown: false, query: "", rows: "", as_of: "", tags: "", about: "" }
const factLine = f => [f.subject, f.property, f.value].map(x => x || "").join(" | ")

function toForm(q) {
  const c = q.checks || {}
  return { ...BLANK, id: q.id, text: q.text, answer: c.answer || "", source: c.source || "", statements: (c.statements || []).join("\n"), facts: (c.facts || []).map(factLine).join("\n"), unknown: !!c.unknown,
    query: c.sparql?.query || "", rows: (c.sparql?.rows || []).join("\n"), as_of: q.as_of || "", tags: (q.tags || []).join(", "), about: q.about || "" }
}

function fromForm(f) {
  const facts = lines(f.facts).map(l => {
    const p = l.split("|")
    if (p.length !== 3) throw new Error(`Write a fact as subject | property | value, not “${l}”`)
    return { subject: p[0].trim(), property: p[1].trim(), value: p[2].trim() }
  })
  return { id: f.id, text: f.text, as_of: f.as_of, about: f.about, tags: f.tags.split(",").map(x => x.trim()).filter(Boolean),
    checks: { answer: f.unknown ? "" : f.answer, source: f.unknown ? "" : f.source.trim(), statements: f.unknown ? [] : lines(f.statements), facts: f.unknown ? [] : facts, unknown: f.unknown,
      ...(f.query.trim() ? { sparql: { query: f.query, rows: lines(f.rows) } } : {}) } }
}

function QuestionFields({ f, set, here }) {
  const on = k => e => set({ ...f, [k]: e.target.type === "checkbox" ? e.target.checked : e.target.value })
  const space = f.about || here
  return html`<label>Question<input class="field" name="text" ref=${af} maxlength="600" required value=${f.text} placeholder="Which plan is Acme Corp on?" onInput=${on("text")}/></label>
    <label class="tick"><input type="checkbox" name="unknown" checked=${f.unknown} onChange=${on("unknown")}/> argus should say that it does not know</label>
    ${!f.unknown && html`<label>Expected answer, in your own words<textarea class="field" name="answer" rows="2" value=${f.answer} placeholder="Acme Corp is on the Summit plan." onInput=${on("answer")}></textarea><span class="help">A model reads the answer and says if it means the same.</span></label>
    <label>Facts the answer must cite, one per line<textarea class="field mono" name="facts" rows="2" value=${f.facts} placeholder="Acme Corp | subscribes to | Summit" onInput=${on("facts")}></textarea><span class="help">Checked without a model, so it is free. Leave the subject or property empty to accept any.</span></label>`}
    ${!f.unknown && html`<label>Words of the passage that it comes from<input class="field" name="source" maxlength="600" value=${f.source} placeholder="upgraded to the Summit plan" onInput=${on("source")}/><span class="help">With it you can <a class="link" href=${href("compare")}>compare presets</a> without a model. Left empty, the first fact counts.</span></label>`}
    <details open=${!!(f.statements || f.query || f.as_of || f.tags)}><summary>More</summary><div class="stack">
      ${!f.unknown && html`<label>What must hold for the answer, one per line<textarea class="field" name="statements" rows="2" value=${f.statements} placeholder="It names the date of the change." onInput=${on("statements")}></textarea></label>`}
      <label>SPARQL query over the graph<textarea class="field mono" name="query" rows="3" value=${f.query} onInput=${on("query")}></textarea></label>
      ${f.query.trim() && html`<label>Rows it must give, one per line, values joined by |<textarea class="field mono" name="rows" rows="2" value=${f.rows} onInput=${on("rows")}></textarea></label>`}
      <div class="cols"><label>Ask as of this day<input class="field" type="date" name="as_of" value=${f.as_of} onInput=${on("as_of")}/></label>
        <label>Tags, with commas<input class="field" name="tags" value=${f.tags} onInput=${on("tags")}/></label></div></div></details>
    <label class="tick"><input type="checkbox" name="about" checked=${!!f.about} onChange=${e => set({ ...f, about: e.target.checked ? here : "" })}/> Show it only to people who may ask in ${space}</label>`
}

function QuestionDialog({ dataset, q, onClose }) {
  const [f, set] = useState(q ? toForm(q) : BLANK)
  const save = async e => {
    e.preventDefault()
    if (await act(async () => call("PutQuestions", { dataset_id: dataset.id, questions: [fromForm(f)], author: author() }), "Question saved")) onClose()
  }
  return html`<${Modal} title=${q ? "Change question" : "Add a question"} onClose=${onClose}><form class="editor tform" onSubmit=${save}>
    <${QuestionFields} f=${f} set=${set} here=${currentNamespace()}/>
    <div class="row"><span class="grow"></span><button type="button" class="btn" onClick=${onClose}>Cancel</button><button class="btn primary">Save question</button></div></form><//>`
}

// Keep a question from another screen as a test. `right` says that its answer was good, so it is what to expect.
export function SaveAsTest({ question, answer = "", facts = [], unknown, right, as_of = "", onClose }) {
  const here = currentNamespace(), sets = useData(() => call("ListDatasets"), [])
  const [f, set] = useState({ ...BLANK, text: question, answer: right && !unknown ? answer.replace(/\*\*|\s*\[\d+\]/g, "") : "", facts: right ? facts.map(factLine).join("\n") : "", unknown: !!unknown, as_of, about: here })
  const [to, setTo] = useState(null), [name, setName] = useState("")
  const list = sets.data?.datasets || [], target = to ?? list[0]?.id ?? ""
  const save = async e => {
    e.preventDefault()
    const done = await act(async () => {
      const q = fromForm(f), id = target || (await call("PutDataset", { name: name || "My questions", author: author() })).id
      await call("PutQuestions", { dataset_id: id, questions: [q], author: author() })
      return id
    }, "Saved as a test. Run it on the Answer tests screen.")
    if (done) onClose()
  }
  return html`<${Modal} title="Save as test" onClose=${onClose}><form class="editor tform" onSubmit=${save}>
    ${!right && answer && html`<p class="small dim">argus answered: “${answer}”. Write what it should have said.</p>`}
    <div class="cols"><label>Dataset<select class="field" name="dataset" value=${target} onChange=${e => setTo(e.target.value)}>${list.map(d => html`<option value=${d.id}>${d.name}</option>`)}<option value="">A new one</option></select></label>
      ${!target && html`<label>Its name<input class="field" name="name" value=${name} placeholder="My questions" onInput=${e => setName(e.target.value)}/></label>`}</div>
    <${QuestionFields} f=${f} set=${set} here=${here}/>
    <div class="row"><span class="grow"></span><button type="button" class="btn" onClick=${onClose}>Cancel</button><button class="btn primary" disabled=${!sets.data}>Save as test</button></div></form><//>`
}

// ---- starting a run -------------------------------------------------------------------------------------------------
function RunDialog({ dataset, runs, onClose }) {
  const spaces = useData(() => spaceCall("List"), []), ask = useData(() => askCall("Suggest"), [])
  const model = ask.data?.writer?.available, past = runs.filter(r => r.state === "RUN_STATE_DONE")
  const [f, set] = useState({ namespace: currentNamespace(), use_model: false, grade: true, budget: "1", models: {}, baseline: past[0]?.id || "" })
  const start = async e => {
    e.preventDefault()
    const r = await act(() => call("StartRun", { dataset_id: dataset.id, namespace: f.namespace, use_model: !!model && f.use_model, grade: !!model && f.grade, budget_usd: +f.budget || 0, baseline_run_id: f.baseline, models: { steps: f.models }, author: author() }))
    if (r) {
      onClose()
      go("tests", dataset.id, { run: r.id })
    }
  }
  const pick = (step, label) => html`<${ModelPick} steps=${[step]} label=${label} value=${f.models[step]} onChange=${m => {
    const { [step]: _, ...models } = f.models
    set({ ...f, models: m ? { ...models, [step]: m } : models })
  }}/>`
  return html`<${Modal} title=${`Run ${dataset.name}`} onClose=${onClose}><form class="editor tform" onSubmit=${start}>
    <label>Namespace to test<select class="field" name="namespace" value=${f.namespace} onChange=${e => set({ ...f, namespace: e.target.value })}>${(spaces.data?.namespaces || [{ name: f.namespace }]).filter(n => !n.state || n.state === "ready").map(n => html`<option value=${n.name}>${n.title || n.name}</option>`)}</select></label>
    <label>Compare with<select class="field" name="baseline" value=${f.baseline} onChange=${e => set({ ...f, baseline: e.target.value })}><option value="">No earlier run</option>${past.map(r => html`<option value=${r.id}>${r.namespace}, ${when(r.started_at)}</option>`)}</select></label>
    ${model ? html`<label class="tick"><input type="checkbox" name="grade" checked=${f.grade} onChange=${e => set({ ...f, grade: e.target.checked })}/> Let a model grade the expected answers</label>${f.grade && pick("grade", "Model that grades")}
      <label class="tick"><input type="checkbox" name="use_model" checked=${f.use_model} onChange=${e => set({ ...f, use_model: e.target.checked })}/> Let a model word the answers of argus</label>${f.use_model && pick("answer", "Model that answers")}
      <label>Spend at most, in dollars<input class="field" type="number" name="budget" min="0.01" step="0.01" value=${f.budget} onInput=${e => set({ ...f, budget: e.target.value })}/></label>`
      : html`<p class="small dim">No model is set up, so this run is free. Expected facts, queries and “should not know” are checked. Expected answers stay not graded.</p>`}
    <div class="row"><span class="grow"></span><button type="button" class="btn" onClick=${onClose}>Cancel</button><button class="btn primary" disabled=${ask.loading && !ask.data}>Start the run</button></div></form><//>`
}

// ---- one result -----------------------------------------------------------------------------------------------------
function Checks({ r }) {
  return html`<ul class="checks">${(r.checks || []).map(c => html`<li><${Verdict} v=${c.verdict}/><div><span class="faint small">${CHECK[c.check] || c.check}${c.by_model ? ", graded by a model" : ""}</span>
    <div class="pre">${c.expected}</div>${c.reason && html`<div class="small dim">${c.reason[0].toUpperCase() + c.reason.slice(1)}</div>`}</div></li>`)}</ul>`
}

function Answered({ a }) {
  if (!a) return null
  if (a.erased) return html`<p class="small dim">The words of this answer were erased, because a source it quoted was deleted.</p>`
  return html`<div class="ansd"><span class="faint small">argus answered${a.writer === "model" ? ", worded by a model" : ""}</span><div class="pre">${(a.text || "Nothing").replace(/\*\*/g, "")}</div>
    ${a.writer_note && html`<p class="note small">${a.writer_note}</p>`}
    ${(a.citations || []).length > 0 && html`<details><summary>${plural(a.citations.length, "citation")}</summary><ol>${a.citations.map(c => html`<li>${c.text}${c.quote && html`<div class="quote sg-plain">“${c.quote}”</div>`}</li>`)}</ol></details>`}</div>`
}

function Correct({ r }) {
  const [note, setNote] = useState("")
  const put = (verdict, done) => act(() => call("CorrectVerdict", { result_id: r.id, verdict, note, author: author() }), done)
  if (r.correction) return html`<div class="row small dim"><span>${r.correction.by?.id || "Someone"} said ${VERDICT[r.correction.verdict][1].toLowerCase()} ${when(r.correction.at)}${r.correction.note ? `: “${r.correction.note}”` : ""}. It was graded ${VERDICT[r.graded][1].toLowerCase()}.</span>
    ${mayWrite() && html`<button class="btn sm" onClick=${() => put("VERDICT_UNSPECIFIED", "The graded verdict counts again")}>Take back</button>`}</div>`
  if (!mayWrite()) return null
  return html`<div class="row"><span class="small dim">Not what you think?</span>${COUNTS.slice(0, 3).filter(([v]) => v !== r.graded).map(([v]) => html`<button class="btn sm" onClick=${() => put(v, "Your verdict counts now")}>It is ${VERDICT[v][1].toLowerCase()}</button>`)}
    <input class="field grow" value=${note} placeholder="Why, if you like" aria-label="Why" onInput=${e => setNote(e.target.value)}/></div>`
}

function Row({ r, before }) {
  const [open, setOpen] = useState(false)
  return html`<li class="res" data-id=${r.question.id}><button class="res-head" aria-expanded=${open} onClick=${() => setOpen(!open)}>
      ${before && html`<${Verdict} v=${before.verdict}/><span class="arrow" aria-label="then">→</span>`}${r.done ? html`<${Verdict} v=${r.verdict}/>` : html`<span class="vd wait">Waiting</span>`}
      <span class="grow">${r.question.text}</span>${r.correction && html`<span class="tag">corrected</span>`}${r.tries > 1 && html`<span class="tag why">asked ${r.tries} times</span>`}</button>
    ${open && html`<div class="res-body">${r.error && html`<p class="err">${inWords(r.error)}</p>`}<${Checks} r=${r}/>
      ${before ? html`<div class="pair"><div><h4>Before</h4><${Answered} a=${before.answer}/></div><div><h4>After</h4><${Answered} a=${r.answer}/></div></div>` : html`<${Answered} a=${r.answer}/>`}
      ${r.done && html`<${Correct} r=${r}/>`}</div>`}</li>`
}

// Why questions of a run have no answer yet, or got none: each reason once. A run that is under way tries again.
function Trouble({ results, live }) {
  const said = new Map()
  results.filter(r => r.error && (r.done || live)).forEach(r => said.set(r.error, (said.get(r.error) || 0) + 1))
  return [...said].map(([why, n]) => html`<p class="notice err" role="status" key=${why}>${plural(n, "question")}: ${inWords(why)}.${results.some(r => r.error === why && !r.done) ? " It is tried again soon." : ""}</p>`)
}

const Hidden = ({ n }) => n ? html`<p class="small dim">${plural(n, "question")} not shown: ${n === 1 ? "it is" : "they are"} about a namespace you may not ask in.</p>` : null

// ---- one run --------------------------------------------------------------------------------------------------------
function RunView({ dataset, runs, id, only }) {
  const state = useData(async () => {
    const [run, res] = await Promise.all([call("GetRun", { id }), call("ListResults", { run_id: id })])
    return { run, ...res }
  }, [id])
  const live = running(state.data?.run)
  useEffect(() => {
    if (!live || state.loading) return
    const t = setTimeout(state.reload, 1500)
    return () => clearTimeout(t)
  }, [live, state.loading])
  const cancel = () => act(() => call("CancelRun", { id }), "Stopped. The questions already asked keep their results.")
  return html`<${Loading} state=${state}>${({ run, results = [], hidden }) => {
    const t = run.totals || {}, shown = results.filter(r => !only || (r.done && r.verdict === only)), others = runs.filter(r => r.id !== id && !running(r))
    return html`<div class="stack"><a class="link small" href=${href("tests", dataset.id, { tab: "runs" })}>All runs of ${dataset.name}</a>
      <section class="panel"><div class="body stack"><div class="row"><h2 class="grow">Run on ${run.namespace}</h2>
          ${live ? mayWrite() && html`<button class="btn" onClick=${cancel}>Stop</button>` : others.length > 0 && html`<select class="field" aria-label="Compare with" value="" onChange=${e => go("tests", dataset.id, { before: e.target.value, after: id })}><option value="">Compare with</option>${others.map(r => html`<option value=${r.id}>${r.namespace}, ${when(r.started_at)}</option>`)}</select>`}</div>
        <${Score} run=${run}/><${Trouble} results=${results} live=${live}/>
        <p class="small dim">Started ${when(run.started_at)} by ${run.by?.id || "someone"}. ${run.state === "RUN_STATE_CANCELLED" ? "Stopped early. " : ""}${t.by_model ? html`Graded by ${run.grader_model}.` : live ? "" : "No model graded it."} It cost ${cost(run.spend_usd)} of ${cost(run.budget_usd)}.${t.by_model ? ` People changed ${t.corrected || 0} of the ${plural(t.by_model, "verdict")} a model gave.` : ""}</p>
        ${run.baseline_run_id && !live && html`<p><a class="link" href=${href("tests", dataset.id, { before: run.baseline_run_id, after: id })}>See what changed since the run it is compared with</a></p>`}</div></section>
      <div class="toolbar"><${Choice} label="Results"><button aria-pressed=${!only} onClick=${() => go("tests", dataset.id, { run: id })}>All<span class="n">${results.length}</span></button>
        ${COUNTS.map(([v]) => html`<button aria-pressed=${only === v} onClick=${() => go("tests", dataset.id, { run: id, only: v })}>${VERDICT[v][1]}<span class="n">${results.filter(r => r.done && r.verdict === v).length}</span></button>`)}<//></div>
      ${shown.length ? html`<ul class="panel results-list">${shown.map(r => html`<${Row} key=${r.id} r=${r}/>`)}</ul>` : html`<${Empty} title="None here">No question of this run has this verdict.<//>`}
      <${Hidden} n=${hidden}/></div>` }}<//>`
}

// ---- two runs -------------------------------------------------------------------------------------------------------
const GROUPS = [["worse", "Got worse", true], ["better", "Got better", true], ["unclear", "Cannot be compared", false], ["same", "Stayed the same", false]]

function CompareView({ dataset, before, after }) {
  const state = useData(() => call("CompareRuns", { before_id: before, after_id: after }), [before, after])
  return html`<${Loading} state=${state}>${c => {
    const gone = c.only_before || 0, added = c.only_after || 0
    return html`<div class="stack"><a class="link small" href=${href("tests", dataset.id, { tab: "runs" })}>All runs of ${dataset.name}</a>
      <section class="panel"><div class="body stack"><h2>${(c.worse || []).length ? `${plural(c.worse.length, "answer")} got worse` : "No answer got worse"}</h2>
        <div class="pair">${[["Before", c.before], ["After", c.after]].map(([l, r]) => html`<div><h4>${l}: <a class="link" href=${href("tests", dataset.id, { run: r.id })}>${r.namespace}, ${when(r.started_at)}</a></h4><${Score} run=${r}/></div>`)}</div>
        <button class="btn sm start" onClick=${() => go("tests", dataset.id, { before: after, after: before })}>Swap the two</button></div></section>
      ${GROUPS.filter(([k]) => (c[k] || []).length).map(([k, label, open]) => html`<details class="grp" open=${open} data-group=${k}><summary><b>${label}</b> <span class="dim">${c[k].length}</span></summary>
        <ul class="panel results-list">${c[k].map(p => html`<${Row} key=${p.after.id} r=${p.after} before=${p.before}/>`)}</ul></details>`)}
      ${gone + added > 0 && html`<p class="small dim">${[gone && `${plural(gone, "question")} only in the first run`, added && `${plural(added, "question")} only in the second`].filter(Boolean).join(", ")}.</p>`}
      <${Hidden} n=${c.hidden}/></div>`
  }}<//>`
}

// ---- one dataset ----------------------------------------------------------------------------------------------------
function expectation(q) {
  const c = q.checks || {}, more = (c.facts || []).length + (c.statements || []).length
  if (c.unknown) return "argus should not know"
  return c.answer || (more ? [...(c.facts || []).map(factLine), ...(c.statements || [])].join(", ") : `${plural((c.sparql?.rows || []).length, "row")} of a query`)
}

function Importer({ dataset, onClose }) {
  const [file, setFile] = useState(null)
  const send = async e => {
    e.preventDefault()
    const bytes = new Uint8Array(await file.arrayBuffer())
    let bin = ""
    for (let i = 0; i < bytes.length; i += 32768) bin += String.fromCharCode(...bytes.subarray(i, i + 32768))
    if (await act(() => call("Import", { dataset_id: dataset.id, filename: file.name, data: btoa(bin), author: author() }), r => `Added ${plural((r.questions || []).length, "question")}`)) onClose()
  }
  return html`<${Modal} title="Import questions" onClose=${onClose}><form class="editor tform" onSubmit=${send}>
    <p class="small">A CSV file whose first row names the columns. Only <b>question</b> is needed, plus one thing to check: <b>answer</b>, <b>facts</b>, <b>statements</b>, <b>source</b> or <b>unknown</b>. You can also use <b>as_of</b>, <b>tags</b> and <b>about</b>. A JSON file is a list of questions.</p>
    <pre class="sample">question,answer,facts,unknown
Which plan is Acme Corp on?,Summit,Acme Corp | subscribes to | Summit,
Who founded Acme Corp?,,,yes</pre>
    <input type="file" accept=".csv,.json" aria-label="File" onChange=${e => setFile(e.target.files[0])}/>
    <p class="help">If one row is wrong, nothing is added and you are told which row it is.</p>
    <div class="row"><span class="grow"></span><button type="button" class="btn" onClick=${onClose}>Cancel</button><button class="btn primary" disabled=${!file}>Import</button></div></form><//>`
}

function Questions({ dataset, data, onEdit, onImport }) {
  const { questions = [], hidden } = data
  const drop = async q => await askFirst("Delete this question?", `“${q.text}” Earlier runs keep their results.`, "Delete the question") && act(() => call("DeleteQuestions", { dataset_id: dataset.id, ids: [q.id], author: author() }), "Question deleted")
  const may = mayWrite()
  if (!questions.length && !hidden && !may) return html`<${Empty} title="No questions yet">Somebody who may review can write one.<//>`
  if (!questions.length && !hidden) return html`<${Empty} title="No questions yet">Write one, import a file, or choose “Save as test” under an answer on the Ask screen.
    <div class="row mt2"><button class="btn primary" onClick=${() => onEdit(null)}>Add a question</button><button class="btn" onClick=${onImport}>Import a file</button></div><//>`
  return html`<div><div class="panel tscroll"><table class="list"><thead><tr><th>Question</th><th>What is right</th><th></th></tr></thead><tbody>${questions.map(q => html`<tr data-id=${q.id}>
      <td>${q.text}<div class="row small">${q.about && html`<span class="tag" title="Only people who may ask there see it">only ${q.about}</span>`}${q.as_of && html`<span class="tag">as of ${q.as_of}</span>`}${(q.tags || []).map(t => html`<span class="tag why">${t}</span>`)}</div></td>
      <td class="dim">${expectation(q)}</td><td class="decide r">${may && html`<button class="btn sm" onClick=${() => onEdit(q)}>Change</button> <button class="btn sm quiet" onClick=${() => drop(q)}>Delete</button>`}</td></tr>`)}</tbody></table></div>
    <${Hidden} n=${hidden}/></div>`
}

const RunList = ({ dataset, runs }) => runs.length ? html`<div class="panel tscroll"><table class="list"><thead><tr><th>Namespace</th><th>When</th><th>Result</th><th class="r">Cost</th></tr></thead><tbody>${runs.map(r => html`<tr>
    <td><a class="link" href=${href("tests", dataset.id, { run: r.id })}>${r.namespace}</a></td><td>${when(r.started_at)}${r.by?.id ? ` by ${r.by.id}` : ""}</td><td><${Score} run=${r}/></td><td class="r num">${cost(r.spend_usd)}</td></tr>`)}</tbody></table></div>`
  : html`<${Empty} title="Not run yet">A run asks every question and says which answers are right. Runs on namespaces you may not ask in are not listed.<//>`

function DatasetView({ id, query }) {
  const state = useData(async () => {
    const [sets, qs, rs] = await Promise.all([call("ListDatasets"), call("ListQuestions", { dataset_id: id }), call("ListRuns", { dataset_id: id })])
    return { dataset: sets.datasets.find(d => d.id === id), qs, runs: rs.runs || [] }
  }, [id])
  const [dialog, setDialog] = useState(null), close = () => setDialog(null)
  return html`<${Loading} state=${state}>${({ dataset, qs, runs }) => {
    const rename = async () => {
      const name = await askText("Rename the dataset", { label: "Name", value: dataset.name })
      if (name) act(() => call("PutDataset", { id, name, description: dataset.description || "" }), "Renamed")
    }
    const drop = async () => {
      if (!await askFirst(`Delete ${dataset.name}?`, `Its ${plural(dataset.questions || 0, "question")} and ${plural(runs.length, "run")} go with it.`, "Delete the dataset")) return
      try {
        await call("DeleteDataset", { id, author: author() })
        toast("Dataset deleted")
        go("tests")
      } catch (e) { toast(e.message, true) }
    }
    const tab = query.tab === "runs" ? "runs" : "questions"
    const inner = query.run ? html`<${RunView} dataset=${dataset} runs=${runs} id=${query.run} only=${query.only} key=${query.run}/>`
      : query.before ? html`<${CompareView} dataset=${dataset} before=${query.before} after=${query.after}/>`
      : html`<div class="toolbar"><div class="seg"><button aria-pressed=${tab === "questions"} onClick=${() => go("tests", id)}>Questions<span class="n">${(qs.questions || []).length}</span></button>
            <button aria-pressed=${tab === "runs"} onClick=${() => go("tests", id, { tab: "runs" })}>Runs<span class="n">${runs.length}</span></button></div><span class="grow"></span>
          ${mayWrite() && tab === "questions" && html`<button class="btn" onClick=${() => setDialog({ edit: null })}>Add question</button><button class="btn" onClick=${() => setDialog("import")}>Import</button>`}</div>
        ${tab === "runs" ? html`<${RunList} dataset=${dataset} runs=${runs}/>` : html`<${Questions} dataset=${dataset} data=${qs} onEdit=${q => setDialog({ edit: q })} onImport=${() => setDialog("import")}/>`}`
    return html`<div class="tests"><${PageHead} title=${dataset.name} back=${[["Answer tests", href("tests")]]}>
        ${mayWrite() && html`<button class="btn quiet" onClick=${rename}>Rename</button><button class="btn quiet" onClick=${drop}>Delete</button>
        <button class="btn primary" disabled=${!(qs.questions || []).length} onClick=${() => setDialog("run")}>Run</button>`}<//>${inner}
      ${dialog === "run" ? html`<${RunDialog} dataset=${dataset} runs=${runs} onClose=${close}/>` : dialog === "import" ? html`<${Importer} dataset=${dataset} onClose=${close}/>`
        : dialog && html`<${QuestionDialog} dataset=${dataset} q=${dialog.edit} onClose=${close}/>`}</div>` }}<//>`
}

// ---- all datasets ---------------------------------------------------------------------------------------------------
function Datasets() {
  const state = useData(() => call("ListDatasets"), []), [name, setName] = useState("")
  const add = async e => {
    e.preventDefault()
    const d = await act(() => call("PutDataset", { name, author: author() }))
    if (d) go("tests", d.id)
  }
  return html`<div class="tests"><${PageHead} title="Answer tests" lede="Write down questions with what a right answer looks like. Run them after a change and see which answers got worse."/>
    ${mayWrite() && html`<form class="toolbar" onSubmit=${add}><input class="field" name="new" value=${name} placeholder="Name of a new dataset" aria-label="Name of a new dataset" onInput=${e => setName(e.target.value)}/><button class="btn primary" disabled=${!name.trim()}>Add dataset</button></form>`}
    <${Loading} state=${state}>${({ datasets = [] }) => datasets.length ? html`<div class="panel tscroll"><table class="list"><thead><tr><th>Dataset</th><th class="r">Questions</th><th>Last run</th></tr></thead><tbody>${datasets.map(d => html`<tr data-id=${d.id}>
        <td><a class="link" href=${href("tests", d.id)}><b>${d.name}</b></a></td><td class="r num">${d.questions || 0}</td>
        <td>${d.last_run ? html`<a href=${href("tests", d.id, { run: d.last_run.id })}><${Score} run=${d.last_run}/><span class="faint small">on ${d.last_run.namespace}, ${when(d.last_run.started_at)}</span></a>` : html`<span class="faint">Not run yet</span>`}</td></tr>`)}</tbody></table></div>`
      : html`<${Empty} title="No datasets yet">${mayWrite() ? "Name one above, then add questions by hand, from a file, or from an answer on the Ask screen." : "Somebody who may review can add one."}<//>`}<//></div>`
}

export const TestsView = ({ id, query }) => id ? html`<${DatasetView} id=${id} query=${query} key=${id}/>` : html`<${Datasets}/>`
