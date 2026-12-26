// Browser test for the Merge screen: the likely duplicates with their reason, choosing two by hand, the two side by side,
// the preview, a merge with its undo, a merge of properties, two that are kept apart, and a proposal.
//
//   ARGUS_DATABASE_URL=postgres://localhost/merge argus demo --team --set sign_in.open=true --addr 127.0.0.1:8767 &
//   node tests/ui/merge.js http://127.0.0.1:8767 [screenshot-dir]
//
// Needs Node 18+ and Playwright, and a fresh demo database (the test changes the ontology).
const { chromium } = require("playwright")
const sayYes = require("./lib/yes.js")
const fs = require("fs")

const base = process.argv[2] || "http://127.0.0.1:8767"
const shots = process.argv[3]
const actor = "Maria Keller"
const headers = { "x-onto-sync": "now", "x-argus-actor": encodeURIComponent(actor), "content-type": "application/json" }
const get = async p => (await fetch(base + p, { headers })).json()
const post = async (p, body) => {
  const r = await fetch(base + p, { method: "POST", headers, body: JSON.stringify(body) })
  if (!r.ok) throw new Error(`${p}: ${r.status} ${await r.text()}`)
  return r.json()
}
let failed = 0
const check = (name, ok, detail = "") => {
  console.log(`${ok ? "ok  " : "FAIL"} ${name}${ok ? "" : " " + detail}`)
  if (!ok) failed++
}

// Adds a class that says the same as "account", with properties, entities and facts of its own. Returns both ids.
async function seed() {
  const graph = await get("/ui/graph")
  const id = label => graph.classes.find(c => c.label === label).id
  const property = (pid, label, kind, range, definition) => ({ op: "add_property", id: pid, label, kind, domain: "cls_sub", range, cardinality: "one", definition })
  const made = await post("/ontology/ops", { reviewer: actor, ops: [
    { op: "add_class", id: "cls_sub", label: "subscriber", definition: "A company that pays for one of our plans." },
    property("prp_sub_seats", "seats", "data", "integer", "How many people may sign in."),
    property("prp_sub_on", "on", "object", id("plan"), "The plan a subscriber pays for."),
    property("prp_sub_mail", "billing email", "data", "string", "Where invoices go.")] })
  if (made.failed.length) throw new Error(JSON.stringify(made.failed))
  const ids = []
  for (const name of ["Juniper Labs", "Saffron Labs", "Harbor Foods"]) ids.push((await post("/ui/entities", { class_id: "cls_sub", name })).id)
  await post("/ui/facts", { subject_id: ids[2], property_id: "prp_sub_mail", value: "invoices@harbor.example" })
  await post("/ui/facts", { subject_id: ids[2], property_id: "prp_sub_seats", value: "12" })
  return { source: "cls_sub", target: id("account") }
}

async function main() {
  const { source, target } = await seed()
  const browser = await chromium.launch()
  const page = await browser.newPage({ viewport: { width: 1440, height: 940 }, deviceScaleFactor: shots ? 2 : 1 })
  page.setDefaultTimeout(8000)
  const errors = []
  page.on("pageerror", e => errors.push(e.message))
  page.on("console", m => m.type() === "error" && errors.push(m.text()))
  await sayYes(page)
  const settle = (ms = 500) => page.waitForTimeout(ms)
  const snap = async name => {
    if (shots) {
      fs.mkdirSync(shots, { recursive: true })
      await page.mouse.move(700, 5)
      await settle(300)
      await page.screenshot({ path: `${shots}/${name}.png` })
    }
  }
  const open = async hash => {
    await page.goto(`${base}/#/${hash}`)
    await settle(900)
  }
  const text = async sel => (await page.locator(sel).first().innerText()).replace(/\s+/g, " ")
  const count = async cls => (await get("/ui/graph")).classes.find(c => c.id === cls)?.instances
  const act = async (name, scope = page) => {
    await scope.getByRole("button", { name }).first().click()
    await settle(1200)
  }

  await page.goto(base + "/")
  await page.evaluate(n => localStorage.setItem("argus.reviewer", n), actor)
  await page.reload()
  await settle(900)

  // ---- the list ----
  await open("merge")
  const pair = page.locator(".mg-pair", { hasText: "subscriber" })
  check("Merge is a tab of Ontology", await text('.tabs a[aria-current="page"]') === "Merge")
  check("two classes that hold the same things are listed with the reason", /both hold .*Labs/.test(await pair.locator(".mg-why").innerText()))
  await snap("01-list")

  // ---- choosing by hand ----
  await page.locator(".mg-pick input").first().fill("subscr")
  await page.keyboard.press("Enter")
  await settle()
  check("the list narrows to the chosen class", await page.locator(".mg-pair").count() === 1)
  await page.locator(".mg-pick input").nth(1).fill("customer")
  check("a class is found by its other name, and only classes fit a class", (await page.locator(".mg-pick .results a").allInnerTexts()).every(t => / class/.test(t.replace(/\s+/g, " "))))
  await page.keyboard.press("Enter")
  await page.waitForSelector(".mg-table")

  // ---- side by side ----
  check("the title says which goes into which", await text("h1") === "Merge “subscriber” into “account”")
  const what = await text(".mg-what")
  check("the preview counts what moves and what comes along", what.includes("3 entities move") && what.includes("billing email"), what)
  check("properties of both are offered to merge along", await page.locator(".mg-along input:checked").count() === 2)
  check("entities of the same name are pointed out", (await text(".mg-mind")).includes("Juniper Labs"))
  check("the merge button is in view", await page.locator(".mg-act .primary").evaluate(b => b.getBoundingClientRect().bottom <= innerHeight))
  await snap("02-compare")
  await page.getByRole("button", { name: "Swap" }).click()
  await settle()
  check("swap turns them round", await text("h1") === "Merge “account” into “subscriber”")
  await page.getByRole("button", { name: "Swap" }).click()
  await settle()
  await page.setViewportSize({ width: 390, height: 844 })
  await settle()
  check("nothing overflows on a phone", await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth))
  await page.setViewportSize({ width: 1440, height: 940 })
  await settle()

  // ---- a name that is taken stops it ----
  const before = await count(target)
  await page.locator(".mg-side input.field").fill("plan")
  await act(/^Merge into/)
  check("a name that is taken stops the merge before anything is saved", await count(source) === 3 && await count(target) === before)

  // ---- merge and undo ----
  await page.getByRole("button", { name: "Use this wording" }).click()
  await page.locator(".mg-side input.field").fill("customer account")
  await act(/^Merge into/)
  await page.waitForSelector(".mg-done")
  const now = (await get("/ui/graph")).classes.find(c => c.id === target)
  check("the merge moves the entities", now.instances === before + 3, String(now.instances))
  check("the chosen name and wording are kept", now.label === "customer account" && now.definition === "A company that pays for one of our plans.")
  check("the old name still finds it", now.aliases.includes("subscriber"))
  await snap("03-merged")
  await act("Undo", page.locator(".mg-done"))
  check("undo brings the class back with its entities", await count(source) === 3 && await count(target) === before)
  const facts = (await get("/ui/graph")).properties.filter(p => p.domain === source)
  check("undo brings the facts back", facts.length === 3 && facts.find(p => p.id === "prp_sub_seats").facts === 1, JSON.stringify(facts.map(p => [p.label, p.facts])))
  check("undo brings the name back", (await get("/ui/graph")).classes.find(c => c.id === target).label === "account")

  // ---- two properties ----
  const seats = (await get("/ui/graph")).properties.find(p => p.label === "seat count")
  await open(`merge?source=prp_sub_seats&target=${seats.id}`)
  check("two properties compare what they belong to", (await text(".mg-table")).includes("Belongs to subscriber account"))
  check("facts that will not fit are pointed out", (await text(".mg-mind")).includes("will not fit"))
  await act(/^Merge into/)
  check("a merge of properties moves the facts", (await get("/ui/graph")).properties.find(p => p.id === seats.id).facts === seats.facts + 1)
  await act("Undo", page.locator(".mg-made"))
  check("it can be undone from the list too", (await get("/ui/graph")).properties.find(p => p.id === seats.id).facts === seats.facts)

  // ---- a proposal, and two that are different ----
  await open(`merge?source=${source}&target=${target}`)
  await act("Propose instead")
  check("a merge can be proposed", (await text("h1, h2")).length > 0 && page.url().includes("proposals"))
  check("a proposal changes nothing yet", await count(source) === 3)
  await open("merge")
  await act("Different", pair)
  check("two that are different leave the list", await pair.count() === 0 && !(await get(`/ui/ontology/duplicates?of=${source}`)).pairs.some(p => [p.a.id, p.b.id].includes(target)))

  // the merge that was refused is answered as a problem of the draft, so the console stays clean
  check("no errors in the console", errors.length === 0, errors.join(" | "))
  await browser.close()
  console.log(failed ? `${failed} failed` : "all passed")
  process.exit(failed ? 1 : 0)
}
main().catch(e => {
  console.error(e)
  process.exit(1)
})
