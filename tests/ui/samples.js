// Browser test for the samples: the offer on an empty Overview, loading one into a namespace of its own, every stop of
// the guided tour, the offer under the namespace picker, and deleting the sample again.
//
//   ARGUS_DATABASE_URL=postgres://localhost/samples argus demo --team --set sign_in.open=true --addr 127.0.0.1:8767 &
//   node tests/ui/samples.js http://127.0.0.1:8767 [screenshot-dir]
//
// Needs Node 18+ and Playwright. The test changes data: run it against a fresh demo database.
const { chromium } = require("playwright")
const fs = require("fs")

const base = process.argv[2] || "http://127.0.0.1:8767"
const shots = process.argv[3]
let failed = 0
const check = (name, ok, detail = "") => {
  console.log(`${ok ? "ok  " : "FAIL"} ${name}${ok ? "" : " " + detail}`)
  if (!ok) failed++
}
const get = async (p, ns = "default") => (await fetch(base + p, { headers: { cookie: `argus_ns=${ns}` } })).json()

async function main() {
  const browser = await chromium.launch()
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: shots ? 2 : 1 })
  await context.addCookies([{ name: "argus_ns", value: "fresh", url: base }])
  const page = await context.newPage()
  const errors = []
  page.on("pageerror", e => errors.push(e.message))
  page.on("console", m => m.type() === "error" && !/status of 4/.test(m.text()) && errors.push(m.text()))
  const snap = async (name, full) => {
    if (shots) {
      fs.mkdirSync(shots, { recursive: true })
      await page.waitForTimeout(350)
      await page.screenshot({ path: `${shots}/${name}.png`, fullPage: !!full })
    }
  }
  const id = v => page.locator(`[data-testid="${v}"]`)
  const text = async v => (await id(v).innerText()).replace(/\s+/g, " ")
  const here = async () => decodeURIComponent((await context.cookies()).find(c => c.name === "argus_ns").value)

  // ---- an empty workspace offers a sample ----
  const before = await get("/ui/summary")
  await page.goto(`${base}/#/overview`)
  await id("sample-card").waitFor()
  check("an empty workspace offers a sample", /SaaS customer calls/.test(await text("sample-card")))
  check("a workspace that is no sample has no tour", await id("tour").count() === 0)
  await snap("01-offer")
  await id("sample-load").click()
  await page.waitForTimeout(150)
  await snap("02-loading")
  await id("tour").waitFor({ timeout: 60000 })
  const ns = await here()
  check("it opens by itself, in a namespace of its own", /^saas-calls-/.test(ns), ns)
  await page.locator(".statement a").first().waitFor()
  check("it is full of facts", /\d{3} facts? about/.test(await page.locator(".statement").innerText()))
  await snap("03-overview")

  // ---- the invented people of the sample are names on what they did, and on no list ----
  const me = await get("/ui/team/me", ns)
  check("the sample's people are known as invented", me.samples.includes("Dana Whitlock"), JSON.stringify(me.samples))
  check("nobody invented can be picked", !me.members.some(m => me.samples.includes(m.name)))
  await page.goto(`${base}/#/people`)
  await page.locator("main.page table.list").first().waitFor()
  check("they are not listed under People", !/Dana Whitlock/.test(await page.locator("main.page").innerText()))
  await page.goto(`${base}/#/history`)
  await page.getByText("Activity log", { exact: true }).click()
  await page.locator("main.page .log .who").first().waitFor()
  check("what they did is marked as sample", /Dana Whitlock \(sample\)|Owen Achterberg \(sample\)|Mira Solberg \(sample\)/.test(await page.locator("main.page").innerText()), (await page.locator("main.page").innerText()).slice(0, 500))
  await snap("03-history")
  await page.goto(`${base}/#/overview`)

  // ---- the tour ----
  const said = [/Enterprise/, /Growth/, /499,000/, /310/, /Meridian Logistics/]
  for (let i = 0; i < said.length; i++) {
    await id("tour-do").click()
    await page.waitForFunction(re => new RegExp(re).test(document.querySelector("main.page").innerText), said[i].source, { timeout: 15000 }).catch(() => {})
    const seen = await page.locator("main.page").innerText()
    check(`question ${i + 1} is answered`, said[i].test(seen), seen.slice(-300))
    if (i === 0 || i === 2 || i === 4) await snap(`04-question-${i + 1}`)
    const box = await id("tour").boundingBox()
    check(`the tour stays in view at question ${i + 1}`, box && box.y >= 0 && box.y < 100, JSON.stringify(box))
    await id("tour-next").click()
  }
  await id("tour-do").click()
  await page.waitForFunction(() => /Brightwater Energy/.test(document.querySelector("main.page").innerText), null, { timeout: 15000 })
  await snap("05-disagreement")
  const both = await page.locator("main.page").innerText()
  check("the disagreement shows both dates", new Set(both.match(/20\d\d-\d\d-\d\d|\d+ \w+ 20\d\d/g)).size > 1, both.slice(0, 600))
  await id("tour-next").click()
  await id("tour-do").click()
  await page.waitForURL(/#\/timeline/)
  await page.waitForTimeout(800)
  await snap("06-timeline")
  await id("tour-next").click()
  await id("tour-do").click()
  await page.waitForFunction(() => /Saffron Hotels/.test(document.querySelector("main.page").innerText), null, { timeout: 15000 })
  await snap("07-alerts")
  await id("tour-next").click()
  const facts = (await get("/ui/summary", ns)).counts.assertions.committed
  await id("tour-do").click()
  for (let i = 0; i < 40 && (await get("/ui/summary", ns)).counts.assertions.committed <= facts; i++) await page.waitForTimeout(500)
  check("the added call is read", (await get("/ui/summary", ns)).counts.assertions.committed > facts)
  await snap("08-new-call")
  check("every stop is marked as done", await page.locator(".tour-stops button.done").count() === 9)
  await page.reload()
  await id("tour").waitFor()
  check("the tour is remembered", await page.locator(".tour-stops button.done").count() === 9)
  await id("tour-toggle").click()
  check("the tour can be hidden", await id("tour-stop").count() === 0)
  await page.setViewportSize({ width: 390, height: 844 })
  await id("tour-toggle").click()
  await page.goto(`${base}/#/overview`)
  const wide = await page.evaluate(() => document.querySelector(".tour").scrollWidth - document.querySelector(".tour").clientWidth)
  check("the tour fits a phone", wide <= 0, String(wide))
  await snap("09-phone")
  await page.setViewportSize({ width: 1440, height: 900 })

  // ---- the picker offers it too, and opens the one that is there ----
  await id("namespace-select").selectOption("default")
  await page.waitForFunction(() => /default/.test(document.cookie) && !document.querySelector('[data-testid="tour"]'))
  await id("samples-open").click()
  await page.locator('.modal [data-testid="sample-card"]').waitFor()
  check("the picker offers the sample that is loaded", /Open the sample/.test(await page.locator(".modal").innerText()))
  await snap("10-dialog")
  await page.locator('.modal [data-testid="sample-load"]').click()
  await id("tour").waitFor()
  check("it is not loaded twice", await here() === ns)

  // ---- deleting ----
  await id("sample-delete").click()
  await id("sample-delete-yes").waitFor()
  await snap("11-delete")
  await id("sample-delete-yes").click()
  await page.waitForFunction(() => /argus_ns=default/.test(document.cookie) && !document.querySelector('[data-testid="tour"]') && document.querySelector(".statement"))
  const left = await get("/ui/namespaces")
  check("the sample is gone from the list", !left.namespaces.some(n => n.name === ns))
  check("nothing of it is left", (await get("/ui/summary", ns)).counts.documents === 0)
  const after = await get("/ui/summary")
  check("the other data is untouched", JSON.stringify(after.counts) === JSON.stringify(before.counts))

  check("no errors on the page", !errors.length, errors.join(" | "))
  await browser.close()
  console.log(failed ? `${failed} failed` : "all passed")
  process.exit(failed ? 1 : 0)
}

main().catch(e => {
  console.error(e)
  process.exit(1)
})
