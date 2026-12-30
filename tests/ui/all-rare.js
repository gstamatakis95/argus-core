// Browser test: the controls that a demo shows only now and then, because they belong to an empty list, to a rare state,
// or to a person with few rights. Where the demo never gets there, the answer of the service is changed on its way.
//
//   ARGUS_DATABASE_URL=memory:// argus demo --team --set sign_in.open=true --addr 127.0.0.1:8767 &
//   node tests/ui/all-rare.js http://127.0.0.1:8767 [screenshot-dir]
const person = require("./lib/person.js")

const many = (one, n) => Array.from({ length: n }, () => one)

// ---- what stands beside the graph ----
async function beside({ page, here, open, press, button, links, pretend, check, rpc }) {
  const side = page.locator(".gside"), canvas = page.locator(".gstage canvas"), head = side.locator("h2")
  const ticket = (await rpc("KnowledgeService/ListEntities", { limit: 200, fold: true })).folded?.[0]
  const group = side.locator(".gtop button", { hasText: ticket.class }).first()
  const graph = async () => {
    await open("graph")
    await page.reload()
    await page.locator(".gcount").waitFor()
  }
  const show = async (what = group) => {
    await graph()
    await what.click()
    await button("Hide", side).waitFor()
  }
  await graph()
  if (!await group.count()) console.log("     the graph lists: " + (await side.locator(".gtop button").allInnerTexts()).join(", "))
  await show()
  await links(show)
  await show()
  const next = side.locator(".glinks button").first(), name = (await next.innerText()).replace(/ \(\d+\)$/, "")
  await next.click()
  await check("a neighbour of many is chosen", async () => await head.innerText() === name)
  await show()
  await press("Show them one by one", side)
  await check("the many are drawn one by one", () => here().includes("unfold="))
  await show()
  await press("Hide", side)
  await check("the many are hidden", () => here().includes("hide="))

  // one entity with more to say than fits
  const thing = side.locator(".gtop button", { hasNotText: ticket.class }).first()
  const less = await pretend("**/*.KnowledgeService/GetEntity", d => {
    const f = d.facts?.find(x => !x.object)
    return f && { ...d, facts: [...d.facts, ...many(f, 12)] }
  })
  await links(() => show(thing))
  await less()

  // a link, found with the mouse on the picture
  await graph()
  await page.waitForTimeout(800)
  const box = await canvas.boundingBox(), ends = head.locator("button")
  const find = async () => {
    for (let y = 0.2; y < 0.85; y += 0.05) {
      for (let x = 0.15; x < 0.85; x += 0.04) {
        await page.mouse.click(box.x + box.width * x, box.y + box.height * y)
        await page.waitForTimeout(30)
        if (await ends.count() === 2) return true
      }
    }
    return false
  }
  await check("a link of the picture opens beside it", find)
  const last = await ends.last().innerText()
  await ends.last().click()
  await check("the end of a link is chosen", async () => await head.innerText() === last)
  await graph()
  await page.waitForTimeout(800)
  await find()
  const first = await ends.first().innerText()
  await ends.first().click()
  await check("and its start", async () => await head.innerText() === first)
  const more = await pretend("**/*.KnowledgeService/GetGraph", d => ({ ...d, edges: d.edges.map(e => ({ ...e, count: e.count + 50 })) }))
  await links(async () => {
    await graph()
    await page.waitForTimeout(800)
    await find()
  })
  await more()
  await canvas.dispatchEvent("pointercancel", { pointerId: 1 })
}

// ---- lists that are empty, or that hold what only an older workspace has ----
async function lists({ page, open, press, says, closes, links, pretend, check, rpc }) {
  const show = (hash, ready) => async () => {
    await open(hash)
    await page.reload()
    await page.locator(ready).first().waitFor()
  }
  const entity = (await rpc("KnowledgeService/ListEntities", { limit: 1 })).items[0], cls = (await rpc("OntologyService/GetGraph")).classes[0]
  const cases = [
    ["**/*.ReviewService/GetLearning", () => ({ labels: 0, skill: { all: {} } }), "trust", ".empty"],
    ["**/*.TeamService/GetInbox", d => ({ ...d, assigned: [], owned: [], discussions: [], notifications: [] }), "inbox", ".help"],
    ["**/*.TeamService/GetMe", d => ({ ...d, member: false, setup: true }), "inbox", ".notice"],
    ["**/*.TeamService/GetQuality", d => ({ ...d, gaps: [{ key: "entity_x", label: "Things without a name", n: 3, items: [{ id: entity.id, label: entity.name }], to: "#/entities?review=UNREVIEWED" }, { key: "fact_x", label: "Facts without a day", n: 2, items: [], to: "#/facts" }] }), "quality", ".gap"],
    ["**/*.TeamService/ListConflicts", d => ({ ...d, schema: [{ kind: "class", a: { ...cls, uses: 3 }, b: { ...cls, uses: 1, label: "client" }, reasons: ["share a name"] }] }), "review?tab=conflicts", ".mg-list"],
    ["**/*.OntologyService/ListDuplicates", d => ({ ...d, merged: [{ id: cls.id, label: "client", into: { id: cls.id, label: cls.label }, kind: "class", by_person: false, by: "agent", at: new Date().toISOString() }] }), "merge", ".mg-made"],
    ["**/*.KnowledgeService/ListEntities", d => ({ ...d, common: [{ property: "uses", id: entity.id, name: entity.name, n: 3 }] }), `entities?class_id=${cls.id}`, ".common"],
  ]
  for (const [address, change, hash, ready] of cases) {
    const end = await pretend(address, change)
    await links(async () => {
      await show(hash, ready)()
      if (hash === "quality") await press(/Things without a name/)
    })
    await end()
  }

  // the matching with standards before it ran, and after the ontology grew
  for (const [change, name] of [[d => ({ ...d, state: null }), "Find matches"], [d => ({ ...d, stale: 2 }), "Match now"]]) {
    const end = await pretend("**/*AlignService/View", change)
    await show("standards", ".page h1")()
    const run = page.waitForResponse("**/*AlignService/Refresh")
    await press(name)
    await check(`${name} runs the matcher`, async () => (await run).ok())
    await end()
  }

  // two that may be the same, and a summary that is out of date
  const pair = (await rpc("KnowledgeService/ListEntities", { limit: 2 })).items.map(e => ({ id: e.id, name: e.name, class: e.class }))
  const asks = await pretend("**/*.TeamService/ListConflicts", d => ({ ...d, asks: [{ id: "itm_x", kind: "duplicate", title: "The same?", detail: { pair, evidence: {} } }], counts: { ...d.counts, asks: 1 } }))
  await links(show("review?tab=conflicts", ".stack a.name"))
  await asks()
  const told = await pretend("**/*.KnowledgeService/GetSummary", d => ({ ...d, stale: true, locked: false }))
  await show(`entities/${entity.id}`, ".summary")()
  await press("Edit", page.locator(".summary"))
  await press("Cancel", page.locator(".summary"))
  await press("Refresh", page.locator(".summary"))
  await says("Summary brought up to date")
  await told()

  // an entity whose class has no property
  const region = (await rpc("KnowledgeService/ListEntities", { limit: 200 })).items.find(e => e.class === "region")
  await open(`entities/${region.id}`)
  await closes("adding a fact that cannot be", () => press(/^Add a? ?fact/), "Close")
}

// ---- when the service is away, and a long history ----
async function trouble({ page, open, press, pretend, check, rpc }) {
  await open("overview")
  await page.route("**/*.KnowledgeService/ListFacts", route => route.fulfill({ status: 500, json: { detail: "Out of order" } }))
  await page.goto(page.url().split("#")[0] + "#/facts")
  await page.getByText("Could not load this").waitFor()
  await page.unroute("**/*.KnowledgeService/ListFacts")
  await press("Try again")
  await check("Try again loads the list", () => page.locator("table tbody tr").first().isVisible())

  const f = (await rpc("KnowledgeService/ListFacts", { limit: 1 })).items[0]
  const end = await pretend("**/*.HistoryService/GetPlane", d => ({ ...d, rects: [...d.rects, ...Array.from({ length: 70 }, (_, i) => ({ ...d.rects[0], id: `ass_${i}`, vid: `v${i}` }))] }))
  await open(`item/fact/${f.id}`)
  const log = page.locator(".clog li")
  await log.first().waitFor()
  const before = await log.count()
  await press(/^Show \d+ older changes/)
  await check("older changes are added", async () => await log.count() > before)
  await end()
}

// ---- small things that no other suite needs ----
async function small({ page, open, press, button, field, dialog, says, escape, links, calm, check, rpc }) {
  // merging two entities, with the smaller name kept
  const [a, b] = (await rpc("KnowledgeService/ListEntities", { limit: 200 })).items.filter(e => e.class === "account").sort((x, y) => y.facts - x.facts)
  await open(`entities?class_id=${a.class_id}`)
  for (const e of [a, b]) await page.locator("tr", { hasText: e.name }).locator("input[type=checkbox]").first().check()
  await press(/^Merge/)
  await dialog.getByLabel(new RegExp(b.name)).check()
  await press("Merge", dialog)
  await says(`into “${b.name}”`)
  await check("the chosen name stays", async () => (await rpc("KnowledgeService/GetEntity", { id: b.id })).name === b.name)

  // the names in the comparison of two classes, and two that cannot be merged
  const graph = await rpc("OntologyService/GetGraph"), id = label => graph.classes.find(c => c.label === label).id
  await open(`merge?source=${id("feature request")}&target=${id("issue")}`)
  await calm()
  await page.locator(".mg-main input").first().fill("problem")
  await page.locator(".mg-main textarea").first().fill("Something that does not work")
  await check("the name to keep is typed", async () => await page.locator(".mg-main input").first().inputValue() === "problem")
  const property = graph.properties.find(p => p.domain && p.label === "relies on"), other = graph.properties.find(p => p.label === "seat count")
  await links(async () => {
    await open(`merge?source=${property.id}&target=${other.id}`)
    await page.getByText("These two cannot be merged").waitFor()
  })

  // a new version of the ontology, with what it added
  const vendor = () => rpc("OntologyService/GetGraph").then(g => g.classes.find(c => c.label === "vendor").id)
  for (const op of [() => ({ op: "add_class", label: "vendor", parent: null, definition: "Somebody we buy from" }), async () => ({ op: "set_definition", target: await vendor(), definition: "Somebody who sells to us" })]) {
    await rpc("OntologyService/EditOntology", { ops: [await op()] })
    await links(async () => {
      await open("history")
      await page.reload()
      await page.locator(".diff").waitFor()
    })
  }

  // a proposal in plain words
  await open("proposals/new")
  await field(/^Or say it in plain words/).fill("rename region to territory")
  await press("Draft")
  await check("the words become a change", () => page.getByText("1 change in this proposal").isVisible())

  // an answer kept as a test
  await open("ask?q=" + encodeURIComponent(`Which plan is ${b.name} on?`))
  const save = button(/as (a )?test/i)
  await save.waitFor()
  await save.click()
  await dialog.locator('[name="dataset"]').selectOption("")
  await dialog.locator('[name="name"]').fill("Plans")
  await escape()
  await check("Escape drops the test", async () => !await dialog.count())
  await calm()

  // words of a source, in the drawer
  const f = (await rpc("KnowledgeService/ListFacts", { limit: 50 })).items.find(x => x.evidence.length)
  await open(`item/fact/${f.id}`)
  await page.locator("button.quote").first().click()
  await page.locator(".drawer mark").first().click()
  await check("a passage in the drawer changes nothing", () => page.locator(".drawer").isVisible())
  await page.locator(".drawer").getByRole("button", { name: "Close" }).click()

  // a copy of the namespace that is being made, closed before it is done
  await press("Clone")
  await page.getByTestId("clone-start").click()
  await page.getByText(/^Cloning/).first().waitFor()
  await escape()
  await check("the copy goes on without its window", async () => !await dialog.count())
}

// ---- somebody who only looks, and somebody without a team ----
async function others({ page, here, arrives, pretend, check }) {
  const lena = await arrives("Lena Fischer")
  await lena.links(() => lena.open("glossary"))
  await lena.page.context().close()
  const end = await pretend("**/*.TeamService/GetMe", d => ({ ...d, member: false, members: [] }))
  await page.reload()
  await page.getByLabel(/^Your name, recorded/).fill("Nobody Yet")
  await check("a name is enough without a team", () => page.evaluate(() => localStorage.getItem("argus.reviewer") === "Nobody Yet"))
  await page.getByRole("link", { name: "Add your colleagues" }).click()
  await check("colleagues are added under People", () => here() === "#/people")
  await end()
}

person(async all => {
  for (const part of [beside, lists, trouble, small, others]) {
    console.log(`     ${part.name}`)
    await part(all)
  }
}, { as: "George", fine: /status of [45]/ })
