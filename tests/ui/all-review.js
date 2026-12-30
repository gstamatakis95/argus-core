// Browser test: every control of Review, Proposals, the inbox and Discussions: the queue by mouse and by key, conflicts,
// the questions of the agents, schema changes, suggestions, and a proposal of every kind.
//
//   ARGUS_DATABASE_URL=memory:// argus demo --team --set sign_in.open=true --addr 127.0.0.1:8767 &
//   node tests/ui/all-review.js http://127.0.0.1:8767 [screenshot-dir]
const person = require("./lib/person.js")

// An agent's call, as an MCP client sends it.
const agent = async (base, name, args) => {
  const r = await fetch(base + "/mcp", { method: "POST", headers: { accept: "application/json, text/event-stream", "content-type": "application/json" },
    body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/call", params: { name, arguments: args } }) })
  return JSON.parse((await r.json()).result.content[0].text)
}

// ---- the queue ----
async function queue({ page, open, unfold, settled, here, press, field, says, links, check, rpc }) {
  const cards = page.locator(".next"), kinds = page.locator('.seg[aria-label="Kind"] button')
  const listed = async q => (await rpc("TeamService/ListWork", { limit: 15, order: "active", ...q })).items
  await open("review")
  await cards.first().waitFor()
  for (const [name, kind] of [["Entities", "entity"], ["Classes", "class"], ["Properties", "property"], ["Facts", "fact"]]) {
    await kinds.filter({ hasText: name }).click()
    await check(`only ${name.toLowerCase()}`, async () => (await cards.locator(".tag.class:first-child").allInnerTexts()).every(t => t === kind) && here().includes(`kind=${kind}`))
    await links(() => open(`review?kind=${kind}`))
    await open(`review?kind=${kind}`)
  }
  await kinds.first().click()
  await check("all kinds again", async () => !/kind=/.test(here()))
  await press("Next")
  await check("the next page", async () => /offset=15/.test(here()) && /^16 to 30/.test(await page.locator(".pager .num").innerText()))
  await press("Previous")
  await field("Whose").selectOption("unassigned")
  await check("what nobody has", async () => /scope=unassigned/.test(here()) && await cards.count() > 0)
  await press("Take it", cards.first())
  await says("It is yours")
  await field("Whose").selectOption("mine")
  await check("what is mine", async () => await cards.count() > 0)
  await field("Whose").selectOption("all")
  await check("everybody's again", async () => await cards.count() === 15)
  await unfold(page.locator("details.more summary"))
  await press("Fixed")
  await check("the fixed order", async () => /order=classic/.test(here()) && await cards.locator(".lchip").count() === 0)
  await unfold(page.locator("details.more summary"))
  await press("Learning")
  await check("the order that learns", async () => !/order=/.test(here()))

  // with the keyboard alone
  await page.reload()
  await open("review?kind=fact")
  await cards.first().waitFor()
  await settled()
  await page.keyboard.press("j")
  await check("j goes to the next card", async () => /cur/.test(await cards.nth(1).getAttribute("class")))
  await page.keyboard.press("k")
  let first = (await listed({ kind: "fact" }))[0]
  await page.keyboard.press("a")
  await says("Accepted")
  await check("a accepts the current card", async () => (await rpc("KnowledgeService/GetFact", { id: first.id })).review === "ACCEPTED")
  await page.reload()
  await cards.first().waitFor()
  first = (await listed({ kind: "fact" }))[0]
  await settled()
  await page.keyboard.press("x")
  await says("Rejected")
  await check("x rejects it", async () => (await rpc("KnowledgeService/GetFact", { id: first.id })).review === "REJECTED")
  await open("review?kind=entity")
  await cards.first().locator(".tag.class", { hasText: "entity" }).first().waitFor()
  await settled()
  await page.keyboard.press("o")
  await check("o opens it", async () => /entities\/ent_/.test(here()))
  await open("review")
  await page.reload()
  await cards.nth(2).click({ position: { x: 4, y: 4 } })
  await check("a click makes a card the current one", async () => /cur/.test(await cards.nth(2).getAttribute("class")))
  await press(/^Keys/)
  await check("Keys lists the keys of the screen", () => page.locator(".modal", { hasText: "Open to check or fix" }).isVisible())
  await settled()
  await page.keyboard.press("Escape")
  await check("Escape closes them", async () => !await page.locator(".modal").count())
}

// ---- conflicts, with questions of every kind ----
async function conflicts({ page, open, calm, press, field, says, links, check, rpc, service }) {
  const g = await rpc("OntologyService/GetGraph"), account = g.classes.find(c => c.label === "account"), prop = label => g.properties.find(p => p.label === label)
  const twins = []
  for (const name of ["Borealis Group", "Borealis Grup"]) twins.push(await rpc("KnowledgeService/AddEntity", { class_id: account.id, name }))
  const fact = (await rpc("KnowledgeService/ListFacts", { limit: 1, property_id: prop("subscribes to").id })).items[0], entity = await rpc("KnowledgeService/GetEntity", { id: twins[0].id })
  // The agents ask these only when a model reads something odd, so the test puts them on the list itself.
  const asks = [
    { id: "q1", kind: "violation", fact }, { id: "q2", kind: "violation", fact }, { id: "q3", kind: "violation", fact },
    { id: "q4", kind: "retype", entity: { ...entity, class: "account" }, suggested: { id: g.classes.find(c => c.label === "competitor").id, label: "competitor" } }, { id: "q5", kind: "retype", entity: { ...entity, class: "account" } },
    { id: "q6", kind: "planned_conflict", text: "rename plan to tariff", payload: { error: "It is retired tomorrow" } }, { id: "q7", kind: "planned_conflict", text: "rename plan", payload: { error: "" } },
    { id: "q8", kind: "lock_conflict", text: "rename team to crew" }, { id: "q9", kind: "lock_conflict", text: "retire team" }, { id: "q10", kind: "violation", fact },
    { id: "q11", kind: "violation", fact }, { id: "q12", kind: "violation", fact }].map(x => ({ payload: {}, confidence: 0.5, created_at: new Date().toISOString(), ...x }))
  const answers = [], facts = (await rpc("KnowledgeService/ListFacts", { limit: 4, review: "UNREVIEWED" })).items.slice(2)
  const group = { why: "Only one value is allowed, and the sources give several", subject: facts[0].subject, property: facts[0].property, facts }
  let kept = false
  await page.route("**/*.TeamService/ListConflicts", async route => {
    const r = await route.fetch(), d = await r.json(), left = asks.filter(a => !answers.some(x => x.id === a.id))
    d.asks = [...left, ...d.asks]
    if (!kept) d.values = [group]
    d.counts.asks += left.length
    d.total += left.length
    route.fulfill({ response: r, json: d })
  })
  await page.route("**/*.ReviewService/DecideItem", route => {
    const said = route.request().postDataJSON()
    if (!said.id.startsWith("q")) return route.continue()
    answers.push(said)
    route.fulfill({ json: { ok: true } })
  })
  const said = async (id, action, more = () => true) => {
    await check(`the answer to ${id} is ${action}`, () => answers.some(a => a.id === id && a.action === action && more(a)), JSON.stringify(answers))
    await check(`${id} leaves the list`, async () => await cards.count() === all - answers.length)
    await calm()
  }
  await open("review?tab=conflicts")
  const cards = page.locator(".doubt")
  await links(() => open("review?tab=conflicts"))
  await open("review?tab=conflicts")
  await cards.first().waitFor()
  const all = await cards.count()
  // two keys before the list is new: the second one must not change the answer
  await page.evaluate(() => ["a", "x"].forEach(key => document.body.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true }))))
  await said("q1", "accept")
  await check("a second key does not answer it again", () => answers.length === 1, JSON.stringify(answers))
  await page.keyboard.press("x")
  await said("q2", "reject", a => a.reason === "not_stated")
  await page.keyboard.press("s")
  await said("q3", "defer")
  await field("Class", cards.first()).selectOption({ label: "account" })
  await field("Class", cards.first()).selectOption({ label: "competitor" }).catch(() => field("Class", cards.first()).selectOption(asks[3].suggested.id))
  await press("Use this class", cards.first())
  await said("q4", "edit", a => a.edit.class_id === asks[3].suggested.id)
  await press("Keep account", cards.first())
  await said("q5", "reject")
  await press("Keep the planned change", cards.first())
  await said("q6", "reject")
  await press("Try it again", cards.first())
  await said("q7", "accept")
  await press("Apply it anyway", cards.first())
  await said("q8", "accept")
  await press("Keep my version", cards.first())
  await said("q9", "reject")
  const last = cards.filter({ hasText: "Breaks a rule" })
  await press("Accept", last.first())
  await said("q10", "accept")
  await press("Reject", last.first())
  await said("q11", "reject")
  await press("Set aside", last.first())
  await said("q12", "defer")
  await cards.first().click({ position: { x: 4, y: 4 } })

  kept = true
  await press("Keep this one")
  await says("Kept that one and rejected the rest")
  await check("one value is kept, the other is not", async () => (await rpc("KnowledgeService/GetFact", { id: facts[0].id })).review === "ACCEPTED" && (await rpc("KnowledgeService/GetFact", { id: facts[1].id })).review === "REJECTED")
  const pair = page.locator("tr", { hasText: "Borealis Grup" })
  await pair.getByRole("button", { name: /^Merge into/ }).click()
  await says("Merged")
  await check("the two are one", async () => (await rpc("KnowledgeService/ListEntities", { q: "Borealis" })).items.length === 1)
  await page.unroute("**/*.TeamService/ListConflicts")
  // a fact from a document that never says who it is about
  const vague = await rpc("IngestService/PutDocument", { format: "text", ref: "vague-note", content: "They told us that they moved to the Summit plan." })
  const added = await rpc("KnowledgeService/AddFacts", { facts: [{ subject: "Quillfeather", subject_class: "account", property: "subscribes to", object: "Summit", quote: "they moved to the Summit plan", doc_id: vague.id }] })
  await check("a fact about somebody the document never names waits", added.facts[0].status === "waiting", JSON.stringify(added))
  const real = page.locator(".doubt")
  await open("review?tab=conflicts")
  const unnamed = real.filter({ hasText: "The document never names Quillfeather" })
  await check("it is asked with the reason", async () => /subject in doubt/i.test(await unnamed.innerText()))
  await press("Accept", unnamed)
  await check("a person can say that it is right", async () => (await rpc("KnowledgeService/GetFact", { id: added.facts[0].fact_id })).review === "ACCEPTED")
  if (await real.count()) await press("Set aside", real.first())
  await service("George")("TeamService/ListConflicts")
}

// ---- schema changes ----
async function schema({ page, open, press, field, says, links, check, rpc }) {
  const cs = (await rpc("OntologyService/ListChanges")).items.find(c => c.kind === "discovery"), rows = page.locator("table.list tbody tr")
  const op = async i => (await rpc("OntologyService/GetChange", { id: cs.id })).ops[i]
  await links(() => open("review?tab=schema"))
  await open("review?tab=schema")
  await page.locator(".versions button").first().click()
  await check("a set of changes has its own address", async () => page.url().includes(cs.id))
  await press("Rename", rows.nth(0))
  await press("Cancel", rows.nth(0))
  await press("Rename", rows.nth(0))
  await field("New name", rows.nth(0)).fill("customer account")
  await press("Save name", rows.nth(0))
  await says("Renamed to “customer account”")
  await check("the class has the new name", async () => (await rpc("OntologyService/GetGraph")).classes.some(c => c.label === "customer account"))
  await press("Accept", rows.nth(1))
  await says("Accepted")
  await check("one change is accepted", async () => (await op(1)).status === "accepted")
  const last = await rows.count() - 1
  await field("Reject", rows.nth(last)).selectOption({ label: "Not relevant to us" })
  await says("Rejected and undone")
  await check("one is rejected", async () => (await op(last)).status === "rejected")
  await press(/^Accept the remaining \d+/)
  await says("Accepted the remaining")
  await check("nothing is left to decide", async () => (await rpc("OntologyService/GetChange", { id: cs.id })).ops.every(o => o.status !== "applied") && !await page.getByRole("button", { name: /^Accept the remaining/ }).count())
}

// ---- suggestions, decided with keys ----
async function suggestions({ page, base, open, calm, press, says, links, check, rpc }) {
  const facts = (await rpc("KnowledgeService/ListFacts", { limit: 60, review: "UNREVIEWED" })).items.filter(f => f.object)
  const sent = []
  for (const f of facts.slice(0, 23)) sent.push(await agent(base, "report_wrong_answer", { fact_id: f.id, agent: "Test agent", why: "It is not so." }))
  const account = (await rpc("KnowledgeService/ListEntities", { limit: 1, class_id: (await rpc("OntologyService/GetGraph")).classes.find(c => c.label === "account").id })).items[0]
  await agent(base, "suggest_fact", { subject: account.id, property: "seat count", object: "7070707", agent: "Test agent", why: "Told on the phone." })
  await check("the agent is told to wait", sent.every(s => s.status === "waiting"), JSON.stringify(sent[0]))
  const cards = page.locator(".sg")
  // Shows a list and turns its page when the card is not on the first one.
  const turnTo = async (card, list = "") => {
    await open(`review?tab=suggestions${list}`)
    await page.reload()
    await cards.first().waitFor()
    await calm()
    if (!await card.count()) await press("Next")
    await card.waitFor()
  }
  await links(() => open("review?tab=suggestions"))
  await open("review?tab=suggestions")
  await press("Next")
  await check("the next page of suggestions", async () => /offset=20/.test(page.url()) && await cards.count() === 4)
  await press("Previous")
  await check("the first page", async () => await cards.count() === 20)
  await cards.nth(1).click({ position: { x: 3, y: 3 } })
  await check("a click makes one the current one", async () => /cur/.test(await cards.nth(1).getAttribute("class")))
  const id = await page.locator(".sg.cur").getAttribute("data-id")
  await page.keyboard.press("x")
  await says("Rejected. No fact was changed.")
  await check("x rejects it", async () => (await rpc("ReviewService/ListSuggestions", { state: "rejected" })).items.some(s => s.id === id))
  await check("the rejected one leaves the list", async () => await page.locator(`.sg[data-id="${id}"]`).count() === 0)
  const next = await page.locator(".sg.cur").getAttribute("data-id")
  await page.keyboard.press("a")
  await says("Accepted")
  await check("a accepts it", async () => (await rpc("ReviewService/ListSuggestions", { state: "accepted" })).items.some(s => s.id === next))
  const value = cards.filter({ hasText: "7070707" })
  await turnTo(value)
  await press("Accept", value)
  await says("Accepted. The fact is in the graph now.")
  await links(async () => {
    await open("review?tab=suggestions&state=accepted")
    await value.getByRole("link", { name: /^Open / }).waitFor()
  })
  await agent(base, "report_wrong_answer", { question: "Who is the largest?", answer: "Nobody.", agent: "Test agent", why: "It is known." })
  const report = cards.filter({ hasText: "Who is the largest?" })
  await turnTo(report)
  await press("Handled", report)
  await check("a handled report leaves the list", async () => !await report.count())
  await turnTo(report, "&state=accepted")
  await press("Save as test", report)
  await press("Cancel", page.locator(".modal"))
  await check("the question can be kept as a test, or not", async () => !await page.locator(".modal").count())
  await press(/^Waiting/)
  await check("what waits is shown again", async () => await cards.count() > 0 && !/state=accepted/.test(page.url()))
}

// ---- proposals: every kind of change in one, votes, and every way it can end ----
async function proposals({ page, open, here, press, field, link, says, links, check, rpc, service }) {
  const change = page.locator(".editor .cols"), choose = (label, value) => field(label, change).selectOption(value)
  const kind = label => field("Change", change).selectOption({ label }), add = () => press("Add this change")
  const lines = page.locator(".row.line")
  // Two classes that nothing uses, for only such a class can go.
  await rpc("OntologyService/EditOntology", { ops: ["spare part", "loose end"].map((label, i) => ({ op: "add_class", id: `cls_spare${i}`, label, definition: "", parent: null, aliases: [] })) })
  await open("proposals/new")
  await page.reload()
  await add()
  await says("Fill in the change first")
  let n = 0
  const added = async what => check(`${what} is in the proposal`, async () => await lines.count() === n + 1).then(() => { n++ })
  await choose("Which one", { label: "team" })
  await field("New name", change).fill("crew")
  await add()
  await added("a new name")
  await kind("Rewrite the definition of")
  await choose("Which one", { label: "region" })
  await field("New definition").fill("A part of the world")
  await add()
  await added("a definition")
  await kind("Move a class under another")
  await choose("Which one", { label: "region" })
  await choose("Under", { label: "feature" }).catch(async () => change.locator("select").nth(2).selectOption((await rpc("OntologyService/GetGraph")).classes.find(c => c.label === "feature").id))
  await add()
  await added("a move")
  await kind("Merge one into another")
  await choose("Merge this", { label: "bug" })
  await choose("Into", { label: "feature request" })
  await add()
  await added("a merge")
  await kind("Retire")
  await choose("Which one", { label: "spare part" })
  await add()
  await added("a class that goes")
  await kind("Add a class")
  await field("Name", change).fill("invoice")
  await change.locator("select").nth(1).selectOption("")
  await field("Definition").fill("What somebody pays")
  await add()
  await added("a class")
  await kind("Add a property")
  await field("Name", change).fill("amount")
  await change.locator("select").nth(1).selectOption((await rpc("OntologyService/GetGraph")).classes.find(c => c.label === "plan").id)
  await field("Points to or holds", change).selectOption("money")
  await field("Definition").fill("How much it is")
  await add()
  await added("a property that holds a value")
  await press("Remove", lines.nth(4))
  await check("one can be taken out", async () => await lines.count() === n - 1 && !/spare part/.test(await lines.allInnerTexts().then(t => t.join())))
  await page.locator("input[placeholder^='Or say it']").fill("rename plan to tariff")
  await page.keyboard.press("Enter")
  await check("plain words become a change", async () => await lines.count() === n && /tariff/.test((await lines.allInnerTexts()).join()))
  await check("they give the proposal a title", async () => /rename plan/i.test(await field("Title").inputValue()))
  await field("Title").fill("A clean start")
  await field(/^Reason/).fill("The words of the contracts")
  await press("Propose")
  await says("Proposed.")
  await check("the proposal opens", async () => /proposals\/\w+_/.test(here()) && await page.getByText("A clean start").first().isVisible())
  const id = here().split("/")[2].split("?")[0], at = async () => rpc("TeamService/GetProposal", { id })
  await press("In favour")
  await says("Noted")
  await check("a vote counts", async () => (await at()).votes.length === 1)
  await press("Needs changes")
  await says("Noted. Say what should change")
  await check("one person has one vote", async () => (await at()).votes.length === 1 && (await at()).votes[0].vote === "changes")
  await press("Needs changes")
  await says("Noted")
  await check("and can take it back", async () => !(await at()).votes.length)
  await field("Decision note (optional)").fill("Agreed on Monday")
  await press("Apply to the ontology")
  await says("Applied. The ontology is now version")
  const graph = await rpc("OntologyService/GetGraph")
  await check("all of it is in the ontology", ["crew", "invoice", "tariff"].every(l => graph.classes.some(c => c.label === l && c.status === "accepted")) && graph.properties.some(p => p.label === "amount" && p.range === "money") && graph.classes.find(c => c.label === "region").definition === "A part of the world")
  await check("the note is on record", () => page.getByText("Agreed on Monday").isVisible())
  await links(() => open(`proposals/${id}`))

  const target = "cls_spare1"
  const make = title => service("Maria Keller")("TeamService/Propose", { title, ops: [{ op: "deprecate", target }] })
  const one = await make("Not this one"), two = await make("Not mine any more")
  // The preview comes after the page, and what it would retire is a link.
  await links(async () => {
    await open(`proposals/${one.id}`)
    await page.locator(".diff .del a").first().waitFor()
  })
  await open(`proposals/${one.id}`)
  await press("Decline")
  await says("Declined")
  await open(`proposals/${two.id}`)
  await press("Withdraw")
  await press("Cancel", page.locator(".modal"))
  await check("Cancel keeps it open", async () => (await rpc("TeamService/GetProposal", { id: two.id })).status === "open")
  await press("Withdraw")
  await press("Withdraw it", page.locator(".modal"))
  await says("Withdrawn")
  await open("proposals")
  const list = page.locator(".plist2 a")
  for (const status of ["Applied", "Declined", "Withdrawn"]) {
    await page.locator(".seg button", { hasText: status }).first().click()
    await check(`only what is ${status.toLowerCase()}`, async () => await list.count() > 0 && (await list.locator(".tag").allInnerTexts()).every(t => t === status))
  }
  await page.locator(".seg button", { hasText: "All" }).first().click()
  await check("all of them", async () => await list.count() >= 3)
  await list.last().click()
  await check("a click opens one", async () => /proposals\/\w+/.test(here()))
  await link("Propose a change").click()
  await link("Cancel").click()
  await check("Cancel goes back to the list", async () => here() === "#/proposals")
}

// ---- inbox and discussions ----
async function inbox({ page, open, press, field, links, check, rpc, service }) {
  const george = service("George"), account = (await rpc("OntologyService/GetGraph")).classes.find(c => c.status === "accepted" && c.instances)
  const talk = body => george("TeamService/AddComment", { target_kind: "class", target_id: account.id, body })
  await talk("What do you think, @[Maria Keller]?")
  const done = await talk("Settled, @[Maria Keller].")
  await george("TeamService/ResolveThread", { id: done.id || done.thread_id, resolved: true })
  await links(() => open("inbox"))
  await open("inbox")
  const unread = page.locator(".notes a.unread"), n = (await rpc("TeamService/GetInbox")).unread
  if (n) await unread.first().click()
  await check("opening a notice marks it as read", async () => (await rpc("TeamService/GetInbox")).unread < Math.max(n, 1))
  await talk("And this, @[Maria Keller]?")
  await open("inbox")
  await press("Mark all read")
  await check("all are read", async () => (await rpc("TeamService/GetInbox")).unread === 0 && !await unread.count())

  await open("discussions")
  const rows = page.locator("table.list tbody tr"), counts = (await rpc("TeamService/ListDiscussions", { state: "open" })).counts
  await page.locator(".seg button", { hasText: "Resolved" }).click()
  await check("what is resolved", async () => await rows.count() === counts.resolved)
  await page.locator(".seg button", { hasText: "All" }).click()
  await check("open and resolved", async () => await rows.count() === counts.resolved + counts.open)
  await field("Only ones I am in").check()
  await check("only mine", async () => await rows.count() === (await rpc("TeamService/ListDiscussions", { state: "all", who: "me" })).items.length)
  await rows.locator("a.name").first().click()
  await check("a discussion opens beside what it is about", () => page.locator(".talk-drawer").isVisible())
}

person(async all => {
  for (const part of [queue, suggestions, conflicts, schema, proposals, inbox]) {
    console.log(`     ${part.name}`)
    await part(all)
  }
})
