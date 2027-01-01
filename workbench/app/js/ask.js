// Ask the graph: a question in plain words, an answer whose every sentence points at numbered facts, and beside
// it those facts with the words of their sources. The answer also says how the question was read (which
// entities, which property, which day in the world, which moment of our knowledge) and lets a person change it.
import { cost, html, useState, useEffect, useRef, useCallback, bus, useData, useOutside, href, timeView, Status, Conf, Quote, toast, Empty, factHref, can, askCall, endOf, ModelPick, Waiting } from "./ui.js"
import { PageHead } from "./parts.js"
import { FactHistory } from "./changelog.js"
import { SaveAsTest } from "./tests.js"
import { GuideButton } from "./guidance.js"
import { patience, Tune } from "./search.js"

const DAY = 86400000
const ms = v => (v ? new Date(v.length === 10 ? v + "T00:00:00Z" : v).getTime() : null)
const MON = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"]
const day = v => {
  if (!v) return ""
  const d = new Date(ms(v))
  return `${d.getUTCDate()} ${MON[d.getUTCMonth()]} ${d.getUTCFullYear()}`
}   // the same form the answer text uses
const span = c => (c.valid_from && c.valid_to ? `${day(c.valid_from)} to ${day(c.valid_to)}` : c.valid_from ? `since ${day(c.valid_from)}` : c.valid_to ? `until ${day(c.valid_to)}` : "no dates known")
const KEY = "argus.ask"
const load = () => { try { return JSON.parse(sessionStorage.getItem(KEY) || "[]") } catch { return [] } }
const save = turns => { try { sessionStorage.setItem(KEY, JSON.stringify(turns.filter(t => t.a).slice(-20))) } catch { /* full or blocked: the conversation just does not survive a reload */ } }
// The conversation, kept here and not in the screen: an answer that a model is still working on also arrives while
// somebody looks at another screen. After a reload nobody waits for it any more, and the answer by rules stays.
let turns = load().map(t => ({ ...t, rewriting: false }))
const setTurns = fn => {
  turns = fn(turns)
  save(turns)
  bus.emit("ask")
}
// Whoever signs in next may be another person, also when an answer still arrives after the session has ended.
bus.on("auth", () => setTurns(() => []))
// What stops the call that a question waits for, by the id of the question.
const stops = new Map()
const stop = id => stops.get(id)?.abort()
const patch = (id, p) => setTurns(ts => ts.map(t => (t.id === id ? { ...t, ...p } : t)))
// The ways to ask that answer with many sources in groups. They cost nothing.
const SURVEYS = ["overview", "themes"]
const writerPref = { get: () => ["model", "reflect", "overview", "themes"].find(w => w === localStorage.getItem("argus.ask.writer")) || "rules", set: v => localStorage.setItem("argus.ask.writer", v) }
// Whether a model judges what they find, which costs.
const judgePref = { get: () => localStorage.getItem("argus.ask.judge") === "on", set: on => localStorage.setItem("argus.ask.judge", on ? "on" : "off") }

// ---- answer text: **bold**, [n] citations, "- " lists ------------------------------------------------------
// flash takes a person to the card of a source.
const flash = (turn, n) => {
  const el = document.getElementById(`ev-${turn}-${n}`)
  if (!el) return
  el.scrollIntoView({ block: "nearest", behavior: "smooth" })
  el.classList.remove("flash")
  void el.offsetWidth
  el.classList.add("flash")
}
function Inline({ text, turn, hot, setHot, show }) {
  return text.split(/(\*\*[^*]+\*\*|\[\d+\])/).filter(Boolean).map(part => {
    if (part.startsWith("**")) return html`<b>${part.slice(2, -2)}</b>`
    const m = /^\[(\d+)\]$/.exec(part)
    if (!m) return part
    const n = +m[1]
    return html`<button class="cite ${hot === n ? "hot" : ""}" aria-label="Source ${n}" title="Show the fact and its quotes"
      onMouseEnter=${() => setHot(n)} onMouseLeave=${() => setHot(null)} onFocus=${() => setHot(n)} onBlur=${() => setHot(null)}
      onClick=${() => {
        if (!show) return flash(turn, n)
        show(n)
        setTimeout(() => flash(turn, n))   // once its group is on the page
      }}>${n}</button>`
  })
}
function Prose({ text, ...rest }) {
  const blocks = []
  for (const line of (text || "").split("\n")) {
    if (!line.trim()) continue
    if (line.startsWith("- ")) {
      const last = blocks[blocks.length - 1]
      if (last && last.list) last.list.push(line.slice(2))
      else blocks.push({ list: [line.slice(2)] })
    }
    else blocks.push({ p: line })
  }
  return blocks.map(b => b.list ? html`<ul>${b.list.map(x => html`<li><${Inline} text=${x} ...${rest}/></li>`)}</ul>` : html`<p><${Inline} text=${b.p} ...${rest}/></p>`)
}

// An overview: what was read, then one part for each group. The sources of the group that is picked stand beside it, since
// all of them together can be hundreds. When a model judged the groups, the answer is its text, and each group lists the
// points that the model read there.
function Overview({ a, picked, pick, ...rest }) {
  const judged = a.overview.weighed > 0
  const [head, ...parts] = judged ? [a.answer] : a.answer.split("\n\n")
  const lines = k => (parts[k] || "").split("\n").filter(x => x.startsWith("- ") && !/^- And \d+ more\.$/.test(x))
  const of = (n, one) => n ? `${n} ${one}${n === 1 ? "" : "s"}` : ""
  const points = g => g.points.map(p => `- ${p.text.replace(/^- |\.$/g, "")}${p.citations.map(n => ` [${n}]`).join("")}.`)
  return html`<${Prose} text=${head} ...${rest}/>
    ${judged && html`<h3 class="ak-from">Put together from</h3>`}
    <ol class="ak-groups">${a.overview.groups.map((g, k) => html`<li key=${k} class=${picked === k ? "on" : ""}>
      <h3>${g.entities.length ? g.entities.map((e, i) => html`${i ? ", " : ""}<a class="name" href=${href("entities", e.id)}>${e.name}</a>`) : g.theme_id ? html`<a class="name" href=${href("themes", g.theme_id)}>${g.name}</a>` : g.name}</h3>
      <span class="faint small">${[of(g.facts, "fact"), of(g.passages, "passage")].filter(Boolean).join(" and ")} from ${of(g.documents, "document")}${g.theme_id || judged ? `, score ${g.score} of 100` : ""}${g.theme_id ? `, a theme of ${g.size} entities` : ""}</span>
      <${Prose} text=${(judged ? points(g) : lines(k)).join("\n")} ...${rest}/>
      <button class="btn sm" aria-pressed=${picked === k} onClick=${() => pick(k)}>${g.citations.length === 1 ? "Show the source" : `Show all ${g.citations.length} sources`}</button></li>`)}</ol>`
}

// The statements of Reflect. What a source says stands plain. What the model concluded, and what nothing on record says,
// is marked.
const SAID = { concluded: ["concluded", "No source says this. The model worked it out from the numbered ones."], missing: ["not on record", "The question needs this, and nothing that was found says it."] }
function Statements({ list, ...rest }) {
  return html`<ul class="said">${list.map(x => html`<li class=${x.kind}><${Inline} text=${x.text.replace(/^- /, "") + x.sources.map(n => ` [${n}]`).join("")} ...${rest}/>
    ${SAID[x.kind] && html` <span class="mark" title=${SAID[x.kind][1]}>${SAID[x.kind][0]}</span>`}</li>`)}</ul>`
}

// ---- how the question was read ------------------------------------------------------------------------------
const SOURCE = { question: "read from your question", "time bar": "from the time bar at the top", you: "set by you", default: "nothing else was asked for" }
function ScopeChip({ axis, value, onAsk }) {
  const [open, setOpen] = useState(false), [v, setV] = useState("")
  const ref = useRef()
  useOutside(ref, open, () => setOpen(false))
  const world = axis === "valid"
  const moved = !!(value.at || value.from || value.to)
  const label = world ? (value.at ? day(value.at) : value.label) : value.at ? day(value.at) : value.from ? value.label : "now"
  const why = SOURCE[value.source] || value.source
  return html`<span class="scope-chip ${moved ? "moved" : ""}" ref=${ref}>
    <button aria-expanded=${open} onClick=${() => {
      setV(value.at ? value.at.slice(0, 10) : "")
      setOpen(!open)
    }} title=${world ? "The day in the world this answer is about" : "The moment of our knowledge this answer is read from"}>
      ${world ? html`<svg width="13" height="13" viewBox="0 0 14 14" aria-hidden="true"><circle cx="7" cy="7" r="5.6" fill="none" stroke="currentColor" stroke-width="1.4"/><path d="M1.6 7h10.8M7 1.4c-2.6 2.9-2.6 8.3 0 11.2M7 1.4c2.6 2.9 2.6 8.3 0 11.2" fill="none" stroke="currentColor" stroke-width="1.2"/></svg>`
        : html`<svg width="13" height="13" viewBox="0 0 14 14" aria-hidden="true"><path d="M2 2.5h7.2a2.3 2.3 0 0 1 2.3 2.3v7H4.3A2.3 2.3 0 0 1 2 9.5z" fill="none" stroke="currentColor" stroke-width="1.4"/><path d="M4.6 5.4h4.2M4.6 7.8h2.8" stroke="currentColor" stroke-width="1.2"/></svg>`}
      <span class="ak-k">${world ? "World" : "Known"}</span><b>${label}</b></button>
    ${open && html`<div class="scope-pop panel">
      <b>${world ? "The day in the world" : "What we knew by the end of"}</b>
      <span class="faint small">${world ? "Facts are read as they held on this day." : "Facts are read as the knowledge base held them then, before later sources and corrections."} Now: ${label}, ${why}.</span>
      <input class="field" type="date" value=${v} onInput=${e => setV(e.target.value)} aria-label=${world ? "Day in the world" : "Day of knowledge"}/>
      <div class="row"><button class="btn sm primary" disabled=${!v} onClick=${() => {
        setOpen(false)
        onAsk(axis, v)
      }}>Ask again for this day</button>
        ${moved && html`<button class="btn sm" onClick=${() => {
          setOpen(false)
          onAsk(axis, "")
        }}>Ask again for now</button>`}</div>
    </div>`}
  </span>`
}

function Reading({ a, onRescope }) {
  const i = a.interpretation
  return html`<div class="reading" aria-label="How the question was read">
    <span class="ak-lbl">Read as</span>
    ${i.entities.map(e => html`<a class="tok ent" href=${href("entities", e.id)} title="Entity${e.class ? " of class " + e.class : ""}${i.carried ? ", carried over from the question before" : ""}">${e.name}</a>`)}
    ${i.properties.map(p => html`<a class="tok prop" href=${href("ontology", p.id)} title="Property in the schema">${p.label}</a>`)}
    ${i.classes.map(c => html`<a class="tok cls" href=${href("ontology", c.id)} title="Class in the schema">${c.label}</a>`)}
    ${i.filter && html`<span class="tok">${i.filter.label}</span>`}
    ${i.intent !== "lookup" && html`<span class="tok">${i.intent === "history" ? "over time" : "what changed"}</span>`}
    ${!i.entities.length && !i.properties.length && !i.classes.length && html`<span class="faint small">no entity or property recognised</span>`}
    ${a.status === "partial" && html`<span class="tag flag" title="The notes below say what is missing">Partial answer</span>`}
    <span class="grow"></span>
    <${ScopeChip} axis="valid" value=${i.valid} onAsk=${onRescope}/>
    <${ScopeChip} axis="known" value=${i.known} onAsk=${onRescope}/>
  </div>`
}

// ---- the answer inside its timeline ----------------------------------------------------------------------------
function Strip({ tl, hot, setHot }) {
  const box = useRef(), [w, setW] = useState(620)
  useEffect(() => {
    const f = () => box.current && setW(Math.max(320, box.current.clientWidth))
    f()
    addEventListener("resize", f)
    return () => removeEventListener("resize", f)
  }, [])
  const bars = tl.lanes.flatMap(l => l.bars), now = ms(tl.today), at = ms(tl.at)
  let lo = Math.min(...bars.map(b => ms(b.valid_from) ?? ms(b.valid_to)), at ?? now), hi = Math.max(now, at ?? now, ...bars.map(b => ms(b.valid_to) ?? ms(b.valid_from)))
  hi = Math.min(hi, Math.max(...bars.map(b => ms(b.valid_to) ?? ms(b.valid_from)), at ?? 0) + 75 * DAY)   // do not let a long quiet stretch up to today squeeze the bars
  const pad = Math.max(6 * DAY, (hi - lo) * 0.04)
  lo -= pad
  hi += pad
  const L = 112, R = 10, x = v => L + (v - lo) * (w - L - R) / Math.max(1, hi - lo), row = 24
  const ticks = []
  {
    const d = new Date(lo)
    d.setUTCDate(1)
    d.setUTCHours(0, 0, 0, 0)
    const step = Math.max(1, Math.ceil((hi - lo) / DAY / 30 / Math.max(2, Math.floor(w / 96))))
    for (let k = 0; k < 200 && d.getTime() <= hi; k++) {
      if (d.getTime() >= lo) ticks.push(d.getTime())
      d.setUTCMonth(d.getUTCMonth() + step)
    }
  }
  let y = 18
  const rows = []
  for (const l of tl.lanes) {
    const tracks = []
    for (const b of l.bars) {
      const s = ms(b.valid_from) ?? lo, e = ms(b.valid_to) ?? hi
      let k = tracks.findIndex(end => end <= s)
      if (k < 0) {
        k = tracks.length
        tracks.push(0)
      }
      tracks[k] = e
      b._k = k
    }
    rows.push({ l, y, n: tracks.length })
    y += tracks.length * row + 6
  }
  return html`<figure class="strip" ref=${box}>
    <svg width=${w} height=${y + 14} role="img" aria-label="The answer on a timeline of the days of the world">
      ${ticks.map(v => html`<g><line x1=${x(v)} x2=${x(v)} y1="13" y2=${y} class="ak-grid"/><text x=${x(v) + 3} y="9" class="ak-tick">${MON[new Date(v).getUTCMonth()]} ${String(new Date(v).getUTCFullYear()).slice(2)}</text></g>`)}
      ${rows.map(({ l, y: ry }) => html`<g>
        <text x="0" y=${ry + 15} class="ak-lane"><title>${l.subject}: ${l.property}</title>${l.property.length > 16 ? l.property.slice(0, 15) + "…" : l.property}</text>
        ${l.bars.map(b => {
          const x1 = x(ms(b.valid_from) ?? lo), x2 = x(Math.min(ms(b.valid_to) ?? hi, hi)), bw = Math.max(3, x2 - x1 - 1), by = ry + b._k * row, room = Math.floor((bw - 8) / 6.4)
          return html`<g class="ak-bar ${b.cited ? "cited" : ""} ${b.stance !== "asserted" ? "neg" : ""} ${b.valid_to ? "" : "open"}">
            <title>${b.stance === "negated" ? "Denied: " : b.stance && b.stance !== "asserted" ? `Only ${b.stance}: ` : ""}${b.value}, ${span(b)}</title>
            <rect x=${x1} y=${by + 2} width=${bw} height=${row - 6} rx="3"/>
            ${room >= 3 && html`<text x=${x1 + 5} y=${by + 15}>${b.value.length > room ? b.value.slice(0, room - 1) + "…" : b.value}</text>`}</g>`
        })}</g>`)}
      ${now >= lo && now <= hi && html`<g><line x1=${x(now)} x2=${x(now)} y1="13" y2=${y} class="ak-now"/><text x=${x(now) - 3} y=${y + 11} class="ak-tick" text-anchor="end">today</text></g>`}
      ${at && html`<g><line x1=${x(at)} x2=${x(at)} y1="13" y2=${y} class="asked"/><text x=${x(at) + 4} y=${y + 11} class="ak-tick asked">asked: ${day(tl.at)}</text></g>`}
    </svg>
    <figcaption class="faint small">${tl.lanes[0].subject} along the days of the world${tl.known_at ? `, as known on ${day(tl.known_at)}` : ""}. Solid bars are the facts this answer cites.</figcaption>
  </figure>`
}

// ---- one cited fact with its quotes -----------------------------------------------------------------------------
const ROLE = { today: "today", context: "nearest on record" }
function Evidence({ c, turn, hot, setHot }) {
  const [hist, setHist] = useState(false)
  if (c.kind === "passage") return html`<li class="ev passage ${hot === c.n ? "hot" : ""}" id=${`ev-${turn}-${c.n}`} onMouseEnter=${() => setHot(c.n)} onMouseLeave=${() => setHot(null)}>
    <span class="ak-n">${c.n}</span><div><div class="head"><b>${c.text}</b><span class="role">source text, not a fact</span></div>
      ${c.evidence.map(e => html`<${Quote} ev=${e}/>`)}</div></li>`
  if (c.kind === "summary" || c.kind === "inferred" || c.kind === "document") return html`<li class="ev ${c.kind} ${hot === c.n ? "hot" : ""}" id=${`ev-${turn}-${c.n}`} onMouseEnter=${() => setHot(c.n)} onMouseLeave=${() => setHot(null)}>
    <span class="ak-n">${c.n}</span><div><div class="head"><span>${c.text}</span><span class="role">${{ summary: "summary of facts", document: "from a live document" }[c.kind] || "follows by logic, not said"}</span></div>
      ${c.reason && html`<p class="faint small">${c.reason}</p>`}
      ${c.evidence.map(e => html`<${Quote} ev=${{ ...e, context: null }}/>`)}
      ${c.kind === "summary" && html`<div class="acts small"><a class="link" href=${href("entities", c.id)}>Open the entity</a></div>`}
      ${c.kind === "document" && html`<div class="acts small"><a class="link" href=${href("live", c.id.split("/")[0])}>Open the document</a></div>`}</div></li>`
  return html`<li class="ev ${c.role} ${hot === c.n ? "hot" : ""}" id=${`ev-${turn}-${c.n}`} onMouseEnter=${() => setHot(c.n)} onMouseLeave=${() => setHot(null)}>
    <span class="ak-n">${c.n}</span>
    <div>
      <div class="head"><span class="triple">
        ${c.subject ? html`<a class="name" href=${href("entities", c.subject.id)}>${c.subject.name}</a>` : html`<span class="faint">unknown</span>`}
        <a class="p" href=${href("ontology", c.property.id)}>${c.property.label}</a>
        ${c.object ? html`<a class="name" href=${href("entities", c.object.id)}>${c.object.name}</a>` : html`<span class="v">${c.value}</span>`}
        ${c.stance && c.stance !== "asserted" && html`<span class="tag ${c.stance}">${c.stance === "negated" ? "denied" : c.stance}</span>`}</span>
        ${ROLE[c.role] && html`<span class="role">${ROLE[c.role]}</span>`}</div>
      <div class="meta small">
        <span title="When this held in the world">${span(c)}</span>
        ${c.learned_at && html`<span class="faint" title="When the knowledge base first held this fact">learned ${day(c.learned_at)}</span>`}
        <${Status} status=${c.review}/><${Conf} value=${c.confidence}/>
        ${c.state === "pending" && html`<span class="tag">held for review</span>`}
      </div>
      ${c.evidence.length ? c.evidence.map(e => html`<${Quote} ev=${{ ...e, context: null }} factId=${c.id}/>`) : html`<p class="faint small mt1">A person entered this fact. It has no source quote.</p>`}
      <div class="acts small">
        ${c.evidence_count > c.evidence.length && html`<span class="faint">${c.evidence_count - c.evidence.length} more ${c.evidence_count - c.evidence.length === 1 ? "quote" : "quotes"}</span>`}
        <button class="link" onClick=${() => setHist(true)}>Changelog</button>
        <a class="link" href=${factHref(c.id)}>Open the fact</a></div>
    </div>
    ${hist && html`<${FactHistory} id=${c.id} onClose=${() => setHist(false)}/>`}
  </li>`
}

// ---- one step of how the answer was found ---------------------------------------------------------------------------
const TOOL = { first_look: "Looked at every kind of source", search_facts: "Searched facts", search_passages: "Searched passages", read_entity: "Read one entity", read_around: "Read around source", answer: "Gave the answer" }
function Step({ r }) {
  const took = r.ms != null ? ` in ${Math.round(r.ms)} ms` : ""
  if (r.step === "model") return html`<li><b>Round ${r.round}: asked ${r.model || "the model"}</b> ${r.input_tokens} tokens read, ${r.output_tokens} written${r.cost_usd ? `, ${cost(r.cost_usd)}` : ""}${took}</li>`
  if (r.step === "weigh") return html`<li><b>A model judged</b> ${r.groups} of what was found: ${r.found} ${r.found === 1 ? "helps" : "help"}</li>`
  if (r.step === "reflect") {
    const args = r.tool === "answer" ? "" : Object.values(r.args || {}).join(", ")
    return html`<li><b>${r.round ? `Round ${r.round}: ` : ""}${TOOL[r.tool] || r.tool}</b> ${args}${r.failed ? html` <span class="faint">sent back: ${r.failed}</span>` : r.found != null ? `: ${r.found} found` : ""}${took}</li>`
  }
  const name = { facts: "Read facts", "hybrid search": "Hybrid search", summaries: "Read summaries", logic: "Worked out by logic", documents: "Read live documents" }[r.step] || "Read versions"
  return html`<li><b>${name}</b>
    ${r.step === "facts" ? ` ${r.entity_id ? "of one entity" : r.property_id ? "of one property" : r.class_id ? "of one class" : "of the whole graph"}, world ${r.valid_at ? day(r.valid_at) : "any day"}, known ${r.tx_at ? day(r.tx_at) : "now"}` : ""}
    ${r.retrievers ? " " + r.retrievers.map(x => `${x.retriever} ${x.hits}`).join(", ") + ", fused by rank" : ""}${r.from?.length && r.ranking ? `, up to ${r.ranking.max_hops || "no"} ${r.ranking.max_hops === 1 ? "link" : "links"} from ${r.from.map(x => x.name).join(", ")}` : ""}: ${r.found} found${took}</li>`
}

// ---- one question and its answer ---------------------------------------------------------------------------------
function Turn({ t, onAsk, last }) {
  const [hot, setHot] = useState(null), [part, setPart] = useState(0), [trace, setTrace] = useState(false), [keep, setKeep] = useState(false)
  const ref = useRef()
  useEffect(() => { if (last && ref.current) ref.current.scrollIntoView({ block: t.a ? "nearest" : "end", behavior: "smooth" }) }, [last, !!t.a])
  const a = t.a, groups = a && a.overview ? a.overview.groups : []
  const cited = groups.length ? a.citations.filter(c => groups[part].citations.includes(c.n)) : a ? a.citations : []
  // The card of a source may be in another group, which has to be on the page before somebody can be taken to it.
  const show = groups.length ? n => setPart(Math.max(0, groups.findIndex(g => g.citations.includes(n)))) : null
  const rescope = (axis, v) => {
    const i = a.interpretation
    const next = { world: i.valid.at || "now", known_at: i.known.at || "now" }
    if (axis === "valid") next.world = v || "now"
    else {
      next.known_at = v || "now"
      if (String(i.valid.source).startsWith("same day") || !i.valid.at) next.world = v || "now"
    }   // the world on the day of the knowledge
    onAsk(t.q, a.overview ? { ...next, mode: a.overview.levels?.length ? "themes" : "overview" } : next)
  }
  const moveAll = () => {
    const i = a.interpretation
    timeView.set({ valid_at: i.valid.at || "", tx_at: i.known.at || "" })
    toast("Every screen now shows this point in time. The clock in the top bar goes back to now.")
  }
  const copy = () => {
    const text = `${t.q}\n\n${a.answer.replace(/\*\*/g, "")}${a.compare ? "\n\nToday: " + a.compare.text.replace(/\*\*/g, "") : ""}\n\n` +
      a.citations.map(c => `[${c.n}] ${c.text}${c.kind === "fact" ? ` (${span(c)})` : ""}\n` + c.evidence.map(e => `    “${e.quote}” (${e.doc_title})`).join("\n")).join("\n")
    navigator.clipboard.writeText(text).then(() => toast("Answer and sources copied"), () => toast("Could not copy", true))
  }
  return html`<article class="ak-turn" ref=${ref}>
    <h2 class="q">${t.q}</h2>
    ${t.error && html`<${Empty} title=${endOf(t, "That did not work")} bad>${t.error}<//>`}
    ${!a && !t.error && html`<div class="panel ans loading" aria-busy="true"><div class="sk w60"></div><div class="sk w90"></div><div class="sk w40"></div><span class="faint small">Reading the graph</span><${Waiting} what="Looking for an answer" onStop=${() => stop(t.id)}/></div>`}
    ${a && html`<div class="ak-cols ${a.citations.length ? "" : "solo"}">
      <section class="panel ans ${a.status}">
        <${Reading} a=${a} onRescope=${rescope}/>
        <div class="prose">${groups.length ? html`<${Overview} a=${a} picked=${part} pick=${setPart} turn=${t.id} hot=${hot} setHot=${setHot} show=${show}/>` : a.statements.length ? html`<${Statements} list=${a.statements} turn=${t.id} hot=${hot} setHot=${setHot}/>` : html`<${Prose} text=${a.answer} turn=${t.id} hot=${hot} setHot=${setHot}/>`}</div>
        ${a.broad && !t.rewriting && html`<div class="ak-broad"><span>This question names nothing on record. An overview reads many more sources and shows them in groups, at no cost.</span>
          <button class="btn" onClick=${() => onAsk(t.q, { mode: "overview" })}>See an overview</button></div>`}
        ${a.ambiguous.length > 0 && html`<div class="pick">${a.ambiguous[0].options.map(o => html`<button class="btn" onClick=${() => onAsk(t.q.replace(a.ambiguous[0].text, o.name))}>
          <b>${o.name}</b><span class="faint small">${o.class || ""}</span></button>`)}</div>`}
        ${a.interpretation.entity_list.length > 0 && html`<div class="pick">${a.interpretation.entity_list.map(e => html`<a class="btn sm" href=${href("entities", e.id)}>${e.name}</a>`)}</div>`}
        ${a.more && html`<p class="small"><a class="link" href=${a.more.entity_id ? href("entities", a.more.entity_id) : href("facts", null, { property_id: a.more.property_id })}>And ${a.more.count} more. See them all</a></p>`}
        ${a.compare && html`<div class="ak-today ${a.compare.same ? "same" : ""}"><span class="ak-lbl">Today</span><div><${Prose} text=${a.compare.text} turn=${t.id} hot=${hot} setHot=${setHot}/></div></div>`}
        ${a.timeline && html`<${Strip} tl=${a.timeline} hot=${hot} setHot=${setHot}/>`}
        ${a.notes.map(n => html`<p class="note small">${n}</p>`)}
        ${a.writer_note && html`<p class="note small">${a.writer_note}</p>`}
        ${t.rewriting && html`<p class="note small rewriting" aria-busy="true">${t.rewriting === "reflect" ? "A model is searching further for this question" : SURVEYS.includes(t.rewriting) ? `A model is reading these ${t.rewriting === "themes" ? "themes" : "groups"}, to score them and to write one answer` : "A model is reading the facts and passages for this question"}</p><${Waiting} what="The answer above is by rules" onStop=${() => stop(t.id)}/>`}
        <footer class="small">
          <span class="grounded" title="Every statement above carries the number of a fact on record">${a.stats.facts ? html`<svg width="13" height="13" viewBox="0 0 14 14" aria-hidden="true"><path d="M2.5 7.4l3 3 6-6.6" fill="none" stroke="currentColor" stroke-width="1.8"/></svg>
            ${a.stats.facts} ${a.stats.facts === 1 ? "fact" : "facts"}, ${a.stats.quotes} ${a.stats.quotes === 1 ? "quote" : "quotes"} from ${a.stats.sources} ${a.stats.sources === 1 ? "source" : "sources"}` : "No fact cited"}</span>
          <span class="faint">${a.writer !== "rules" ? `written by ${a.model || "a model"}${a.cost_usd ? ` (${cost(a.cost_usd)})` : ""}` : "written by rules, no model"} in ${a.stats.took_ms < 1000 ? Math.round(a.stats.took_ms) + " ms" : (a.stats.took_ms / 1000).toFixed(1) + " s"}</span>
          <span class="grow"></span>
          ${(a.interpretation.valid.at || a.interpretation.known.at) && html`<button class="link" onClick=${moveAll} title="Move every screen of the workbench to this point in time">Open the workbench at this point</button>`}
          <button class="link" aria-expanded=${trace} onClick=${() => setTrace(!trace)}>How this was found</button>
          <button class="link" onClick=${copy}>Copy</button>
          ${can("curate") && !a.overview && html`<button class="link" onClick=${() => setKeep(true)} title="Ask this again after changes and see if the answer is still right">Save as test</button>`}
        </footer>
        ${keep && html`<${SaveAsTest} question=${t.q} answer=${a.answer} right unknown=${a.status === "none"} asOf=${(a.interpretation.valid.at || "").slice(0, 10)} onClose=${() => setKeep(false)}
          facts=${a.citations.filter(c => c.kind === "fact" && !ROLE[c.role] && c.stance === "asserted").slice(0, 20).map(c => ({ subject: c.subject?.name, property: c.property.label, value: c.object ? c.object.name : String(c.value ?? "") }))}/>`}
        ${trace && html`<ol class="trace small">
          <li><b>Understood</b> ${a.interpretation.entities.length} ${a.interpretation.entities.length === 1 ? "entity" : "entities"}, ${a.interpretation.properties.length} ${a.interpretation.properties.length === 1 ? "property" : "properties"},
            world: ${a.interpretation.valid.label} (${SOURCE[a.interpretation.valid.source] || a.interpretation.valid.source}), knowledge: ${a.interpretation.known.label} (${SOURCE[a.interpretation.known.source] || a.interpretation.known.source})</li>
          ${a.stats.reads.map(r => html`<${Step} r=${r}/>`)}
          <li><b>Answered from</b> the graph, ${a.citations.length} cited</li></ol>`}
      </section>
      ${a.citations.length > 0 && html`<aside class="evs" aria-label="The facts this answer rests on"><h3>${groups.length ? `Sources of ${groups[part].name}` : "Rests on"}</h3>
        <ol>${cited.map(c => html`<${Evidence} c=${c} turn=${t.id} hot=${hot} setHot=${setHot} key=${c.n}/>`)}</ol></aside>`}
    </div>`}
    ${a && last && a.followups.length > 0 && html`<div class="follow"><span class="faint small">Ask next</span>${a.followups.map(f => html`<button class="btn sm" onClick=${() => onAsk(f)}>${f}</button>`)}</div>`}
  </article>`
}

// ---- the screen ----------------------------------------------------------------------------------------------------
const Welcome = () => html`<div class="welcome"><${PageHead} title="Ask the graph" lede="Ask in your own words. Every sentence of the answer cites a fact on record, and it can look back at a day in the world or at what we believed on a day."/></div>`

// Below the box: questions this graph can answer, and how an answer is made.
function Starters({ onAsk, s }) {
  return html`<div>
    ${s.data && s.data.questions.length > 0 && html`<section class="starters"><h2>Questions this graph can answer</h2>${s.data.questions.map(x => html`<button onClick=${() => onAsk(x.q)}><span class="txt">${x.q}</span><span class="grp">${x.group}</span></button>`)}</section>`}
    ${s.data && !s.data.questions.length && html`<${Empty} title="The graph is empty">Load sources first, then questions about them can be answered here.<//>`}
    <ol class="how" aria-label="How an answer is made">
      <li><b>Reads the question</b><span>Finds the entities and properties you name, and the time you mean on each axis.</span></li>
      <li><b>Reads the graph at that point</b><span>The same facts every screen shows, as they held then and as we knew them then.</span></li>
      <li><b>Cites every statement</b><span>Each sentence carries the number of a fact. Each fact shows its source quotes.</span></li>
    </ol>
  </div>`
}

// ---- the options of a question ---------------------------------------------------------------------------------------
// Nobody has to set any. Only what differs from the standard is sent, and it holds until the page is left.
const SOURCES = [["facts", "Facts", "What is on record, each with its quotes"], ["passages", "Source passages", "Text that nobody made a fact of"], ["summaries", "Summaries", "What is known about each entity, in sentences"],
  ["inferred", "What follows by logic", "Worked out by the reasoner, no source says it"], ["documents", "Live documents", "Sections that are up to date"], ["pending", "Facts held for review", "The agents were not sure of them"]]
const LIMITS = [["max_tokens", "Token budget of the question", 1, null], ["max_facts", "Most facts", 1, 500], ["max_passages", "Most passages", 1, 500], ["groups", "Groups of an overview", 1, 24], ["evidence_tokens", "Most tokens of sources", 1, null]]
const REFLECT = [["rounds", "Most rounds of searching", 1, 20], ["budget_usd", "Most dollars", 0, null]]
const optionsOf = o => {
  const include = {}, limits = {}
  for (const [k] of SOURCES) if (o[k]) include[k] = o[k] === "include"
  if (o.reviewed_only) include.reviewed_only = true
  if (o.min_confidence) include.min_confidence = +o.min_confidence
  for (const [k] of [...LIMITS, ...REFLECT]) if (o[k]) limits[k.replace("max_", "")] = +o[k]
  const { timeout_ms, ...ranking } = o.ranking || {}
  if (timeout_ms) limits.timeout_ms = timeout_ms
  return { include, limits, ranking, ...o.guidance && { guidance: { text: o.guidance } } }
}
const count = ({ ranking = {}, ...o }) => Object.keys(o).length + Object.keys(ranking).length
function Options({ o, set }) {
  const put = (k, v) => {
    const next = { ...o }
    if (v) next[k] = v
    else delete next[k]
    set(next)
  }
  const number = ([k, label, min, max]) => html`<label key=${k}><span>${label}</span><input class="field" type="number" name=${k} min=${min} max=${max} step=${k === "budget_usd" ? "0.01" : "1"} placeholder=${k === "max_tokens" || k === "budget_usd" ? "no limit" : "standard"} value=${o[k] || ""} onInput=${e => put(k, e.target.value)}/></label>`
  return html`<div class="ak-opts" id="ask-options">
    <label class="ak-said" title="Rules word their answers in one way and do not read this"><span>How a model's answers should read</span><textarea class="field" rows="2" name="guidance" maxlength="1000" placeholder="For example: answer in Greek, in one sentence" value=${o.guidance || ""} onInput=${e => put("guidance", e.target.value)}></textarea></label>
    <fieldset><legend>The answer may rest on</legend>
      ${SOURCES.map(([k, label, why]) => html`<label key=${k} title=${why}><span>${label}</span><select class="field" name=${k} value=${o[k] || ""} onChange=${e => put(k, e.target.value)}>
        <option value="">standard</option><option value="include">yes</option><option value="exclude">no</option></select></label>`)}
    </fieldset>
    <fieldset><legend>Which facts, and how much</legend>
      <label><span>Only facts a person reviewed</span><input type="checkbox" name="reviewed_only" checked=${!!o.reviewed_only} onChange=${e => put("reviewed_only", e.target.checked)}/></label>
      <label><span>Lowest confidence, 0 to 1</span><input class="field" type="number" name="min_confidence" min="0" max="1" step="0.05" placeholder="standard" value=${o.min_confidence || ""} onInput=${e => put("min_confidence", e.target.value)}/></label>
      ${LIMITS.map(number)}
    </fieldset>
    <fieldset><legend>How it searches</legend><${Tune} value=${o.ranking || {}} set=${r => put("ranking", Object.keys(r).length && r)} part="ask"/></fieldset>
    <fieldset><legend>Reflect</legend>${REFLECT.map(number)}
      <button type="button" class="btn sm" disabled=${!Object.keys(o).length} onClick=${() => set({})}>Forget all options</button>
    </fieldset>
  </div>`
}

export function AskView({ query }) {
  const [, tick] = useState(0)
  useEffect(() => bus.on("ask", () => tick(n => n + 1)), [])
  const [text, setText] = useState("")
  const [picked, setPicked] = useState(writerPref.get())
  const info = useData(() => askCall("Suggest"), [])
  const llm = info.data ? info.data.writer : null
  const noModel = !!llm && !llm.available
  const writer = noModel && picked === "model" ? "rules" : picked
  const [opts, setOpts] = useState({}), [openOpts, setOpenOpts] = useState(false)
  const [judge, setJudge] = useState(judgePref.get())
  const how = useRef({})
  how.current = { writer, noModel, opts, judge }
  const input = useRef()
  useEffect(() => { input.current && input.current.focus() }, [])

  const ask = useCallback(async (q, scope) => {
    q = (q || "").trim()
    if (!q) return
    const id = `${Date.now().toString(36)}${turns.length}`
    const prev = [...turns].reverse().find(t => t.a && t.a.context.entity_ids.length), ctx = prev ? prev.a.context : null
    setTurns(ts => [...ts, { id, q }])
    setText("")
    setOpenOpts(false)   // the options stay as they are, only their panel makes room for the answer
    const asked = { question: q, ...ctx && { ctx_entities: ctx.entity_ids, ctx_properties: ctx.property_ids }, ...optionsOf(how.current.opts), ...scope }
    const { writer, noModel, judge, opts } = how.current
    stops.set(id, new AbortController())
    const wait = { signal: stops.get(id).signal, most: patience(opts.ranking || {}, "ask") }
    if (SURVEYS.includes(writer) || writer === "reflect" && noModel) asked.mode = asked.mode || writer   // costs nothing, so there is no need to show the rules first
    try {
      const a = await askCall("Ask", asked, null, wait)
      const survey = SURVEYS.includes(asked.mode)
      const useModel = (survey ? judge && a.overview : ["model", "reflect"].includes(writer)) && !noModel && a.status !== "ambiguous"
      const mode = survey ? asked.mode : writer
      patch(id, { a, rewriting: useModel && mode })
      if (useModel) {
        try { patch(id, { a: await askCall("Ask", { ...asked, mode, judge: survey }, null, wait), rewriting: false }) }
        catch (e) {
          patch(id, { rewriting: false })
          if (e.code !== "canceled") toast(e.message, true)
        }
      }
    } catch (e) { patch(id, { error: e.message || "The service did not answer.", code: e.code }) }
    stops.delete(id)
  }, [])
  useEffect(() => {
    if (query && query.q) {
      ask(query.q, SURVEYS.includes(query.mode) ? { mode: query.mode } : undefined)
      history.replaceState(null, "", href("ask"))
    }
  }, [query && query.q])
  const keys = e => {
    if (e.key === "Enter" && !e.shiftKey) {
      e.preventDefault()
      ask(text)
    }
    else if (e.key === "ArrowUp" && !text && turns.length) {
      e.preventDefault()
      setText(turns[turns.length - 1].q)
    }
  }
  const pickWriter = w => {
    if (w === "model" && noModel) return toast(llm.why, true)
    writerPref.set(w)
    setPicked(w)
  }
  const grow = el => {
    if (el) {
      el.style.height = "auto"
      el.style.height = Math.min(160, el.scrollHeight) + "px"
    }
  }
  useEffect(() => grow(input.current), [text])
  return html`<div class="ask ${turns.length ? "" : "start"}">
    ${turns.length === 0 ? html`<${Welcome}/>` : html`<${PageHead} title="Ask" lede="Answers are made only of facts on record. Select a number to see the fact and the words it came from.">
      <${GuideButton} parts=${["answers", "about"]}/><button class="btn" onClick=${() => {
        setTurns(() => [])
        input.current.focus()
      }}>New conversation</button><//>`}
    <div class="ak-thread">${turns.map((t, k) => html`<${Turn} t=${t} key=${t.id} onAsk=${ask} last=${k === turns.length - 1}/>`)}</div>
    <form class="composer panel" onSubmit=${e => {
      e.preventDefault()
      ask(text)
    }}>
      <textarea ref=${input} rows="1" value=${text} placeholder=${turns.length ? "Ask a follow-up, for example “and in June?”" : "Ask about an entity, a property, a day, or what we believed on a day"} aria-label="Your question"
        onInput=${e => setText(e.target.value)} onKeyDown=${keys}></textarea>
      ${openOpts && html`<${Options} o=${opts} set=${setOpts}/>`}
      <div class="ak-bar">
        <div class="seg sm" role="group" aria-label="Who words the answer">
          <button type="button" aria-pressed=${writer === "rules"} onClick=${() => pickWriter("rules")} title="Sentences are assembled from the facts by rules. No model, no cost, the same answer every time.">Rules, free</button>
          <button type="button" aria-pressed=${writer === "model"} class=${noModel ? "off" : ""} onClick=${() => pickWriter("model")}
            title=${llm && llm.available ? `${llm.model} answers from the facts and passages on record.` : (llm && llm.why) || "A model answers from the facts and passages on record."}>Model</button>
          <button type="button" aria-pressed=${writer === "reflect"} onClick=${() => pickWriter("reflect")}
            title=${noModel ? "One look at every kind of source: facts, passages, summaries and what follows by logic. With a model it would search several times." : "A model searches several times, puts together what it finds, and marks what it concluded and what is missing. Slower, and it costs more."}>Reflect</button>
          <button type="button" aria-pressed=${writer === "overview"} onClick=${() => pickWriter("overview")}
            title="For a question about everything, such as what customers complain about. Reads many sources and shows them in groups. No model, no cost.">Overview, free</button>
          <button type="button" aria-pressed=${writer === "themes"} onClick=${() => pickWriter("themes")}
            title="For a question about the whole graph. Every theme, a group of closely linked entities, is scored for the question, and the best ones answer. No model, no cost.">Themes, free</button></div>
        ${!noModel && SURVEYS.includes(writer) && html`<label class="ak-judge" title="A model reads what was found, scores every ${writer === "themes" ? "theme" : "group"} from 0 to 100 for your question, leaves out what does not help, and writes one answer from the best. This costs."><input type="checkbox" checked=${judge} onChange=${e => {
          judgePref.set(e.target.checked)
          setJudge(e.target.checked)
        }}/>Let a model judge</label>`}
        ${!noModel && (judge || !SURVEYS.includes(writer)) && writer !== "rules" && html`<${ModelPick} bare key=${writer} steps=${SURVEYS.includes(writer) ? ["weigh", "answer"] : [writer === "reflect" ? "reflect" : "answer"]}/>`}
        <button type="button" class="btn sm" aria-expanded=${openOpts} aria-controls="ask-options" onClick=${() => setOpenOpts(!openOpts)}>Options${count(opts) ? ` (${count(opts)})` : ""}</button>
        <span class="faint small ak-hint">${timeView.active() ? "Following the time bar unless your question names a time. " : ""}Enter to ask, Shift+Enter for a new line</span>
        <span class="grow"></span>
        ${turns.length === 0 && html`<${GuideButton} parts=${["answers", "about"]}/>`}
        <button class="btn primary" disabled=${!text.trim()}>Ask</button>
      </div>
    </form>
    ${turns.length === 0 && html`<${Starters} onAsk=${ask} s=${info}/>`}
  </div>`
}
