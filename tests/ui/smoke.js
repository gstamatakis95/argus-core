// Browser smoke test for the workbench. Drives the real UI against a running service and checks the
// result of every write through the API.
//
//   ARGUS_DATABASE_URL=postgres://localhost/smoke argus demo --team --set sign_in.open=true --addr 127.0.0.1:8765 &      (use a throwaway database: this test edits it)
//   node tests/ui/smoke.js http://127.0.0.1:8765 [screenshot-dir]
//
// Needs Node 18+ and Playwright (npm i playwright). It is not part of the pytest run.
const { chromium } = require("playwright")
const { bar } = require("./lib/person.js")
const sayYes = require("./lib/yes.js")
const fs = require("fs")

const base = process.argv[2] || "http://127.0.0.1:8765"
const shots = process.argv[3]
const rpc = require("./lib/calls.js")(base)
const guidance = () => rpc("SettingsService/GetGuidance")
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
  page.on("console", m => m.type() === "error" && errors.push(m.text()))
  await sayYes(page)
  const open = async hash => {
    await page.goto(`${base}/#/${hash}`)
    await page.waitForTimeout(700)
  }
  const snap = async name => {
    if (shots) {
      fs.mkdirSync(shots, { recursive: true })
      await page.waitForTimeout(250)
      await page.screenshot({ path: `${shots}/${name}.png` })
    }
  }
  // Writes on a Neo4j store take longer than on SQLite (a bulk accept of 40 facts is about a second): use SETTLE_MS=2000 there.
  const settle = () => page.waitForTimeout(+process.env.SETTLE_MS || 600)

  await page.goto(base + "/")
  await page.waitForSelector(".page-title h1")
  await bar.become(page, "George")   // the demo seeds a team, and George is its admin
  check("the name is in the bar and in the title of the tab", (await page.title()).endsWith("Argus Workbench") && await page.getByRole("link", { name: "Argus Workbench", exact: true }).isVisible())
  check("overview loads", (await page.textContent(".page-title h1")).includes("facts"))
  await snap("01-overview")

  // ---- ontology: map, rename, definition, add class ----
  const g0 = await rpc("OntologyService/GetGraph")
  const plan = g0.classes.find(c => c.label === "plan")
  await open(`ontology/${plan.id}`)
  check("map draws every class", (await page.locator(".gnode").count()) === g0.classes.filter(c => c.status === "accepted").length)
  await snap("02-ontology-map")
  await page.locator(".page-head").getByRole("button", { name: "Export" }).click()
  const [file] = await Promise.all([page.waitForEvent("download"), page.getByRole("button", { name: "SHACL shapes" }).click()])
  check("an ontology export is saved as a file", file.suggestedFilename() === "shapes.ttl", file.suggestedFilename())
  await page.click(".insp-title .editable")
  await page.fill(".insp-title input", "subscription plan")
  await page.keyboard.press("Enter")
  await settle()
  let g = await rpc("OntologyService/GetGraph")
  let p = g.classes.find(c => c.id === plan.id)
  check("rename a class in place", p.label === "subscription plan" && p.aliases.includes("plan") && p.locked && p.review === "REVIEWED", JSON.stringify(p))
  await page.click("text=Add class")
  await page.fill(".modal input", "partner")
  await page.fill(".modal textarea", "A company that resells or implements our product.")
  await page.click(".modal .btn.primary")
  await settle()
  g = await rpc("OntologyService/GetGraph")
  check("add a class", g.classes.some(c => c.label === "partner" && c.origin === "human"))

  // ---- entities: filter, status, bulk accept, merge, rename ----
  await open("entities?q=Juniper")
  check("entity filter", (await page.locator("table.list tbody tr").count()) === 4)
  await page.locator("table.list tbody tr").nth(0).locator(".st-btn").click()
  await page.click(".menu >> text=Accepted")
  await settle()
  let ents = (await rpc("KnowledgeService/ListEntities", { q: "Juniper" })).items
  check("set one status", ents[0].review === "ACCEPTED" && ents[0].locked)
  await page.locator("table.list tbody tr").nth(2).locator("input[type=checkbox]").check()
  await page.locator("table.list tbody tr").nth(3).locator("input[type=checkbox]").check()
  await snap("03-entities-bulk")
  await page.click(".bulk >> text=Mark reviewed")
  await settle()
  ents = (await rpc("KnowledgeService/ListEntities", { q: "Juniper" })).items
  check("bulk status", ents[2].review === "REVIEWED" && ents[3].review === "REVIEWED")
  await page.locator("table.list tbody tr").nth(2).locator("input[type=checkbox]").check()
  await page.locator("table.list tbody tr").nth(3).locator("input[type=checkbox]").check()
  await page.click(".bulk >> text=Merge")
  await snap("04-merge-dialog")
  await page.click(".modal .btn.primary")
  await page.waitForSelector(".modal", { state: "detached" })
  await settle()
  ents = (await rpc("KnowledgeService/ListEntities", { q: "Juniper" })).items
  check("merge two entities", ents.length === 3 && ents.some(e => e.aliases.some(a => a.startsWith("Juniper"))), JSON.stringify(ents.map(e => [e.name, e.aliases])))

  const ent = ents[0]
  await open(`entities/${ent.id}`)
  await page.waitForSelector(".group")
  await snap("05-entity")
  await page.click("h1 .editable")
  await page.fill("h1 input", ent.name + " Inc")
  await page.keyboard.press("Enter")
  await settle()
  let e1 = await rpc("KnowledgeService/GetEntity", { id: ent.id })
  check("rename an entity", e1.name === ent.name + " Inc" && e1.aliases.includes(ent.name))

  // ---- facts: edit a value, reject with the keyboard, open the source ----
  const before = e1.facts.find(f => !f.object && f.state === "committed")
  await page.locator(".group .fact", { hasText: String(before.value) }).first().locator("text=Edit").click()
  await page.locator(".editor input.field").first().fill("12345")
  await snap("06-fact-edit")
  await page.click(".editor .btn.primary")
  await settle()
  e1 = await rpc("KnowledgeService/GetEntity", { id: ent.id })
  const old = e1.facts.find(f => f.id === before.id), neu = e1.facts.find(f => f.property.id === before.property.id && f.origin === "human")
  check("correct a fact", old.review === "REJECTED" && neu && neu.review === "REVIEWED" && neu.evidence_count > 0, JSON.stringify([old && old.review, neu]))
  await page.locator(".quote").first().click()
  await page.waitForSelector(".drawer mark.on")
  check("quote opens the source at the passage", (await page.locator(".drawer mark.on").count()) > 0)
  await snap("07-source-drawer")
  await page.keyboard.press("Escape")

  await open("facts?review=UNREVIEWED")
  await page.waitForSelector("table.list tbody tr")
  const firstId = (await rpc("KnowledgeService/ListFacts", { review: "UNREVIEWED", limit: 40 })).items[0].id
  await snap("08-facts")
  await page.keyboard.press("x")
  await settle()
  check("keyboard reject", (await rpc("KnowledgeService/GetFact", { id: firstId })).review === "REJECTED")
  await page.keyboard.press("a")
  await settle()
  await page.locator("thead input[type=checkbox]").check()
  await Promise.all([
    page.waitForResponse(r => r.url().endsWith(".ReviewService/TagMany")),
    page.click(".bulk >> text=Accept"),
  ])
  const counts = (await rpc("KnowledgeService/ListFacts", { limit: 1 })).facets.review
  check("bulk accept a page of facts", counts.ACCEPTED >= 39, JSON.stringify(counts))

  // ---- sources ----
  const doc = (await rpc("SourcesService/ListSources", { source_type: "transcript" })).items[0]
  await open(`sources/${doc.id}`)
  await page.waitForSelector(".reader mark")
  await page.locator(".reader mark:not(:has(a))").first().click()  // plain evidence text: an entity name inside a highlight is a link to that entity
  check("clicking a passage narrows the facts", (await page.locator(".margin .mfact.on").count()) >= 1)
  await snap("09-source")

  // ---- review: queue and schema changes ----
  await open("review")
  await page.waitForSelector(".next")
  await snap("10-review-queue")
  const q0 = (await rpc("ReviewService/ListItems", { limit: 500 })).items, doubt = q0.find(i => i.kind === "assertion" && i.fact)
  await open(`item/fact/${doubt.target_id}`)
  await page.locator(".st-btn").first().click()
  await page.click(".menu >> text=Accepted")
  await settle()
  check("a verdict on a fact settles the doubt about it", (await rpc("ReviewService/ListItems", { limit: 500 })).items.length === q0.length - 1)
  await open("review?tab=schema")
  await page.waitForSelector("td.decide")
  await snap("11-schema-changes")
  const cs = (await rpc("OntologyService/ListChanges")).items.find(c => c.kind === "discovery")
  const dog = (await rpc("OntologyService/GetChange", { id: cs.id })).ops.find(o => o.op.label === "team")
  await page.locator("tr", { hasText: "Added class “team”" }).locator("select").selectOption("not_relevant")
  await settle()
  g = await rpc("OntologyService/GetGraph")
  const team = g.classes.find(c => c.id === dog.op.id)
  check("reject a live schema change", team.status === "deprecated" && team.review === "REJECTED", JSON.stringify(team))

  // ---- history, undo, guidance ----
  await open("history")
  await page.waitForSelector(".diff")
  check("versions listed", (await page.locator(".versions button").count()) >= 3)
  await snap("12-history")
  await open("history?tab=log&people=1")
  await page.waitForSelector(".log .g")
  check("log shows people's changes", (await page.textContent(".log")).includes("George"))
  await snap("13-activity-log")
  const vBefore = g.version
  const v = (await rpc("OntologyService/ListVersions")).items.find(x => x.changeset_id && x.kind === "human" && x.ops === 1 && x.version !== vBefore) || (await rpc("OntologyService/ListVersions")).items[0]
  await open(`history/${v.version}`)
  await page.click("text=Undo this version")
  await settle()
  check("undo a version", (await rpc("OntologyService/GetGraph")).version !== vBefore)
  await open("guidance")
  await page.click(".guide-head:has-text('Facts')")
  await page.fill("[aria-label=Facts]", "Always note prices.")
  await page.click(".guide-body .btn.primary")
  await page.waitForSelector(".guide-head:has-text('yours added')")
  const said = (await guidance()).parts.find(p => p.part === "facts")
  check("guidance in own words", said.own.text === "Always note prices." && said.standard_used, JSON.stringify(said))
  await snap("14-guidance-own-words")
  await page.click("button:text-is('See the whole prompt')")
  await page.waitForSelector(".guide-prompt mark:has-text('Always note prices.')")
  check("the whole prompt shows the ontology", (await page.textContent(".guide-prompt")).includes("Properties:"))
  await page.fill("[aria-label=Facts]", "Always note deadlines.")
  await page.waitForSelector(".guide-prompt mark:has-text('Always note deadlines.')")
  check("trying a text saves nothing", (await guidance()).parts.find(p => p.part === "facts").own.text === "Always note prices.")
  await page.evaluate(() => {
    const e = document.querySelector(".guide-prompt")
    e.scrollTop = e.scrollHeight
    document.querySelector(".guide-body").scrollIntoView()
  })
  await snap("14-whole-prompt")
  await page.click("text=Remove mine")
  await page.waitForSelector(".guide-head:has-text('yours added')", { state: "detached" })
  await page.click(".guide-head:has-text('Facts')")
  await page.waitForSelector(".guide-body", { state: "detached" })
  const entity = (await rpc("KnowledgeService/ListEntities", { limit: 1 })).items[0]
  for (const [where, part] of [["ask", "Answers"], ["sources", "Facts"], ["facts", "Facts"], ["ontology", "Ontology"], ["entities", "Entities"], [`entities/${entity.id}`, "Summaries"]]) {
    await open(where)
    await page.click("button:text-is('Prompts')")
    await page.fill(`.modal [aria-label="${part}"]`, `From ${where}.`)
    await page.click(".modal .guide-body .btn.primary")
    await page.waitForSelector(".modal .guide-head:has-text('yours added')")
    check(`prompts from ${where}`, (await guidance()).parts.find(p => p.title === part).own.text === `From ${where}.`)
    if (where === "ask") await snap("14-prompts-on-ask")
    await page.click(".modal >> text=Remove mine")
    await page.waitForSelector(".modal .guide-head:has-text('yours added')", { state: "detached" })
    await page.click(".modal >> text=Close")
  }
  await open("guidance")
  check("rules learned from corrections", (await rpc("ReviewService/ListRules")).items.length > 0)
  await page.fill("textarea", "rename region to territory")
  await page.click("text=Draft the change")
  await settle()
  await snap("14-guidance")
  if (await page.locator("text=Apply 1 change").count()) {
    await page.click("text=Apply 1 change")
    await settle()
    check("plain-language edit", (await rpc("OntologyService/GetGraph")).classes.some(c => c.label === "territory" && c.aliases.includes("region")))
  }
  else check("plain-language edit drafted", false, await page.textContent(".editor"))

  // ---- search, version view, dark, narrow ----
  await open("overview")
  await page.keyboard.press("/")
  await page.keyboard.type("summit")
  await page.waitForSelector(".results a")
  await snap("15-search")
  await page.keyboard.press("Enter")
  await settle()
  check("search jumps to a result", page.url().includes("#/entities/") || page.url().includes("#/sources/") || page.url().includes("#/ontology/"))
  await open("ontology?version=0.1.0")
  check("old versions open read-only", (await page.textContent(".page")).includes("Editing is off"))
  await page.emulateMedia({ colorScheme: "dark" })
  await open(`ontology/${g0.classes.find(c => c.label === "account").id}`)
  await snap("16-ontology-dark")
  await page.emulateMedia({ colorScheme: "light" })
  await page.setViewportSize({ width: 420, height: 860 })
  await open("facts")
  check("narrow screens do not scroll sideways", await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth + 1))
  await snap("17-facts-phone")

  check("no browser errors", errors.length === 0, errors.slice(0, 5).join(" | "))
  await browser.close()
  console.log(failed ? `${failed} check(s) failed` : "all checks passed")
  process.exit(failed ? 1 : 0)
}

main()
