// Browser test for picking how the ontology is found: the choice on the Overview, the run that uses it, where the method
// is named afterwards, and that only a steward can change it.
//
//   argus demo --team --set sign_in.open=true --addr 127.0.0.1:8771 &
//   node tests/ui/methods.js http://127.0.0.1:8771 [screenshot-dir]
//
// Needs Node 18+ and Playwright. The test changes the settings: run it against a fresh demo database.
const { chromium } = require("playwright")
const fs = require("fs")

const base = process.argv[2] || "http://127.0.0.1:8771"
const shots = process.argv[3]
let failed = 0
const check = (name, ok, detail = "") => {
  console.log(`${ok ? "ok  " : "FAIL"} ${name}${ok ? "" : " " + detail}`)
  if (!ok) failed++
}
const rpc = require("./lib/calls.js")(base)

async function main() {
  const people = (await rpc("TeamService/ListMembers")).items
  const named = role => (people.find(m => m.role === role) || {}).name
  const browser = await chromium.launch()
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: shots ? 2 : 1 })
  const errors = []
  page.on("pageerror", e => errors.push(e.message))
  page.on("console", m => m.type() === "error" && !/status of 4/.test(m.text()) && errors.push(m.text()))
  const box = page.locator('[data-testid="methods"]')
  const snap = async (name, el = page) => {
    if (shots) {
      fs.mkdirSync(shots, { recursive: true })
      await page.waitForTimeout(300)
      await el.screenshot({ path: `${shots}/${name}.png` })
    }
  }
  // the choice is folded away under "How the agents work"
  const unfold = async () => {
    await page.locator(".more summary", { hasText: "How the agents work" }).click()
    await box.waitFor()
  }
  const open = async who => {
    await page.goto(`${base}/#/overview`)
    await page.evaluate(n => localStorage.setItem("argus.reviewer", n), who)
    await page.reload()
    await unfold()
  }
  const last = text => page.waitForFunction(t => (document.querySelector('[data-testid="method-last"]') || {}).textContent?.includes(t), text, { timeout: 60000 })

  // ---- a curator sees the choice and cannot change it ----
  await open(named("Curator"))
  await box.getByText("People who manage the settings can change this.").waitFor()
  check("a curator cannot change the method", await box.locator('input[value="profile"]').isDisabled())

  // ---- a steward picks Profile, and the next run uses it ----
  await open(named("Steward"))
  check("Standard is picked at the start", await box.locator('input[value="evidence"]').isChecked())
  check("Profile is marked as experimental", /Profile\s*experimental/.test(await box.innerText()), await box.innerText())
  await last("Standard")
  await snap("01-standard")
  await box.getByText("Profile", { exact: true }).click()
  await page.waitForFunction(() => document.querySelector('[data-testid="methods"] input[value="profile"]').checked && !document.querySelector('[data-testid="methods"]').disabled)
  check("the choice is saved", (await rpc("WorkbenchService/GetOverview")).discovery.chosen === "profile")
  check("choosing alone runs nothing", (await rpc("WorkbenchService/GetOverview")).discovery.last.method === "Standard")
  await page.reload()
  await unfold()
  check("the choice is there after a reload", await box.locator('input[value="profile"]').isChecked())
  await page.getByRole("button", { name: "Look for new classes and properties" }).click()
  await last("Profile")
  check("the last run says Profile", true)
  await snap("02-profile")
  await snap("03-picker", box)

  // ---- where the method is named afterwards ----
  await page.goto(`${base}/#/history`)
  await page.locator(".versions button").first().waitFor()
  check("History names the method of a discovery", /Agents: discovery, (Standard|Profile)/.test(await page.locator(".versions").innerText()))
  await snap("04-history")
  await page.goto(`${base}/#/review?tab=schema`)
  await page.locator(".hist h2").first().waitFor()
  check("a schema change names its method", /with (Standard|Profile)/.test(await page.locator(".hist h2").first().innerText()))

  // ---- a phone, the keyboard, and back again ----
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto(`${base}/#/overview`)
  await unfold()
  const b = await box.boundingBox()
  check("the picker fits a phone", b.x >= 0 && b.x + b.width <= 390, JSON.stringify(b))
  await box.scrollIntoViewIfNeeded()
  await snap("05-phone")
  await box.locator('input[value="profile"]').focus()
  await page.keyboard.press("ArrowUp")
  await page.waitForFunction(() => document.querySelector('[data-testid="methods"] input[value="evidence"]').checked && !document.querySelector('[data-testid="methods"]').disabled)
  check("the arrow keys pick Standard again", (await rpc("WorkbenchService/GetOverview")).discovery.chosen === "evidence")
  check("no errors in the console", errors.length === 0, errors.join(" | "))
  await browser.close()
  console.log(failed ? `${failed} failed` : "all passed")
  process.exit(failed ? 1 : 0)
}

main().catch(e => {
  console.error(e)
  process.exit(1)
})
