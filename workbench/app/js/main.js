// Shell: navigation, global search, routing, toasts.
import { html, render, useState, useEffect, useRef, useCallback, api, useData, useRoute, useOutside, bus, href, go, reviewer, setReviewer, plural, Glyph } from "./ui.js"
import { OverviewView } from "./overview.js"
import { OntologyView } from "./ontology.js"
import { MergeView } from "./merge.js"
import { EntitiesView, EntityView } from "./entities.js"
import { FactsView, Triple } from "./facts.js"
import { Loading } from "./ui.js"
import { SourcesView, DocumentView, SourceDrawer } from "./sources.js"
import { ReviewView } from "./review.js"
import { Changelog } from "./changelog.js"
import { HistoryView } from "./history.js"
import { GuidanceView, GuideDialog } from "./guidance.js"
import { InboxView, DiscussionsView, TeamView } from "./work.js"
import { PeopleView } from "./people.js"
import { ConnectView } from "./connect.js"
import { SignIn, Welcome, PasswordBanner, PasswordDialog } from "./signin.js"
import { ProposalsView } from "./proposals.js"
import { QualityView, GlossaryView } from "./quality.js"
import { LearningView } from "./learn.js"
import { loadTeam, useTeam, usePulse, Identity, Presence, Bell, ConflictDialog, TalkDrawer, Discussion, AssignControl } from "./team.js"
import { FactBody } from "./facts.js"
import { GraphView } from "./graph.js"
import { TimeBar, TimeBanner, TimeView } from "./temporal.js"
import { AlertsView, AlertCount, WatchButton } from "./alerts.js"
import { AskView } from "./ask.js"
import { DropLayer, UploadTray, restoreUploads } from "./uploads.js"
import { StandardsView } from "./align.js"
import { ReasonerView } from "./reasoner.js"
import { TimelineView } from "./timeline.js"
import { TestsView } from "./tests.js"
import { LiveDocsView } from "./livedocs.js"
import { AutomationsView } from "./automations.js"
import { NamespacePicker } from "./namespace.js"
import { Tour, SamplesDialog } from "./samples.js"

// The sidebar: groups with a name, in the order of the work. The first group needs none.
const NAV = [
  ["", [["overview", "Overview"], ["ask", "Ask"]]],
  ["Knowledge", [["entities", "Entities"], ["facts", "Facts"], ["graph", "Graph"], ["timeline", "Timeline"], ["live", "Live documents"], ["sources", "Sources"]]],
  ["Schema", [["ontology", "Ontology"], ["merge", "Merge"], ["glossary", "Glossary"], ["standards", "Standards"], ["reasoner", "Reasoner"]]],
  ["Work", [["inbox", "Inbox"], ["alerts", "Alerts"], ["review", "Review"], ["proposals", "Proposals"], ["discussions", "Discussions"], ["automations", "Automations"]]],
  ["Checks", [["quality", "Quality"], ["tests", "Answer tests"], ["learning", "Learning"], ["time", "Time"], ["history", "History"]]],
  ["Setup", [["team", "Team"], ["people", "People and access"], ["connect", "Connect an agent"], ["guidance", "Prompts and guidance"]]],
]
const SECTION = { classes: ["Classes", x => href("ontology", x.id)], properties: ["Properties", x => href("ontology", x.id)], entities: ["Entities", x => href("entities", x.id)], documents: ["Sources", null], facts: ["Facts", null] }

function Search() {
  const [q, setQ] = useState(""), [res, setRes] = useState(null), [cur, setCur] = useState(0)
  const ref = useRef(), input = useRef(), timer = useRef()
  useOutside(ref, useCallback(() => setRes(null), []))
  useEffect(() => {
    const k = e => {
      if (e.key === "/" && !e.target.closest("input, textarea, select")) {
        e.preventDefault()
        input.current.focus()
      }
    }
    document.addEventListener("keydown", k)
    return () => document.removeEventListener("keydown", k)
  }, [])
  const type = v => {
    setQ(v)
    clearTimeout(timer.current)
    if (!v.trim()) return setRes(null)
    timer.current = setTimeout(() => api("/ui/search", { params: { q: v } }).then(r => {
      setRes(r)
      setCur(0)
    }, () => {}), 140)
  }
  const flat = []
  if (res) for (const k of ["classes", "properties", "entities", "facts", "documents"]) res[k].forEach(x => flat.push({ k, x,
    to: k === "facts" ? (x.subject ? href("entities", x.subject.id) : href("facts", null, { q })) : k === "documents" ? href("sources", x.id, { find: q }) : SECTION[k][1](x) }))
  const pick = to => {
    setRes(null)
    setQ("")
    input.current.blur()
    location.hash = to
  }
  const keys = e => {
    if (!res) return
    if (e.key === "ArrowDown") {
      e.preventDefault()
      setCur(c => Math.min(flat.length - 1, c + 1))
    } else if (e.key === "ArrowUp") {
      e.preventDefault()
      setCur(c => Math.max(0, c - 1))
    }
      else if (e.key === "Enter" && flat[cur]) pick(flat[cur].to)
      else if (e.key === "Escape") {
        setRes(null)
        input.current.blur()
      }
  }
  let i = -1, last = ""
  return html`<div class="search" ref=${ref} role="search">
    <svg width="14" height="14" viewBox="0 0 14 14" aria-hidden="true"><circle cx="6" cy="6" r="4.3" fill="none" stroke="currentColor" stroke-width="1.6"/><path d="M9.3 9.3L13 13" stroke="currentColor" stroke-width="1.6"/></svg>
    <input ref=${input} value=${q} placeholder="Search classes, entities, facts and source text" aria-label="Search everything" onInput=${e => type(e.target.value)} onKeyDown=${keys} onFocus=${() => q && type(q)}/>
    ${!q && html`<kbd>/</kbd>`}
    ${res && html`<div class="results">${flat.length ? flat.map(r => {
      i++
      const head = r.k !== last ? (last = r.k, html`<h3>${SECTION[r.k][0]}</h3>`) : null
      const n = i
      return html`${head}<a href=${r.to} aria-selected=${n === cur} onMouseEnter=${() => setCur(n)} onClick=${e => {
        e.preventDefault()
        pick(r.to)
      }}>
        ${r.k === "facts" ? html`<${Triple} f=${r.x} link=${false}/>` : r.k === "documents" ? html`<b>${r.x.title}</b><span class="hint">${r.x.snippet ? "…" + r.x.snippet + "…" : ""}</span>`
          : html`<b>${r.x.label}</b><span class="hint">${r.x.hint}</span>`}</a>`
    })
      : html`<div class="empty" style="padding:.625rem"><b>Nothing matches “${q}”</b>Search looks at names, aliases, values and the text of every source.</div>`}</div>`}
  </div>`
}

function Toasts() {
  const [list, setList] = useState([])
  useEffect(() => bus.on("toast", t => {
    if (!t.text) return
    setList(l => [...l.slice(-2), t])
    setTimeout(() => setList(l => l.filter(x => x.id !== t.id)), t.bad ? 7000 : 3800)
  }), [])
  return html`<div class="toasts" role="status" aria-live="polite">${list.map(t => html`<div class="toast ${t.bad ? "bad" : ""}" key=${t.id}>${t.text}</div>`)}</div>`
}

// One fact on its own page: where a notification or a discussion about a fact lands.
function ItemView({ id, graph }) {
  const state = useData(() => api(`/ui/facts/${id}`), [id])
  return html`<${Loading} state=${state}>${f => html`<div>
    <div class="crumbs" style="margin-bottom:.5rem"><a href=${href("facts")}>Facts</a><i>›</i>${f.subject && html`<a href=${href("entities", f.subject.id)}>${f.subject.name}</a>`}<span class="grow"></span><${WatchButton} kind="fact" id=${id} label="this fact" sm=${true}/></div>
    <div class="panel" style="padding:.875rem 1rem"><${FactBody} f=${f} properties=${graph.properties} quotes=${4} log=${false}/></div>
    <h3 style="margin:1.125rem 0 .375rem">Changelog</h3><div class="panel" style="padding:.75rem 1rem"><${Changelog} id=${id} key=${id}/></div>
    <h3 style="margin:1.125rem 0 .375rem">Assigned to</h3><${AssignControl} kind="fact" id=${id}/>
    <h3 style="margin:1.125rem 0 .5rem">Discussion</h3><${Discussion} kind="fact" id=${id} key=${id}/></div>`}<//>`
}

const FOLDED = "argus.nav.folded"
const folded = () => {
  try {
    return JSON.parse(localStorage.getItem(FOLDED) || "[]")
  } catch {
    return []
  }
}

// The links of the sidebar. A group folds away under its name, and stays so on this computer. The screen that is
// open keeps its link in view even when its group is folded.
function Sections({ view, open, unread }) {
  const [shut, setShut] = useState(folded)
  const fold = name => {
    const next = shut.includes(name) ? shut.filter(n => n !== name) : [...shut, name]
    localStorage.setItem(FOLDED, JSON.stringify(next))
    setShut(next)
  }
  const count = id => id === "review" && open > 0 ? html`<span class="count">${open}</span>`
    : id === "inbox" && unread > 0 ? html`<span class="count pill">${unread}</span>`
      : id === "alerts" ? html`<${AlertCount}/>` : null
  return html`<nav aria-label="Sections">${NAV.map(([name, links]) => html`
    ${name && html`<button type="button" aria-expanded=${!shut.includes(name)} onClick=${() => fold(name)}>${name}
      <svg width="10" height="10" viewBox="0 0 10 10" aria-hidden="true"><path d="M2 3.5l3 3 3-3" fill="none" stroke="currentColor" stroke-width="1.5"/></svg></button>`}
    ${links.filter(([id]) => id === view || !shut.includes(name)).map(([id, label]) => html`<a href=${href(id)} aria-current=${id === view ? "page" : null}>${label}${count(id)}</a>`)}`)}</nav>`
}

const Brand = () => html`<svg width="20" height="20" viewBox="0 0 20 20" aria-hidden="true"><circle cx="10" cy="10" r="8" fill="none" stroke="currentColor" stroke-width="2"/><path d="M10 2a8 8 0 0 1 0 16z" fill="currentColor"/></svg><span>Ontology workbench</span>`

function App() {
  const route = useRoute()
  const team = useTeam()
  useEffect(() => {
    loadTeam()
    restoreUploads()
  }, [])
  usePulse(location.hash.split("?")[0] || "#/overview")
  const graph = useData(() => api("/ui/graph"), [])
  const summary = useData(() => api("/ui/summary"), [])
    const [needToken, setNeedToken] = useState(false)
  useEffect(() => bus.on("auth", () => setNeedToken(true)), [])
  useEffect(() => { window.scrollTo(0, 0) }, [route.view, route.id])
  const [menu, setMenu] = useState(false)   // the sidebar on a phone
  useEffect(() => setMenu(false), [route.view, route.id])
  useEffect(() => {
    const k = e => e.key === "Escape" && setMenu(false)
    document.addEventListener("keydown", k)
    return () => document.removeEventListener("keydown", k)
  }, [])
  const g = graph.data, s = summary.data
  const open = s ? Object.values(s.open_items).reduce((a, b) => a + b, 0) + s.changesets_to_review.length + (s.suggestions || 0) : 0
  const titles = Object.fromEntries(NAV.flatMap(([, links]) => links))
  useEffect(() => { document.title = `${titles[route.view] || "Overview"} · Ontology workbench` }, [route.view])
  const outside = needToken || !g && graph.error && /^you are not in the workspace/i.test(graph.error.message)   // nobody is in yet
  let view
  if (needToken) view = html`<${SignIn} onIn=${() => {
    setNeedToken(false)
    graph.reload()
    summary.reload()
    bus.emit("changed")
  }}/>`
  else if (outside) view = html`<${Welcome}/>`
  else if (!g) view = graph.error ? html`<div class="panel empty err"><b>Could not reach the service</b>${graph.error.message}</div>` : html`<div class="empty">Loading</div>`
  else if (route.view === "ontology") view = html`<${OntologyView} id=${route.id} query=${route.query} graph=${g}/>`
  else if (route.view === "merge") view = html`<${MergeView} query=${route.query} graph=${g}/>`
  else if (route.view === "entities") view = route.id ? html`<${EntityView} id=${route.id} graph=${g} key=${route.id}/>` : html`<${EntitiesView} query=${route.query} graph=${g}/>`
  else if (route.view === "graph") view = html`<${GraphView} query=${route.query} graph=${g}/>`
  else if (route.view === "facts") view = html`<${FactsView} query=${route.query} graph=${g}/>`
  else if (route.view === "live") view = html`<${LiveDocsView} id=${route.id} query=${route.query}/>`
  else if (route.view === "sources") view = route.id ? html`<${DocumentView} id=${route.id} query=${route.query} graph=${g} key=${route.id}/>` : html`<${SourcesView} query=${route.query}/>`
  else if (route.view === "review") view = html`<${ReviewView} id=${route.id} query=${route.query} graph=${g}/>`
  else if (route.view === "history") view = html`<${HistoryView} id=${route.id} query=${route.query} graph=${g}/>`
  else if (route.view === "guidance") view = html`<${GuidanceView}/>`
  else if (route.view === "inbox") view = html`<${InboxView}/>`
  else if (route.view === "alerts") view = html`<${AlertsView} id=${route.id} query=${route.query}/>`
  else if (route.view === "discussions") view = html`<${DiscussionsView} query=${route.query}/>`
  else if (route.view === "team") view = html`<${TeamView} query=${route.query}/>`
  else if (route.view === "people") view = html`<${PeopleView}/>`
  else if (route.view === "connect") view = html`<${ConnectView}/>`
  else if (route.view === "proposals") view = html`<${ProposalsView} id=${route.id} query=${route.query} graph=${g} key=${route.id === "new" ? "new" : "list"}/>`
  else if (route.view === "quality") view = html`<${QualityView}/>`
  else if (route.view === "tests") view = html`<${TestsView} id=${route.id} query=${route.query}/>`
  else if (route.view === "automations") view = html`<${AutomationsView} id=${route.id} query=${route.query}/>`
  else if (route.view === "ask") view = html`<${AskView} query=${route.query}/>`
  else if (route.view === "timeline") view = html`<${TimelineView} id=${route.id} query=${route.query} graph=${g} key=${route.id || "all"}/>`
  else if (route.view === "learning") view = html`<${LearningView}/>`
  else if (route.view === "time") view = html`<${TimeView} query=${route.query}/>`
  else if (route.view === "standards") view = html`<${StandardsView} id=${route.id} query=${route.query} graph=${g}/>`
  else if (route.view === "reasoner") view = html`<${ReasonerView} id=${route.id || ""} query=${route.query} graph=${g}/>`
  else if (route.view === "glossary") view = html`<${GlossaryView} query=${route.query}/>`
  else if (route.view === "item" && route.id) view = html`<${ItemView} id=${location.hash.split("/")[3].split("?")[0]} graph=${g}/>`
  else view = html`<${OverviewView}/>`
  if (outside) return html`<div class="gate"><div class="brand"><${Brand}/></div><main>${view}</main><${Toasts}/></div>`
  return html`<div class="shell ${menu ? "nav-open" : ""}">
    <aside class="rail">
      <a class="brand" href="#/overview"><${Brand}/></a>
      <${NamespacePicker}/>
      <${Sections} view=${route.view} open=${open} unread=${team.unread}/>
      <div class="foot" title="Your name goes on record with every change you make"><${Identity}/>
        <a href="/docs/" target="_blank" rel="noopener">Guides</a></div>
    </aside>
    ${menu && html`<button class="nav-back" aria-label="Close the menu" onClick=${() => setMenu(false)}></button>`}
    <div class="main">
      <div class="topbar"><button class="btn nav-toggle" aria-label="Menu" aria-expanded=${menu} onClick=${() => setMenu(true)}><svg width="16" height="16" viewBox="0 0 16 16" aria-hidden="true"><path d="M2 4h12M2 8h12M2 12h12" stroke="currentColor" stroke-width="1.6"/></svg></button><${Search}/><span class="grow"></span><${TimeBar}/><${Presence}/><${Bell}/>${g && html`<a class="version" href=${href("history")} title="Ontology version">version ${g.version}</a>`}</div>
      <div class="bars"><${PasswordBanner} account=${team.account}/><${TimeBanner}/><${Tour}/></div>
      <main class="page">${view}</main>
    </div>
    ${g && html`<${SourceDrawer} graph=${g}/>`}
    <${TalkDrawer}/><${ConflictDialog}/><${SamplesDialog}/><${GuideDialog}/><${PasswordDialog} tenant=${team.me && team.me.tenant} account=${team.account}/>
    <${UploadTray}/><${DropLayer}/>
    <${Toasts}/>
  </div>`
}

const root = document.getElementById("root")
root.textContent = ""
render(html`<${App}/>`, root)
