// Makes the live demo: argus as WebAssembly, the workbench beside it, and story.json, which holds the answers that the
// interactive parts of the pages show. They are recorded from the same program, so a page never shows an answer that
// argus does not give.
import fs from "node:fs"
import path from "node:path"
import zlib from "node:zlib"
import { build, sample, start, support, WASM } from "./engine.mjs"
import { BASE, CORE, MADE, SITE, write } from "./paths.mjs"

const OUT = path.join(SITE, "public/live")
const MISSION = "Artemis III"
const DISPUTED = "Artemis I"
const QUESTIONS = [
  ["Who is the commander of Artemis III?", "What is true now"],
  ["What was the destination of Artemis III in 2024?", "What was true on another day"],
  ["What did we believe the launch date of Artemis III was in 2021?", "What was known back then"],
  ["How did the launch date of Artemis II change over time?", "How something changed"],
  ["Which astronauts work for NASA?", "One question over every document"],
]

// What a page needs of a fact.
const fact = f => ({ id: f.id, property: f.property.label, one: f.property.cardinality === "one", value: f.object ? f.object.name : f.value,
  from: f.valid_from, to: f.valid_to, learned: f.created_at.slice(0, 10), negated: f.assertion_status !== "asserted", locked: f.locked })

// The paragraphs of a document that something was read from, joined to one text, with the marks moved along.
function marked(body, marks) {
  let text = "", start = 0
  const moved = []
  for (const line of body.split("\n")) {
    const here = marks.filter(m => m.start >= start && m.end <= start + line.length)
    if (here.length) {
      moved.push(...here.map(m => ({ ...m, start: m.start - start + text.length, end: m.end - start + text.length })))
      text += `${line}\n`
    }
    start += line.length + 1
  }
  return { body: text.trimEnd(), marks: moved }
}

// The years of one mission: its documents with the marked words, and the facts read from them.
async function years(get) {
  const { citations } = await get("ask.v1.AskService/Ask", { question: QUESTIONS[0][0] })
  const id = citations[0].subject.id
  const facts = new Map()
  const sources = []
  for (const d of (await get("knowledge.v1.SourcesService/ListSources", { limit: 200 })).items) {
    const doc = await get("knowledge.v1.SourcesService/GetSource", { id: d.id })
    const marks = doc.evidence.map(e => ({ ...e, facts: e.facts.filter(f => doc.facts[f].subject.id === id) })).filter(e => e.facts.length)
    if (!marks.length) continue
    for (const m of marks) for (const f of m.facts) if (!facts.has(f) || d.date < facts.get(f).date) facts.set(f, { ...fact(doc.facts[f]), source: d.id, date: d.date })
    sources.push({ id: d.id, title: d.title, date: d.date, ...marked(doc.body, marks) })
  }
  const { lanes } = await get("knowledge.v1.HistoryService/GetTimeline", { entity_id: id })
  for (const b of lanes.flatMap(l => l.bars)) if (facts.has(b.id)) Object.assign(facts.get(b.id), { from: b.valid_from, to: b.valid_to })
  const told = sources.filter(s => [...facts.values()].some(f => f.source === s.id))
  return { subject: MISSION, sources: told.sort((a, b) => a.date.localeCompare(b.date)), facts: [...facts.values()] }
}

// One question with its answer and the quotes under it.
async function answer(get, [question, label]) {
  const a = await get("ask.v1.AskService/Ask", { question })
  if (a.status !== "answered") throw new Error(`"${question}" has no answer`)
  return { label, question, answer: a.answer, compare: a.compare && a.compare.text, lanes: a.timeline ? a.timeline.lanes : [],
    citations: a.citations.map(c => ({ n: c.n, text: c.text, locked: c.locked, quote: c.evidence[0].quote, title: c.evidence[0].doc_title, speaker: c.evidence[0].speaker })) }
}

// Two sources that disagree.
async function dispute(get) {
  const v = (await get("review.v1.TeamService/ListConflicts")).values.find(c => c.subject.name === DISPUTED)
  return { subject: v.subject.name, property: v.property.label, sides: v.facts.map(f => ({ value: f.value,
    quote: f.evidence[0].quote, title: f.evidence[0].doc_title, speaker: f.evidence[0].speaker })) }
}

// What was on record about one thing, on both time axes. only keeps the values that a word is in.
async function plane(get, subject, property, label, only = "") {
  const { citations } = await get("ask.v1.AskService/Ask", { question: `What do we know about ${subject}?` })
  const id = citations.map(c => c.subject).find(s => s.name === subject).id
  const { rects } = await get("knowledge.v1.HistoryService/GetPlane", { entity_id: id, property_id: property })
  const day = t => t && t.slice(0, 10)
  const out = []
  for (const r of rects.filter(r => r.state !== "rejected" && r.value.includes(only)).sort((a, b) => a.tx_from.localeCompare(b.tx_from))) {
    // a source that only says it again adds nothing to the map
    const before = out.find(o => o.value === r.value && o.from === r.valid_from && o.to === r.valid_to && o.until === day(r.tx_from))
    if (before) before.until = day(r.tx_to)
    else out.push({ value: r.value, from: r.valid_from, to: r.valid_to, known: day(r.tx_from), until: day(r.tx_to) })
  }
  return { subject, label, rects: out }
}

async function record() {
  const request = await start()
  const namespace = await sample(request)
  const get = (call, body) => request(`/argus.${call}`, body, namespace)
  const answers = []
  for (const q of QUESTIONS) answers.push(await answer(get, q))
  const story = { today: new Date().toISOString().slice(0, 10), years: await years(get), answers, dispute: await dispute(get),
    planes: [await plane(get, MISSION, "destination", "destination"), await plane(get, "Artemis II", "backupCrew", "Canadian backup", "Gibbons")] }
  write(path.join(MADE, "story.json"), JSON.stringify(story, null, 1))
  console.log(`recorded ${story.years.facts.length} facts and ${answers.length} answers`)
}

// The workbench, with addresses that work in any folder and the bridge that sends its requests to the program.
function workbench() {
  fs.cpSync(path.join(CORE, "workbench/app"), path.join(OUT, "app"), { recursive: true })
  const scripts = fs.readdirSync(path.join(OUT, "app/js")).map(f => `js/${f}`)
  for (const f of ["index.html", ...scripts]) {
    const file = path.join(OUT, "app", f)
    fs.writeFileSync(file, fs.readFileSync(file, "utf8").replace(/(["'`])\/app\//g, "$1./").replace(/"\/docs\/(?:([a-z-]+)\.html)?/g, (_, guide) => `"${BASE}docs/${guide ? `${guide}/` : ""}`))
  }
  const file = path.join(OUT, "app/index.html")
  const html = fs.readFileSync(file, "utf8")
  fs.writeFileSync(file, html.replace("<head>", '<head>\n<script src="../bridge.js"></script>'))
}

fs.rmSync(OUT, { recursive: true, force: true })
if (!process.env.KEEP_WASM || !fs.existsSync(WASM)) build()
workbench()
for (const f of ["bridge.js", "worker.js"]) write(path.join(OUT, f), fs.readFileSync(path.join(SITE, "playground", f)))
write(path.join(OUT, "wasm_exec.js"), fs.readFileSync(support()))
const packed = zlib.gzipSync(fs.readFileSync(WASM), { level: 9 })
write(path.join(OUT, "argus.wasm.gz"), packed)
write(path.join(MADE, "live.json"), JSON.stringify({ bytes: packed.length }))
console.log(`live demo: ${(packed.length / 1e6).toFixed(1)} MB to download`)
await record()
process.exit(0)
