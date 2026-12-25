// Browser test for the time views: entity timeline, two-axis chart, fact history, the time bar and the compare page.
//
//   ARGUS_DATABASE_URL=postgres://localhost/t argus demo --team --set sign_in.open=true --domain temporal --addr 127.0.0.1:8765 &
//   node tests/ui/temporal.js http://127.0.0.1:8765 [screenshot-dir]
//
// Needs Node 18+ and Playwright. It is not part of the pytest run. It only reads, so the database can be reused.
const { chromium } = require("playwright")
const fs = require("fs")

const base = process.argv[2] || "http://127.0.0.1:8765"
const shots = process.argv[3]
const get = async p => (await fetch(base + p)).json()
let failed = 0
const check = (name, ok, detail = "") => {
  console.log(`${ok ? "ok  " : "FAIL"} ${name}${ok ? "" : " " + detail}`)
  if (!ok) failed++
}

// Runs in the page: what the changelog says about versions made up here, which the demo data does not have.
async function told() {
  const { changes, about } = await import(new URL("changelog.js", document.querySelector("script[type=module][src]").src))
  const at = n => `2026-01-${String(n).padStart(2, "0")}T09:00:00.000000+00:00`
  const r = (id, n, value, more) => ({ id, vid: `${id}-${n}`, value, tx_from: at(n), tx_to: null, valid_from: null, valid_to: null, state: "committed", assertion_status: "asserted",
    author_kind: "agent", author: "population", reason: null, confidence: 0.8, locked: false, object_id: null, property: "plan", here: true, ...more })
  const ann = { author_kind: "human", author: "Ann" }
  const plane = { cardinality: "one", rects: [
    r("a", 1, "Starter", { valid_from: "2026-01-01" }), r("a", 2, "Starter", { valid_from: "2026-01-01", confidence: 0.9 }), r("a", 3, "Starter", { valid_from: "2026-01-01", valid_to: "2026-01-03", state: "superseded" }),
    r("b", 3, "Scale", { valid_from: "2026-01-03" }), r("b", 4, "Scale", { valid_from: "2026-01-03", state: "rejected", ...ann }), r("c", 4, "Summit", { valid_from: "2026-01-03", ...ann }),
    r("c", 5, "Summit", { valid_from: "2026-01-02", ...ann }), r("d", 6, "Apex", { state: "pending" }), r("d", 7, "Apex", { state: "retracted" })],
    sources: [{ id: "q1", fact_id: "a", tx_from: at(1), quote: "one" }, { id: "q2", fact_id: "a", tx_from: at(2), quote: "two" }] }
  const list = changes(plane), got = list.map(e => e.kind).join(), mine = about(list, plane, "c").map(e => e.kind).join()
  const want = "withdrawn,held,dates,corrected,replaced,confirmed,first"
  return [got === want && mine === "dates,corrected,replaced", `${got} | ${mine}`]
}

async function main() {
  const browser = await chromium.launch()
  const page = await browser.newPage({ viewport: { width: 1440, height: 1000 }, deviceScaleFactor: shots ? 2 : 1 })
  const errors = [], bad = []
  page.on("pageerror", e => errors.push(e.message))
  page.on("console", m => m.type() === "error" && errors.push(m.text()))
  page.on("response", r => r.status() >= 500 && bad.push(`${r.status()} ${r.url()}`))
  const snap = async (name, sel) => {
    if (!shots) return
    fs.mkdirSync(shots, { recursive: true })
    await page.waitForTimeout(250)
    await (sel ? await page.$(sel) : page).screenshot({ path: `${shots}/${name}.png` })
  }

  // the account with the busiest timeline
  const ents = (await get("/ui/entities?class_id=Account&limit=50")).items
  let best = null, bestN = 0
  for (const e of ents) {
    const t = await get(`/temporal/timeline/${e.id}`)
    const n = t.lanes.reduce((a, l) => a + l.bars.length, 0)
    if (n > bestN) {
      bestN = n
      best = e
    }
  }
  check("an account has a timeline with several periods", bestN >= 4, `best=${bestN}`)

  await page.goto(`${base}/#/entities/${best.id}`)
  await page.waitForSelector(".tl .bar")
  await page.waitForTimeout(600)
  const bars = await page.$$eval(".tl .bar", els => els.length)
  check("entity page draws one bar per period", bars === bestN, `${bars} vs ${bestN}`)
  await snap("temporal-entity")
  await snap("temporal-timeline", ".timeline")

  await page.click(".tl .more")
  await page.waitForSelector(".plane rect")
  await page.waitForTimeout(300)
  check("two-axis chart draws rectangles", (await page.$$eval(".plane rect", e => e.length)) >= 2)
  await page.hover(".plane rect >> nth=1")
  await snap("temporal-plane", ".modal")
  await page.keyboard.press("Escape")

  await page.click(".tl .bar.past")
  await page.waitForSelector(".fhist ol li")
  await page.waitForTimeout(300)
  check("fact history lists versions", (await page.$$eval(".fhist ol li", e => e.length)) >= 1)
  await snap("temporal-fact-history", ".modal")
  await page.keyboard.press("Escape")

  // the changelog of a value that changed several times, from the list of facts and on its own page
  const facts = (await get("/ui/facts?limit=200")).items.filter(f => f.property.cardinality === "one")
  let changed = null, most = 0
  for (const f of facts) {
    const n = new Set((await get(`/temporal/plane/${f.subject.id}/${f.property.id}`)).rects.map(r => r.id)).size
    if (n > most) {
      most = n
      changed = f
    }
  }
  check("a property had several values", most >= 3, `most=${most}`)
  await page.goto(`${base}/#/item/fact/${changed.id}`)
  await page.waitForSelector(".clog li")
  const kinds = () => page.$$eval(".clog li", els => els.map(e => e.dataset.kind))
  const every = await kinds()
  check("changelog goes back to the first value", every.at(-1) === "first" && every.filter(k => k === "replaced").length >= 2, every.join())
  check("changelog shows old and new", (await page.$$eval(".clog li[data-kind=replaced] .what", els => els.every(e => e.querySelector("s") && e.querySelector("b")))))
  check("changelog quotes its sources", (await page.$$(".clog .quote")).length >= 2)
  await snap("temporal-changelog")
  await page.click(".clog .seg button")
  check("changelog of one value is shorter", (await kinds()).length < every.length)
  await page.goto(`${base}/#/facts`)
  await page.click("table.list button:text('Changelog')")
  await page.waitForSelector(".modal .clog li")
  await page.keyboard.press("j")
  check("changelog opens over the list of facts", (await page.$$(".modal .clog li")).length >= 1)
  await page.keyboard.press("Escape")
  check("changelog closes", !(await page.$(".modal")))
  check("changes are named for what they are", ...await page.evaluate(told))
  await page.goto(`${base}/#/entities/${best.id}`)
  await page.waitForSelector(".scrub input")

  // scrub what we knew
  const n = await page.$eval(".scrub input", el => +el.max)
  await page.$eval(".scrub input", (el, v) => {
    el.value = v
    el.dispatchEvent(new Event("input", { bubbles: true }))
  }, Math.floor(n / 3))
  await page.waitForTimeout(700)
  const fewer = await page.$$eval(".tl .bar", els => els.length)
  check("earlier knowledge shows no more periods than today", fewer <= bars, `${fewer} vs ${bars}`)
  await snap("temporal-earlier-knowledge", ".timeline")
  await page.$eval(".scrub input", el => {
    el.value = el.max
    el.dispatchEvent(new Event("input", { bubbles: true }))
  })

  // the time bar puts the whole workbench at another day
  await page.click(".timebar .btn")
  await page.waitForSelector(".timepop")
  await page.fill(".timepop input[type=date]", "2026-04-15")
  await page.waitForTimeout(900)
  check("banner says editing is off", /Editing is off/.test(await page.textContent(".timebanner")))
  await snap("temporal-timebar")
  await page.click("h1")
  const then = await get(`/temporal/snapshot/assertions?valid_at=2026-04-15&limit=1`), now = await get(`/temporal/snapshot/assertions?limit=1`)
  check("snapshot on an earlier day differs from today", then.total !== now.total, `${then.total} vs ${now.total}`)
  const w = await fetch(`${base}/ui/entities?valid_at=2026-04-15`, { method: "POST", headers: { "content-type": "application/json" }, body: "{}" })
  check("writes are refused at another time", w.status === 409, String(w.status))
  await page.goto(`${base}/#/graph?focus=${best.id}`)
  await page.waitForTimeout(1800)
  check("graph keeps the banner", !!(await page.$(".timebanner")))
  await snap("temporal-graph")
  await page.goto(`${base}/#/facts`)
  await page.waitForTimeout(1000)
  await snap("temporal-facts")
  await page.click(".timebanner .btn")
  await page.waitForTimeout(500)
  check("back to now removes the banner", !(await page.$(".timebanner")))

  await page.goto(`${base}/#/time?from_valid=2026-03-01&to_valid=2026-07-01`)
  await page.waitForSelector(".diff3")
  await page.waitForTimeout(600)
  check("compare page shows three columns", (await page.$$eval(".diff3 > *", e => e.length)) === 3)
  await snap("temporal-compare")

  check("no console errors", !errors.length, errors.join(" | "))
  check("no server errors", !bad.length, bad.join(" | "))
  await browser.close()
  process.exit(failed ? 1 : 0)
}

main().catch(e => {
  console.error("FAILED", e.message)
  process.exit(1)
})
