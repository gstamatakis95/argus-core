// Browser test for People: people and agents with their tokens, a role on one namespace, teams, roles of
// one's own, the access log and a second workspace. Drives the real UI and checks every write through the API.
//
//   ARGUS_DATABASE_URL=memory:// argus demo --team --set sign_in.open=true --addr 127.0.0.1:8766 &     (a throwaway database: this test edits it)
//   node tests/ui/people.js http://127.0.0.1:8766 [screenshot-dir]
//
// Needs Node 18+ and Playwright.
const { chromium } = require("playwright")
const sayYes = require("./lib/yes.js")
const fs = require("fs")

const base = process.argv[2] || "http://127.0.0.1:8766"
const shots = process.argv[3]
const rpc = require("./lib/calls.js")(base, (who, token) => ({ "x-argus-actor": encodeURIComponent(who), ...token && { authorization: `Bearer ${token}` } }))
// One call as somebody by name or with a token: the status, and the answer when there is one.
const ask = (name, body = {}, who = "George", token = "") => rpc(name, body, who, token).then(body => ({ status: 200, body }), e => ({ status: e.status, body: {} }))
const call = (name, ...more) => ask(`AccessService/${name}`, ...more)
const list = async (name, key) => (await call(name, { tenant: "default" })).body[key] || []
const member = async name => (await list("ListMembers", "members")).find(m => (m.handle || m.user.name) === name)
let failed = 0
const check = (name, ok, detail = "") => {
  console.log(`${ok ? "ok  " : "FAIL"} ${name}${ok ? "" : " " + detail}`)
  if (!ok) failed++
}

async function main() {
  const browser = await chromium.launch()
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: shots ? 2 : 1 })
  const errors = []
  page.on("pageerror", e => errors.push(e.message))
  await sayYes(page)
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"])
  const settle = (ms = 700) => page.waitForTimeout(ms)
  const open = async hash => {
    await page.goto(`${base}/#/${hash}`)
    await page.waitForSelector("h1")
    await settle(900)
  }
  const snap = async name => {
    if (!shots) return
    fs.mkdirSync(shots, { recursive: true })
    await page.screenshot({ path: `${shots}/${name}.png` })
  }
  const more = async (who, what) => {
    await page.click(`button[aria-label='More about ${who}']`)
    await page.click(`[role=menuitem]:has-text("${what}")`)
    await page.waitForSelector(".modal")
    await settle(400)
  }
  await page.goto(base + "/")
  await page.evaluate(() => localStorage.setItem("argus.reviewer", "George"))
  await page.reload()

  // ---- a person with a role on one namespace, and their token ----
  await open("people")
  await page.click("text=Add person")
  await page.fill(".modal input.field", "Sam Okafor")
  await snap("01-add-person")
  await page.click(".modal .btn.primary")
  await page.waitForSelector("code.token")
  const secret = (await page.textContent("code.token")).trim()
  await snap("02-token")
  const sam = await member("Sam Okafor")
  check("an admin adds a person, who reads one namespace", sam.role === "member" && (await list("ListGrants", "grants")).some(g => g.subject.id === sam.user.id && g.role === "viewer" && g.namespace === "default"))
  await page.click("text=Copy and close")
  check("the token is on the clipboard", (await page.evaluate(() => navigator.clipboard.readText())) === secret)
  const asSam = (await ask("TeamService/GetMe", {}, "", secret)).body
  check("the token says who they are", asSam.name === "Sam Okafor" && asSam.role === "Viewer" && !asSam.can.steward, JSON.stringify(asSam).slice(0, 200))
  check("a viewer cannot give roles", (await call("SetMemberRole", { tenant: "default", user_id: sam.user.id, role: "admin" }, "", secret)).status === 403)

  await more("Sam Okafor", "Give a role on a namespace")
  await page.selectOption(".modal select[aria-label=Role]", { label: "Reviewer" })
  await page.click(".modal .btn.primary")
  await settle()
  check("one role for each namespace, the new one", (await page.textContent("[data-testid=people] .chip")).includes("Reviewer") && (await page.locator("[data-testid=people] .chip").count()) === 1)
  await page.click("button[aria-label='Take away Reviewer on default from Sam Okafor']")
  await settle()
  check("a role is taken away again", (await page.locator("[data-testid=people] .chip").count()) === 0)
  await page.selectOption("select[aria-label='Role of Sam Okafor']", { label: "Editor" })
  await settle()
  check("change the role in the workspace", (await member("Sam Okafor")).role === "editor")
  await more("Sam Okafor", "What they may do")
  check("the rights of a person", (await page.textContent(".modal")).includes("Edit the ontology"))
  await snap("03-rights")
  await page.click(".modal .btn:has-text('Close')")
  await more("Sam Okafor", "Access tokens")
  await page.click(".modal button:has-text('Revoke')")
  await settle()
  check("a revoked token no longer works", (await ask("TeamService/GetMe", {}, "", secret)).status === 401)
  await page.keyboard.press("Escape")

  // ---- an agent, whose own screen has a test in connect.js ----
  const reader = await call("AddMember", { tenant: "default", kind: "agent", name: "Nightly reader", role: "viewer" })
  check("an agent is a member with a token", reader.body.member.user.kind === "agent" && !!reader.body.token)
  await page.reload()
  await open("people")
  await snap("04-people")

  // ---- teams ----
  await open("people/teams")
  await page.click("text=New team")
  await page.fill(".modal input.field", "Support")
  await page.check(".modal label:has-text('Sam Okafor') input")
  await page.check(".modal label:has-text('Nightly reader') input")
  await snap("05-team")
  await page.click(".modal .btn.primary")
  await settle()
  await page.click("[data-testid=teams] button:has-text('Give a role')")
  await page.selectOption(".modal select[aria-label=Role]", { label: "Reviewer" })
  await page.click(".modal .btn.primary")
  await settle()
  const team = (await list("ListTeams", "teams"))[0]
  check("a team with two members and a role", team.member_ids.length === 2 && (await list("ListGrants", "grants")).some(g => g.subject.id === team.id && g.role === "reviewer"))
  await snap("06-teams")

  // ---- a role of one's own ----
  await open("people/roles")
  await page.click("text=New role")
  await page.fill(".modal input.field", "Librarian")
  await page.check(".modal label:has-text('Add sources') input")
  await page.click(".modal .btn.primary")
  await settle()
  const role = (await list("ListRoles", "roles")).find(r => r.name === "Librarian")
  check("a role with chosen rights", role && role.actions.includes("sources.upload") && !role.actions.includes("ontology.edit"))
  await snap("07-roles")

  // ---- invites, the log, workspaces ----
  await open("people/invites")
  check("without a sign-in provider the invites say what to do", (await page.textContent(".panel.empty")).includes("Add people under People"))
  await open("people/log")
  const log = await page.textContent("[data-testid=log]")
  check("the log names who did what", ["George", "Sam Okafor", "Support", "Librarian"].every(w => log.includes(w)), log.slice(0, 400))
  await snap("08-log")
  await page.evaluate(() => localStorage.setItem("argus.reviewer", ""))
  await page.reload()
  await open("models")
  await page.click("text=Limits of this workspace")
  await page.click("text=Add a limit")
  await page.fill("[data-testid=limit] label:has-text('Model') input", "small")
  await page.fill("[data-testid=limit] label:has-text('Requests') input", "20")
  await snap("09-limits")
  await page.click(".modal .btn.primary")
  await settle()
  await page.click("text=Limits of this workspace")
  await page.waitForSelector("[data-testid=limit]")
  check("a limit for models is kept", (await page.inputValue("[data-testid=limit] label:has-text('Requests') input")) === "20")
  await page.click(".modal .btn.quiet:has-text('Cancel')")
  await open("people/workspaces")
  await page.click("text=New workspace")
  await page.fill(".modal input.field", "Second")
  await page.click(".modal .btn.primary")
  await settle()
  await snap("09-workspaces")
  await page.click("[data-testid=workspaces] tr:has-text('Second') button:has-text('Open')")
  await settle(1800)
  check("a second workspace has none of the people of the first", !(await fetchPeople(page)).includes("Sam Okafor"))
  await page.evaluate(() => {
    localStorage.clear()
    sessionStorage.clear()   // a tab stays in its workspace otherwise
  })

  // ---- a viewer looks, and changes nothing ----
  await page.evaluate(() => localStorage.setItem("argus.reviewer", "Lena Fischer"))
  await page.reload()
  await open("people")
  check("a viewer sees no way to change people", (await page.locator("text=Add person").count()) === 0 && (await page.locator("[data-testid=people] select").count()) === 0)
  await page.setViewportSize({ width: 390, height: 844 })
  await open("people")
  check("nothing hangs out of a phone's screen", await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth))
  await snap("10-phone")
  check("no errors in the page", !errors.length, errors.join("; "))
  await browser.close()
  console.log(failed ? `${failed} failed` : "all passed")
  process.exit(failed ? 1 : 0)
}

// The people the screen lists in the workspace that is open.
async function fetchPeople(page) {
  await page.goto(`${base}/#/people`)
  await page.waitForSelector("[data-testid=people]")
  return page.textContent("[data-testid=people]")
}

main().catch(e => {
  console.error(e)
  process.exit(1)
})
