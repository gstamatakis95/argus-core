// Browser test for what every screen has in common, see docs/pages/design.html: one title, the shared header, at most one main
// action in it, named buttons, no sideways scrolling, a menu that fits a laptop. Then the parts themselves: tabs, the
// search box as a way to a screen, keys, questions, and Undo.
//
//   ARGUS_DATABASE_URL=memory:// argus demo --team --set sign_in.open=true --addr 127.0.0.1:8767 &
//   node tests/ui/screens.js http://127.0.0.1:8767 [screenshot-dir]
//
// Needs Node 18+ and Playwright.
const { chromium } = require("playwright")
const { bar, under } = require("./lib/person.js")
const fs = require("fs")
const path = require("path")

const base = process.argv[2] || "http://127.0.0.1:8767"
const shots = process.argv[3]
const rpc = require("./lib/calls.js")(base, () => ({ "x-argus-actor": "George" }))
let failed = 0
const check = (name, ok, detail = "") => {
  console.log(`${ok ? "ok  " : "FAIL"} ${name}${ok ? "" : " " + detail}`)
  if (!ok) failed++
}

// What is wrong with the screen that is open, as a list of short sentences.
const faults = () => {
  const out = [], titles = [...document.querySelectorAll(".page h1")], room = document.documentElement
  if (titles.length !== 1) out.push(`${titles.length} titles`)
  if (!document.querySelector(".page .page-head")) out.push("no page header")
  if (document.querySelectorAll(".page-head .btn.primary").length > 1) out.push("more than one main action in the header")
  const lede = document.querySelector(".page-title .lede")
  if (lede && lede.textContent.length > 170) out.push(`${lede.textContent.length} characters under the title`)
  if (room.scrollWidth > room.clientWidth) out.push("scrolls sideways")
  const mute = [...document.querySelectorAll("button, a[href]")].filter(e => !e.textContent.trim() && !e.getAttribute("aria-label") && !e.title)
  if (mute.length) out.push(`${mute.length} buttons without a name`)
  if (document.querySelector(".page .empty.err")) out.push("an error: " + document.querySelector(".page .empty.err").textContent)
  return out
}

async function main() {
  const { SCREENS, TABS, MENU } = await import("data:text/javascript," + encodeURIComponent(fs.readFileSync(path.join(__dirname, "../../workbench/app/js/screens.js"), "utf8")))
  const browser = await chromium.launch()
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: shots ? 2 : 1 })
  const page = await context.newPage()
  await page.addInitScript(() => localStorage.setItem("argus.reviewer", "George"))
  const errors = []
  page.on("pageerror", e => errors.push(e.message))
  page.on("console", m => m.type() === "error" && !/status of 4/.test(m.text()) && errors.push(m.text()))
  const ready = async p => {
    await p.locator(".page h1").first().waitFor({ timeout: 15000 })
    await p.waitForFunction(() => location.hash === "#/parts" || !document.querySelector(".page .skeleton"), null, { timeout: 15000 })
  }
  const open = async (p, hash) => {
    await p.goto(`${base}/#/${hash}`)
    await p.evaluate(() => new Promise(done => setTimeout(done, 60)))
    await ready(p)
  }
  const snap = async (name, p = page) => shots && p.screenshot({ path: path.join(shots, name + ".png") })

  // ---- every screen, on a laptop and on a phone ----
  const graph = await rpc("OntologyService/GetGraph"), entity = (await rpc("KnowledgeService/ListEntities", { limit: 1 })).items[0], docs = await rpc("SourcesService/ListSources"), fact = (await rpc("KnowledgeService/ListFacts", { limit: 1 })).items[0]
  const tabs = TABS.review.filter(([, , q]) => q).map(([v, , q]) => `${v}?${new URLSearchParams(q)}`)
  const places = [...SCREENS.map(([id]) => id), ...tabs, `entities/${entity.id}`, `ontology/${graph.classes[0].id}`, `sources/${(docs.items || docs)[0].id}`, `item/fact/${fact.id}`, "proposals/new", "parts"]
  const phone = await (await browser.newContext({ viewport: { width: 390, height: 844 }, deviceScaleFactor: 1 })).newPage()
  await page.goto(base + "/")
  await phone.goto(base + "/")
  const walk = async (p, size) => {
    for (const place of places) {
      await open(p, place)
      const wrong = await p.evaluate(faults)
      check(`${place} on a ${size}`, !wrong.length, wrong.join(", "))
      if (size === "laptop") await snap(place.replace(/[^a-z]+/gi, "-").slice(0, 24), p)
    }
  }
  await Promise.all([walk(page, "laptop"), walk(phone, "phone")])

  // ---- a list beside its pane, in windows where both just fit ----
  for (const width of [1190, 1240, 1440]) {
    for (const place of ["facts", "entities", "review", "sources"]) {
      await open(page, place)
      check(`${place} keeps clear of its pane at ${width} px`, await under(page, width) === 0)
    }
  }
  await page.setViewportSize({ width: 1240, height: 900 })
  await open(page, "facts")
  const clipped = await page.evaluate(() => [...document.querySelectorAll("table.facts .tag.negated")].filter(t => t.getBoundingClientRect().right > t.closest("td").getBoundingClientRect().right).length)
  check("no fact hides that it is negated", clipped === 0, `${clipped} do`)
  await page.setViewportSize({ width: 1440, height: 900 })

  // ---- an address without a screen ----
  await page.goto(`${base}/#/nowhere`)
  check("an unknown address says so", await page.locator(".empty", { hasText: "There is no such screen" }).waitFor({ timeout: 5000 }).then(() => true, () => false))

  // ---- the menu ----
  await open(page, "overview")
  check("the whole menu fits on a laptop", await (await bar.places(page)).evaluate(n => n.scrollHeight <= n.clientHeight))
  check("the menu has one link for each place", await page.locator(".places a").count() === MENU.flatMap(([, links]) => links).length)
  await open(page, "merge")
  check("the bar says where one is", await page.locator(".place > button").innerText() === "Merge")
  check("the open place is marked in the menu", await (await bar.places(page)).locator('a[aria-current="page"]').innerText() === "Merge")
  await bar.shut(page)
  await open(page, "alerts")
  check("a screen of a place keeps the place", /^Inbox/.test(await page.locator(".place > button").innerText()))
  check("the open one is marked in the second list", /^Alerts/.test(await (await bar.tabs(page)).locator('a[aria-current="page"]').innerText()))
  await bar.shut(page)
  await open(page, "merge")
  check("the window is named after the screen", /^Merge/.test(await page.title()))

  // ---- the search box leads to screens ----
  await page.keyboard.press("Control+k")
  await page.keyboard.type("answer te")
  await page.locator(".results a", { hasText: "Answer tests" }).waitFor()
  await page.keyboard.press("Enter")
  await page.waitForFunction(() => location.hash === "#/tests")
  check("a screen can be reached by typing its name", true)

  // ---- keys, and a verdict that is taken back ----
  await open(page, "review?kind=fact")
  const first = (await rpc("TeamService/ListWork", { kind: "fact", limit: 1, order: "active" })).items[0]
  check("only the current card has a main button", await page.locator(".page .btn.primary").count() === 1)
  await page.keyboard.press("j")
  check("j moves on", await page.locator(".next").nth(1).getAttribute("aria-current") === "true")
  await page.keyboard.press("k")
  await page.keyboard.press("?")
  await page.locator(".modal .keys-list").first().waitFor()
  check("? shows the keys of the screen", /Accept/.test(await page.locator(".modal").innerText()))
  await snap("keys")
  await page.keyboard.press("Escape")
  check("Escape closes the dialog", !await page.locator(".modal").count())
  const review = async () => (await rpc("KnowledgeService/GetFact", { id: first.id })).review
  await page.keyboard.press("x")
  const undo = page.locator(".toast button", { hasText: "Undo" })
  await undo.waitFor()
  check("x rejects the current card", await review() === "REJECTED")
  await snap("undo")
  await undo.click()
  await page.locator(".toast", { hasText: "Undone" }).waitFor()
  check("Undo takes it back as if nothing happened", await review() === "UNREVIEWED")

  // ---- questions ----
  await open(page, "parts")
  const ask = page.getByRole("button", { name: "Yes or no" })
  await ask.click()
  await page.locator(".modal").waitFor()
  check("the button says what happens", await page.locator("[data-yes]").innerText() === "Delete the rule")
  for (let i = 0; i < 5; i++) await page.keyboard.press("Tab")
  check("the focus stays in the dialog", await page.evaluate(() => !!document.activeElement.closest(".modal")))
  await snap("question")
  await page.keyboard.press("Escape")
  await page.locator(".toast", { hasText: "Cancelled" }).waitFor()
  check("and goes back to where it was", await ask.evaluate(b => b === document.activeElement))
  await page.getByRole("button", { name: "Type to confirm" }).click()
  check("nothing is deleted before the name is typed", await page.locator("[data-yes]").isDisabled())
  await page.keyboard.type("demo")
  await page.locator("[data-yes]").click()
  await page.locator(".toast", { hasText: "Answered: demo" }).waitFor()

  check("no errors in the browser", !errors.length, errors.join(" | "))
  await browser.close()
  console.log(failed ? `${failed} check(s) failed` : "all checks passed")
  process.exit(failed ? 1 : 0)
}

main().catch(e => {
  console.error(e)
  process.exit(1)
})
