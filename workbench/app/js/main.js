// Shell: the one bar with the menu and the search box, which screen is open, and the messages at the bottom.
import { html, Caret, render, useState, useEffect, useRef, useData, useLast, useStop, useRoute, useOutside, useEscape, useErrorBoundary, bus, href, forget, short, tryAgain, chosenTenant, setTenant, Empty, Skeleton, Loading, knowledgeCall, ontologyCall, benchCall } from "./ui.js"
import { MENU, SCREENS, placeOf, titleOf } from "./screens.js"
import { PageHead, ScreenTabs, Questions, KeysDialog, useKeys, Drop, About } from "./parts.js"
import { PartsView } from "./gallery.js"
import { OverviewView } from "./overview.js"
import { OntologyView, CheckupView, EvidenceDialog } from "./ontology.js"
import { MergeView } from "./merge.js"
import { SplitView } from "./split.js"
import { EntitiesView, EntityView } from "./entities.js"
import { FactsView, FactBody, Triple } from "./facts.js"
import { SourcesView, DocumentView, SourceDrawer } from "./sources.js"
import { ReviewView } from "./review.js"
import { Changelog } from "./changelog.js"
import { HistoryView } from "./history.js"
import { GuidanceView, GuideDialog } from "./guidance.js"
import { ModelsView } from "./models.js"
import { InboxView, DiscussionsView } from "./work.js"
import { PeopleView } from "./people.js"
import { ConnectView } from "./connect.js"
import { SignIn, Welcome, PasswordBanner, PasswordDialog } from "./signin.js"
import { ProposalsView } from "./proposals.js"
import { QualityView, GlossaryView } from "./quality.js"
import { TrustView } from "./learn.js"
import { arrive, loadTeam, useTeam, usePulse, Identity, Avatar, Presence, Bell, ConflictDialog, TalkDrawer, Discussion, AssignControl } from "./team.js"
import { GraphView } from "./graph.js"
import { TimeBar, TimeBanner } from "./temporal.js"
import { AlertsView, useAlerts, WatchButton } from "./alerts.js"
import { AskView } from "./ask.js"
import { SearchView } from "./search.js"
import { DropLayer, UploadTray, restoreUploads } from "./uploads.js"
import { ReasonerView } from "./reasoner.js"
import { TimelineView } from "./timeline.js"
import { TestsView } from "./tests.js"
import { LiveDocsView } from "./livedocs.js"
import { ClustersView } from "./clusters.js"
import { ThemesView } from "./themes.js"
import { SamePatterns } from "./clusterhelp.js"
import { TaxonomiesView } from "./taxonomies.js"
import { RecordsView } from "./records.js"
import { AutomationsView } from "./automations.js"
import { PipelineView, StepsView } from "./pipeline.js"
import { ExplainView, WalkView, ReadingView, FormedView } from "./explain.js"
import { GroupsView, LevelsView, WordingView, SubjectsView, SameView } from "./grouping.js"
import { PresetsView, CompareView } from "./presets.js"
import { NamespacePicker, tellGone } from "./namespace.js"
import { Tour, SamplesDialog } from "./samples.js"

// The groups of the search results, and where a result leads.
const SECTION = {
  screens: ["Go to", ([id]) => href(id)],
  classes: ["Classes", x => href("ontology", x.id)],
  properties: ["Properties", x => href("ontology", x.id)],
  entities: ["Entities", x => href("entities", x.id)],
  facts: ["Facts", (x, q) => x.subject ? href("entities", x.subject.id) : href("facts", null, { q })],
  documents: ["Sources", (x, q) => href("sources", x.id, { find: q })],
  deep: ["Look further", (x, q) => href("search", null, { q })],
}
// The screens with a word that starts with what was typed.
const screensFor = q => SCREENS.filter(([, name]) => (" " + name.toLowerCase()).includes(" " + q.trim().toLowerCase()))

function Search() {
  const [q, setQ] = useState(""), [res, setRes] = useState(null), [cur, setCur] = useState(0)
  const ref = useRef(), input = useRef(), timer = useRef(), last = useLast(), [next, stop] = useStop()
  const close = () => {
    clearTimeout(timer.current)
    last()
    stop()
    setRes(null)
  }
  useOutside(ref, !!res, close)
  useKeys([[["/"], "", () => input.current.focus()]])
  useEffect(() => {
    const k = e => {
      if (e.key !== "k" || !(e.metaKey || e.ctrlKey)) return
      e.preventDefault()
      input.current.focus()
    }
    document.addEventListener("keydown", k)
    return () => document.removeEventListener("keydown", k)
  }, [])
  const type = v => {
    setQ(v)
    clearTimeout(timer.current)
    last()
    stop()
    if (!v.trim()) return setRes(null)
    timer.current = setTimeout(() => {
      const show = r => {
        setRes({ ...r, screens: screensFor(v), deep: [{ label: "Search by meaning and links", hint: `for “${v.trim()}”` }] })
        setCur(0)
      }
      last(benchCall("SearchAll", { q: v }, null, { signal: next() }), show, e => show({ failed: e.message }))
    }, 140)
  }
  const flat = res ? Object.keys(SECTION).flatMap(k => (res[k] || []).map(x => ({ k, x, to: SECTION[k][1](x, q) }))) : []
  const pick = to => {
    close()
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
    } else if (e.key === "Enter" && flat[cur]) pick(flat[cur].to)
    else if (e.key === "Escape") {
      close()
      input.current.blur()
    }
  }
  return html`<div class="search" ref=${ref} role="search">
    <svg width="14" height="14" viewBox="0 0 14 14" aria-hidden="true"><circle cx="6" cy="6" r="4.3" fill="none" stroke="currentColor" stroke-width="1.6"/><path d="M9.3 9.3L13 13" stroke="currentColor" stroke-width="1.6"/></svg>
    <input ref=${input} value=${q} placeholder="Search" aria-label="Search everything" onInput=${e => type(e.target.value)} onKeyDown=${keys} onFocus=${() => q && type(q)}/>
    ${!q && html`<kbd>/</kbd>`}
    ${res && html`<div class="results">${res.failed ? html`<${Empty} title="No answer" inside cls="tight">${res.failed}<//>` : flat[0]?.k === "deep" && html`<${Empty} title=${`Nothing matches “${q}”`} inside cls="tight">This box looks at names, aliases, values and the text of every source.<//>`}${flat.map((r, n) => html`${r.k !== flat[n - 1]?.k && html`<h3>${SECTION[r.k][0]}</h3>`}<a href=${r.to} aria-selected=${n === cur} onMouseEnter=${() => setCur(n)} onClick=${e => {
        e.preventDefault()
        pick(r.to)
      }}>
        ${r.k === "screens" ? html`<b>${r.x[1]}</b><span class="hint">${r.x[2]}</span>` : r.k === "facts" ? html`<${Triple} f=${r.x} link=${false}/>`
          : r.k === "documents" ? html`<b>${r.x.title}</b><span class="hint">${r.x.snippet ? "…" + r.x.snippet + "…" : ""}</span>` : html`<b>${r.x.label}</b><span class="hint">${r.x.hint}</span>`}</a>`)}</div>`}
  </div>`
}

// The messages at the bottom. One that offers Undo stays longer, and a second change takes its place.
function Toasts() {
  const [list, setList] = useState([])
  const drop = id => setList(l => l.filter(x => x.id !== id))
  useEffect(() => bus.on("toast", t => {
    if (!t.text) return
    setList(l => [...l.filter(x => !(t.undo && x.undo)).slice(-2), t])
    setTimeout(() => drop(t.id), t.undo ? 10000 : t.bad ? 7000 : 3800)
  }), [])
  return html`<div class="toasts" role="status" aria-live="polite">${list.map(t => html`<div class="toast ${t.bad ? "bad" : ""}" key=${t.id} title=${t.text.length > 300 ? t.text : null}>${short(t.text, 300)}${t.undo && html`<button type="button" onClick=${() => {
    drop(t.id)
    t.undo()
  }}>Undo</button>`}</div>`)}</div>`
}

// One fact on its own page: where a notification or a discussion about a fact lands.
function ItemView({ id, graph }) {
  const state = useData(() => knowledgeCall("GetFact", { id }), [id])
  return html`<${Loading} state=${state}>${f => html`<div class="stack loose">
    <${PageHead} title="One fact" back=${[["Facts", href("facts")], ...f.subject ? [[f.subject.name, href("entities", f.subject.id)]] : []]}><${WatchButton} kind="fact" id=${id} label="this fact"/><//>
    <div class="panel body"><${FactBody} f=${f} properties=${graph.properties} quotes=${4} log=${false}/></div>
    <${SamePatterns} evidence=${f.evidence}/>
    <section><h2>Changelog</h2><div class="panel body"><${Changelog} id=${id} key=${id}/></div></section>
    <section><h2>Assigned to</h2><${AssignControl} kind="fact" id=${id}/></section>
    <section><h2>Discussion</h2><${Discussion} kind="fact" id=${id} key=${id}/></section></div>`}<//>`
}

// Which groups of places stand in which column of the menu.
const COLUMNS = [["Read", "Work"], ["Ontology", "Sources"], ["Checks", "Setup"]]

// The menu of places: one button in the bar with the name of the open one, and under it all of them.
function Places({ view, counts }) {
  const place = placeOf(view), all = Object.fromEntries(MENU), name = MENU.flatMap(([, links]) => links).find(([id]) => id === place)
  const waits = counts[place] ? html`<span class="n">${counts[place]}</span>` : null
  return html`<${Drop} cls="place" label="Go to a screen" button=${html`<span>${name ? name[1] : "Menu"}</span>${place === "inbox" || place === "review" ? waits : null}<${Caret}/>`}>
    ${shut => html`<nav class="places pop" aria-label="Sections">${COLUMNS.map(names => html`<div>${names.map(n => html`<section aria-label=${n}><h2>${n}</h2>
      ${all[n].map(([id, label]) => html`<a href=${href(id)} aria-current=${id === place ? "page" : null} onClick=${shut}>${label}${counts[id] > 0 && html`<span class="count">${counts[id]}</span>`}</a>`)}</section>`)}</div>`)}</nav>`}<//>`
}

// The name people see, kept in one place: the title of index.html.
const NAME = document.title

const Brand = () => html`<svg width="22" height="22" viewBox="0 0 32 32" aria-hidden="true"><path d="M3 28L16 4l13 24" fill="none" stroke="currentColor" stroke-width="4.6"/><circle cx="16" cy="22.6" r="4.2" fill="currentColor"/></svg><span>${NAME.split(" ")[0]}</span>`

// An address that no screen answers to.
const nowhere = () => html`<${Empty} title="There is no such screen">Pick one from the menu, or press <kbd>/</kbd> to search.<//>`

// Every screen by its id. `g` is the ontology as a graph, which most of them need.
const VIEWS = {
  overview: () => html`<${OverviewView}/>`,
  ask: ({ query }) => html`<${AskView} query=${query}/>`,
  search: ({ query }) => html`<${SearchView} query=${query}/>`,
  entities: ({ id, query }, g) => id ? html`<${EntityView} id=${id} graph=${g} key=${id}/>` : html`<${EntitiesView} query=${query} graph=${g}/>`,
  facts: ({ query }, g) => html`<${FactsView} query=${query} graph=${g}/>`,
  item: ({ id }, g) => html`<${ItemView} id=${location.hash.split(/[/?]/)[3]} graph=${g}/>`,
  graph: ({ query }, g) => html`<${GraphView} query=${query} graph=${g}/>`,
  themes: ({ id, query }) => html`<${ThemesView} id=${id} query=${query} key=${id || "all"}/>`,
  timeline: ({ id, query }, g) => html`<${TimelineView} id=${id} query=${query} graph=${g} key=${id || "all"}/>`,
  sources: ({ id, query }, g) => id ? html`<${DocumentView} id=${id} query=${query} graph=${g} key=${id}/>` : html`<${SourcesView} query=${query}/>`,
  records: ({ id, query }) => html`<${RecordsView} id=${id} query=${query}/>`,
  taxonomies: ({ id, query }) => html`<${TaxonomiesView} id=${id} query=${query}/>`,
  clusters: ({ id, query }) => html`<${ClustersView} id=${id} query=${query}/>`,
  live: ({ id, query }) => html`<${LiveDocsView} id=${id} query=${query}/>`,
  ontology: ({ id, query }, g) => html`<${OntologyView} id=${id} query=${query} graph=${g}/>`,
  glossary: ({ query }) => html`<${GlossaryView} query=${query}/>`,
  checkup: () => html`<${CheckupView}/>`,
  merge: ({ id, query }, g) => html`<${MergeView} id=${id} query=${query} graph=${g}/>`,
  split: ({ id, query }, g) => html`<${SplitView} id=${id} query=${query} graph=${g}/>`,
  reasoner: ({ id, query }, g) => html`<${ReasonerView} id=${id || ""} query=${query} graph=${g}/>`,
  inbox: () => html`<${InboxView}/>`,
  alerts: ({ id, query }) => html`<${AlertsView} id=${id} query=${query}/>`,
  discussions: ({ query }) => html`<${DiscussionsView} query=${query}/>`,
  review: ({ id, query }, g) => html`<${ReviewView} id=${id} query=${query} graph=${g}/>`,
  proposals: ({ id, query }, g) => html`<${ProposalsView} id=${id} query=${query} graph=${g} key=${id === "new" ? "new" : "list"}/>`,
  automations: ({ id, query }) => html`<${AutomationsView} id=${id} query=${query}/>`,
  quality: () => html`<${QualityView}/>`,
  tests: ({ id, query }) => html`<${TestsView} id=${id} query=${query}/>`,
  trust: () => html`<${TrustView}/>`,
  history: ({ id, query }, g) => html`<${HistoryView} id=${id} query=${query} graph=${g}/>`,
  people: () => html`<${PeopleView}/>`,
  connect: () => html`<${ConnectView}/>`,
  guidance: () => html`<${GuidanceView}/>`,
  models: () => html`<${ModelsView}/>`,
  pipeline: ({ query }) => html`<${PipelineView} query=${query}/>`,
  explain: ({ query }) => html`<${ExplainView} query=${query}/>`,
  walk: ({ query }) => html`<${WalkView} query=${query}/>`,
  reading: ({ id }) => html`<${ReadingView} id=${id}/>`,
  formed: ({ query }) => html`<${FormedView} query=${query}/>`,
  grouping: ({ query }) => html`<${GroupsView} query=${query}/>`,
  levels: ({ query }) => html`<${LevelsView} query=${query}/>`,
  wording: ({ id, query }) => html`<${WordingView} id=${id} query=${query}/>`,
  subjects: ({ id }) => html`<${SubjectsView} id=${id}/>`,
  same: ({ query }) => html`<${SameView} query=${query}/>`,
  presets: ({ query }) => html`<${PresetsView} query=${query}/>`,
  compare: ({ query }) => html`<${CompareView} query=${query}/>`,
  steps: ({ query }) => html`<${StepsView} query=${query}/>`,
  parts: () => html`<${PartsView}/>`,
}

// Somebody signs in where a sign-in has ended. They may be another person, so nothing of the earlier one stays.
const startAgain = () => {
  forget()
  location.reload()
}

// The screen that is open. One that cannot be shown says so, and the next address is tried anew.
function Screen({ route, graph }) {
  const [fault, clear] = useErrorBoundary()
  useEffect(() => clear(), [route])
  if (fault) return html`<${Empty} title="Could not show this" bad>The address may be cut off, or argus has a fault here. ${fault.message}<//>`
  return (VIEWS[route.view] || nowhere)(route, graph)
}

// Which workspace this is, for somebody may work in several with namespaces of the same name.
function Workspace({ team }) {
  const here = team.me && team.account && (team.account.workspaces || []).find(w => w.id === team.me.tenant)
  return here && html`<a class="workspace" href=${href("people", "workspaces")} title="The workspace you are in. Go here to open another one.">Workspace <b>${here.name}</b></a>`
}

// Who is here, behind their picture at the end of the bar: their name, the workspace, the version and the guides.
function Me({ team, version }) {
  const me = team.me, name = me && (me.mode === "members" || me.member) ? me.name : "?"
  return html`<${Drop} bare cls="me" label="You and this workspace" button=${html`<${Avatar} name=${name} size=${24} title="You and this workspace"/>`}>
    ${shut => html`<div class="who pop right" title="Your name goes on record with every change you make"><${Identity}/><${Workspace} team=${team}/>
      ${version && html`<a class="version" href=${href("history")} title="Ontology version" onClick=${shut}>Ontology version ${version}</a>`}
      <a href="/docs/" target="_blank" rel="noopener">Guides</a></div>`}<//>`
}

// Everything around a screen, for somebody who is in. `away` hides it while they sign in again, and loses nothing that they
// were writing.
function Shell({ away, onOutside }) {
  const route = useRoute()
  const team = useTeam(), alerts = useAlerts()
  useEffect(() => {
    loadTeam()
    restoreUploads()
    tellGone()
  }, [])
  // The workspace was erased, or they were taken out of it. Without a role here GetMe tells whether the namespace is gone.
  const left = error => {
    if (notIn(error)) onOutside()
    if (error?.code === "permission_denied") arrive().catch(() => {})
  }
  usePulse(location.hash.split("?")[0] || "#/overview", left)
  const graph = useData(() => ontologyCall("GetGraph"), [])
  const summary = useData(() => benchCall("GetOverview"), [])
  useEffect(() => { window.scrollTo(0, 0) }, [route.view, route.id])
  const g = graph.data, s = summary.data
  const open = s ? Object.values(s.open_items).reduce((a, b) => a + b, 0) + s.changesets_to_review.length + (s.suggestions || 0) : 0
  const unread = team.unread + alerts.unread
  useEffect(() => { document.title = [titleOf(route.view), NAME].filter(Boolean).join(" · ") }, [route.view])
  useEffect(() => left(graph.error), [graph.error])
  let view
  if (!g) view = graph.error ? html`<${Empty} title="Could not reach the service" bad>${graph.error.message}<//>` : html`<${Skeleton}/>`
  else view = html`<${Screen} route=${route} graph=${g}/>`
  return html`<div class="shell" hidden=${away}>
    <header class="topbar">
      <a class="brand" href="#/overview" aria-label=${NAME}><${Brand}/></a>
      <${Places} view=${route.view} counts=${{ review: open, inbox: unread }}/><${ScreenTabs} ...${route} counts=${{ inbox: team.unread, alerts: alerts.unread }}/><${About}/>
      <span class="grow"></span><${NamespacePicker}/><${Search}/><${TimeBar}/><${Presence}/><${Bell} unread=${unread}/><${Me} team=${team} version=${g?.version}/>
    </header>
    <div class="bars"><${PasswordBanner} account=${team.account}/><${TimeBanner} view=${route.view}/><${Tour}/></div>
    <main class="page">${view}</main>
    ${g && html`<${SourceDrawer} graph=${g}/>`}
    <${Questions}/><${KeysDialog}/><${TalkDrawer}/><${ConflictDialog}/><${SamplesDialog}/><${GuideDialog}/><${EvidenceDialog}/><${PasswordDialog} tenant=${team.me && team.me.tenant} account=${team.account}/>
    <${UploadTray}/><${DropLayer}/>
    <${Toasts}/>
  </div>`
}

// Whether the service said that the caller is in no workspace, or not in this one.
const notIn = error => !!error && /^you are not in the workspace/i.test(error.message)

// The door: nobody is in yet, or has to sign in again.
function Gate({ children }) {
  useEscape(true, () => {})   // Escape closes nothing behind the door
  return html`<div class="gate"><div class="brand"><${Brand}/></div><main>${children}</main><${Toasts}/></div>`
}

// Asks first who is there, and shows the door or the screens. Nothing else is asked for before that.
function App() {
  const [at, setAt] = useState("asking"), was = useRef(null)   // was: whose screens these are
  // Signing in goes back to the workspace that the tab was in, or to one's own when that is not for them.
  const signedIn = async () => {
    try {
      return await arrive()
    } catch (e) {
      if (!notIn(e) || !chosenTenant()) throw e
      setTenant("")
      return arrive()
    }
  }
  const enter = async ask => {
    tryAgain()
    try {
      const me = await ask()
      if (was.current && (was.current.name !== me.name || was.current.tenant !== me.tenant)) return startAgain()
      const back = !!was.current
      was.current = me
      setAt("in")
      if (back) ["time", "changed"].forEach(e => bus.emit(e))
    } catch (e) {
      if (e.code === "unauthenticated" || e.gone) return   // the event below shows the door, and the page moves on by itself
      if (was.current) return startAgain()
      setAt(notIn(e) ? "outside" : "in")
    }
  }
  useEffect(() => {
    const off = bus.on("auth", () => {
      forget()
      setAt("out")
    })
    enter(arrive)
    return off
  }, [])
  const screens = at === "in" || at === "out" && was.current
  return html`${at === "asking" && html`<main class="page"><${Skeleton}/></main>`}
    ${at === "out" && html`<${Gate}><${SignIn} onIn=${() => enter(signedIn)}/><//>`}
    ${at === "outside" && html`<${Gate}><${Welcome}/><//>`}
    ${screens && html`<${Shell} key="shell" away=${at === "out"} onOutside=${() => setAt("outside")}/>`}`
}

const root = document.getElementById("root")
root.textContent = ""
render(html`<${App}/>`, root)
