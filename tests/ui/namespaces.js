// Browser test for cloning a namespace: the dialog under the namespace picker, one clone per moment, names that are
// suggested and names that are refused, progress, opening a clone, and that a clone and its source change apart.
//
//   ARGUS_DATABASE_URL=postgres://localhost/spaces argus demo --team --set sign_in.open=true --addr 127.0.0.1:8767 &
//   node tests/ui/namespaces.js http://127.0.0.1:8767 [screenshot-dir]
//
// Needs Node 18+ and Playwright. The test changes data: run it against a fresh demo database.
const { chromium } = require("playwright")
const { bar } = require("./lib/person.js")
const fs = require("fs")

const base = process.argv[2] || "http://127.0.0.1:8767"
const shots = process.argv[3]
let failed = 0
const check = (name, ok, detail = "") => {
  console.log(`${ok ? "ok  " : "FAIL"} ${name}${ok ? "" : " " + detail}`)
  if (!ok) failed++
}
const rpc = require("./lib/calls.js")(base, (ns = "default") => ({ cookie: `argus_ns=${ns}`, "argus-namespace": ns }))
const spaces = () => rpc("NamespacesService/List")
const local = d => new Date(d.getTime() - d.getTimezoneOffset() * 60000).toISOString().slice(0, 16)

async function main() {
  const browser = await chromium.launch()
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: shots ? 2 : 1 })
  const errors = []
  page.on("pageerror", e => errors.push(e.message))
  page.on("console", m => m.type() === "error" && !/status of 4/.test(m.text()) && errors.push(m.text()))
  const snap = async name => {
    if (shots) {
      fs.mkdirSync(shots, { recursive: true })
      await page.waitForTimeout(300)
      await page.screenshot({ path: `${shots}/${name}.png` })
    }
  }
  const id = v => page.locator(`[data-testid="${v}"]`)
  const ready = n => page.waitForFunction(k => document.querySelectorAll('[data-testid="clone-status"][data-state="ready"]').length === k, n, { timeout: 90000 })

  const people = (await rpc("TeamService/ListMembers")).items
  const me = (people.find(m => m.role === "Steward") || people[0] || {}).name
  if (me) await page.addInitScript(n => localStorage.setItem("argus.reviewer", n), me)
  const before = await rpc("WorkbenchService/GetOverview")
  await page.goto(`${base}/#/overview`)
  await bar.namespace(page)
  await id("namespace-clone").click()
  await id("clone-form").waitFor()
  check("the dialog offers a clone of now with a name ready", (await id("clone-name").inputValue()) === "default-copy" && await id("clone-at").count() === 0)
  const contrast = await page.evaluate(() => {
    const canvas = document.createElement("canvas").getContext("2d", { willReadFrequently: true })
    const linear = v => v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4
    const light = c => {
      canvas.fillStyle = c
      canvas.fillRect(0, 0, 1, 1)
      const [r, g, b] = [...canvas.getImageData(0, 0, 1, 1).data].map(v => linear(v / 255))
      return 0.2126 * r + 0.7152 * g + 0.0722 * b
    }
    const sheet = light(getComputedStyle(document.querySelector(".modal")).backgroundColor)
    return Math.min(...[...document.querySelectorAll(".modal h2, .modal p, .modal label, .modal input")].map(el => {
      const t = light(getComputedStyle(el).color)
      return (Math.max(t, sheet) + 0.05) / (Math.min(t, sheet) + 0.05)
    }))
  })
  check("the dialog's text can be read against its background", contrast >= 4.5, String(contrast))
  await snap("01-dialog")

  // ---- names and moments that are refused ----
  await id("clone-name").fill("default")
  await id("clone-start").click()
  await page.locator('[role="dialog"] [role="alert"], .modal [role="alert"]').first().waitFor()
  check("a namespace cannot be cloned over the default one", await id("clone-form").count() === 1)
  await id("clone-name").fill("Copy of today")

  // ---- two moments, two clones ----
  await id("clone-add").click()
  check("another moment is another clone", await id("clone-row").count() === 2 && /2 clones/.test(await id("clone-start").innerText()))
  const minuteNow = local(new Date())
  await id("clone-at").fill(minuteNow)
  const suggested = await id("clone-name").nth(1).inputValue()
  check("the suggested name carries the day", suggested === `default-${minuteNow.slice(0, 10)}`, suggested)
  await snap("02-two-moments")
  const first = (await rpc("HistoryService/GetAxes")).tx.min
  const wait = new Date(first).getTime() + 61000 - Date.now()
  if (new Date(minuteNow).getTime() < new Date(first).getTime()) {
    await page.waitForTimeout(Math.max(0, wait))
    await id("clone-at").fill(local(new Date()))
  }
  await id("clone-start").click()
  await id("clone-status").first().waitFor()
  await snap("03-copying")
  await ready(2)
  check("both clones become ready while the dialog is open", true)
  await snap("04-ready")
  const list = (await spaces()).namespaces
  const copy = list.find(n => n.name === "copy-of-today")
  check("a clone records where it came from", copy && copy.cloned_from === "default" && !!copy.as_of, JSON.stringify(copy))

  // ---- the clone holds the same, and changes apart ----
  await id("clone-open").first().click()
  await bar.namespace(page)
  await id("namespace-origin").waitFor()
  check("opening a clone switches to it and says what it is", (await id("namespace-select").inputValue()) === "copy-of-today" && /Cloned from default/.test(await id("namespace-origin").innerText()))
  await snap("05-inside-the-clone")
  const there = await rpc("WorkbenchService/GetOverview", {}, "copy-of-today")
  check("the clone has the facts of its source", there.facts === before.facts || JSON.stringify(there.facts) === JSON.stringify(before.facts), `${JSON.stringify(there).slice(0, 200)} / ${JSON.stringify(before).slice(0, 200)}`)

  // ---- a name that is not there, for whoever may make one and for a viewer ----
  for (const [who, name] of [["a steward", me], ["a viewer", "Lena Fischer"]]) {
    const context = await browser.newContext(), lost = await context.newPage(), picked = lost.locator("#ns-select")
    lost.on("pageerror", e => errors.push(e.message))
    await context.addInitScript(n => localStorage.setItem("argus.reviewer", n), name)
    await context.addCookies([{ name: "argus_ns", value: "ghost-123", url: base }])
    let loads = 0
    lost.on("load", () => loads++)
    await lost.goto(`${base}/#/facts`)
    const word = lost.locator(".toast", { hasText: "There is no namespace ghost-123 here. You are in default now." })
    await word.waitFor()
    await lost.locator(".page-title h1 a").first().waitFor()
    check(`${who} lands in the default namespace`, await picked.inputValue() === "default" && !(await picked.innerText()).includes("ghost"))
    await lost.waitForTimeout(1500)
    check("the page loads once more and no further", loads === 2, String(loads))
    await lost.reload()
    await lost.locator(".page-title h1 a").first().waitFor()
    check("it is said once", !await word.count())
    await context.close()
  }
  check("nobody made it by looking", !(await spaces()).namespaces.some(n => n.name === "ghost-123"))

  // ---- a phone-sized window, and the time bar ----
  await page.setViewportSize({ width: 1000, height: 700 })
  await page.reload()
  await bar.namespace(page)
  await id("namespace-clone").click()
  await id("clone-past").click()
  const box = await page.locator(".modal").first().boundingBox()
  check("the dialog fits a small window", box && box.x >= 0 && box.x + box.width <= 1000 && box.y >= 0 && box.y + box.height <= 700, JSON.stringify(box))
  await snap("06-small-window")
  check("no errors in the console", errors.length === 0, errors.join(" | "))
  await browser.close()
  console.log(failed ? `${failed} failed` : "all passed")
  process.exit(failed ? 1 : 0)
}

main().catch(e => {
  console.error(e)
  process.exit(1)
})
