// Browser test for the answer tests: a dataset is written by hand, imported and filled from the Ask screen, run without
// a model, corrected by a person, run again after a fact changed, and the two runs are compared.
//
//   argus demo --team --set sign_in.open=true --addr 127.0.0.1:8769 &
//   node tests/ui/tests.js http://127.0.0.1:8769 [screenshot-dir]
//
// Needs Node 18+ and Playwright, and a fresh demo database (the test changes a fact).
const { chromium } = require("playwright")
const sayYes = require("./lib/yes.js")
const fs = require("fs")

const base = process.argv[2] || "http://127.0.0.1:8769"
const shots = process.argv[3]
let failed = 0
const check = (name, ok, detail = "") => {
  console.log(`${ok ? "ok  " : "FAIL"} ${name}${ok ? "" : " " + detail}`)
  if (!ok) failed++
}
const get = async p => (await fetch(base + p)).json()

async function main() {
  const facts = (await get("/ui/facts?limit=400")).items.filter(f => f.state === "committed" && f.assertion_status === "asserted" && f.subject && f.property.label === "subscribes to")
  const plan = facts[0], question = `Which plan does ${plan.subject.name} subscribe to?`

  const browser = await chromium.launch()
  const page = await browser.newPage({ viewport: { width: 1440, height: 1000 }, deviceScaleFactor: shots ? 2 : 1 })
  const errors = []
  page.on("pageerror", e => errors.push(e.message))
  page.on("console", m => m.type() === "error" && errors.push(m.text()))
  page.on("response", r => r.status() === 404 && errors.push(r.url()))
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
  await page.goto(base + "/")
  await page.evaluate(() => localStorage.setItem("argus.reviewer", "Dana Okafor"))

  // ---- a dataset, by hand and from a file ----
  await page.goto(base + "/#/tests")
  await page.reload()
  await page.fill('input[name="new"]', "Plans")
  await button("Add dataset").click()
  await page.waitForSelector("h1:has-text('Plans')")
  check("an empty dataset cannot be run", await button("Run").isDisabled())
  await button("Add a question").click()
  await page.fill('.modal [name="text"]', "Who won the chess final in Reykjavik?")
  await page.check('.modal [name="unknown"]')
  await button("Save question").click()
  await page.waitForSelector("tr[data-id]")
  await button("Import").click()
  await page.setInputFiles('.modal input[type="file"]', { name: "bad.csv", mimeType: "text/csv", buffer: Buffer.from("question,facts\nWho?,Acme\n") })
  await page.locator(".modal").getByRole("button", { name: "Import" }).click()
  await page.locator(".toast.bad").waitFor()
  check("a wrong row is named", /row 2/.test(await text(page.locator(".toast.bad"))), await text(page.locator(".toast.bad")))
  await snap("import")
  const csv = `question,answer,facts\n${question},,${plan.subject.name} | subscribes to | No Such Plan\nWhat is new?,Everything is new,\n`
  await page.setInputFiles('.modal input[type="file"]', { name: "q.csv", mimeType: "text/csv", buffer: Buffer.from(csv) })
  await page.locator(".modal").getByRole("button", { name: "Import" }).click()
  await page.waitForFunction(() => document.querySelectorAll("tr[data-id]").length === 3)
  check("the file adds its questions", true)

  // ---- from an answer ----
  await page.goto(base + "/#/ask?q=" + encodeURIComponent(question))
  await button("Save as test").click()
  await page.waitForSelector(".modal [name=dataset] option:has-text('Plans')", { state: "attached" })
  const kept = await page.inputValue('.modal [name="facts"]')
  check("the cited fact is what to expect", kept.includes(plan.object.name), kept)
  await page.fill('.modal [name="answer"]', "")
  await snap("save-as-test")
  await page.locator(".modal").getByRole("button", { name: "Save as test" }).click()
  await page.waitForSelector(".modal", { state: "detached" })

  // ---- the first run ----
  await page.goto(base + "/#/tests")
  await page.locator("tr[data-id] a").first().click()
  await page.waitForFunction(() => document.querySelectorAll("tr[data-id]").length === 4)
  check("it is shown only to people of the namespace", /only default/.test(await text(page.locator("tr[data-id]").last())))
  await snap("questions")
  const run = async () => {
    const was = page.url()
    await button("Run").click()
    await page.waitForSelector(".modal .btn.primary:not([disabled])")
    await settle(300)
    await button("Start the run").click()
    await page.waitForFunction(u => location.href !== u, was)
    await settle()
    await page.waitForSelector(".results-list")
    await page.waitForFunction(() => !document.querySelector(".vd.wait"), null, { timeout: 60000 })
    await settle()
  }
  await run()
  const result = q => page.locator(".res", { hasText: q })
  const verdicts = async () => (await page.locator(".res-head .vd").allInnerTexts()).join()
  check("each question has its verdict", await verdicts() === "Right,Wrong,Not graded,Right", await verdicts())
  await result(question).first().locator(".res-head").click()
  check("a wrong answer says what was expected", /No Such Plan/.test(await text(result(question).first())) && /does not cite/.test(await text(result(question).first())))
  await snap("run")
  await button("It is right").click()
  await settle(800)
  check("a person's verdict counts", /corrected/.test(await text(result(question).first())) && /^Right/.test(await text(result(question).first())))
  await button("Take back").click()
  await settle(800)
  check("and can be taken back", /^Wrong/.test(await text(result(question).first())))

  // ---- a change, and the second run ----
  const plans = [...new Set(facts.map(f => f.object.name))], other = facts.find(f => f.object.name !== plan.object.name && plans.includes(f.object.name)).object
  for (const f of facts.filter(f => f.subject.id === plan.subject.id)) {
    const res = await fetch(`${base}/ui/facts/${f.id}/edit`, { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify({ edit: { object_id: other.id }, reason: "wrong plan", reviewer: "Dana Okafor" }) })
    if (!res.ok) console.log("the fact was not changed:", res.status, await res.text())
  }
  await page.locator(".crumbs + h1").waitFor()
  await run()
  check("the second run sees the change", await verdicts() === "Right,Wrong,Not graded,Wrong", await verdicts())
  await page.getByRole("link", { name: /See what changed/ }).click()
  await page.waitForSelector("details.grp")
  check("the comparison names what got worse", /1 answer got worse/.test(await text(page.locator(".tests h2").first())))
  await page.locator('[data-group="worse"] .res-head').click()
  check("both answers are side by side", (await page.locator('[data-group="worse"] .pair .ansd').count()) === 2)
  await snap("compare")
  await page.goto(base + "/#/tests")
  await page.waitForSelector("tr[data-id] .tally")
  await snap("datasets")

  // ---- narrow, and the end ----
  await page.setViewportSize({ width: 420, height: 900 })
  await settle()
  check("nothing spills on a phone", await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1))
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.locator("tr[data-id] a").first().click()
  await button("Delete").first().click()
  await page.waitForSelector("text=No datasets yet")
  check("a dataset can be deleted", true)
  const unexpected = errors.filter(e => !/status of 400/.test(e))
  check("no errors in the console", unexpected.length === 0, unexpected.join("\n"))
  await browser.close()
  console.log(failed ? `${failed} failed` : "all passed")
  process.exit(failed ? 1 : 0)
}

main().catch(e => {
  console.error(e)
  process.exit(1)
})
