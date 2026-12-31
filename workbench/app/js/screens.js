// The map of the workbench: every screen once, with the place it has in the menu. The menu, the tabs, the search box
// and the browser suite "screens" all read this list, and docs/pages/design.html says which job each screen serves.

// The menu: groups with a name, in the order of the work. The first group needs none.
export const MENU = [
  ["", [["overview", "Overview"], ["ask", "Ask"]]],
  ["Knowledge", [["entities", "Entities"], ["facts", "Facts"], ["graph", "Graph"], ["timeline", "Timeline"], ["sources", "Sources"], ["clusters", "Clusters"], ["taxonomies", "Taxonomies"], ["live", "Live documents"], ["ontology", "Ontology"]]],
  ["Work", [["inbox", "Inbox"], ["review", "Review"], ["automations", "Automations"]]],
  ["Checks", [["quality", "Quality"], ["history", "History"]]],
  ["Setup", [["people", "People"], ["connect", "Connect an agent"], ["models", "Models"]]],
]

// A place with several screens shows them as tabs. The key is its link in the menu. A tab is a screen, a label, and
// the query when several tabs are one screen.
export const TABS = {
  ontology: [["ontology", "Map"], ["glossary", "Glossary"], ["merge", "Merge"], ["split", "Split"], ["reasoner", "Reasoner"]],
  sources: [["sources", "Documents"], ["records", "Records"]],
  inbox: [["inbox", "For you"], ["alerts", "Alerts"], ["discussions", "Discussions"]],
  review: [["review", "Next"], ["review", "Suggested by agents", { tab: "suggestions" }], ["review", "Conflicts", { tab: "conflicts" }],
    ["review", "Schema changes", { tab: "schema" }], ["proposals", "Proposals"]],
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
