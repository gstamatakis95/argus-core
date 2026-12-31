// Browser test for signing in with a username and password: the first page, a wrong password, the account every new
// installation starts with, a colleague with a password, changing one, and what is said where others can reach Argus.
//
//   ARGUS_DATABASE_URL=memory:// argus demo --addr 127.0.0.1:8766 &
//   node tests/ui/password.js http://127.0.0.1:8766 [screenshot-dir]
//
// Needs Node 18+ and Playwright.
const { chromium } = require("playwright")
const { address } = require("./lib/calls.js")
const fs = require("fs")

const base = process.argv[2] || "http://127.0.0.1:8766"
const shots = process.argv[3]
// The same Argus under a name that is not this machine's.
const away = base.replace(/\/\/[^:/]+/, "//argus.internal")
// A name that anybody can own, and lead to this machine.
const foreign = base.replace(/\/\/[^:/]+/, "//argus.test")
let failed = 0
const check = (name, ok, detail = "") => {
  console.log(`${ok ? "ok  " : "FAIL"} ${name}${ok ? "" : " " + detail}`)
  if (!ok) failed++
}

// One person with a browser of their own.
async function person(browser, at) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: shots ? 2 : 1 })
  const page = await context.newPage()
  page.errors = []
  page.on("pageerror", e => page.errors.push(e.message))
  page.signIn = async (username, password) => {
    await page.fill("input[name=username]", username)
    await page.fill("input[name=password]", password)
    await page.click("[data-testid=sign-in] button")
  }
  page.snap = async name => {
    if (!shots) return
    fs.mkdirSync(shots, { recursive: true })
    await page.screenshot({ path: `${shots}/${name}.png` })
  }
  await page.goto(`${at}/#/people`)
  await page.waitForSelector("[data-testid=sign-in]")
  return page
}

// Asks until the answer is yes, or gives up after some seconds.
async function soon(name, ask) {
  let last = false
  for (const until = Date.now() + 8000; !last && Date.now() < until;) {
    last = await ask()
    if (!last) await new Promise(done => setTimeout(done, 80))
  }
  check(name, last)
}

// ---- what is their own opens for somebody who signed in, in the first workspace and in the next ----
async function ownThings(admin) {
  const refused = [], authors = []
  admin.on("response", r => r.status() >= 400 && refused.push(`${r.status()} ${r.url()}`))
  // GetMe is what tells the page who it is
  admin.on("request", r => r.headers()["x-argus-actor"] && !r.url().endsWith("GetMe") && authors.push(r.url()))
  const visit = async where => {
    for (const [view, title] of [["alerts", "Alerts"], ["inbox", "Inbox"]]) {
      await admin.goto(`${base}/#/${view}`)
      await soon(`${title} opens in ${where}`, () => admin.locator(".page h1", { hasText: title }).count())
      await admin.waitForLoadState("networkidle")
      check(`${title} loads in ${where}`, !await admin.locator(".page .empty.bad").count() && !/Could not/.test(await admin.textContent(".page")))
    }
    check(`the bell counts in ${where}`, await admin.locator(".bell").count() === 1)
  }
  await visit("the first workspace")
  await admin.goto(`${base}/#/people/workspaces`)
  await admin.click(".page >> text=New workspace")
  await admin.fill(".modal input", "Second office")
  await admin.click(".modal .btn.primary")
  await admin.click("[data-testid=workspaces] tr:has-text('Second office') >> text=Open")
  await soon("the rail says which workspace it is", async () => /Second office/.test(await admin.textContent(".rail .workspace").catch(() => "")))
  check("they have their own name there", /admin/i.test(await admin.textContent(".rail .ident")), await admin.textContent(".rail .ident"))
  await visit("the second workspace")
  check("nothing was refused", !refused.length, refused.join(", "))
  check("no request said another name", !authors.length, authors.join(", "))
}

// ---- two tabs in two workspaces ----
async function twoTabs(admin) {
  const tab = await admin.context().newPage()
  const named = p => p.locator(".rail .workspace").textContent()
  await tab.goto(`${base}/#/people/workspaces`)
  await soon("a new tab opens the workspace chosen last", async () => /Second office/.test(await named(tab)))
  await tab.click("[data-testid=workspaces] tr:not(:has-text('Second office')) >> text=Open")
  await soon("a tab can go to the other", async () => !/Second office/.test(await named(tab).catch(() => "Second office")))
  await admin.reload()
  await admin.waitForSelector(".rail .workspace")
  check("the first tab stays in its workspace when it loads again", /Second office/.test(await named(admin)), await named(admin))
  await tab.close()
  await admin.goto(`${base}/#/people/workspaces`)
  await admin.click("[data-testid=workspaces] tr:not(:has-text('Second office')) >> text=Open")
  await soon("and can go back", async () => !/Second office/.test(await named(admin).catch(() => "Second office")))
}

// ---- a session that ends while something is being written ----
async function sessionEnds(admin) {
  await admin.goto(`${base}/#/ontology`)
  await admin.click(".page >> text=Add class")
  await admin.fill(".modal label:has-text('Name') input", "Delivery slot")
  await admin.fill(".modal textarea", "A long text that somebody typed.")
  await admin.context().clearCookies()
  await admin.click(".modal .btn.primary")
  await admin.waitForSelector("[data-testid=sign-in]")
  check("the screens are away while nobody is in", !await admin.locator(".rail").isVisible())
  await admin.signIn("admin", "admin")
  await admin.waitForSelector(".rail .ident", { state: "visible" })
  check("what they wrote is still there", await admin.inputValue(".modal textarea").catch(() => "") === "A long text that somebody typed.")
  await admin.click(".modal .btn.primary")
  await soon("and it can be saved now", () => admin.locator(".insp-title", { hasText: "Delivery slot" }).count())
}

// ---- an old browser in front of a new Argus ----
async function oldBrowser(browser) {
  const page = await person(browser, base)
  await page.context().addCookies([{ name: "argus_ns", value: "ghost-123", url: base }])
  await page.reload()
  await page.signIn("admin", "admin")
  await page.waitForSelector(".toast:has-text('There is no namespace ghost-123 here. You are in default now.')")
  check("a browser that remembers a namespace from elsewhere lands in the default one", await page.inputValue("#ns-select") === "default")
  await page.snap("03-not-here")
  await page.context().close()
}

async function main() {
  const browser = await chromium.launch({ args: ["--host-resolver-rules=MAP argus.internal 127.0.0.1, MAP argus.test 127.0.0.1"] })

  // ---- the first page ----
  const admin = await person(browser, base)
  const page = await admin.textContent("[data-testid=sign-in]")
  check("the first page asks for a username and a password", await admin.locator("[data-testid=sign-in] input").count() === 2)
  check("it says nothing of tokens or providers", !/token|provider|sign in with/i.test(page), page)
  check("it says how a new Argus opens", /username admin and the password admin/.test(page), page)
  await admin.snap("01-sign-in")
  await admin.signIn("admin", "wrong")
  await admin.waitForSelector("[data-testid=sign-in] [role=alert]")
  check("a wrong password is refused", /wrong/.test(await admin.textContent("[role=alert]")))
  await admin.snap("02-wrong")
  await admin.signIn("admin", "admin")
  await admin.waitForSelector(".rail .ident")
  check("admin owns the workspace", (await admin.textContent(".rail .ident")).includes("Owner"), await admin.textContent(".rail .ident"))
  check("nobody is warned on their own machine", !await admin.locator("[data-testid=standard-password]").count())
  await oldBrowser(browser)
  await ownThings(admin)
  await twoTabs(admin)
  await sessionEnds(admin)
  await admin.goto(`${base}/#/people`)

  // ---- a colleague ----
  await admin.click(".page-head >> text=Add person")
  await admin.fill(".modal label:has-text('Name') >> nth=0 >> input", "Ann Lee")
  check("a username is proposed", await admin.inputValue(".modal label:has-text('Username') input") === "ann")
  await admin.fill(".modal label:has-text('Username') input", "ann")
  await admin.fill(".modal input[type=password]", "first")
  await admin.snap("03-add-person")
  await admin.click(".modal .btn.primary")
  await admin.waitForSelector("[data-testid=people] >> text=Ann Lee")
  check("no token is shown", !await admin.locator(".modal").count())
  await admin.snap("04-people")

  const ann = await person(browser, base)
  await ann.signIn("ann", "first")
  await ann.waitForSelector(".rail .ident")
  check("Ann is in", (await ann.textContent(".rail .ident")).includes("Ann Lee"))
  await ann.click(".rail .ident >> text=Password")
  for (const leave of [() => ann.keyboard.press("Escape"), () => ann.click(".modal >> text=Cancel")]) {
    await ann.waitForTimeout(100)
    await leave()
    await ann.waitForSelector(".modal", { state: "detached" })
    await ann.click(".rail .ident >> text=Password")
  }
  await ann.fill(".modal input[name=old]", "first")
  await ann.fill(".modal input[name=password]", "second")
  await ann.snap("05-change")
  await ann.click(".modal .btn.primary")
  await ann.waitForSelector(".modal", { state: "detached" })
  await ann.click(".rail .ident >> text=Sign out")
  await ann.waitForSelector("[data-testid=sign-in]")
  await ann.signIn("ann", "first")
  await ann.waitForSelector("[role=alert]")
  await ann.signIn("ann", "second")
  await ann.waitForSelector(".rail .ident")

  // ---- she forgot it ----
  await admin.click("button[aria-label='More about Ann Lee']")
  await admin.click("[role=menuitem] >> text=Set a password")
  await admin.fill(".modal input[name=password]", "third")
  await admin.click(".modal .btn.primary")
  await admin.waitForSelector(".modal", { state: "detached" })
  check("a new password signs her out", await ann.evaluate(at => fetch(at, { method: "POST", headers: { "content-type": "application/json" }, body: "{}" }).then(r => r.status), address("OntologyService/GetGraph")) === 401)

  // ---- a name that another site may own ----
  const other = await person(browser, foreign)
  await other.signIn("admin", "admin")
  check("the first password is refused there, and says why", /works only at localhost/.test(await other.textContent("[role=alert]")), await other.textContent("[role=alert]"))

  // ---- where others can reach it ----
  const far = await person(browser, away)
  await far.signIn("admin", "admin")
  await far.waitForSelector("[data-testid=standard-password]")
  await far.snap("06-banner")
  await far.click("[data-testid=standard-password] button")
  await far.fill(".modal input[name=old]", "admin")
  await far.fill(".modal input[name=password]", "a better one")
  await far.click(".modal .btn.primary")
  await far.waitForSelector("[data-testid=standard-password]", { state: "detached" })
  const next = await person(browser, base)
  check("the page no longer says how to get in", !/password admin/.test(await next.textContent("[data-testid=sign-in]")))
  const errors = [admin, ann, far, next].flatMap(p => p.errors)
  check("no errors in the pages", !errors.length, errors.join("; "))
  await browser.close()
  console.log(failed ? `${failed} failed` : "all passed")
  process.exit(failed ? 1 : 0)
}

main().catch(e => {
  console.error(e)
  process.exit(1)
})
