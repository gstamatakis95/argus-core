// Browser test for the team features of the workbench: identity and roles, discussion, assignment, the
// prioritised queue, conflicts, proposals, quality, glossary, saved views, export, stale-edit protection.
// Drives the real UI and checks the result of every write through the API.
//
//   ARGUS_DATABASE_URL=postgres://localhost/team argus demo --team --set sign_in.open=true --alerts=false --addr 127.0.0.1:8766 &     (a throwaway database: this test edits it,
//                                           without the alert demo calls, which would change the order of the review queue)
//   node tests/ui/team.js http://127.0.0.1:8766 [screenshot-dir]
//
// Needs Node 18+ and Playwright. It is not part of the pytest run.
const { chromium } = require("playwright")
const { bar } = require("./lib/person.js")
const sayYes = require("./lib/yes.js")
const fs = require("fs")

const base = process.argv[2] || "http://127.0.0.1:8766"
const shots = process.argv[3]
const as = name => ({ "x-argus-actor": encodeURIComponent(name), "content-type": "application/json" })
const rpc = require("./lib/calls.js")(base, (who = "George") => as(who))
let failed = 0
const check = (name, ok, detail = "") => {
  console.log(`${ok ? "ok  " : "FAIL"} ${name}${ok ? "" : " " + detail}`)
  if (!ok) failed++
}

async function main() {
  const browser = await chromium.launch()
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: shots ? 2 : 1 })
  const errors = []
  page.on("pageerror", e => errors.push(e.message))
  page.on("console", m => m.type() === "error" && !/403|409/.test(m.text()) && errors.push(m.text()))
  await sayYes(page)
  const settle = (ms = 700) => page.waitForTimeout(ms)
  const open = async hash => {
    await page.goto(`${base}/#/${hash}`)
    await settle(900)
  }
  const snap = async name => {
    if (shots) {
      fs.mkdirSync(shots, { recursive: true })
      await settle(300)
      await page.screenshot({ path: `${shots}/${name}.png` })
    }
  }
  const iam = async name => {
    await bar.become(page, name)
    await settle()
  }

  await page.goto(base + "/")
  await page.waitForSelector(".page-title h1")
  await iam("Maria Keller")
  check("identity is chosen from the team", (await bar.who(page)).includes("Steward"))

  // ---- inbox ----
  await open("inbox")
  await page.waitForSelector(".notes a")
  const inbox0 = await rpc("TeamService/GetInbox", {}, "Maria Keller")
  check("inbox lists notifications and owned classes", (await page.locator(".notes a.unread").count()) === inbox0.unread && inbox0.owned.length > 0 && inbox0.proposals.length === 1)
  await snap("01-inbox")
  await page.click("text=Mark all read")
  await settle()
  check("mark all read", (await rpc("TeamService/GetInbox", {}, "Maria Keller")).unread === 0 && (await page.locator(".bell b").count()) === 0)

  // ---- what to review next ----
  await open("review")
  await page.waitForSelector(".next")
  const q0 = await rpc("TeamService/ListWork", { limit: 40 }, "Maria Keller")
  check("queue is ordered by score", (await page.locator(".next .score b").allTextContents()).map(Number).join() === q0.items.map(i => i.score).join())
  await snap("02-review-next")
  await page.locator(".pane .marks").first().click()
  // The demo discusses one fact near the top, but equal scores are ordered by random ids: the first may have no thread yet.
  const fact0 = q0.items[0].id
  const before = (await rpc("TeamService/ListComments", { target_id: fact0 })).items.length
  await page.waitForSelector(before ? ".talk-drawer .say" : ".talk-drawer .compose textarea")
  await page.fill(".talk-drawer .compose textarea", "Checked the recording: the later statement wins. @Pri")
  await page.waitForSelector(".compose .results a")
  await snap("03-discussion-mention")
  await page.keyboard.press("Enter")
  await page.click(".talk-drawer .compose >> text=Comment")
  await settle()
  let threads = (await rpc("TeamService/ListComments", { target_id: fact0 })).items
  check("comment with a mention", threads.length === before + 1 && threads[before].comments[0].mentions.join() === "Priya Nair", JSON.stringify(threads.map(t => t.comments.map(c => c.mentions))))
  check("the mentioned person is notified", (await rpc("TeamService/GetInbox", {}, "Priya Nair")).notifications.some(n => n.kind === "mention" && n.actor === "Maria Keller"))
  await page.locator(".talk-drawer .thread").first().locator("text=Resolve").click()
  await settle()
  threads = (await rpc("TeamService/ListComments", { target_id: fact0 })).items
  check("resolve a discussion", threads.filter(t => t.resolved).length === 1)
  await page.selectOption(".talk-drawer select[aria-label=Person]", "Priya Nair")
  await settle()
  check("reassign from the drawer", (await rpc("TeamService/GetMarks"))[fact0].assignee === "Priya Nair")
  await page.click(".talk-drawer >> text=Close")
  await page.selectOption(".toolbar select[aria-label=Whose]", "mine")
  await settle(900)
  const mine = await rpc("TeamService/ListWork", { whose: "mine", limit: 40 }, "Maria Keller")
  check("my queue is what I own or am assigned", mine.total > 0 && mine.total < q0.total && mine.items.every(i => i.owner === "Maria Keller" || i.assignee === "Maria Keller"))
  const firstMine = mine.items.find(i => i.kind !== "fact")
  await page.locator(".next", { hasText: firstMine.entity ? firstMine.entity.name : firstMine.element.label }).first().locator("td").nth(2).click()
  await page.locator(".pane").getByRole("button", { name: "Accept" }).click()
  await settle()
  check("accept from the queue", (await rpc("TeamService/ListWork", { whose: "mine" }, "Maria Keller")).total === mine.total - 1)

  // ---- conflicts ----
  const con0 = await rpc("TeamService/ListConflicts")
  await open("review?tab=conflicts")
  await page.waitForSelector("td.decide")
  await snap("04-conflicts")
  const pair = con0.duplicates[0]
  await page.locator("tr", { hasText: pair.a.name }).first().locator("text=Different").click()
  await settle()
  check("keep two look-alike entities apart", (await rpc("TeamService/ListConflicts")).duplicates.length === con0.duplicates.length - 1)

  // ---- bulk assign, saved view, export ----
  await open("entities?review=UNREVIEWED&sort=facts")
  await page.waitForSelector("table.list tbody tr")
  await page.locator("table.list tbody tr").nth(0).locator("input[type=checkbox]").check()
  await page.locator("table.list tbody tr").nth(1).locator("input[type=checkbox]").check()
  await page.click(".bulk >> text=Assign to")
  await snap("05-bulk-assign")
  await page.click(".bulk .menu >> text=Tomás Ortiz")
  await settle()
  const ents = (await rpc("KnowledgeService/ListEntities", { review: "UNREVIEWED", sort: "facts", limit: 2 })).items
  const marks = await rpc("TeamService/GetMarks")
  check("assign a selection", ents.every(e => marks[e.id] && marks[e.id].assignee === "Tomás Ortiz"))
  check("the assignee has it in the inbox", (await rpc("TeamService/GetInbox", {}, "Tomás Ortiz")).assigned.filter(a => a.target_kind === "entity").length === 2)
  await page.click("text=Save view")
  await page.fill(".modal input.field", "Unreviewed, busiest first")
  await page.click(".modal .btn.primary")
  await settle()
  check("save a view", (await rpc("TeamService/ListViews", {}, "Lena Fischer")).items.some(v => v.name === "Unreviewed, busiest first" && v.query.review === "UNREVIEWED"))
  await open("entities")
  await page.click(".page-head >> text=Views")
  await snap("06-saved-views")
  await page.click(".menu >> text=Unreviewed, busiest first")
  await settle()
  check("open a saved view", page.url().includes("review=UNREVIEWED") && page.url().includes("sort=facts"))
  const [dl] = await Promise.all([page.waitForEvent("download"), (async () => {
    await page.click(".page-head >> text=Export")
    await page.click(".menu >> text=CSV")
  })()])
  const csv = fs.readFileSync(await dl.path(), "utf8").trim().split("\n")
  check("export the filtered list", dl.suggestedFilename() === "entities.csv" && csv[0].startsWith("name,class") && csv.length - 1 === (await rpc("KnowledgeService/ListEntities", { review: "UNREVIEWED", limit: 1 })).total, `${csv.length} lines`)

  // ---- proposals: a viewer proposes, the team weighs in, a steward applies ----
  await iam("Lena Fischer")
  const g0 = await rpc("OntologyService/GetGraph")
  const plan = g0.classes.find(c => c.label === "plan")
  await open(`ontology/${plan.id}`)
  await page.waitForSelector(".insp-title")
  const refused = await rpc("OntologyService/EditOntology", { ops: [{ op: "rename", target: plan.id, label: "tariff" }] }, "Lena Fischer").catch(e => e)
  check("a viewer cannot edit the ontology directly", refused.status === 403 && await page.locator(".insp-title .editable").count() === 0)
  await snap("07-viewer")
  await page.click(".inspector >> text=Propose a change")
  await page.waitForSelector("text=What should change")
  await page.fill(".editor .cols input.field", "subscription plan")
  await page.click("text=Add this change")
  await settle()
  await page.fill("input[placeholder^='Or say']", "merge integration into feature")
  await page.click("text=Draft")
  await settle()
  await page.fill("input[placeholder='Merge client into account']", "Call plans what the contracts call them")
  await page.fill("textarea[placeholder^='What goes wrong']", "Contracts and invoices say subscription plan. Integrations are features in every customer conversation.")
  await settle(4200)   // let the refusal toast from the step before clear
  await snap("08-propose")
  await page.click(".btn.primary >> text=Propose")
  await settle(1000)
  let props = (await rpc("TeamService/ListProposals", { status: "open" })).items
  const mineP = props.find(p => p.title.startsWith("Call plans"))
  check("a viewer can propose", !!mineP && mineP.changes === 2 && page.url().includes(mineP.id) && (await rpc("OntologyService/GetGraph")).version === g0.version, JSON.stringify(props))
  await iam("Tomás Ortiz")
  await open(`proposals/${mineP.id}`)
  await page.click(".seg >> text=In favour")
  await settle()
  await page.fill(".compose textarea", "Agree. Sales already says subscription plan on calls.")
  await page.click(".compose >> text=Comment")
  await settle()
  check("a curator cannot apply", (await page.locator("text=Apply to the ontology").count()) === 0)
  await iam("Maria Keller")
  await open(`proposals/${mineP.id}`)
  await page.waitForSelector(".diff")
  await snap("09-proposal")
  await page.fill(".editor input.field", "Agreed with sales and support")
  await page.click("text=Apply to the ontology")
  await settle(1200)
  const g1 = await rpc("OntologyService/GetGraph")
  const done = await rpc("TeamService/GetProposal", { id: mineP.id })
  check("a steward applies the proposal", done.status === "applied" && g1.version === done.version_after && g1.classes.find(c => c.id === plan.id).label === "subscription plan"
    && g1.classes.find(c => c.label === "integration").status === "deprecated", JSON.stringify([done.status, g1.version]))
  check("the author is told", (await rpc("TeamService/GetInbox", {}, "Lena Fischer")).notifications.some(n => n.text.includes("applied your proposal")))

  // ---- compare versions ----
  await open(`history?tab=compare&from=${g0.version}&to=${g1.version}`)
  await page.waitForSelector(".diff")
  check("compare two versions", (await page.textContent(".diff")).includes("subscription plan") && (await page.textContent(".page")).includes("Maria Keller"))
  await snap("10-compare-versions")

  // ---- stale edit: Priya changes an entity while Maria has it open ----
  const ent = (await rpc("KnowledgeService/ListEntities", { sort: "facts", limit: 1 })).items[0]
  await open(`entities/${ent.id}`)
  await page.waitForSelector("h1 .editable")
  await rpc("KnowledgeService/EditEntity", { id: ent.id, name: ent.name + " Group" }, "Priya Nair")
  await page.click("h1 .editable")
  await page.fill("h1 input", ent.name + " Ltd")
  await page.keyboard.press("Enter")
  await page.waitForSelector(".modal >> text=Someone else changed this")
  check("a stale edit is caught", (await page.textContent(".modal")).includes("Priya Nair") && (await rpc("KnowledgeService/GetEntity", { id: ent.id })).name === ent.name + " Group")
  await snap("11-stale-edit")
  await page.click("text=Show me the latest")
  await page.waitForFunction(n => document.querySelector("h1").textContent.includes(n), ent.name + " Group", { timeout: 5000 }).catch(() => {})  // the page reloads the entity, and a fixed wait was a coin toss
  check("the latest is shown", (await page.textContent("h1")).includes(ent.name + " Group"))
  check("the assignee or owner hears about the change", (await rpc("TeamService/GetInbox", {}, "Tomás Ortiz")).notifications.some(n => n.kind === "change") || !(await rpc("TeamService/GetMarks"))[ent.id])

  // ---- entity page with discussion, quality, glossary, team ----
  const talked = Object.entries(await rpc("TeamService/GetMarks")).find(([id, m]) => id.startsWith("ent_") && m.open)
  await open(`entities/${talked[0]}`)
  await page.waitForSelector(".talk .say")
  await snap("12-entity-discussion")
  // two curators work through part of the queue, so the quality screen has something to measure
  const todo = (await rpc("KnowledgeService/ListFacts", { review: "UNREVIEWED", sort: "confidence", limit: 500 })).items.filter((_, i) => i % 3 === 0)
  const already = (await rpc("TeamService/GetQuality")).headline.checked  // the demo team has reviewed a few facts already (active.seed_demo)
  const half = Math.ceil(todo.length / 2)
  for (const [who, part] of [["Tomás Ortiz", todo.slice(0, half)], ["Priya Nair", todo.slice(half)]])   // the less sure the agents were, the more often a person rejects
    await rpc("ReviewService/TagMany", { items: part.map((f, i) => ({ kind: "fact", id: f.id, review: ((i * 37) % 100) / 100 > f.confidence + 0.04 ? "REJECTED" : "ACCEPTED" })) }, who)
  await open("quality")
  await page.waitForSelector(".tiles")
  const q = await rpc("TeamService/GetQuality")
  check("quality dashboard", (await page.locator(".tile").count()) === 8 && (await page.locator("table.cov tbody tr").count()) === Math.min(10, q.classes.length) && q.headline.entities_looked_at >= 1 && q.headline.checked === already + todo.length && q.headline.precision > 0.5)
  await snap("13-quality")
  await page.evaluate(() => document.querySelector(".grid2").scrollIntoView())
  await snap("14-quality-calibration")
  await open("glossary")
  await page.waitForSelector(".gloss article")
  const terms = (await rpc("TeamService/GetGlossary")).items
  check("glossary lists every term", (await page.locator(".gloss article").count()) === terms.length)
  const term = terms.find(t => t.kind === "class" && !t.locked)
  await page.locator(".gloss article", { has: page.locator(`a[href="#/ontology/${term.id}"]`) }).locator(".def .editable").click()
  await page.fill(".gloss textarea", "Defined by the team in one plain sentence.")
  await page.click(".gloss .btn.primary")
  await settle()
  check("edit a definition in the glossary", (await rpc("TeamService/GetGlossary")).items.find(t => t.id === term.id).definition === "Defined by the team in one plain sentence.")
  await snap("15-glossary")
  await open("discussions?state=all")
  await page.waitForSelector("table.list tbody tr")
  check("discussions in one place", (await page.locator("table.list tbody tr").count()) === (await rpc("TeamService/ListDiscussions", { state: "all" })).items.length)
  await snap("16-discussions")
  await iam("George")
  await open("people")
  await page.waitForSelector("table.list tbody tr")
  await snap("17-people")
  const owner = (await rpc("TeamService/ListMembers")).items.find(m => m.owns.length), row = page.locator("table.list tbody tr", { hasText: owner.name }).first()
  check("people shows what each one looks after", (await row.textContent()).includes(owner.owns[0].label), owner.name)
  await open("history?tab=people")
  await page.waitForSelector(".notes a")
  const feed = (await page.textContent(".notes")).toLowerCase()
  check("activity feed mixes corrections and talk", ["proposed", "assigned", "commented", "a fact"].every(w => feed.includes(w)))
  await snap("18-activity")

  // ---- two people at once: presence and live refresh ----
  const other = await browser.newPage({ viewport: { width: 1200, height: 800 } })
  await other.goto(base + "/")
  await other.waitForSelector(".page-title h1")
  await bar.become(other, "Priya Nair")
  await other.goto(`${base}/#/entities/${ent.id}`)
  await open(`entities/${ent.id}`)
  await page.waitForSelector('.presence a[title^="Priya Nair"]', { timeout: 20000 })
  check("presence shows who else is here", (await page.locator('.presence a[title^="Priya Nair"]').count()) === 1)
  await rpc("TeamService/AddComment", { target_kind: "entity", target_id: ent.id, body: "Live from another session." }, "Priya Nair")
  await page.waitForSelector("text=Live from another session.", { timeout: 20000 })
  check("another person's change appears without a reload", true)
  await snap("19-presence")
  await other.close()

  // ---- dark and narrow ----
  await page.emulateMedia({ colorScheme: "dark" })
  await open("review")
  await page.waitForSelector(".next")
  await snap("20-review-dark")
  await page.emulateMedia({ colorScheme: "light" })
  await page.setViewportSize({ width: 420, height: 860 })
  for (const h of ["inbox", "review", "quality", "proposals", "glossary", "people"]) {
    await open(h)
    check(`narrow ${h} does not scroll sideways`, await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth + 1))
  }
  await open("inbox")
  await snap("21-inbox-phone")

  check("no browser errors", errors.length === 0, errors.slice(0, 5).join(" | "))
  await browser.close()
  console.log(failed ? `${failed} check(s) failed` : "all checks passed")
  process.exit(failed ? 1 : 0)
}

main()
