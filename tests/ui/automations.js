// Browser test for the automations: a rule is written in the form and as its file, tried on past changes, published,
// started by a person's correction, paused, brought back from an older version and deleted. A web hook is connected and
// called.
//
//   ARGUS_SECRETS_KEY=$(openssl rand -base64 32) argus demo --team --set sign_in.open=true --set automations.private_hosts=true --addr 127.0.0.1:8769 &
//   node tests/ui/automations.js http://127.0.0.1:8769 [screenshot-dir]
//
// Needs Node 18+ and Playwright, and a fresh demo database (the test changes a fact).
const { chromium } = require("playwright")
const sayYes = require("./lib/yes.js")
const fs = require("fs")
const http = require("http")

const base = process.argv[2] || "http://127.0.0.1:8769"
const shots = process.argv[3]
let failed = 0
const check = (name, ok, detail = "") => {
  console.log(`${ok ? "ok  " : "FAIL"} ${name}${ok ? "" : " " + detail}`)
  if (!ok) failed++
}
const get = async p => (await fetch(base + p)).json()

async function main() {
  const called = []
  const hook = http.createServer((q, s) => {
    let b = ""
    q.on("data", d => { b += d })
    q.on("end", () => {
      called.push({ key: q.headers.authorization, body: JSON.parse(b) })
      s.setHeader("content-type", "application/json")
      s.end('{"ok":true}')
    })
  })
  await new Promise(r => hook.listen(0, "127.0.0.1", r))
  const facts = (await get("/ui/facts?limit=400")).items.filter(f => f.state === "committed" && f.assertion_status === "asserted" && f.object && f.property.label === "subscribes to")
  const fact = facts[0], other = facts.find(f => f.object.id !== fact.object.id).object

  const browser = await chromium.launch()
  const page = await browser.newPage({ viewport: { width: 1440, height: 1000 }, deviceScaleFactor: shots ? 2 : 1 })
  const errors = []
  page.on("pageerror", e => errors.push(e.message))
  page.on("console", m => m.type() === "error" && !/status of 4\d\d/.test(m.text()) && errors.push(m.text()))
  await sayYes(page)
  page.setDefaultTimeout(8000)
  const settle = (ms = 500) => page.waitForTimeout(ms)
  const snap = async name => {
    if (shots) {
      fs.mkdirSync(shots, { recursive: true })
      await page.locator(".toasts").evaluate(e => { e.style.display = "none" })
      await settle(250)
      await page.screenshot({ path: `${shots}/${name}.png` })
      await page.locator(".toasts").evaluate(e => { e.style.display = "" })
    }
  }
  const text = async l => (await l.innerText()).replace(/\s+/g, " ")
  const button = name => page.getByRole("button", { name, exact: true })
  const clean = async () => {
    await settle(60)
    await page.waitForFunction(() => /No mistakes/.test(document.querySelector('.au-edit [role="status"]')?.textContent || ""))
  }
  await page.goto(base + "/")
  await page.evaluate(() => localStorage.setItem("argus.reviewer", "George"))

  // ---- the list and the seeded rule ----
  await page.goto(base + "/#/automations")
  await page.reload()
  await page.waitForSelector('li[data-id="note-changes"]')
  check("the list says when a rule starts and what follows", /When .* of a .* is new or is replaced.*Then: write a log line/.test(await text(page.locator('li[data-id="note-changes"]'))), await text(page.locator('li[data-id="note-changes"]')))
  await snap("list")

  // ---- an example that does not fit this ontology ----
  await page.goto(base + "/#/automations/new")
  await page.waitForSelector(".au-examples button")
  check("there are examples to start from", await page.locator(".au-examples button").count() === 5)
  await page.locator(".au-examples button").first().click()
  await page.waitForSelector(".au-form")
  check("a mistake stands where it is", /no class “?"?Service/i.test(await text(page.locator(".au-form section", { hasText: "What happens" }).or(page.locator(".au-form section:has(.au-kinds)")).first())))
  check("it cannot be tried with a mistake", await button("Try on past changes").isDisabled())

  // ---- a web hook, so that the rule can call something ----
  await page.goto(base + "/#/automations?tab=connections")
  await page.locator(".au-examples button", { hasText: "Connect a web hook" }).click()
  await page.fill('.modal [name="name"]', "pager")
  await page.fill('.modal [name="url"]', `http://127.0.0.1:${hook.address().port}/in`)
  await page.fill('.modal [name="secret"]', "s3cret")
  await button("Connect").click()
  await page.waitForSelector('li[data-name="pager"]')
  check("a connection never shows its key", !JSON.stringify(await get("/ui/automations/connections")).includes("s3cret"))
  check("a web hook shows its host only", (await get("/ui/automations/connections")).items[0].url === `http://127.0.0.1:${hook.address().port}/…`)
  await page.locator('li[data-name="pager"]').getByRole("button", { name: "Change" }).click()
  await page.fill('.modal [name="secret"]', "s3cret")
  await button("Save").click()
  await page.waitForSelector(".modal", { state: "detached" })
  await snap("connections")

  // ---- the form ----
  await page.goto(base + "/#/automations/new")
  await page.locator(".au-examples button", { hasText: "An empty rule" }).click()
  await page.waitForSelector(".au-form")
  await page.fill('[name="title"]', "Tell the pager about a new plan")
  check("the short name follows the title", await page.inputValue('[name="name"]') === "tell-the-pager-about-a-new-plan")
  await page.locator(".au-kinds label", { hasText: "A value is replaced" }).click()
  await page.locator(".au-kinds label", { hasText: "A person corrects" }).click()
  await page.selectOption('[name="class"]', "Account")
  await page.selectOption('[name="property"]', "subscribesTo")
  const step = page.locator(".au-step").first()
  await step.locator('[name="tool"]').selectOption({ label: "Call a web hook" })
  await step.locator('[name="to"]').selectOption("pager")
  await step.locator('[name="data"]').fill("Plan: ")
  await step.locator(".chip", { hasText: "new value" }).click()
  await clean()
  check("values are put into a text", await step.locator('[name="data"]').inputValue() === "Plan: {.after.value.name}", await step.locator('[name="data"]').inputValue())
  await snap("form")
  await button("File").click()
  const file = await page.inputValue('[name="source"]')
  check("the form writes an Open Workflow file", file.includes("type: argus.fact.corrected") && file.includes("call: webhook:1.0.0@default") && file.includes('${ "Plan: \\(.after.value.name)" }'), file)

  // ---- the file ----
  await page.fill('[name="source"]', file.replace("subscribesTo", "subscribesToo"))
  await page.waitForSelector(".au-problems")
  check("a mistake is named with its line", /Line 13.*subscribesTo/.test(await text(page.locator(".au-problems"))), await text(page.locator(".au-problems")))
  await snap("file")
  await page.fill('[name="source"]', file.replace("document:", "# the pager\ndocument:"))
  await clean()
  check("a comment keeps the rule in the file", await button("Form").isDisabled())
  await page.fill('[name="source"]', file)
  await clean()
  await button("Form").click()
  await page.waitForSelector(".au-form")
  check("the form reads the file back", await page.inputValue('[name="property"]') === "subscribesTo" && await step.locator('[name="data"]').inputValue() === "Plan: {.after.value.name}")

  // ---- the trial ----
  await page.locator(".au-kinds label", { hasText: "A fact is new" }).click()
  await clean()
  await button("Try on past changes").click()
  await page.waitForSelector(".au-trial details")
  const trial = await text(page.locator(".au-trial"))
  check("the trial tells what would have started it", /would have started \d+ times/.test(trial), trial)
  await page.locator(".au-trial summary").first().click()
  check("the trial sends nothing", /Not sent in a trial/.test(await text(page.locator(".au-trial"))) && called.length === 0)
  await snap("trial")
  await page.locator(".au-kinds label", { hasText: "A fact is new" }).click()
  await clean()

  // ---- save, publish, and a correction that starts it ----
  await button("Save draft").click()
  await page.waitForSelector("h1:has-text('Tell the pager')")
  const id = "tell-the-pager-about-a-new-plan"
  await button("Publish").click()
  await page.locator(".modal .btn.primary").click()
  await page.waitForSelector(".page-head .au-chip.good")
  check("the rule is live", (await get(`/ui/automations/rules/${id}`)).state === "live")
  await fetch(`${base}/ui/facts/${fact.id}/edit`, { method: "POST", headers: { "content-type": "application/json", "x-argus-actor": "George" }, body: JSON.stringify({ edit: { object_id: other.id }, reviewer: "George" }) })
  for (let i = 0; i < 40 && !called.length; i++) await settle(250)
  check("the web hook was called once with the value and the key", called.length === 1 && called[0].key === "Bearer s3cret" && called[0].body.data === `Plan: ${other.name}`, JSON.stringify(called))
  await page.locator(".seg button", { hasText: "Runs" }).click()
  await page.waitForSelector('li[data-state="finished"]')
  await page.locator('li[data-state="finished"] button.au-run').click()
  await page.waitForSelector(".au-steps li")
  const run = await text(page.locator('li[data-state="finished"]'))
  check("the run shows the change and its step", run.includes(`${fact.subject.name}, subscribes to: corrected from ${fact.object.name} to ${other.name}`) && /Call a web hook Done/.test(run), run)
  await snap("runs")

  // ---- why ----
  await page.goto(`${base}/#/entities/${fact.subject.id}`)
  await page.locator("a", { hasText: "Which rules started" }).click()
  await page.waitForSelector(".au-why")
  const why = await text(page.locator(".autos"))
  check("each change says which rules fit it", /Fits ?Tell the pager/.test(why) && /Does not fit ?Tell the pager.*It waits for/.test(why), why.slice(0, 600))
  await snap("why")

  // ---- a new version, and the old one back ----
  await page.goto(`${base}/#/automations/${id}`)
  await page.waitForSelector(".au-form")
  await button("Add a wait").click()
  await page.locator('.au-step [name="wait"]').fill("2")
  await page.locator('.au-step [name="unit"]').selectOption("days")
  await clean()
  await page.locator(".au-step").last().getByRole("button", { name: "Move up" }).click()
  await clean()
  check("steps can be moved", await page.locator(".au-step").first().locator('[name="wait"]').inputValue() === "2")
  await button("Publish").click()
  await page.locator(".modal .btn.primary").click()
  await page.waitForSelector(".modal", { state: "detached" })
  await settle()

  // ---- a run that is held while the rule is paused ----
  const now = (await get(`/ui/facts?limit=400&entity=${fact.subject.id}`)).items.find(f => f.state === "committed" && f.property.label === "subscribes to" && f.subject.id === fact.subject.id && f.object.id === other.id)
  await fetch(`${base}/ui/facts/${now.id}/edit`, { method: "POST", headers: { "content-type": "application/json", "x-argus-actor": "George" }, body: JSON.stringify({ edit: { object_id: fact.object.id }, reviewer: "George" }) })
  await button("Pause").click()
  await page.waitForSelector(".page-head .au-chip.warn")
  for (let i = 0; i < 20 && !(await get(`/ui/automations/runs?rule=${id}&state=held`)).items.length; i++) await settle(250)
  await page.reload()
  await page.waitForSelector(".au-form")
  await button("Publish").click()
  await page.waitForSelector(".modal .au-held")
  await snap("held")
  await page.locator(".modal .au-held label").last().click()
  await page.locator(".modal .btn.primary").click()
  await page.waitForSelector(".page-head .au-chip.good")
  const held = (await get(`/ui/automations/runs?rule=${id}`)).items.map(r => r.state)
  check("held runs end when the person says so", held.join() === "stopped,finished" && called.length === 1, held.join())
  await page.locator(".seg button", { hasText: "History" }).click()
  await page.waitForSelector(".au-hist li")
  check("both versions are kept", await page.locator(".au-hist li").count() === 2)
  await button("Show").last().click()
  await snap("history")
  await button("Bring back").last().click()
  await page.waitForSelector(".au-form")
  await page.waitForFunction(() => document.querySelectorAll(".au-step").length === 1).catch(() => {})
  check("the first version is back as a draft", await page.locator(".au-step").count() === 1 && (await get(`/ui/automations/rules/${id}`)).changed)

  // ---- two people at once ----
  await page.fill('[name="title"]', "Mine")
  await clean()
  const theirs = file.replace("Tell the pager about a new plan", "Theirs")
  await fetch(`${base}/ui/automations/rules/${id}`, { method: "PUT", headers: { "content-type": "application/json", "x-argus-actor": "Mia" }, body: JSON.stringify({ source: theirs }) })
  await settle()
  await button("Save").click()
  await settle()
  check("nobody saves over somebody else", (await get(`/ui/automations/rules/${id}`)).draft === theirs && /Mia changed this rule/.test(await text(page.locator(".toasts"))), await text(page.locator(".toasts")))

  await button("Pause").click()
  await page.waitForSelector(".page-head .au-chip.warn")
  await button("Delete").click()
  await page.waitForSelector('li[data-id="note-changes"]')
  await settle()
  check("the rule is gone", !await page.locator(`li[data-id="${id}"]`).count())

  // ---- narrow, and dark ----
  await page.setViewportSize({ width: 420, height: 900 })
  await page.goto(base + "/#/automations/note-changes")
  await page.waitForSelector(".au-form")
  await page.emulateMedia({ colorScheme: "dark" })
  await snap("narrow-dark")
  check("no errors in the console", !errors.length, errors.join(" | "))
  await browser.close()
  hook.close()
  console.log(failed ? `${failed} failed` : "all passed")
  process.exit(failed ? 1 : 0)
}

main().catch(e => {
  console.error(e)
  process.exit(1)
})
