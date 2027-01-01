// The map of the workbench: every screen once, with the place it has in the menu. The menu, the tabs, the search box
// and the browser suite "screens" all read this list, and docs/pages/design.html says which job each screen serves.

// The menu: groups with a name, in three columns, the first one read first.
export const MENU = [
  ["Read", [["overview", "Overview"], ["ask", "Ask"], ["entities", "Entities"], ["facts", "Facts"], ["graph", "Graph"], ["themes", "Themes"], ["timeline", "Timeline"], ["live", "Live documents"]]],
  ["Work", [["inbox", "Inbox"], ["review", "Review"], ["automations", "Automations"]]],
  ["Ontology", [["ontology", "Ontology"], ["glossary", "Glossary"], ["merge", "Merge"], ["split", "Split"], ["checkup", "Checkup"], ["reasoner", "Reasoner"]]],
  ["Sources", [["sources", "Sources"], ["records", "Records"], ["clusters", "Clusters"], ["taxonomies", "Taxonomies"]]],
  ["Checks", [["quality", "Quality"], ["history", "History"]]],
  ["Setup", [["pipeline", "Pipeline"], ["people", "People"], ["connect", "Connect an agent"], ["models", "Models"]]],
]

// A place with several screens has a second list beside it in the bar. The key is its link in the menu. A tab is a
// screen, a label, and the query when several tabs are one screen.
export const TABS = {
  ask: [["ask", "Ask"], ["search", "Search"]],
  inbox: [["inbox", "For you"], ["alerts", "Alerts"], ["discussions", "Discussions"]],
  review: [["review", "Next"], ["review", "Suggested by agents", { tab: "suggestions" }], ["review", "Conflicts", { tab: "conflicts" }],
    ["review", "Schema changes", { tab: "schema" }], ["proposals", "Proposals"]],
  pipeline: [["pipeline", "All stages"], ["explain", "Explain a question"], ["walk", "Graph walk"], ["reading", "Explain a document"], ["formed", "From words to ontology"], ["grouping", "Groups of documents"],
    ["levels", "From few to many"], ["wording", "Inside a group"], ["subjects", "Subjects"], ["same", "Same or different"], ["steps", "Models for each step"], ["presets", "Presets"], ["compare", "Compare presets"]],
  models: [["models", "Providers"], ["guidance", "Prompts and guidance"]],
  quality: [["quality", "Progress"], ["trust", "Trust"], ["tests", "Answer tests"]],
}

const LINKS = MENU.flatMap(([, links]) => links)
// The link in the menu that a screen belongs to.
export const placeOf = view => Object.keys(TABS).find(k => TABS[k].some(([v]) => v === view)) || view

// Every screen as [id, name, where it is], for the search box and the title of the window.
export const SCREENS = LINKS.flatMap(([id, name]) => TABS[id]
  ? TABS[id].filter(([v], i, all) => all.findIndex(([w]) => w === v) === i).map(([v, tab]) => v === id ? [id, name, ""] : [v, tab, name])
  : [[id, name, ""]])
// A page that is in no menu has no name of its own here.
export const titleOf = view => (SCREENS.find(([id]) => id === view) || [])[1]
