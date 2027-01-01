// Presets: settings under a name, to load them into a namespace, and to try two of them on the same questions before
// one is taken. A preset is known in the whole workspace. It holds how Argus searches, reads and groups, and never a
// model, a limit or a guidance.
import { html, useState, useData, useBusy, act, can, af, href, goQuietly, plural, when, service, settingsCall, save, Loading, Empty, Modal } from "./ui.js"
import { askFirst } from "./parts.js"
import { currentNamespace } from "./namespace.js"
import { Frame, Says, KNOBS, STAGES, said, useSettings } from "./pipeline.js"
import { many, useTip } from "./pictures.js"

const testCall = service("argus.answertests.v1.AnswerTestsService")
const PARTS = [["asking", "Questions", "How it searches and answers"], ["reading", "Documents", "How it reads, maps and joins"], ["grouping", "Groups", "How it groups documents and files them"]]
const NOW = "As it is now"
const nameOf = p => p || NOW
const partsOf = p => p.parts.map(x => PARTS.find(([id]) => id === x)?.[1] || x).join(", ")
// What a path of the settings is called: the name of its knob, or who does the stage that it belongs to.
const called = path => {
  const own = KNOBS[path]?.label, x = STAGES.find(x => x.by?.path === path), also = STAGES.flatMap(x => x.also || []).find(b => b.path === path)
  return own || (x ? `${x.name}, done by` : also?.label) || path.replace(/^algorithms\.|params\./g, "").replace(/[._]/g, " ").replace(/^./, c => c.toUpperCase())
}
const at = (o, path) => path.split(".").reduce((x, k) => x?.[k], o)
const load = (p, after) => askFirst(`Load “${p.name}”?`, `It changes ${plural(p.changes.length, "setting")} for everybody in this namespace. To be able to go back, save what is set now as a preset first. Argus reads nothing again by itself.`, "Load it", false)
  .then(yes => yes && act(() => settingsCall("LoadPreset", { name: p.name }), `“${p.name}” is loaded`)).then(r => r && after())

// The sets of questions that a preset can be tried on.
const loadSets = () => testCall("ListDatasets").then(d => d.datasets || [], () => [])
const tryThem = (presets, dataset_id) => testCall("TryPresets", { presets, dataset_id })

// ---- all presets ----------------------------------------------------------------------------------------------------
// A name, what it is good for and which parts it holds. Changes that are not saved yet go into it too.
function SaveForm({ s, file, onClose }) {
  const [name, setName] = useState(file?.name || ""), [good_for, setGood] = useState(file?.good_for || ""), [parts, setParts] = useState(file?.parts || ["asking"]), [busy, run] = useBusy()
  const keep = e => {
    e.preventDefault()
    run(() => act(() => settingsCall("PutPreset", { name: name.trim(), good_for: good_for.trim(), parts, ...file ? { settings: file.settings } : { changes: s.drafted() } }), "Saved as a preset")).then(r => r && onClose(r.name))
  }
  return html`<${Modal} title=${file ? "Add the preset of a file" : "Save as a preset"} onClose=${() => onClose()}><form class="editor tform" onSubmit=${keep}><label>Name<input class="field" name="name" ref=${af} required maxlength="60" value=${name} onInput=${e => setName(e.target.value)}/></label>
      <label>Good for<input class="field" name="good_for" maxlength="120" placeholder="Names, numbers, codes" value=${good_for} onInput=${e => setGood(e.target.value)}/></label>
      ${!file && html`<fieldset class="pl-parts"><legend>What it holds</legend>${PARTS.map(([id, label, does]) => html`<label class="tick"><input type="checkbox" name=${id} checked=${parts.includes(id)} onChange=${e => setParts(e.target.checked ? [...parts, id] : parts.filter(p => p !== id))}/><span>${label}<span class="small dim">${does}</span></span></label>`)}</fieldset>`}
      <p class="small dim">${!file && s.changes ? `Your ${plural(s.changes, "change")} that ${s.changes === 1 ? "is" : "are"} not saved yet ${s.changes === 1 ? "is" : "are"} part of it. ` : ""}Models, limits and guidance are never in a preset. One of the same name is replaced.</p>
      <div class="row end"><button type="button" class="btn" onClick=${() => onClose()}>Cancel</button><button class="btn primary" disabled=${busy || !name.trim() || !parts.length}>Save</button></div></form><//>`
}

// How many of the questions a preset finds the source for, as a bar beside that of the settings of now.
const Found = ({ t, of, now }) => t ? html`<span class="pl-found-bar"><i style=${{ width: `${t.given / Math.max(1, of) * 100}%` }}></i>${now != null && html`<s style=${{ left: `${now / Math.max(1, of) * 100}%` }}></s>`}</span><span class="num">${t.given} of ${of}</span>` : html`<span class="dim">Changes nothing here</span>`

// What a preset would change, as a table of then and now.
const Changes = ({ s, p }) => p.changes.length ? html`<table class="pl-table"><thead><tr><th>Setting</th><th>Now</th><th>With it</th></tr></thead><tbody>${p.changes.map(path => html`<tr><th scope="row">${called(path)}</th><td>${said(path, s.saved(path))}</td><td><b>${said(path, at(p.result, path) ?? s.standard(path))}</b></td></tr>`)}</tbody></table>` : html`<p>The namespace has these settings already.</p>`

function OfPreset({ s, p, set, reload }) {
  const may = can("settings.manage"), drop = () => askFirst(`Delete “${p.name}”?`, "Namespaces that loaded it keep their settings.", "Delete").then(yes => yes && act(() => settingsCall("DeletePreset", { name: p.name }), "Deleted")).then(r => {
    if (!r) return
    set({ on: "" })
    reload()
  })
  return html`<h2>${p.name}</h2><p class="dim">${p.good_for || "Nobody said what it is good for"}</p><p class="small dim">${p.built_in ? "Comes with Argus" : `Saved ${when(p.updated_at)}${p.updated_by?.id ? ` by ${p.updated_by.id}` : ""}`}. ${p.whole ? "Loading it sets all of its parts, also back to the standard." : "Loading it changes only what is listed here."}</p>
    <h3>What it changes here</h3><${Changes} s=${s} p=${p}/>
    <div class="row pl-do"><button type="button" class="btn primary" disabled=${!may || !p.changes.length} title=${may ? "" : "People who manage the settings can load it"} onClick=${() => load(p, reload)}>Load it</button><a class="btn" href=${href("compare", null, { b: p.name })}>Compare with now</a></div>
    <div class="row mt1"><button type="button" class="btn sm" onClick=${() => save(`${p.name.toLowerCase().replace(/[^a-z0-9]+/g, "-")}.json`, JSON.stringify({ name: p.name, good_for: p.good_for, parts: p.parts, settings: p.settings }, null, 2), "application/json")}>Download</button>${!p.built_in && may && html`<button type="button" class="btn sm" onClick=${drop}>Delete</button>`}</div>`
}

export function PresetsView({ query }) {
  const { state, s } = useSettings(), list = useData(() => settingsCall("ListPresets").then(d => d.presets || []), []), sets = useData(loadSets, []), set = more => goQuietly("presets", null, { ...query, ...more }), may = can("settings.manage")
  const asking = (list.data || []).filter(p => p.parts.includes("asking")).slice(0, 19).map(p => p.name), dataset = sets.data?.[0], tried = useData(() => dataset && asking.length ? tryThem(["", ...asking], dataset.id).catch(() => null) : Promise.resolve(null), [dataset?.id, asking.join("\n")])
  const [form, setForm] = useState(null), of = tried.data ? tried.data.questions.length : 0, done = name => tried.data?.presets.find(t => t.preset === name), now = done(""), all = list.data || [], best = tried.data && [...tried.data.presets].sort((a, b) => b.given - a.given || a.mean_place - b.mean_place)[0]
  const again = () => {
    list.reload()
    state.reload()
    tried.reload()
  }
  const read = async e => {
    const file = e.target.files[0]
    e.target.value = ""
    const p = file && await act(async () => JSON.parse(await file.text()))
    if (p) setForm({ file: { name: p.name || "", good_for: p.good_for || "", parts: p.parts || [], settings: p.settings || {} } })
  }
  return html`<${Loading} state=${state}>${() => html`<${Loading} state=${list}>${() => {
    const p = all.find(x => x.name === query.on) || all[0]
    return html`<${Frame} title="Presets" lede="Settings under a name. Save those you have, load others, and try them on the same questions first." s=${s} label=${p?.name} open=${!!query.on} onClose=${() => set({ on: "" })} side=${p && html`<${OfPreset} s=${s} p=${p} set=${set} reload=${again} key=${p.name}/>`}
      actions=${html`<a class="btn" href=${href("compare")}>Compare two</a>${may && html`<label class="btn">Add from a file<input class="sr" type="file" accept=".json" aria-label="File of a preset" onChange=${read}/></label><button type="button" class="btn primary" onClick=${() => setForm({})}>Save as a preset</button>`}`}>
      <${Says} n=${now && `${now.given} of ${of}`} of="sources given, as it is now">${!tried.data ? `${plural(all.length, "preset")} to choose from.${tried.loading && dataset ? " Each is being tried on the questions now." : ""}` : best.preset && best.given > now.given ? `“${best.preset}” gives the source for ${best.given} of ${plural(of, "question")}, more than the settings of now.` : "No preset gives more sources than the settings of now."} ${of > 0 && of < 30 ? "So few questions show a direction and no proof." : ""}<//>
      <div class="pl-scroll"><table class="pl-list"><thead><tr><th>Preset</th><th>Good for</th><th>Holds</th><th>Changes here</th><th>${dataset ? html`Sources given, in “${dataset.name}”` : "Sources given"}</th></tr></thead><tbody>
        <tr><th scope="row">${NOW}</th><td class="dim">${s.changes ? `${plural(s.changes, "change")} not saved yet` : "What everybody works with"}</td><td></td><td></td><td class="tally-of">${now && html`<${Found} t=${now} of=${of}/>`}</td></tr>
        ${all.map(x => html`<tr class=${x === p ? "on" : ""} key=${x.name}><th scope="row"><button type="button" class="link" aria-pressed=${x === p} onClick=${() => set({ on: x.name })}>${x.name}</button>${!x.built_in && html` <span class="small dim">yours</span>`}</th><td>${x.good_for}</td><td>${partsOf(x)}</td><td>${x.changes.length ? plural(x.changes.length, "setting") : "Nothing"}</td><td class="tally-of">${tried.data && html`<${Found} t=${done(x.name)} of=${of} now=${now?.given}/>`}</td></tr>`)}</tbody></table></div>
      <p class="small dim pl-key">${dataset && tried.data ? "Every preset that searches was just tried on these questions. No model was asked, and nothing was saved. The line is the settings of now." : dataset ? "" : html`Make a set of questions in <a class="link" href=${href("tests")}>Answer tests</a> to see which preset finds more.`}</p>
      ${form && html`<${SaveForm} s=${s} file=${form.file} onClose=${name => {
        setForm(null)
        if (!name) return
        again()
        set({ on: name })
      }}/>`}<//>`
  }}<//>`}<//>`
}

// ---- two presets on the same questions ------------------------------------------------------------------------------
// By how many places a source moved up from A to B. One that is lost counts as one place after the last that is drawn.
const moved = ([a, b], last) => (a || last + 1) - (b || last + 1)
// Each question as a line from the place of its source with A to the place with B.
function Moves({ rows, fits, last, on, onPick }) {
  const [tip, box] = useTip(), x = n => `${((n ? Math.min(n, last) : last + 1) - .5) / (last + 1) * 100}%`
  return html`<div class="pl-scroll pic"><ul class="pl-moves"><li class="head" aria-hidden="true"><span></span><span class="track"><b class="pl-good" style=${{ left: 0 }}>Given</b><b class="dim" style=${{ left: `${fits("passage") / (last + 1) * 100 }%` }}>Too far down</b></span><span></span></li>${rows.map(q => {
      const by = moved(q.places, last), [a, b] = q.places, lo = Math.min(a || last + 1, b || last + 1), hi = Math.max(a || last + 1, b || last + 1)
      return html`<li class=${on === q.id ? "on" : ""} key=${q.id}><button type="button" class="link" aria-pressed=${on === q.id} onClick=${() => onPick(q.id)}>${q.text}</button>
        <span class="track" ...${tip(q.text, `A: ${a ? `place ${a}` : "not found"}`, `B: ${b ? `place ${b}` : "not found"}`)}><i class="zone" style=${{ width: `${fits(q.kind) / (last + 1) * 100}%` }}></i>${by !== 0 && html`<i class=${`move ${by > 0 ? "up" : "down"}`} style=${{ left: x(lo), right: `calc(100% - ${x(hi)})` }}></i>`}<i class="a" style=${{ left: x(a) }}></i><i class="b" style=${{ left: x(b) }}></i></span>
        <b class=${by > 0 ? "pl-good" : by < 0 ? "pl-bad" : "dim"}>${!a && !b ? "Lost" : by > 0 ? a ? `${by} up` : "Found" : by < 0 ? b ? `${-by} down` : "Lost" : "Same"}</b></li>`
    })}<li class="head" aria-hidden="true"><span class="small dim">Place of the source in the results</span><span class="track small">${[1, 5, 10, 15, 20, 30, 40].filter(n => n <= last - 3 || n === 20 && last > 22).map(n => html`<span style=${{ left: x(n) }}>${n}</span>`)}<span style=${{ left: x(0) }}>Lost</span></span><span></span></li></ul>${box}</div>`
}

// What differs between two searches.
const KEYS = ["vector_weight", "graph_weight", "candidates", "anchors", "max_hops", "fan_out", "keep_near", "reranker"]
const differs = (a, b) => [...KEYS.map(k => [`search.${k}`, a.ranking[k], b.ranking[k]]), ["ask.passages", a.passages, b.passages]].filter(([, x, y]) => JSON.stringify(x) !== JSON.stringify(y))

const Side = ({ side, t, of, name, all, onSet }) => html`<div class=${`pl-side ${side}`}><label>${side.toUpperCase()}<select class="field" name=${side} value=${name} onChange=${e => onSet(e.target.value)}><option value="">${NOW}</option>${all.map(p => html`<option value=${p.name}>${p.name}</option>`)}</select></label>
    <p><b class="num">${t.given} of ${of}</b> <span class="dim">sources given</span></p><p><b class="num">${t.mean_place ? t.mean_place.toFixed(1) : "None"}</b> <span class="dim">mean place</span></p></div>`

export function CompareView({ query }) {
  const { state, s } = useSettings(), list = useData(() => settingsCall("ListPresets").then(d => (d.presets || []).filter(p => p.parts.includes("asking"))), []), sets = useData(loadSets, []), set = more => goQuietly("compare", null, { ...query, ...more })
  const a = query.a || "", b = query.b ?? list.data?.[0]?.name ?? "", dataset = query.set || sets.data?.[0]?.id, known = !!(list.data && sets.data)
  const found = useData(() => !known ? Promise.resolve(null) : dataset ? tryThem([a, b], dataset) : Promise.resolve({}), [a, b, dataset, known]), d = found.data, may = can("settings.manage")
  const again = () => {
    state.reload()
    list.reload()
    found.reload()
  }
  // Many questions take a while, so the page is there before the first result.
  const first = () => html`<${Frame} title="Compare presets" lede="Two presets on the same questions, by where the source of the right answer comes in the results." s=${s}>${!found.error && html`<p class="dim" role="status">Argus tries both presets on every question. With many questions this takes some seconds.</p>`}<${Loading} state=${found}>${() => null}<//><//>`
  return html`<${Loading} state=${state}>${() => html`<${Loading} state=${list}>${() => html`<${Loading} state=${sets}>${() => {
    if (!d) return first()
    if (!d.presets) return html`<${Frame} title="Compare presets" lede="Two presets on the same questions." s=${s}><${Empty} title="There are no questions to try them on"><p>Make a set of questions in <a class="link" href=${href("tests")}>Answer tests</a>. A question that names its source can be compared without a model.</p><//><//>`
    const [ta, tb] = d.presets, fits = kind => kind === "fact" ? ta.facts : Math.max(ta.passages, tb.passages), last = Math.max(20, Math.min(50, Math.max(...d.questions.flatMap(q => q.places), 0)))
    const rows = [...d.questions].sort((x, y) => Math.abs(moved(y.places, last)) - Math.abs(moved(x.places, last))), q = rows.find(x => x.id === query.on) || rows[0], up = rows.filter(x => moved(x.places, last) > 0).length, down = rows.filter(x => moved(x.places, last) < 0).length, diff = differs(ta, tb), preset = list.data.find(p => p.name === b)
    return html`<${Frame} title="Compare presets" lede="Two presets on the same questions, by where the source of the right answer comes in the results." s=${s} label="The question" open=${!!query.on} onClose=${() => set({ on: "" })} actions=${html`<button type="button" class="btn" onClick=${() => set({ a: b, b: a })}>Swap A and B</button>`}
      side=${html`${q && html`<h2>${q.text}</h2><p class="dim">${moveSaid(q, last, fits)}</p><p class="small">Looks for “${q.source}”</p><div class="row"><a class="btn sm" href=${href("explain", null, { q: q.text, src: q.source })}>Explain this question</a></div>`}
        <h3>What differs between A and B</h3>${diff.length ? html`<table class="pl-table"><thead><tr><th>Setting</th><th>A</th><th>B</th></tr></thead><tbody>${diff.map(([path, x, y]) => html`<tr><th scope="row">${called(path)}</th><td>${said(path, x)}</td><td><b>${said(path, y)}</b></td></tr>`)}</tbody></table>` : html`<p>Nothing. Both search the same way.</p>`}
        <h3>Test with</h3><div class="pl-set"><label class="pl-pick"><span>Questions</span><select class="field" name="set" value=${dataset} onChange=${e => set({ set: e.target.value, on: "" })}>${sets.data.map(x => html`<option value=${x.id}>${x.name}</option>`)}</select></label></div><p class="small dim">${d.without_source ? `${plural(d.without_source, "question")} ${d.without_source === 1 ? "names" : "name"} no source and ${d.without_source === 1 ? "is" : "are"} left out. ` : ""}${d.left_out ? `${d.left_out} more did not fit. ` : ""}<a class="link" href=${href("tests")}>Change the questions</a></p>
        <div class="row pl-do">${preset && html`<button type="button" class="btn primary" disabled=${!may || !preset.changes.length} onClick=${() => load(preset, again)}>Use B</button>`}<button type="button" class="btn" onClick=${found.reload}>Run again</button></div>${preset && html`<p class="small dim">“Use B” loads the preset for everybody in this namespace.</p>`}`}>
      <div class="pl-sides"><${Side} side="a" t=${ta} of=${rows.length} name=${a} all=${list.data} onSet=${v => set({ a: v })}/><${Side} side="b" t=${tb} of=${rows.length} name=${b} all=${list.data} onSet=${v => set({ b: v })}/><div class="pl-sum" role="status">${found.loading ? html`<span class="dim">Trying both again</span>` : html`<b class="pl-good">${up} better</b><b class="pl-bad">${down} worse</b><span class="dim">${rows.length - up - down} the same</span>`}</div></div>
      ${rows.length ? html`<${Moves} rows=${rows} fits=${fits} last=${last} on=${q.id} onPick=${id => set({ on: id })}/>` : html`<${Empty} title="No question names its source">Say for a question which words or which fact the right answer comes from.<//>`}
      <p class="small dim pl-key"><span><s class="dot a"></s>A, ${nameOf(a)}</span><span><s class="dot b"></s>B, ${nameOf(b)}</span><span>${rows.length < 30 ? `${plural(rows.length, "question")} show a direction and no proof. ` : ""}No model was asked.</span></p><//>`
  }}<//>`}<//>`}<//>`
}
const moveSaid = (q, last, fits) => {
  const [a, b] = q.places, can = b && b <= fits(q.kind) ? "so the answer can use it" : "so the answer cannot use it"
  if (!a && !b) return "Neither finds the source."
  if (a === b) return `The source is at place ${a} with both, ${can}.`
  return !b ? `The source was at place ${a}, and B loses it.` : !a ? `A does not find the source. With B it is at place ${b}, ${can}.` : `The source moved from place ${a} to ${b}, ${can}.`
}
