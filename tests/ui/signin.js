// Browser test for signing in with a provider: a plug-in in another process, the first owner, an invite, a team that
// follows a group of the provider, and signing out. tools/ui-suites.sh starts the plug-in (tests/ui/plugins/identity.js).
//
//   node tests/ui/plugins/identity.js 9100 &
//   ARGUS_DATABASE_URL=memory:// argus demo --addr 127.0.0.1:8766 \
//     --set 'sign_in.plugins=[http://127.0.0.1:9100]' --set 'sign_in.owners=[ann@example.org]' &
//   node tests/ui/signin.js http://127.0.0.1:8766 [screenshot-dir]
//
// Needs Node 18+ and Playwright.
const { chromium } = require("playwright")
const { address } = require("./lib/calls.js")
const fs = require("fs")

const base = process.argv[2] || "http://127.0.0.1:8766"
const shots = process.argv[3]
let failed = 0
const check = (name, ok, detail = "") => {
  console.log(`${ok ? "ok  " : "FAIL"} ${name}${ok ? "" : " " + detail}`)
  if (!ok) failed++
}

// One person with a browser of their own.
async function person(browser) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: shots ? 2 : 1 })
  const page = await context.newPage()
  page.errors = []
  page.on("pageerror", e => page.errors.push(e.message))
  page.signIn = async name => {
    await page.click("text=Sign in with Campus")
    await page.fill("input[name=name]", name)
    await page.click("button")
    await page.waitForURL(u => u.href.startsWith(base))
    await page.waitForTimeout(1200)
  }
  page.snap = async name => {
    if (!shots) return
    fs.mkdirSync(shots, { recursive: true })
    await page.screenshot({ path: `${shots}/${name}.png` })
  }
  return page
}

async function main() {
  const browser = await chromium.launch()

  // ---- the first owner ----
  const ann = await person(browser)
  await ann.goto(`${base}/#/people/invites`)
  await ann.waitForSelector("[data-testid=sign-in] a")
  await ann.snap("01-sign-in")
  await ann.signIn("Ann")
  check("Ann goes straight in", !(await ann.locator("[data-testid=welcome]").count()))
  await ann.goto(`${base}/#/people/teams`)
  await ann.waitForSelector("text=New team")
  check("Ann owns the workspace", (await ann.textContent(".rail .ident")).includes("Owner"))
  await ann.click("text=New team")
  await ann.fill(".modal input.field", "Staff")
  await ann.fill(".modal input[placeholder='provider:group']", "campus:staff")
  await ann.click(".modal .btn.primary")
  await ann.click("[data-testid=teams] button:has-text('Give a role')")
  await ann.selectOption(".modal select[aria-label=Role]", { label: "Reviewer" })
  await ann.click(".modal .btn.primary")
  await ann.goto(`${base}/#/people/invites`)
  await ann.click(".page-head >> text=Invite")
  await ann.fill(".modal input[type=email]", "bob@example.org")
  await ann.selectOption(".modal select[aria-label=Role]", { label: "Member" })
  await ann.click(".modal .btn.primary")
  await ann.waitForSelector("[data-testid=invites]")
  await ann.snap("02-invites")

  // ---- somebody she invited ----
  const bob = await person(browser)
  await bob.goto(`${base}/#/overview`)
  await bob.signIn("Bob")
  await bob.waitForSelector("[data-testid=welcome]")
  await bob.snap("03-welcome")
  await bob.click("text=Accept")
  await bob.waitForSelector(".rail .ident")
  check("Bob's group makes him a reviewer", (await bob.textContent(".rail .ident")).includes("Reviewer"), await bob.textContent(".rail .ident"))
  await bob.snap("04-in")
  await bob.click(".rail .ident >> text=Sign out")
  await bob.waitForSelector("[data-testid=sign-in]")
  check("Bob is out", (await bob.evaluate(at => fetch(at, { method: "POST", headers: { "content-type": "application/json" }, body: "{}" }).then(r => r.status), address("OntologyService/GetGraph"))) === 401)
  check("no errors in the pages", !ann.errors.length && !bob.errors.length, [...ann.errors, ...bob.errors].join("; "))
  await browser.close()
  console.log(failed ? `${failed} failed` : "all passed")
  process.exit(failed ? 1 : 0)
}

main().catch(e => {
  console.error(e)
  process.exit(1)
})
