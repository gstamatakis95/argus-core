// Browser test: everything a person does with records. Files of JSON objects are added, any field filters them, a record
// is read, the kind that argus proposed is corrected and taken back, and a kind is made of a record that fits none.
//
//   ARGUS_DATABASE_URL=memory:// argus demo --team --set sign_in.open=true --addr 127.0.0.1:8767 &
//   node tests/ui/all-records.js http://127.0.0.1:8767 [screenshot-dir]
//
// Needs Node 18+ and Playwright.
const person = require("./lib/person.js")

const HOSTS = [["web-01", "Ubuntu 24.04"], ["web-02", "Ubuntu 24.04"], ["db-01", "Debian 12"], ["mail-01", "Debian 12"]]
const RULES = ["Many failed sign-ins", "Sign-in from a new country", "Unusual download"]
const USERS = ["amara.osei", "bruno.keller", "chen.li"]
// A made-up alert. Some have fields that others lack.
const alert = n => ({ id: `ALR-${1200 + n}`, title: RULES[n % 3], detected_at: `2026-12-${String(n % 20 + 1).padStart(2, "0")}T0${n % 9}:15:00Z`, severity: ["high", "medium", "low", "high"][n % 4], risk_score: 95 - n * 3,
  host: { name: HOSTS[n % 4][0], os: HOSTS[n % 4][1], ip: `10.0.4.${n % 4 + 10}` }, user: { name: USERS[n % 3], department: "Finance" }, rule: { name: RULES[n % 3], id: `R-${n % 3 + 7}` }, sensor: { build: `7.${n}.2`, uptime_s: 86400 + n * 977 },
  tags: ["sign-in", `batch-${n % 2}`], ...(n % 5 === 0 ? { analyst_note: `Seen by the night shift, call ${n}` } : {}) })
const invoice = n => ({ invoice_no: `INV-${300 + n}`, customer: { name: ["Juniper Foods", "Alder Bank"][n % 2], country: "GR" }, currency: "EUR", total: 120 + n * 40, due: `2027-01-${10 + n}`, paid: n % 2 === 0 })
const ROW = ".rec-table tbody tr"

person(async ({ page, here, open, check, snap, press, button, link, field, says, leads, links, calm, reloaded, arrives, pretend, rpc }) => {
  const total = async n => (await page.locator(".toolbar b", { hasText: /records?$/ }).innerText()) === `${n} record${n === 1 ? "" : "s"}`
  const add = async (name, objects) => {
    await page.locator("[data-testid=file-input]").first().setInputFiles({ name, mimeType: "application/json", buffer: Buffer.from(objects.map(o => JSON.stringify(o)).join("\n")) })
    await page.locator(".tray .up.ok", { hasText: name }).waitFor()
  }
  const shown = locator => locator.first().waitFor({ timeout: 10000 }).then(() => true, () => false)
  const filter = async (path, test, value) => {
    await field("Field").fill(path)
    await field("Test").selectOption({ label: test })
    if (value !== undefined) await field("Value").fill(value)
    await press("Add the filter")
    await calm()
  }

  // ---- nothing yet, then two files ----
  await open("records")
  await check("without records it says how they come", () => page.getByText("No records yet").isVisible())
  await leads("the button", link("Go to the sources"), /^#\/sources/)
  await open("sources")
  await add("alerts-2026-12.jsonl", Array.from({ length: 24 }, (_, n) => alert(n)))
  await check("the tray counts the records", () => page.locator(".tray").getByText("24 records. Every field can be searched and filtered.").isVisible())
  await add("invoices.jsonl", Array.from({ length: 6 }, (_, n) => invoice(n)))
  await add("odd.jsonl", [{ colour: "teal", finish: "matt", litres: 5 }, { colour: "red", finish: "matt", litres: 2 }])
  await leads("the tray", link("Open", page.locator(".tray .up").first()), /^#\/records/)
  await leads("a file added lately", link("alerts-2026-12.jsonl", page.locator(".recent-uploads")), /^#\/records/)
  for (let i = 0; i < 60; i++) {
    const d = await rpc("RecordsService/ListKinds")
    if (d.records === 32 && d.kinds?.length === 2 && d.kinds.every(k => !k.waiting)) break
    await page.waitForTimeout(500)
  }

  // ---- filters ----
  await press("Clear", page.locator(".tray"))
  await open("records")
  await check("all records are there", () => total(32))
  await filter("host.name", "is", "db-01")
  await check("a filter on a field", () => total(6))
  await page.locator(".toast").first().waitFor({ state: "detached", timeout: 15000 }).catch(() => {})
  await snap("01-records")
  await filter("severity", "is not", "low")
  await filter("risk_score", "is from", "60")
  await check("filters hold together", async () => await total(0).catch(() => false) || await page.locator(ROW).count() < 6 || await page.getByText("No record passes").isVisible())
  await press("Remove the filter severity is not low")
  await press("Remove the filter risk_score is from 60")
  await press("Remove the filter host.name is db-01")
  await check("and come off again", () => total(32))
  await filter("analyst_note", "is there")
  await check("a field that few have", () => total(5))
  await open("records")
  await filter("", "contains", "JUNIPER")
  await check("a word in any field", () => total(3))
  await open("records")
  await filter("colour", "is", "nothing")
  await check("nothing passes", () => page.getByText("No record passes these filters").isVisible())
  await open("records")
  const alerts = (await rpc("RecordsService/ListKinds")).kinds.find(k => k.name === "Alert")
  await field("Kind").selectOption(alerts.id)
  await check("one kind", async () => here().includes(alerts.id) && await total(24))
  await check("its columns are what goes to the graph", () => page.locator(".rec-table th", { hasText: "host.name" }).isVisible())
  await field("Column").fill("sensor.build")
  await press("Add the column")
  await check("another column", () => page.locator(ROW, { hasText: "7.3.2" }).isVisible())
  await press("Hide the column rule.name")
  await check("a column less", async () => await page.locator(".rec-table th", { hasText: "rule.name" }).count() === 0)
  await snap("02-kind")
  await page.getByText("How this works").click()
  await check("it says how it works", () => page.getByText("Every object in it becomes a record, and").isVisible())
  const long = await pretend("**/*RecordsService/FindRecords", d => { d.total = 120 })
  await page.reload()
  await press("Next")
  await check("the next page", () => /offset=50/.test(here()), here())
  await press("Previous")
  await check("the page before", () => !/offset=/.test(here()), here())
  await long()
  await links(() => open("records"))

  // ---- one record ----
  await open(`records?f=${encodeURIComponent('[["id","TEST_IS","ALR-1205"]]')}`)
  await check("the filter in the address", () => total(1))
  await page.locator(`${ROW} a`).click()
  await check("a record has all its fields", async () => await page.locator(".rec-fields tbody tr").count() === 17)
  await field("Find in this record").fill("sensor")
  await check("two of them match", async () => await page.locator(".rec-fields tbody tr").count() === 2)
  await field("Find in this record").fill("zzz")
  await check("none matches", () => page.getByText("Nothing in this record matches").isVisible())
  await field("Find in this record").fill("")
  await snap("03-record")
  await press("Open the document")
  await check("the document opens beside it", () => page.locator(".drawer").getByText("host.name: web-02").first().isVisible())
  await page.keyboard.press("Escape")
  const record = here().slice(2)
  await leads("the same value", link("Records with the same host.name"), /^#\/records\?f=/)
  await links(() => open(record))
  await leads("its entity", link("See it in the graph"), /^#\/entities\//)
  await open(`sources/${record.split("/")[1]}`)
  await leads("the source", link("See its fields"), /^#\/records\/doc_/)

  // ---- a kind ----
  const facts = async () => (await rpc("KnowledgeService/ListFacts", { limit: 1, state: "all" })).total
  await open(`records/${alerts.id}`)
  await check("it says who proposed it", () => page.getByText("24 records. Proposed by argus.").isVisible())
  await check("a host is a thing", async () => await field("Where host.name goes").inputValue() === "thing" && await field("What host.name is called").inputValue() === "Host")
  await check("its system is a fact about it", async () => await field("Where host.os goes").inputValue() === "about host.name")
  await snap("04-mapping")
  const before = await facts()
  await field("Where sensor.build goes").selectOption("fact")
  await field("What sensor.build is called").fill("sensor version")
  await press("Put it back")
  await check("nothing changed", async () => await field("Where sensor.build goes").inputValue() === "")
  await field("Where sensor.build goes").selectOption("fact")
  await field("What sensor.build is called").fill("sensor version")
  await field("Where rule.name goes").selectOption("")
  await page.locator("[name=name]").fill("Security alert")
  await page.locator("[name=name-field]").selectOption("id")
  await press("Save the kind")
  await says("Saved")
  await check("the kind has its new name", () => shown(page.locator("h1", { hasText: "Security alert" })))
  await check("the records follow", async () => (await rpc("KnowledgeService/ListEntities", { q: "ALR-1205" })).items.some(e => e.name === "ALR-1205" && e.status === "active"))
  await check("it says who changed it", () => shown(page.getByText("Changed by Maria Keller")))
  await page.locator(".toast button", { hasText: "Undo" }).last().click()
  await says("Undone")
  await check("the old name is back", () => shown(page.locator("h1", { hasText: /^Alert$/ })))
  await check("and so are its facts", async () => await facts() >= before && !(await rpc("KnowledgeService/ListEntities", { q: "ALR-1205" })).items.some(e => e.name === "ALR-1205" && e.status === "active"))
  await field("Find a field").fill("sensor")
  await page.keyboard.press("Enter")
  await check("a field is found by its name", async () => await page.locator(".rec-map tbody tr").count() === 2)
  await field("Find a field").fill("")
  await page.keyboard.press("Tab")
  await check("all fields are back", async () => await page.locator(".rec-map tbody tr").count() > 10)
  await page.locator("[name=name]").fill("Alarm")
  await field("Where sensor.build goes").selectOption("fact")
  const seen = (await rpc("RecordsService/ListKinds")).kinds.find(k => k.id === alerts.id)
  await rpc("RecordsService/SetKind", { kind: { ...seen, rules: seen.rules.map(r => r.field === "severity" ? { ...r, name: "urgency" } : r) }, author: { kind: "AUTHOR_KIND_HUMAN", id: "Priya Nair" } })
  await reloaded()
  await check("what is typed stays when somebody else saves the kind", async () => await page.locator("[name=name]").inputValue() === "Alarm" && await field("Where sensor.build goes").inputValue() === "fact" && await field("What severity is called").inputValue() === "urgency")
  await press("Take it out of the graph")
  await says("Off")
  await check("also when the kind is switched off", async () => await page.locator("[name=name]").inputValue() === "Alarm")
  await press("Save and put it into the graph")
  await says("Saved")
  await check("both changes are kept", async () => {
    const k = (await rpc("RecordsService/ListKinds")).kinds.find(k => k.id === alerts.id)
    return k.name === "Alarm" && k.rules.some(r => r.field === "sensor.build") && k.rules.some(r => r.name === "urgency")
  })
  await rpc("RecordsService/SetKind", { kind: seen, author: { kind: "AUTHOR_KIND_HUMAN", id: "Maria Keller" } })
  await reloaded()
  await check("the kind is as it was", async () => await page.locator("[name=name]").inputValue() === "Alert" && await button("Put it back").isDisabled())
  await press("Take it out of the graph")
  await says("Off")
  await check("it says so", () => shown(page.getByText("Not in the graph. The records can still")))
  await press("Put it into the graph")
  await says("On")
  await leads("its records", link("See the records"), /^#\/records\?kind=/)
  await links(() => open(`records/${alerts.id}`))
  const note = await pretend("**/*RecordsService/ListKinds", d => { d.kinds.forEach(k => Object.assign(k, { note: "The class of this kind was taken out of the ontology." })) })
  await open("records")
  await check("a kind that is stuck is marked", () => page.getByText("Needs a look").first().isVisible())
  await open(`records/${alerts.id}`)
  await leads("the note", link("Look at the ontology"), /^#\/ontology/)
  await note()
  for (const cut of ["cols=x", "cols=5", "cols=null", "f=[[1,2,3]]", "f=[["]) {
    await open(`records?${cut}`)
    await check(`a link with ${cut} still shows the records`, () => page.locator(ROW).count().then(n => n > 10))
  }
  await open("records/knd_nothing")
  await check("a kind that is not there says so", () => page.getByText("There is no such kind").isVisible())
  await open("records/doc_nothing")
  await check("a record that is gone says so", () => page.getByText("This record is gone").isVisible())

  // ---- records that name each other ----
  await open("sources")
  await add("customers.jsonl", ["Juniper Foods", "Alder Bank", "Globex", "Initech"].map((name, n) => ({ code: `C-${100 + n}`, name, segment: ["retail", "bank"][n % 2], seats: 40 + n * 25 })))
  await add("tickets.jsonl", Array.from({ length: 8 }, (_, n) => ({ ticket_no: `T-${n}`, title: `Question ${n}`, customer_id: `C-${100 + n % 4}`, status: ["open", "closed"][n % 2], escalation: `C-${100 + (n + 1) % 4}` })))
  let tickets
  for (let i = 0; i < 60; i++) {
    const d = await rpc("RecordsService/ListKinds")
    tickets = d.kinds?.find(k => /^ticket$/i.test(k.name))
    if (tickets && d.kinds.length === 4 && d.kinds.every(k => !k.waiting)) break
    await page.waitForTimeout(500)
  }
  const customer = (await rpc("RecordsService/ListKinds")).kinds.find(k => /^customer$/i.test(k.name))
  await press("Clear", page.locator(".tray"))
  await open(`records/${tickets.id}`)
  await check("the id of a customer leads to the customers", async () => await field("Where customer_id goes").inputValue() === `record ${customer.id}` && await page.locator(".rec-map tr", { hasText: "customer_id" }).getByText("by code").isVisible())
  await snap("05-links")
  await links(() => open(`records/${tickets.id}`))
  await field("Where escalation goes").selectOption("")
  // Whoever changes a field back right after saving keeps that, also when the screen has yet to read itself again.
  const slowly = async route => {
    await new Promise(done => setTimeout(done, 1000))
    await route.continue().catch(() => {})
  }
  await page.route("**/ListKinds", slowly)
  await press("Save the kind")
  await says("Saved")
  await field("Where escalation goes").selectOption(`record ${customer.id}`)
  await page.waitForTimeout(1500)
  await page.unroute("**/ListKinds", slowly)
  await check("argus looks for the field", () => page.getByText("Argus finds the field when you save").isVisible())
  await press("Save the kind")
  await check("and finds it", () => shown(page.locator(".rec-map tr", { hasText: "escalation" }).getByText("by code")))
  await field("Where status goes").selectOption(`record ${customer.id}`)
  await press("Save the kind")
  await check("a field that leads nowhere is refused", () => shown(page.getByText(/no field of customer has the values of status/i)))
  await press("Put it back")

  // ---- lists of objects ----
  await open("sources")
  const affects = [[["alphalib", "1.4.2"], ["betalib", "2.0.1"]], [["alphalib", "1.5.0"]], [["betalib", "2.10.0"], ["gammalib", "3.1"]], [["gammalib", "2.10.0"]]]
  await add("vulnerabilities.jsonl", affects.map((list, n) => ({ cve: `CVE-2099-000${n + 1}`, title: `CVE-2099-000${n + 1}`, severity: ["high", "low"][n % 2], affected: list.map(([name, fixed]) => ({ package: { name }, fixed })) })))
  let flaws
  for (let i = 0; i < 60; i++) {
    flaws = (await rpc("RecordsService/ListKinds")).kinds?.find(k => k.name === "Vulnerability")
    if (flaws && !flaws.waiting) break
    await page.waitForTimeout(500)
  }
  await press("Clear", page.locator(".tray"))
  await open(`records/${flaws.id}`)
  await check("each item of the list is a thing", async () => await field("Where affected[] goes").inputValue() === "item" && await field("What affected[] is called").inputValue() === "Affected package")
  await check("the version is a fact about the item", () => page.locator(".rec-map tr", { hasText: "affected[].fixed" }).getByText("Fact about the Affected package").count().then(n => n === 1))
  await snap("06-items")
  await field("Where affected[] goes").selectOption("")
  await check("without it the version is about the record", () => page.locator(".rec-map tr", { hasText: "affected[].fixed" }).getByText("Fact about the record").count().then(n => n === 1))
  await field("Where affected[] goes").selectOption("item")
  await field("What affected[] is called").fill("Affected library")
  await press("Put it back")
  await check("the items have their name back", async () => await field("What affected[] is called").inputValue() === "Affected package")
  await open("records")
  await filter("affected[].package.name", "is", "gammalib")
  await check("two affect the package", () => total(2))
  await filter("affected[].fixed", "is", "2.10.0")
  await check("and one repairs it in that version", () => total(1))

  // ---- a record that fits no kind ----
  await open("records?kind=none")
  await check("two fit none", () => total(2))
  await page.locator(`${ROW} a`).first().click()
  await press("Make a kind of it")
  await says("A new kind with 2 records")
  await check("its page opens", () => /^#\/records\/knd_/.test(here()), here())

  // ---- somebody who may only look, and a phone ----
  const reader = await arrives("Lena Fischer")
  await reader.open(`records/${alerts.id}`)
  await check("who only reads sees the mapping as text", async () => await reader.page.locator(".rec-map").getByText("Names a thing").first().isVisible() && await reader.button("Save the kind").count() === 0)
  const phone = await arrives("Maria Keller", { viewport: { width: 390, height: 844 } })
  for (const at of ["records", `records/${alerts.id}`, record]) {
    await phone.open(at)
    await check(`${at.slice(0, 12)} fits a phone`, () => phone.page.evaluate(() => document.documentElement.scrollWidth <= innerWidth))
  }
})
