// Records: documents with many fields, such as JSON objects. Any field filters them, without any setup. Records with
// about the same fields are of one kind, and the page of a kind says which of its fields go to the graph: argus proposes
// that, and people change it.
import { html, useState, act, toast, reviewer, can, doer, useData, useBusy, useWhile, Loading, Pager, href, go, plural, Empty, openSource, service } from "./ui.js"
import { PageHead } from "./parts.js"

const call = service("argus.records.v1.RecordsService")
const PER_PAGE = 50
const TESTS = [["TEST_IS", "is"], ["TEST_IS_NOT", "is not"], ["TEST_CONTAINS", "contains"], ["TEST_FROM", "is from"], ["TEST_UP_TO", "is up to"], ["TEST_HAS", "is there"], ["TEST_HAS_NOT", "is not there"]]
const needsValue = test => !test.startsWith("TEST_HAS")
const SHAPES = { SHAPE_TEXT: "text", SHAPE_NUMBER: "number", SHAPE_DATE: "date", SHAPE_YES_NO: "yes or no", SHAPE_PROSE: "long text" }

// A list that stands in the address. What is no list, such as a link that was cut off, counts as an empty one.
const listOf = text => {
  try {
    const list = JSON.parse(text || "[]")
    return Array.isArray(list) ? list : []
  } catch { return [] }
}
const allTexts = list => list.every(x => typeof x === "string")
// The filters as they stand in the address: a list of [field, test, value].
const filtersOf = q => listOf(q.f).filter(f => Array.isArray(f) && allTexts(f) && TESTS.some(([test]) => test === f[1]))
const asked = list => list.map(([field, test, value]) => ({ field, test, values: needsValue(test) ? [value] : [] }))
const wordsOf = ([field, test, value]) => `${field || "any field"} ${TESTS.find(([t]) => t === test)?.[1] || "is"}${needsValue(test) ? ` ${value}` : ""}`
const only = (field, value, kind) => href("records", null, { kind, f: JSON.stringify([[field, "TEST_IS", value]]) })
const dayOf = r => (r.date || "").slice(0, 10)
const listed = (words, last = "and") => words.length < 2 ? words.join("") : `${words.slice(0, -1).join(", ")} ${last} ${words.at(-1)}`

// Writes a kind, and offers to set it back to what it was.
const setKind = (kind, said) => act(() => call("SetKind", { kind, author: { kind: "AUTHOR_KIND_HUMAN", id: reviewer() } }), "").then(r => {
  if (r) toast(said, false, r.before && (() => setKind(r.before, "Undone")))
  return r
})

// ---- the filters ----------------------------------------------------------------------------------------------------
function AddFilter({ fields, onAdd }) {
  const [field, setField] = useState(""), [test, setTest] = useState("TEST_IS"), [value, setValue] = useState("")
  const often = fields.find(f => f.path === field)?.often || [], wanting = needsValue(test) ? !value.trim() : !field.trim()
  const add = e => {
    e.preventDefault()
    onAdd([field.trim(), test, needsValue(test) ? value.trim() : ""])
    setField("")
    setValue("")
  }
  return html`<form class="toolbar rec-add" onSubmit=${add}>
    <input class="field" name="field" list="rec-fields" aria-label="Field" placeholder="Any field" autocomplete="off" value=${field} onInput=${e => setField(e.target.value)}/>
    <select class="field" name="test" aria-label="Test" value=${test} onChange=${e => setTest(e.target.value)}>${TESTS.map(([id, label]) => html`<option value=${id}>${label}</option>`)}</select>
    ${needsValue(test) && html`<input class="field" name="value" list="rec-values" aria-label="Value" placeholder="Value" autocomplete="off" value=${value} onInput=${e => setValue(e.target.value)}/>`}
    <button class="btn" disabled=${wanting}>Add the filter</button>
    <datalist id="rec-fields">${fields.map(f => html`<option value=${f.path}/>`)}</datalist>
    <datalist id="rec-values">${often.map(o => html`<option value=${o.value}/>`)}</datalist></form>`
}

function Filters({ kinds, unsorted, query, fields, set }) {
  const list = filtersOf(query)
  const put = f => set({ f: f.length ? JSON.stringify(f) : "" })
  return html`<section class="panel body rec-filters" aria-label="Filters">
    <${AddFilter} fields=${fields} onAdd=${f => put([...list, f])}/>
    <label class="rec-kind">Kind<select class="field" name="kind" value=${query.kind || ""} onChange=${e => set({ kind: e.target.value, cols: "" })}><option value="">All kinds</option>
      ${kinds.map(k => html`<option value=${k.id}>${k.name} (${(k.records || 0).toLocaleString()})</option>`)}${unsorted > 0 && html`<option value="none">In no kind (${unsorted.toLocaleString()})</option>`}</select></label>
    ${list.length > 0 && html`<ul class="rec-chips">${list.map((f, i) => html`<li class="tag" key=${i}><span>${wordsOf(f)}</span><button type="button" class="link" aria-label=${`Remove the filter ${wordsOf(f)}`} onClick=${() => put(list.filter((_, k) => k !== i))}>×</button></li>`)}</ul>`}</section>`
}

// ---- the table ------------------------------------------------------------------------------------------------------
// The columns to begin with: what goes to the graph for a kind, else fields that many records have with values that come
// again.
function firstColumns(kind, fields) {
  const rules = (kind?.rules || []).filter(r => r.goes !== "GOES_ITEM").map(r => r.field)
  if (rules.length) return rules.slice(0, 5)
  const short = fields.filter(f => f.shape !== "SHAPE_PROSE" && !/(^|\.)title$/.test(f.path))
  const telling = short.filter(f => f.values > 1 && f.values * 2 <= f.records)
  return (telling.length ? telling : short).slice(0, 5).map(f => f.path)
}

function AddColumn({ onAdd }) {
  const [field, setField] = useState("")
  return html`<form class="row rec-column" onSubmit=${e => {
    e.preventDefault()
    onAdd(field.trim())
    setField("")
  }}><input class="field" name="column" list="rec-fields" aria-label="Column" placeholder="Another field" autocomplete="off" value=${field} onInput=${e => setField(e.target.value)}/><button class="btn" disabled=${!field.trim()}>Add the column</button></form>`
}

const valuesAt = (r, path) => (r.values || []).filter(v => v.path === path).map(v => v.value).join(", ")

function Table({ d, cols, setCols }) {
  return html`<div class="panel rec-scroll"><table class="list rec-table"><thead><tr><th>Record</th><th>Date</th>${cols.map(c => html`<th key=${c}>${c} <button type="button" class="link" aria-label=${`Hide the column ${c}`} onClick=${() => setCols(cols.filter(x => x !== c))}>×</button></th>`)}</tr></thead>
    <tbody>${(d.records || []).map(r => html`<tr key=${r.id}><td><a class="name" href=${href("records", r.id)}>${r.title}</a></td><td class="dim num">${dayOf(r)}</td>${cols.map(c => html`<td key=${c}>${valuesAt(r, c)}</td>`)}</tr>`)}</tbody></table></div>`
}

// What of a kind goes to the graph, in one sentence.
function inWords(k) {
  const rules = k.rules || [], things = rules.filter(r => r.goes !== "GOES_FACT"), facts = rules.length - things.length
  if (!rules.length) return "Each is an entity. None of its fields go to the graph."
  return `${things.length ? `Linked to ${listed([...new Set(things.map(r => r.name))])}` : "Linked to nothing"}, with ${plural(facts, "kind")} of facts.`
}

function KindList({ kinds }) {
  return html`<section><h2>Kinds of records</h2><p class="dim mt1">Records with about the same fields. The page of a kind says which fields go to the graph.</p>
    <ul class="panel rec-kinds">${kinds.map(k => html`<li key=${k.id}><div><a class="link" href=${href("records", k.id)}>${k.name}</a><span class="small dim">${plural(k.records || 0, "record")}. ${k.active ? inWords(k) : "Not in the graph."}</span></div>
      ${!k.active && html`<span class="tag">Off</span>`}${k.note && html`<span class="tag open">Needs a look</span>`}</li>`)}</ul></section>`
}

function Found({ query, kinds, fields, set }) {
  const kind = kinds.find(k => k.id === query.kind), offset = +query.offset || 0
  const chosen = listOf(query.cols), cols = query.cols && (chosen.length || query.cols === "[]") && allTexts(chosen) ? chosen : firstColumns(kind, fields)
  const state = useData(() => call("FindRecords", { filters: asked(filtersOf(query)), kind_id: query.kind || "", columns: cols.length ? cols : ["-"], page: { size: PER_PAGE, cursor: offset ? String(offset) : "" } }),
    [query.f, query.kind, offset, cols.join("\n")])
  const setCols = c => set({ cols: JSON.stringify(c), offset })
  return html`<${Loading} state=${state}>${d => d.total ? html`<div aria-busy=${state.loading}>
      <div class="toolbar"><b class="grow">${plural(d.total, "record")}</b><${AddColumn} onAdd=${c => cols.includes(c) || setCols([...cols, c])}/></div>
      <${Table} d=${d} cols=${cols} setCols=${setCols}/>
      <${Pager} total=${d.total} offset=${offset} limit=${PER_PAGE} noun="record" onChange=${o => set({ offset: o || "" })}/></div>`
    : html`<${Empty} title="No record passes these filters">Take a filter away, or look for a part of the value with “contains”.<//>`}<//>`
}

const HowItWorks = () => html`<details class="more"><summary>How this works</summary><div class="rec-how">
  <p>Drop a .json or .jsonl file on any screen. Every object in it becomes a record, and every field of it can be filtered at once, whatever the fields are called.</p>
  <p>When some records have about the same fields, they become a kind. argus proposes which fields name things, such as a host or a customer, and which are facts, such as a severity. Those go to the graph, the rest stays on the record. A field with the id of another record, such as the customer_id of a ticket, links the two. The items of a list, such as the packages that a vulnerability affects, can be things of their own, so that each keeps its own values.</p>
  <p>Long texts in a record are read like any other document.</p></div></details>`

function List({ query }) {
  const known = useData(() => call("ListKinds"), []), fields = useData(() => call("GetFields", { kind_id: query.kind || "" }), [query.kind])
  const set = change => go("records", null, { ...query, offset: "", ...change })
  return html`<${PageHead} title="Records" lede="Documents with many fields. Filter them by any field, and choose which fields go to the graph."/>
    <${Loading} state=${known}>${k => k.records ? html`<div class="stack loose">
      <${Loading} state=${fields}>${f => html`<${Filters} kinds=${k.kinds || []} unsorted=${k.unsorted || 0} query=${query} fields=${f.fields || []} set=${set}/>
        <${Found} query=${query} kinds=${k.kinds || []} fields=${f.fields || []} set=${set}/>`}<//>
      ${k.kinds?.length > 0 && html`<${KindList} kinds=${k.kinds}/>`}<${HowItWorks}/></div>`
      : html`<${Empty} title="No records yet">Drop a .json or .jsonl file on this window. Every object in it becomes a record.<div class="mt3"><a class="btn primary" href=${href("sources")}>Go to the sources</a></div><//>`}<//>`
}

// ---- one record -----------------------------------------------------------------------------------------------------
function One({ id }) {
  const state = useData(() => call("GetRecord", { id }), [id]), kinds = useData(() => call("ListKinds"), [])
  const [find, setFind] = useState(""), [working, setWorking] = useState(false), back = [["Records", href("records")]]
  if (state.error?.code === "not_found") return html`<${PageHead} title="This record is gone" back=${back}/><${Empty} title="Its document was deleted, or a newer one took its place">Look for it among the records.<//>`
  const make = async () => {
    setWorking(true)
    const r = await act(() => call("SetKind", { like: id, author: { kind: "AUTHOR_KIND_HUMAN", id: reviewer() } }), r => `A new kind with ${plural(r.kind.records, "record")}`)
    setWorking(false)
    if (r) go("records", r.kind.id)
  }
  return html`<${Loading} state=${state}>${r => {
    const kind = kinds.data?.kinds?.find(k => k.id === r.kind_id), has = find.trim().toLowerCase()
    const shown = (r.values || []).filter(v => !has || `${v.path} ${v.value}`.toLowerCase().includes(has))
    return html`<div class="stack loose"><${PageHead} title=${r.title} back=${back} meta=${html`<p class="dim mt2">${kind ? html`<a class="link" href=${href("records", kind.id)}>${kind.name}</a>` : "A record of no kind"}, ${plural(r.fields || 0, "field")}, ${dayOf(r)}</p>`}>
        ${r.entity_id && html`<a class="btn" href=${href("entities", r.entity_id)}>See it in the graph</a>`}
        <button class="btn" onClick=${() => openSource(r.id)}>Open the document</button>
        ${!r.kind_id && can("steward") && html`<button class="btn primary" disabled=${working} onClick=${make}>Make a kind of it</button>`}<//>
      <div><div class="toolbar"><input class="field" name="find" aria-label="Find in this record" placeholder="Find a field or a value" value=${find} onInput=${e => setFind(e.target.value)}/></div>
      ${shown.length ? html`<div class="panel rec-scroll"><table class="list rec-fields"><thead><tr><th>Field</th><th>Value</th><th><span class="sr">Filter</span></th></tr></thead><tbody>${shown.map(v => {
        const path = v.path.replace(/\[\d+\]/g, "[]"), value = v.value || ""
        return html`<tr key=${v.path}><td class="dim">${v.path}</td><td class="rec-value">${value}</td><td class="r">${value.length <= 200 && html`<a class="btn sm quiet" href=${only(path, value)} aria-label=${`Records with the same ${v.path}`}>Same value</a>`}</td></tr>`
      })}</tbody></table></div>` : html`<${Empty} title="Nothing in this record matches">Try a shorter word.<//>`}</div></div>`
  }}<//>`
}

// ---- one kind -------------------------------------------------------------------------------------------------------
// Where a field goes, as one choice: nowhere, a thing, a record of some kind, or a fact about the record or about a thing.
// For a list of objects: nowhere, or a thing for each item.
const goesOf = r => !r ? "" : r.goes === "GOES_ITEM" ? "item" : r.record_kind ? `record ${r.record_kind}` : r.goes === "GOES_THING" ? "thing" : r.about ? `about ${r.about}` : "fact"
const plain = path => (path.replace(/\[\]/g, "").split(".").at(-1) || path).replace(/([a-z\d])([A-Z])/g, "$1 $2").replace(/[_-]+/g, " ").toLowerCase()
const large = s => s.charAt(0).toUpperCase() + s.slice(1)
// The lists of objects that a field lies in, the innermost first: a[].b[] and a[] for a[].b[].c.
const listsAround = path => [...path.matchAll(/\[\](?=\.)/g)].map(m => path.slice(0, m.index + 2)).reverse()
// The fields with a row for each list of objects before the first field in it.
function withLists(paths) {
  const all = new Set()
  for (const p of paths) for (const at of [...listsAround(p).reverse(), p]) all.add(at)
  return [...all]
}

function changed(rules, field, goes, kinds) {
  const to = kinds.find(k => goes === `record ${k.id}`), names = goes === "thing" || !!to
  const was = rules.find(r => r.field === field), rest = rules.filter(r => r.field !== field)
  // What was said about a thing goes with it.
  const kept = was?.goes === "GOES_THING" && !names ? rest.filter(r => r.about !== field) : rest
  if (!goes) return kept
  if (goes === "item") return [...rest, { field, name: `${large(plain(field).replace(/s$/, ""))} item`.replace(/^Item item$/, "Item"), goes: "GOES_ITEM", about: "", record_kind: "" }]
  const name = to ? to.name : was && !was.record_kind && (was.goes === "GOES_THING") === (goes === "thing") ? was.name : goes === "thing" ? large(plain(field)) : plain(field)
  const rule = { field, name, record_kind: to?.id || "", goes: names ? "GOES_THING" : "GOES_FACT", about: goes.startsWith("about ") ? goes.slice(6) : "" }
  const at = rules.indexOf(was)
  return at < 0 ? [...kept, rule] : rules.filter(r => r === was || kept.includes(r)).map(r => r === was ? rule : r)
}

function FieldRow({ path, f, rule, rules, kinds, own, may, onGoes, onName }) {
  const things = rules.filter(r => r.goes === "GOES_THING"), item = listsAround(path).map(l => rules.find(r => r.field === l && r.goes === "GOES_ITEM")).find(Boolean)
  const list = path.endsWith("[]") && (!f || rule?.goes === "GOES_ITEM"), often = list ? "A list of objects" : (f?.often || []).slice(0, 3).map(o => o.value).join(", ")
  const choices = list ? [["", "Only its fields count"], ["item", "Each item is a thing"]] : [["", "Stays on the record"], ["thing", "Names a thing"], ["fact", `Fact about the ${item ? item.name : "record"}`], ...things.filter(t => t.field !== path).map(t => [`about ${t.field}`, `Fact about the ${t.name}`]),
    ...kinds.map(k => [`record ${k.id}`, k.id === own ? `Names another ${k.name} record` : `Names a record: ${k.name}`])]
  const goes = goesOf(rule)
  return html`<tr class=${rule ? "on" : ""}><td><b>${path}</b><div class="small dim rec-often">${often}</div></td><td class="dim">${f ? SHAPES[f.shape] : ""}</td><td class="r num dim">${f ? (f.records || 0).toLocaleString() : ""}</td>
    <td>${may ? html`<select class="field" aria-label=${`Where ${path} goes`} value=${goes} onChange=${e => onGoes(e.target.value)}>${choices.map(([id, label]) => html`<option value=${id}>${label}</option>`)}</select>` : choices.find(([id]) => id === goes)?.[1]}</td>
    <td>${rule?.record_kind ? html`<a class="link" href=${href("records", rule.record_kind)}>${rule.name}</a> <span class="small dim">${rule.record_field ? `by ${rule.record_field}` : "Argus finds the field when you save"}</span>` : rule && (may ? html`<input class="field" aria-label=${`What ${path} is called`} maxlength="100" required value=${rule.name} onInput=${e => onName(e.target.value)}/>` : rule.name)}</td></tr>`
}

// What a person can change of a kind, to compare two of them.
const ruleText = r => JSON.stringify(r && [r.name, r.goes, r.about || "", r.record_kind || ""])
const kindText = k => JSON.stringify([k.name, k.name_field || "", (k.rules || []).map(r => [r.field, ruleText(r)]).sort()])

// The kind as it is `now`, with what a person changed since they saw it as `base`. So neither they nor somebody who
// saved in between loses anything, but where both changed the same field.
function rebased({ base, draft }, now) {
  const own = key => (draft[key] || "") !== (base[key] || "") ? draft[key] : now[key]
  const at = (k, field) => (k.rules || []).find(r => r.field === field)
  const fields = [...new Set([...(now.rules || []), ...(draft.rules || [])].map(r => r.field))]
  const rules = fields.map(f => ruleText(at(draft, f)) !== ruleText(at(base, f)) && ruleText(at(draft, f)) !== ruleText(at(now, f)) ? at(draft, f) : at(now, f)).filter(Boolean)
  return { ...now, name: own("name"), name_field: own("name_field"), rules }
}

// The kind as the service has it at this moment, else as it was shown.
const newest = async k => (await call("ListKinds")).kinds?.find(x => x.id === k.id) || k

function Mapping({ k, kinds, may }) {
  const [mine, setMine] = useState(null), [find, setFind] = useState(""), [search, setSearch] = useState(""), [working, run] = useBusy()
  // What was saved is shown until the service tells it, and from then on what the service tells.
  const draft = !mine || mine.saved && kindText(mine.base) !== kindText(k) ? k : rebased(mine, k)
  // A change right after saving starts from what was saved, also while the service has yet to tell it.
  const seen = kindText(k), base = mine?.on !== seen ? k : mine.saved ? draft : mine.base
  const setDraft = draft => setMine({ base, on: seen, draft })
  const state = useData(() => call("GetFields", { kind_id: k.id, search }), [k.id, search])
  const rules = draft.rules || []
  const same = kindText(draft) === seen
  const setRules = rules => setDraft({ ...draft, rules })
  const save = e => {
    e.preventDefault()
    run(async () => {
      const saved = await act(async () => rebased({ base, draft }, await newest(k)), "")
      if (saved && await setKind({ ...saved, active: true }, "Saved. The records follow in a moment.")) setMine({ base: k, on: seen, draft, saved: true })
    })
  }
  return html`<${Loading} state=${state}>${d => {
    const fields = d.fields || [], by = new Map(fields.map(f => [f.path, f]))
    const ruled = rules.filter(r => !search || r.field.toLowerCase().includes(search.toLowerCase())), rest = withLists(fields.map(f => f.path)).filter(p => !rules.some(r => r.field === p))
    const names = [...new Set([draft.name_field, ...fields.filter(f => f.shape !== "SHAPE_PROSE").map(f => f.path)].filter(Boolean))]
    const row = (path, rule) => html`<${FieldRow} key=${path} path=${path} f=${by.get(path)} rule=${rule} rules=${rules} kinds=${kinds} own=${k.id} may=${may} onGoes=${g => setRules(changed(rules, path, g, kinds))} onName=${name => setRules(rules.map(r => r.field === path ? { ...r, name } : r))}/>`
    return html`<form class="stack loose" data-unsaved=${same ? null : "yes"} onSubmit=${save}>
      ${may && html`<section class="panel body rec-names" aria-label="Names">
        <label>Name of the kind<input class="field" name="name" required maxlength="100" value=${draft.name} onInput=${e => setDraft({ ...draft, name: e.target.value })}/><span class="help">The class that its records have in the graph.</span></label>
        <label>A record is called by<select class="field" name="name-field" value=${draft.name_field || ""} onChange=${e => setDraft({ ...draft, name_field: e.target.value })}><option value="">Its title</option>${names.map(p => html`<option value=${p}>${p}</option>`)}</select></label></section>`}
      <section><div class="toolbar"><h2 class="grow">What goes to the graph</h2><input class="field" name="search" aria-label="Find a field" placeholder="Find a field" value=${find} onInput=${e => setFind(e.target.value)} onKeyDown=${e => {
        if (e.key !== "Enter") return
        e.preventDefault()
        setSearch(find.trim())
      }} onBlur=${() => setSearch(find.trim())}/></div>
        <div class="panel rec-scroll"><table class="list rec-map"><thead><tr><th>Field</th><th>Values</th><th class="r">Records</th><th>In the graph</th><th>Called</th></tr></thead>
          <tbody>${ruled.map(r => row(r.field, r))}${rest.map(p => row(p))}</tbody></table></div>
        ${d.left_out > 0 && html`<p class="small dim mt2">${plural(d.left_out, "more field")} not listed. Find one by a part of its name.</p>`}</section>
      ${may && html`<div class="row end rec-save"><button type="button" class="btn" disabled=${same} onClick=${() => setMine(null)}>Put it back</button><button class="btn primary" disabled=${working || same}>${k.active ? "Save the kind" : "Save and put it into the graph"}</button></div>`}</form>`
  }}<//>`
}

function Kind({ id }) {
  const state = useData(() => call("ListKinds").then(d => ({ kinds: d.kinds || [], k: d.kinds?.find(k => k.id === id) })), [id])
  const k = state.data?.k, may = can("steward"), [working, run] = useBusy()
  const turn = active => run(async () => {
    const now = await act(() => newest(k), "")
    if (now) await setKind({ ...now, active }, active ? "On. Its records go to the graph in a moment." : "Off. Its records leave the graph in a moment.")
  })
  useWhile(state, k?.waiting > 0 && !k.note, 1000, 15000)
  const back = [["Records", href("records")]]
  if (state.data && !k) return html`<${PageHead} title="There is no such kind" back=${back}/><${Empty} title="Its records may be of another kind now">Look for it among the kinds of records.<//>`
  return html`<${Loading} state=${state}>${({ k, kinds }) => html`<div class="stack loose">
    <${PageHead} title=${k.name} back=${back} meta=${html`<p class="dim mt2">${plural(k.records || 0, "record")}. ${k.of_texts ? "Read from a pattern of texts. " : ""}${k.author?.id === "argus" ? "Proposed by argus" : `Changed by ${doer(k.author?.id, k.author?.kind === "AUTHOR_KIND_AGENT" ? "agent" : "human")}`}.</p>`}>
      <a class="btn" href=${href("records", null, { kind: id })}>See the records</a>
      ${may && html`<button class="btn ${k.active ? "" : "primary"}" disabled=${working} onClick=${() => turn(!k.active)}>${k.active ? "Take it out of the graph" : "Put it into the graph"}</button>`}<//>
    ${k.note ? html`<p class="notice panel" role="status">${k.note} <a class="link" href=${href("ontology")}>Look at the ontology</a></p>` : k.waiting > 0 ? html`<p class="notice panel" role="status">The rules are being applied to ${plural(k.waiting, "record")}.</p>`
      : !k.active && html`<p class="notice panel" role="status">${k.of_texts ? "Not in the graph yet. argus read these fields from the places where the documents of a pattern differ. Check them, and then put them into the graph." : "Not in the graph. The records can still be searched and filtered."}</p>`}
    <${Mapping} k=${k} kinds=${kinds} may=${may}/></div>`}<//>`
}

export function RecordsView({ id, query }) {
  if (!id) return html`<${List} query=${query}/>`
  return id.startsWith("knd_") ? html`<${Kind} key=${id} id=${id}/>` : html`<${One} key=${id} id=${id}/>`
}
