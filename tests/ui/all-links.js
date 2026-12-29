// Browser test: every link of the workbench leads somewhere. It opens each screen, follows each link of a kind that it has
// not followed yet, looks whether a screen with a heading came up at the address the link promised, and comes back. A new
// link on a screen that is listed here is tried without a change to this file.
//
//   ARGUS_DATABASE_URL=memory:// argus demo --domain temporal --backdate --team --set sign_in.open=true --addr 127.0.0.1:8767 &
//   node tests/ui/all-links.js http://127.0.0.1:8767 [screenshot-dir]
const person = require("./lib/person.js")

// What makes the links of the lists: something was said, handed over, proposed, decided and changed.
async function busyTeam({ get, service }) {
  const g = await get("/ui/graph"), as = service("Maria Keller")
  const cls = g.classes.filter(c => c.status === "accepted" && c.instances).sort((a, b) => b.instances - a.instances)[0]
  const prop = g.properties.find(p => p.status === "accepted" && p.kind === "object" && p.facts)
  const entity = (await get(`/ui/entities?class_id=${cls.id}&limit=5`)).items[0]
  const facts = (await get("/ui/facts?limit=20")).items
  const say = (kind, id, body) => as.post("/ui/team/comments", { target_kind: kind, target_id: id, body, thread_id: null })
  await say("class", cls.id, "Is this the right word, @[George]?")
  await say("entity", entity.id, "Who knows them, @[George]?")
  await say("fact", facts[0].id, "Is this still so, @[George]?")
  await as.post("/ui/team/assign", { items: [{ kind: "entity", id: entity.id }, { kind: "fact", id: facts[1].id }, { kind: "class", id: cls.id }], assignee: "George" })
  await as.post("/ui/team/owners", { target_id: cls.id, owner: "George" })
  const { id } = await as.post("/ui/team/proposals", { title: "A better name", rationale: "It is shorter", ops: [{ op: "rename", target: cls.id, label: `${cls.label} (new)` }] })
  const done = await as.post("/ui/team/proposals", { title: "Say what it means", rationale: "", ops: [{ op: "set_definition", target: prop.id, definition: "What joins the two." }] })
  await as.post(`/ui/team/proposals/${done.id}/apply`, { note: "" })
  const gone = g.properties.find(p => p.status === "accepted" && p.kind === "data" && !p.facts) || g.properties.find(p => p.status === "accepted" && p.kind === "data")
  await as.post("/ontology/ops", { ops: [{ op: "add_class", label: "partner", definition: "Works with us", parent: cls.id, aliases: [] }, { op: "deprecate", target: gone.id }], reviewer: "Maria Keller", rationale: "" })
  for (const [i, f] of facts.slice(2, 10).entries()) await as.post("/review/tags", { kind: "fact", id: f.id, review: i % 3 ? "ACCEPTED" : "REJECTED", reviewer: "Maria Keller" })
  const child = (await get("/ui/graph")).classes.find(c => c.label === "partner")
  return { cls, prop, entity, facts, proposal: id, applied: done.id, child }
}

person(async ({ page, base, check, get, service, open, links }) => {
  const { cls, prop, entity, facts, proposal, applied, child } = await busyTeam({ get, service })
  const docs = (await get("/ui/documents?limit=5")).items, relation = facts.find(f => f.object)
  const screens = ["overview", "entities", `entities/${entity.id}`, "facts?state=all", `item/fact/${facts[0].id}`, "sources", `sources/${docs[0].id}`, "records", "clusters", "taxonomies", "live", "live/new",
    "ontology", `ontology/${cls.id}`, `ontology/${child.id}`, `ontology/${prop.id}`, "ontology?version=0.1.0", "glossary", "merge", `merge?source=${cls.id}`, `merge?source=${cls.id}&target=${child.id}`, "standards", "reasoner", "inbox", "alerts",
    "discussions", "review", "review?kind=entity", "review?kind=class", "review?tab=suggestions", "review?tab=conflicts", "review?tab=schema", "proposals", `proposals/${proposal}`, `proposals/${applied}`, "proposals/new",
    "automations", "automations/new", "automations?tab=runs", "quality", "trust", "tests", "history", "history?tab=compare&from=0.0.0", "history?tab=log", "history?tab=people",
    "people", "connect", "guidance", "timeline", `timeline/${entity.id}`, "graph", `graph?focus=${(relation.subject || entity).id}`]
  let n = 0
  for (const s of screens) n = await links(() => open(s))
  await check(`the ${screens.length} screens have links of many kinds`, n > 80, n)
  await check("an address that no screen has says so", async () => {
    await page.goto(`${base}/#/nowhere`)
    return page.getByText("There is no such screen").isVisible()
  })
}, { as: "George" })
