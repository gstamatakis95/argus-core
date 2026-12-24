// Makes the live demo: argus as WebAssembly, the workbench beside it, and story.json, which holds the answers that the
// interactive parts of the pages show. They are recorded from the same program, so a page never shows an answer that
// argus does not give.
import fs from "node:fs"
import path from "node:path"
import zlib from "node:zlib"
import { build, sample, start, support, WASM } from "./engine.mjs"
import { BASE, CORE, MADE, SITE, write } from "./paths.mjs"

const OUT = path.join(SITE, "public/live")
const COMPANY = "Juniper Labs"
const DISPUTED = "Brightwater Energy"
const QUESTIONS = [
  ["Which plan is Juniper Labs on?", "What is true now"],
  ["Which plan was Juniper Labs on in {250}?", "What was true on another day"],
  ["What did we believe the contract value of Saffron Hotels was in {235}?", "What you believed before a correction"],
  ["How did the seat count of Brightwater Energy change over time?", "How something changed"],
  ["Which accounts use Live Dashboards?", "One question over every customer"],
]

// The month so many days ago, as the tour of the sample writes it.
const month = days => new Date(Date.now() - days * 864e5).toLocaleDateString("en-GB", { month: "long", year: "numeric", timeZone: "UTC" })

// What a page needs of a fact.
const fact = f => ({ id: f.id, property: f.property.label, one: f.property.cardinality === "one", value: f.object ? f.object.name : f.value,
  from: f.valid_from, to: f.valid_to, learned: f.created_at.slice(0, 10), negated: f.assertion_status !== "asserted", locked: f.locked })

// The year of one customer: its sources with the marked words, and the facts read from them.
async function year(get) {
  const { citations } = await get(`/ask?q=${encodeURIComponent(`Which plan is ${COMPANY} on?`)}`)
  const id = citations[0].subject.id
  const facts = new Map()
  const sources = []
  for (const d of (await get("/ui/documents?limit=200")).items) {
    const doc = await get(`/ui/documents/${d.id}`)
    const marks = doc.evidence.map(e => ({ ...e, facts: e.facts.filter(f => doc.facts[f].subject.id === id) })).filter(e => e.facts.length)
    if (!marks.length) continue
    for (const m of marks) for (const f of m.facts) facts.set(f, { ...fact(doc.facts[f]), source: d.id, start: m.start, end: m.end })
    sources.push({ id: d.id, title: d.title, call: d.source_type === "transcript", date: d.date, body: doc.body, marks })
  }
  const { lanes } = await get(`/temporal/timeline/${id}`)
  for (const b of lanes.flatMap(l => l.bars)) if (facts.has(b.id)) Object.assign(facts.get(b.id), { from: b.valid_from, to: b.valid_to })
  return { company: COMPANY, sources: sources.sort((a, b) => a.date.localeCompare(b.date)), facts: [...facts.values()] }
}

// One question with its answer and the quotes under it.
async function answer(get, [text, label]) {
  const question = text.replace(/\{(\d+)\}/, (_, d) => month(Number(d)))
  const a = await get(`/ask?q=${encodeURIComponent(question)}`)
  if (a.status !== "answered") throw new Error(`"${question}" has no answer`)
  return { label, question, answer: a.answer, compare: a.compare && a.compare.text, lanes: a.timeline ? a.timeline.lanes : [],
    citations: a.citations.map(c => ({ n: c.n, text: c.text, locked: c.locked, quote: c.evidence[0].quote, title: c.evidence[0].doc_title, speaker: c.evidence[0].speaker })) }
}

// Two sources that disagree.
async function dispute(get) {
  const v = (await get("/ui/team/conflicts")).values.find(c => c.subject.name === DISPUTED)
  return { subject: v.subject.name, property: v.property.label, sides: v.facts.map(f => ({ value: f.value,
    quote: f.evidence[0].quote, title: f.evidence[0].doc_title, speaker: f.evidence[0].speaker })) }
}

// What was believed about one value, on both time axes.
async function plane(get, company, property, label) {
  const { citations } = await get(`/ask?q=${encodeURIComponent(`What do we know about ${company}?`)}`)
  const id = citations.map(c => c.subject).find(s => s.name === company).id
  const { rects } = await get(`/temporal/plane/${id}/${property}`)
  const day = t => t && t.slice(0, 10)
  const money = v => v.replace(/^(\d+)\.00 USD$/, (_, n) => `$${Number(n).toLocaleString("en-US")}`)
  return { company, label, rects: rects.filter(r => r.state !== "rejected").map(r => ({ value: money(r.value),
    from: r.valid_from, to: r.valid_to, known: day(r.tx_from), until: day(r.tx_to), by: r.author_kind === "human" ? r.author : "" })) }
}

async function record() {
  const request = await start()
  const namespace = await sample(request)
  const get = url => request("GET", url, { namespace })
  const answers = []
  for (const q of QUESTIONS) answers.push(await answer(get, q))
  const story = { today: new Date().toISOString().slice(0, 10), year: await year(get), answers, dispute: await dispute(get),
    planes: [await plane(get, COMPANY, "subscribesTo", "plan"), await plane(get, "Saffron Hotels", "contractValue", "contract value")] }
  write(path.join(MADE, "story.json"), JSON.stringify(story, null, 1))
  console.log(`recorded ${story.year.facts.length} facts and ${answers.length} answers`)
}

// The workbench, with addresses that work in any folder and the bridge that sends its requests to the program.
function workbench() {
  fs.cpSync(path.join(CORE, "workbench/app"), path.join(OUT, "app"), { recursive: true })
  const scripts = fs.readdirSync(path.join(OUT, "app/js")).map(f => `js/${f}`)
  for (const f of ["index.html", ...scripts]) {
    const file = path.join(OUT, "app", f)
    fs.writeFileSync(file, fs.readFileSync(file, "utf8").replace(/(["'`])\/app\//g, "$1./").replace('"/docs/"', `"${BASE}docs/"`))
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
