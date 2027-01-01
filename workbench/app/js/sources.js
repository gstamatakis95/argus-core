// Sources: the documents the agents read. Evidence is highlighted in place, so a fact can always be
// checked against the words around it.
import { named, factValue, html, Choice, useState, useEffect, useRef, useMemo, act, useData, Loading, Pager, Modal, bus, href, go, plural, StatusPicker, Empty, Drawer, can, sourceCall } from "./ui.js"
import { PageHead, KeysButton, Pane, useCursor, useKeys } from "./parts.js"
import { AddFiles, AddText, RecentUploads, fileKind } from "./uploads.js"
import { Triple, FactBody } from "./facts.js"
import { GuideButton } from "./guidance.js"

const TYPE = { transcript: "Call transcript", page: "Page" }
const isText = x => /^text:/.test(x.source_ref || "")
// A source that was added by hand says what kind of file it was.
const typeOf = x => {
  const up = /^upload:/.test(x.source_ref || ""), kind = up && fileKind(x.source_ref.split("#")[0])   // after # comes which record of the file
  if (isText(x) && x.source_type === "page") return "Text"
  return up && x.source_type === "page" ? kind : (TYPE[x.source_type] || x.source_type) + (up ? ` (${kind})` : "")
}

// The picked source beside the list: every fact that was read in it, with the words.
function InShort({ x }) {
  const state = useData(() => sourceCall("GetSource", { id: x.id }), [x.id]), d = state.data && state.data.id === x.id ? state.data : null
  const read = d ? d.evidence.flatMap(e => e.facts.map(id => ({ id, f: d.facts[id], words: d.body.slice(e.start, e.end).replace(/^[|\s]+|[|\s]+$/g, "").replace(/(\s*\|\s*)+/g, ", ") }))).filter((r, i, all) => r.f && all.findIndex(o => o.id === r.id) === i) : []
  return html`<div><h2><a href=${href("sources", x.id)}>${x.title}</a></h2>
    <p class="dim">${typeOf(x)}${x.date ? `, ${x.date}` : ""}. ${plural(x.facts, "fact")} about ${plural(x.entities, "entity", "entities")}.</p>
    <div class="row mt2"><a class="btn sm" href=${href("sources", x.id)}>Read it</a><a class="btn sm quiet" href=${href("facts", null, { doc_id: x.id })}>Its facts</a></div>
    <h3>What was read, in its place</h3>
    ${d ? read.length ? read.slice(0, 20).map(r => html`<div class="read" key=${r.id}><mark>${r.words}</mark><a class="link" href=${href("sources", x.id, { fact: r.id })}>${r.f.subject ? `${r.f.subject.name}, ` : ""}${r.f.property.label}: ${factValue(r.f)}</a></div>`) : html`<p class="help">No facts were extracted from this source.</p>` : html`<p class="help">Loading</p>`}
    ${read.length > 20 && html`<p class="help mt1">and ${read.length - 20} more</p>`}</div>`
}

export function SourcesView({ query }) {
  const q = { q: "", source_type: "", offset: 0, ...query }
  const set = patch => go("sources", null, { ...q, offset: 0, ...patch })
  const limit = 40
  const state = useData(() => sourceCall("ListSources", { q: q.q, source_type: q.source_type, offset: +q.offset, limit }), [JSON.stringify(q)])
  const [text, setText] = useState(q.q)
  useEffect(() => setText(q.q), [q.q])
  const items = state.data ? state.data.items : [], list = useCursor(items.length, "source"), picked = items[list.cur]
  useKeys([...list.keys, [["o", "Enter"], "Read it", () => picked && go("sources", picked.id)]])
  return html`<div>
    <${PageHead} title="Sources" lede="The transcripts, pages and files the agents read. Open one to see exactly which words each fact came from.">
      <${GuideButton} parts=${["facts", "entities", "about"]}/><${AddText}/><${AddFiles}/><//>
    <div class="toolbar">
      <form onSubmit=${e => {
        e.preventDefault()
        set({ q: text })
      }}><input class="field" style="width:17.5rem" placeholder="Search the text of every source" value=${text} onInput=${e => setText(e.target.value)}/></form>
      <${Choice} label="Type">${[["", "All"], ["transcript", "Calls"], ["page", "Pages"]].map(([k, l]) => html`<button aria-pressed=${q.source_type === k} onClick=${() => set({ source_type: k })}>${l}</button>`)}<//><span class="grow"></span><${KeysButton}/>
    </div>
    ${can("sources.upload") && html`<div class="dropzone"><svg width="16" height="16" viewBox="0 0 44 44" aria-hidden="true"><path d="M12 5h14l8 8v26H12z" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linejoin="round"/><path d="M23 34V20m-6 6 6-6 6 6" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round" stroke-linejoin="round"/></svg>
      <span><b>Drop files anywhere on this window to add them.</b> PDF, Word, slides, spreadsheets, Markdown, text, web pages, JSON and call transcripts are read right away. No file? Press <b>Add text</b>.</span></div>`}
    <${RecentUploads}/>
    <${Loading} state=${state}>${d => d.items.length ? html`<div class="beside"><div class="slim"><div class="panel"><table class="list">
      <thead><tr><th>Title</th><th>Type</th><th>Date</th><th class="r">Facts</th><th class="r">Entities</th></tr></thead>
      <tbody>${d.items.map((x, i) => html`<tr key=${x.id} ref=${list.ref(i)} aria-current=${i === list.cur ? "true" : null} class=${i === list.cur ? "cur" : ""} onClick=${e => !e.target.closest("a") && list.pick(i)}><td class="long"><a class="name" href=${href("sources", x.id, q.q ? { find: q.q } : null)}>${x.title}</a>
          ${x.snippet && html`<div class="dim">…${x.snippet}…</div>`}</td>
        <td class="dim">${typeOf(x)}</td><td class="dim num">${x.date || ""}</td><td class="r num">${x.facts}</td><td class="r num">${x.entities}</td></tr>`)}</tbody></table></div>
      ${state.data && html`<${Pager} total=${state.data.total} offset=${+q.offset} limit=${limit} noun="source" onChange=${o => go("sources", null, { ...q, offset: o })}/>`}</div>
      <${Pane} label="The picked source" ...${list.pane}>${picked && html`<${InShort} x=${picked}/>`}<//></div>`
      : html`<div class="panel"><${Empty} title=${q.q ? `No source contains “${q.q}”` : "No sources yet"} inside>${q.q ? "Try a shorter phrase." : "Drop files on this window, choose them with Add files, or paste a text with Add text. They are read and extracted right away."}<//></div>`}<//>
  </div>`
}

// Cut [start, end) of the body into runs that share the same set of annotations.
function pieces(doc, start, end, classHue, opts) {
  const cuts = new Set([start, end])
  const ev = opts.facts ? doc.evidence.filter(e => e.end > start && e.start < end) : []
  const ms = opts.entities ? doc.mentions.filter(m => m.end > start && m.start < end) : []
  ev.forEach(e => {
    cuts.add(Math.max(start, e.start))
    cuts.add(Math.min(end, e.end))
  })
  ms.forEach(m => {
    cuts.add(Math.max(start, m.start))
    cuts.add(Math.min(end, m.end))
  })
  const pts = [...cuts].sort((a, b) => a - b)
  const out = []
  for (let i = 0; i < pts.length - 1; i++) {
    const a = pts[i], b = pts[i + 1]
    const e = ev.filter(x => x.start <= a && x.end >= b), m = ms.find(x => x.start <= a && x.end >= b)
    out.push({ a, b, text: doc.body.slice(a, b), facts: [...new Set(e.flatMap(x => x.facts))], span: e[0] && [e[0].start, e[0].end], mention: m, hue: m && classHue[m.class_id] })
  }
  return out
}

function Passage({ doc, start, end, classHue, opts, active, onFacts }) {
  return pieces(doc, start, end, classHue, opts).map(p => {
    let node = p.text
    if (p.mention) node = html`<a class="m" style="--mc:${p.hue}" href=${href("entities", p.mention.entity_id)} title=${p.mention.name} onClick=${e => e.stopPropagation()}>${node}</a>`
    if (p.facts.length) {
      const on = p.facts.some(f => active.has(f))
      node = html`<mark class=${on ? "on" : ""} data-facts=${p.facts.join(" ")} onClick=${() => onFacts(p.facts)}>${node}</mark>`
    }
    return node
  })
}

// The part of a document that lies in [start, end), so that a cell is not compared with all of a long table.
const within = (doc, start, end) => ({ ...doc, evidence: doc.evidence.filter(e => e.end > start && e.start < end), mentions: doc.mentions.filter(m => m.end > start && m.start < end) })

const ROWS = 200
// A table of a page, with its first rows and a button for more. It opens at the row of the fact that was asked for.
function Rows({ doc, rows, active, P }) {
  const at = useMemo(() => {
    const ev = active.size ? doc.evidence.find(e => e.facts.some(f => active.has(f)) && e.start < rows[rows.length - 1].at(-1)[1] && e.end > rows[0][0][0]) : null
    return ev ? rows.findIndex(r => r[0][0] < ev.end && r.at(-1)[1] >= ev.start) : 0
  }, [doc, rows, active])
  const [kept, setKept] = useState([1, ROWS])
  const [from, to] = at && (at < kept[0] || at > kept[1]) ? [Math.max(1, at - 20), at + ROWS] : kept
  const last = Math.min(rows.length - 1, to)
  const cells = (row, Cell) => {
    const part = within(doc, row[0][0], row.at(-1)[1])
    return html`<tr key=${row[0][0]}>${row.map(c => html`<${Cell} class=${Cell === "td" && c[1] - c[0] < 14 ? "nowrap" : ""}>${P(...c, part)}<//>`)}</tr>`
  }
  return html`<div class="wide">
    ${from > 1 && html`<button class="btn sm" onClick=${() => setKept([Math.max(1, from - ROWS), to])}>Show earlier rows</button>`}
    <table><tbody>${cells(rows[0], "th")}${rows.slice(from, last + 1).map(r => cells(r, "td"))}</tbody></table>
    ${last < rows.length - 1 && html`<button class="btn sm" onClick=${() => setKept([from, to + ROWS])}>Show more rows</button> <span class="faint small">Rows ${from.toLocaleString()} to ${last.toLocaleString()} of ${(rows.length - 1).toLocaleString()}</span>`}</div>`
}

// The body of one document. Transcripts read as turns, pages as headed sections.
export function Reader({ doc, classHue, opts, active, onFacts }) {
  const P = (s, e, part) => html`<${Passage} doc=${part || doc} start=${s} end=${e} classHue=${classHue} opts=${opts} active=${active} onFacts=${onFacts}/>`
  if (doc.source_type === "transcript") {
    const turns = doc.segments.filter(s => s.kind === "turn")
    return html`<div class="reader">${turns.map(t => html`<div class="turn ${t.role || ""}"><div class="who"><b>${t.speaker}</b>${t.t_start || ""}</div><div>${P(t.start, t.end)}</div></div>`)}</div>`
  }
  return html`<${Page} doc=${doc} active=${active} P=${P}/>`
}

function Page({ doc, active, P }) {
  const parts = useMemo(() => partsOf(doc), [doc])
  return html`<div class="reader">${parts.map(x => x.heading ? html`<h2>${P(...x.heading)}</h2>` : x.para ? html`<p class="mb2">${P(...x.para)}</p>`
    : html`<${Rows} key=${x.table[0][0][0]} doc=${doc} rows=${x.table} active=${active} P=${P}/>`)}</div>`
}

function partsOf(doc) {
  // a page: walk the body line by line so offsets stay exact, grouping markdown table lines into tables
  const out = []
  let pos = 0, table = null
  for (const line of doc.body.split("\n")) {
    const a = pos, b = pos + line.length
    pos = b + 1
    if (line.trim().startsWith("|")) {
      if (/^\|[\s|:-]+\|?$/.test(line.trim())) continue
      const bars = []
      for (let i = 0; i < line.length; i++) if (line[i] === "|") bars.push(i)
      if (bars[bars.length - 1] !== line.trimEnd().length - 1) bars.push(line.length)
      const cells = bars.slice(0, -1).map((p, k) => {
        let s = p + 1, e = bars[k + 1]
        while (s < e && line[s] === " ") s++
        while (e > s && line[e - 1] === " ") e--
        return [a + s, a + e]
      })
      if (!cells.length) continue
      if (!table) {
        table = []
        out.push({ table })
      }
      table.push(cells)
      continue
    }
    table = null
    if (!line.trim()) continue
    const h = line.match(/^(#+)\s+/)
    out.push(h ? { heading: [a + h[0].length, b] } : { para: [a, b] })
  }
  return out
}

function useClassHue(graph) {
  return useMemo(() => {
    const byId = Object.fromEntries(graph.classes.map(c => [c.id, c]))
    const root = c => {
      let x = c
      const seen = new Set()
      while (x.parent && byId[x.parent] && !seen.has(x.id)) {
        seen.add(x.id)
        x = byId[x.parent]
      }
      return x.id
    }
    const roots = [...new Set(graph.classes.filter(c => c.status === "accepted").map(root))].sort((a, b) => byId[a].label.localeCompare(byId[b].label))
    const hue = Object.fromEntries(roots.map((r, i) => [r, `var(--c${i % 8})`]))
    return { hue: Object.fromEntries(graph.classes.map(c => [c.id, hue[root(c)]])), roots: roots.map(r => ({ id: r, label: byId[r].label, color: hue[r] })) }
  }, [graph])
}

function scrollToSpan(root, span, factId) {
  if (!root) return
  const marks = [...root.querySelectorAll("mark")]
  const m = (factId && marks.find(x => x.dataset.facts.split(" ").includes(factId))) || marks[0]
  if (m && (factId || span)) m.scrollIntoView({ block: "center" })
}

const CARDS = 200
export function DocumentView({ id, query, graph }) {
  const state = useData(() => sourceCall("GetSource", { id }), [id])
  const { hue, roots } = useClassHue(graph)
  const [opts, setOpts] = useState({ facts: true, entities: true })
  const [active, setActive] = useState(new Set(query.fact ? [query.fact] : []))
  const ref = useRef()
  const [removing, setRemoving] = useState(false), [cards, setCards] = useState(CARDS)
  const remove = () => act(() => sourceCall("DeleteSource", { id }), "Source removed. Facts that had no other source were retracted.").then(r => {
    setRemoving(false)
    if (r) go("sources")
  })
  useEffect(() => {
    if (!state.data || !query.fact) return
    setActive(new Set([query.fact]))
    setTimeout(() => scrollToSpan(ref.current, null, query.fact), 30)
  }, [state.data && state.data.id, query.fact])
  return html`<${Loading} state=${state}>${doc => {
    const order = [...new Set(doc.evidence.flatMap(e => e.facts))]
    const used = new Set(doc.mentions.map(m => m.class_id))
    const shown = active.size ? order.filter(f => active.has(f)) : order
    return html`<div>
      <${PageHead} title=${doc.title} back=${[["Sources", href("sources")], [typeOf(doc)]]} lede=${`${doc.meta.date || ""}${doc.meta.participants ? " with " + doc.meta.participants.map(p => p.name).join(" and ") : ""}. ${plural(order.length, "fact")} and ${plural(new Set(doc.mentions.map(m => m.entity_id)).size, "entity", "entities")} came from this source.`} meta=${html`${doc.meta.upload && html`<p class="small dim mt1">Added by ${named(doc.meta.upload.by)} ${isText(doc) ? "as a text" : `as ${doc.meta.upload.name}`}${doc.meta.pages ? `, ${plural(doc.meta.pages, "page")}` : ""}${doc.meta.hidden_sheets ? `, without ${plural(doc.meta.hidden_sheets, "hidden sheet")}` : ""}${doc.revision > 1 ? `, revision ${doc.revision}` : ""}.${" "}${doc.meta.date_source === "document" ? "Dated by the file itself." : doc.meta.date_source === "file" ? isText(doc) ? "Dated by who added it." : "Dated by when the file was last changed." : "Dated by the day it was added."}</p>`}`}>
        ${doc.meta.record && html`<a class="btn" href=${href("records", doc.id)}>See its fields</a>`}
        <${GuideButton} parts=${["facts", "entities"]}/>${can("sources.delete") && html`<button class="btn danger" onClick=${() => setRemoving(true)}>Remove this source</button>`}<//>
      ${removing && html`<${Modal} title="Remove this source?" onClose=${() => setRemoving(false)}>
        <p>“${doc.title}” leaves the knowledge base. Facts that rest only on it are retracted, and facts that other sources also support stay. The history keeps what was known before, so earlier points in time still read the same.</p>
        <div class="row"><button class="btn danger" onClick=${remove}>Remove the source</button><button class="btn quiet" onClick=${() => setRemoving(false)}>Keep it</button></div><//>`}
      <div class="toolbar">
        <label class="btn sm"><input type="checkbox" checked=${opts.facts} onChange=${e => setOpts({ ...opts, facts: e.target.checked })}/><mark>Evidence for facts</mark></label>
        <label class="btn sm"><input type="checkbox" checked=${opts.entities} onChange=${e => setOpts({ ...opts, entities: e.target.checked })}/>Entities</label>
        ${opts.entities && roots.filter(r => [...used].some(c => hue[c] === r.color)).map(r => html`<span class="small" style="border-bottom:2px solid ${r.color}">${r.label}</span>`)}
      </div>
      <div class="doc">
        <div ref=${ref}><${Reader} doc=${doc} classHue=${hue} opts=${opts} active=${active} onFacts=${f => setActive(new Set(f))}/>
          ${doc.unmapped.length > 0 && html`<div class="mt6 lede"><h3>Heard here but not placed</h3><p class="help">The agents noticed these but the ontology has no place for them. If they matter, add a class or property and run the agents again.</p>
            ${doc.unmapped.map(u => html`<div class="quote sg-plain">“${u.context}”<cite>possible ${u.kind}: ${u.label}</cite></div>`)}</div>`}</div>
        <div class="margin">
          <div class="row mb2"><h3 class="grow">${active.size ? `${plural(shown.length, "fact")} from the selected passage` : "Facts from this source"}</h3>
            ${active.size > 0 && html`<button class="btn sm quiet" onClick=${() => setActive(new Set())}>Show all</button>`}</div>
          ${shown.length === 0 && html`<p class="help">No facts were extracted from this source.</p>`}
          ${shown.slice(0, cards).map(f => doc.facts[f] && html`<div class="mfact ${active.has(f) ? "on" : ""}" key=${f} onMouseEnter=${() => {
            const m = ref.current && [...ref.current.querySelectorAll("mark")].filter(x => x.dataset.facts.split(" ").includes(f))
            m && m.forEach(x => x.classList.add("on"))
          }}
              onMouseLeave=${() => { if (!active.has(f)) ref.current && ref.current.querySelectorAll("mark.on").forEach(x => { if (!x.dataset.facts.split(" ").some(i => active.has(i))) x.classList.remove("on") }) }}
              onClick=${() => {
                setActive(new Set([f]))
                setTimeout(() => scrollToSpan(ref.current, null, f), 30)
              }}>
            <${FactBody} f=${doc.facts[f]} properties=${graph.properties} quotes=${0}/></div>`)}
          ${shown.length > cards && html`<button class="btn sm" onClick=${() => setCards(cards + CARDS)}>Show more facts</button>`}
        </div>
      </div></div>` }}<//>`
}

// Slide-over used everywhere a quote is clicked: the source, scrolled to the quoted words.
export function SourceDrawer({ graph }) {
  const [req, setReq] = useState(null)
  useEffect(() => bus.on("source", setReq), [])
  useEffect(() => {
    const h = () => setReq(null)
    addEventListener("hashchange", h)
    return () => removeEventListener("hashchange", h)
  }, [])
  return req && html`<${OpenSource} req=${req} graph=${graph} onClose=${() => setReq(null)} key=${req.docId}/>`
}

function OpenSource({ req, graph, onClose }) {
  const state = useData(() => sourceCall("GetSource", { id: req.docId }), []), doc = state.data
  const { hue } = useClassHue(graph)
  const ref = useRef()
  const active = useMemo(() => {
    if (!doc) return new Set()
    if (req.factId) return new Set([req.factId])
    return new Set(doc.evidence.filter(e => req.span && e.start < req.span[1] && e.end > req.span[0]).flatMap(e => e.facts))
  }, [req, doc])
  useEffect(() => {
    if (doc) setTimeout(() => {
      if (!ref.current) return
      const m = ref.current.querySelector("mark.on") || ref.current.querySelector("mark")
      m && m.scrollIntoView({ block: "center" })
    }, 40)
  }, [req, !doc])
  const facts = doc ? [...active].map(f => doc.facts[f]).filter(Boolean) : []
  return html`<${Drawer} label="Source" onClose=${onClose}>
      <header><div class="grow slim"><h2 class="nowrap">${doc ? doc.title : "Opening the source"}</h2>
          ${doc && html`<span class="dim small">${TYPE[doc.source_type] || doc.source_type}${doc.meta.date ? ", " + doc.meta.date : ""}</span>`}</div>
        ${doc && html`<a class="btn sm" href=${href("sources", doc.id, req.factId ? { fact: req.factId } : null)}>Open the full page</a>`}
        <button class="btn sm quiet" aria-label="Close" onClick=${onClose}>Close</button></header>
      <div class="body" ref=${ref}>
        ${facts.length > 0 && html`<div class="mb3 line-in">${facts.slice(0, 3).map(f => html`<div class="row mb1" key=${f.id}><span class="grow"><${Triple} f=${f}/></span><${StatusPicker} kind="fact" id=${f.id} status=${f.review}/></div>`)}</div>`}
        <${Loading} state=${state}>${doc => html`<${Reader} doc=${doc} classHue=${hue} opts=${{ facts: true, entities: false }} active=${active} onFacts=${() => {}}/>`}<//>
      </div><//>`
}
