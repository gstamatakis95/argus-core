// Opens the built site in Chromium and uses it as a visitor does: the interactive parts, the search, a phone, and the
// live demo with a question and a file. `node scripts/browser.mjs preview` takes the picture for link previews instead.
// Playwright comes from NODE_PATH, as for tests/ui.
import fs from "node:fs"
import http from "node:http"
import path from "node:path"
import { createRequire } from "node:module"
import { BASE, SITE } from "./paths.mjs"

const { chromium } = createRequire(import.meta.url)("playwright")
const DIST = path.join(SITE, "dist")
const TYPES = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".json": "application/json", ".wasm": "application/wasm" }

const server = http.createServer((req, res) => {
  const wanted = decodeURIComponent(new URL(req.url, "http://site").pathname)
  let file = path.join(DIST, wanted.slice(BASE.length))
  if (wanted.endsWith("/")) file = path.join(file, "index.html")
  if (!wanted.startsWith(BASE) || !file.startsWith(DIST) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) {
    res.writeHead(404).end()
    return
  }
  res.writeHead(200, { "content-type": TYPES[path.extname(file)] || "application/octet-stream" })
  fs.createReadStream(file).pipe(res)
})
await new Promise(ready => server.listen(0, "127.0.0.1", ready))
const home = `http://127.0.0.1:${server.address().port}${BASE}`
const browser = await chromium.launch()
const problems = []

// A page that reports every error it meets.
async function visit(address, options = {}) {
  const context = await browser.newContext({ viewport: { width: 1360, height: 900 }, colorScheme: "light", ...options })
  const page = await context.newPage()
  page.on("pageerror", e => problems.push(`${address}: ${e.message}`))
  page.on("response", r => { if (r.status() >= 400) problems.push(`${address}: ${r.status()} ${r.url()}`) })
  await page.goto(home + address)
  return page
}

function expect(what, ok) {
  console.log(`${ok ? "ok  " : "FAIL"} ${what}`)
  if (!ok) problems.push(what)
}

// Waits for a text to show, and says whether it did.
const shows = (scope, text, timeout = 8000) => scope.getByText(text).first().waitFor({ timeout }).then(() => true, () => false)

async function landing() {
  const page = await visit("")
  await page.locator("argus-year[data-ready]").waitFor()
  const year = page.locator(".year")
  await year.locator(".stop").first().click()
  expect("the year starts with the plan of January", await shows(year.locator(".kept"), "Growth"))
  await year.locator(".stop").last().click()
  await year.locator(".fact", { hasText: "Enterprise" }).click()
  expect("a fact opens the sentence it came from", await shows(year.locator(".heard .mark[aria-pressed=true]"), "is on Enterprise since"))
  await page.locator(".ask .questions button").nth(2).click()
  expect("an answer about an earlier belief also says what is true today", await shows(page.locator(".ask .compare"), "$449,000"))
  await page.locator(".dispute .small-button").first().click()
  expect("a decision is kept", await shows(page.locator(".dispute .verdict"), "no agent can change it"))
}

async function guides() {
  const page = await visit("docs/configuration/")
  await page.locator(".find-setting input").fill("budget")
  expect("settings can be searched", (await page.locator("tbody tr:visible").count()) < 10)
  await page.locator("figure .open").first().click()
  expect("a diagram opens large", await page.locator("dialog.zoom img").isVisible())
  await page.keyboard.press("Escape")
  await page.keyboard.press("Control+k")
  await page.locator("dialog input").fill("reranker")
  expect("the search finds a guide", await shows(page.locator("dialog"), "Ask and search"))
  await page.goto(`${home}docs/time/`)
  const clocks = page.locator(".clocks")
  await clocks.locator("input").last().press("End")
  expect("the two clocks give the plan as known today", await shows(clocks.locator(".result"), "Enterprise"))
}

async function phone() {
  for (const address of ["", "docs/", "docs/time/", "docs/configuration/"]) {
    const page = await visit(address, { viewport: { width: 390, height: 844 }, colorScheme: "dark" })
    await page.waitForLoadState("networkidle")
    expect(`/${address} fits a phone`, await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth))
    await page.context().close()
  }
}

async function live() {
  const page = await visit("live/?open=ask")
  await page.locator("iframe:not([hidden])").waitFor({ timeout: 90000 })
  const app = page.frameLocator("iframe")
  await app.getByRole("button", { name: "Ask it" }).click()
  expect("the live demo answers a question", await shows(app, "That holds since", 20000))
  await app.getByRole("link", { name: "Sources" }).click()
  for (const file of ["q4-renewals.md", "northwind-account-review.pdf", "copperfield-onboarding.docx"]) {
    await app.getByTestId("file-input").first().setInputFiles(path.join(SITE, "../data/samples/drop", file))
    const row = app.locator(".tray .up[data-state=ok]", { hasText: file })
    expect(`the live demo reads ${file}`, await row.first().waitFor({ timeout: 40000 }).then(() => true, () => false))
  }
}

async function preview() {
  const page = await visit("", { viewport: { width: 1200, height: 630 } })
  await page.locator("argus-year[data-ready]").waitFor()
  await page.evaluate(() => document.fonts.ready)
  await page.screenshot({ path: path.join(SITE, "public/preview.png") })
}

const parts = process.argv[2] === "preview" ? [preview] : [landing, guides, phone, live]
await Promise.all(parts.map(p => p().catch(e => problems.push(`${p.name}: ${e.message}`))))
await browser.close()
server.close()
if (problems.length) {
  console.error([...new Set(problems)].join("\n"))
  process.exit(1)
}
