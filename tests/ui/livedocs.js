// Browser test for live documents: one is described from a template, previewed and written, a fact changes and only its
// section is written again, a person words a section, and the text is read as it was and for another day.
//
//   argus demo --team --set sign_in.open=true --addr 127.0.0.1:8773 &
//   node tests/ui/livedocs.js http://127.0.0.1:8773 [screenshot-dir]
//
// Needs Node 18+ and Playwright, and a fresh demo database (the test changes a name).
const { chromium } = require("playwright")
const sayYes = require("./lib/yes.js")
const fs = require("fs")

const base = process.argv[2] || "http://127.0.0.1:8773"
const shots = process.argv[3]
let failed = 0
const check = (name, ok, detail = "") => {
  console.log(`${ok ? "ok  " : "FAIL"} ${name}${ok ? "" : " " + detail}`)
  if (!ok) failed++
}
const get = async p => (await fetch(base + p)).json()

async function main() {
  const facts = (await get("/ui/facts?limit=400")).items.filter(f => f.state === "committed" && f.assertion_status === "asserted" && f.subject && f.property.label === "subscribes to")
  const who = facts[0].subject, renamed = who.name + " Holding"

  const browser = await chromium.launch()
  const page = await browser.newPage({ viewport: { width: 1440, height: 1000 }, deviceScaleFactor: shots ? 2 : 1 })
  const errors = []
  page.on("pageerror", e => errors.push(e.message))
  page.on("console", m => m.type() === "error" && errors.push(m.text()))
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

  await page.goto(base + "/#/live")
  await page.locator(".ld-templates a").first().waitFor()
  await snap("live-start")
  await page.locator(".ld-templates a").first().click()
  await page.locator(".ld-part").first().waitFor()
  const parts = await page.locator(".ld-part").count()
  await page.locator("[name=name]").fill(`${who.name}, account brief`)
  await page.locator("[name=prompt]").fill(`What we know about ${who.name}: the plan, the people and the open problems.`)
  await button("Prompts").click()
  await page.locator(".guide-dialog").getByText("Live Documents").first().waitFor()
  await snap("live-prompts")
  await button("Close").click()
  await button("Preview").click()
  await page.locator(".ld-describe .ld-section").first().waitFor({ timeout: 20000 })
  check("a preview has every section", await page.locator(".ld-describe .ld-section").count() === parts)
  await snap("live-describe")
  await button("Save").click()
  await page.locator(".ld-reader .ld-section").first().waitFor({ timeout: 20000 })
  await page.locator(".ld-state.good").waitFor({ timeout: 20000 })
  const body = await text(page.locator(".ld-body"))
  check("the text is about the customer", body.includes(who.name), body.slice(0, 200))
  check("statements have sources with quotes", await page.locator(".ld-cite").count() > 0 && await page.locator(".ld-sources .quote").count() > 0)
  await page.locator(".ld-cite").first().hover()
  check("a number lights up its source", await page.locator(".ld-sources li.hot").count() === 1)
  await snap("live-document")
  const id = page.url().split("/live/")[1]

  await page.locator(".ld-section").last().getByRole("button", { name: /^Change/ }).click()
  await page.getByRole("menuitem", { name: /Word it yourself/ }).click()
  await page.locator("[name=words]").fill("They are our oldest customer.")
  await button("Save my words").click()
  await page.locator(".ld-own").waitFor()
  check("a person's words stand", (await text(page.locator(".ld-own"))) === "They are our oldest customer.")

  const res = await fetch(`${base}/ui/entities/${who.id}`, { method: "PATCH", headers: { "content-type": "application/json" }, body: JSON.stringify({ name: renamed, effective: "now" }) })
  check("the customer has another name", res.ok, String(res.status))
  const read = async () => (await fetch(base + "/argus.livedocs.v1.LiveDocsService/GetDocument", { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify({ id }) })).json()
  for (let i = 0; i < 60; i++) {
    const d = await read()
    if (d.state.status === "STATUS_READY" && JSON.stringify(d.text).includes(renamed)) break
    await settle(1500)
  }
  await page.reload()
  await page.locator(".ld-section").first().waitFor()
  const now = await text(page.locator(".ld-body"))
  check("the change is in the text by itself", now.includes(renamed))
  check("the person's words still stand", now.includes("They are our oldest customer."))
  check("their section is marked", await page.locator(".ld-section .ld-state.old").count() === 1)
  await page.locator(".ld-why summary").click()
  await snap("live-stale")

  await page.getByRole("button", { name: /versions$/ }).click()
  await snap("live-versions")
  await page.locator(".ld-versions a").last().click()
  await page.getByText("As it was known").waitFor()
  await page.waitForFunction(n => !document.querySelector(".ld-body")?.innerText.includes(n), renamed)
  check("the first version reads as before", !(await text(page.locator(".ld-body"))).includes(renamed))
  await page.getByRole("link", { name: "Back to now" }).click()
  await page.waitForFunction(n => document.querySelector(".ld-body")?.innerText.includes(n), renamed)

  await page.evaluate(() => sessionStorage.setItem("argus.time", JSON.stringify({ valid_at: "2001-01-01" })))
  await page.reload()
  await page.getByRole("button", { name: /^Write it for/ }).click()
  await page.locator(".ld-section").first().waitFor()
  check("nothing held so long ago", (await text(page.locator(".ld-body"))).includes("Nothing on record"))
  await page.evaluate(() => sessionStorage.removeItem("argus.time"))

  await page.goto(base + "/#/live")
  await page.reload()
  await page.locator(".ld-list a").waitFor()
  check("the list says that a part is out of date", (await text(page.locator(".ld-list"))).includes("Out of date"))
  await snap("live-list")
  await page.setViewportSize({ width: 390, height: 844 })
  await page.locator(".ld-list a").click()
  await page.locator(".ld-section").first().waitFor()
  await settle()
  check("it fits a phone", await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth))
  await snap("live-phone")
  await button("Delete").click()
  await page.locator(".ld-templates").waitFor()
  check("no error in the console", !errors.length, errors.join("\n"))
  await browser.close()
  console.log(failed ? `${failed} failed` : "all good")
  process.exit(failed ? 1 : 0)
}

main().catch(e => {
  console.error(e)
  process.exit(1)
})
