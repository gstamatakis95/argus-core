// Browser test: every control on the way in, with a provider: an access token, workspaces, invites that are declined,
// withdrawn and accepted, and somebody who worked here with a token before. tools/ui-suites.sh starts the plug-in.
//
//   node tests/ui/plugins/identity.js 9100 &
//   ARGUS_DATABASE_URL=memory:// argus demo --addr 127.0.0.1:8766 \
//     --set 'sign_in.plugins=[http://127.0.0.1:9100]' --set 'sign_in.owners=[ann@example.org]' \
//     --set 'sign_in.creators=[dana@example.org]' &
//   node tests/ui/all-signin.js http://127.0.0.1:8766 [screenshot-dir]
const person = require("./lib/person.js")
const calls = require("./lib/calls.js")

async function signIn({ page, base, link }, name) {
  await link(/^Sign in with/).click()
  await page.locator("input[name=name]").fill(name)
  await page.locator("button").click()
  await page.waitForURL(u => u.href.startsWith(base))
  await page.locator(".rail .ident, [data-testid=welcome] h1").first().waitFor()
}

// ---- the door ----
async function door({ page, base, open, press, field, link, unfold, check }) {
  const refused = [], note = r => r.status() === 401 && refused.push(r.url().split("/").pop())
  page.on("response", note)
  await open("overview")
  await page.waitForLoadState("networkidle")
  await check("only the question who is there is refused before anybody signs in", refused.join() === "GetMe", refused.join())
  page.off("response", note)
  await unfold(page.locator("summary", { hasText: "Use an access token" }))
  await field("Access token").fill("nonsense")
  await press("Use this token")
  await check("a wrong token opens nothing", () => link(/^Sign in with/).isVisible())
  // a deployment without passwords and providers
  await page.route("**/sign-in", route => route.fulfill({ json: { providers: [] } }))
  await page.reload()
  await field("Access token").fill("nonsense")
  await press("Use this token")
  await check("nor where it is the only way in", () => field("Access token").isVisible())
  await page.unroute("**/sign-in")
  await page.evaluate(() => sessionStorage.clear())
  await page.reload()
  await signIn({ page, base, link }, "Ann")
  const ident = page.locator(".rail .ident"), thread = page.locator(".ak-thread")
  await check("Ann is in", async () => /ann/i.test(await ident.innerText()))

  // her session ends while she asks, and she signs in again in the same tab
  await open("ask")
  await page.locator(".composer textarea").fill("A question of Ann")
  await page.keyboard.press("Enter")
  await thread.getByText("A question of Ann").first().waitFor()
  await page.context().clearCookies()
  await page.evaluate(() => { location.hash = "#/facts" })
  await signIn({ page, base, link }, "Ann")
  await open("ask")
  await check("whoever signs in after a session has ended finds no conversation", async () => !await thread.getByText("A question of Ann").count())
}

// ---- workspaces, of an owner ----
async function workspaces({ page, open, press, field, dialog, says, closes, check }) {
  const row = name => page.locator("tbody tr", { hasText: name })
  await open("people/workspaces")
  await closes("a new workspace", () => press("New workspace"))
  await press("New workspace")
  await field("Name", dialog).fill("Second office")
  await press("Create", dialog)
  await says("Made Second office")
  await press("Rename", row("Second office"))
  await press("Cancel", dialog)
  await press("Rename", row("Second office"))
  await field("Name", dialog).fill("Third office")
  await page.keyboard.press("Enter")
  await says("Renamed")
  await press("Pause", row("Third office"))
  await says("Paused")
  await check("a paused workspace says so", async () => /Paused/.test(await row("Third office").innerText()))
  await press("Resume", row("Third office"))
  await says("Work goes on")
}

// ---- invites ----
async function invites(all) {
  const { page, base, open, press, field, dialog, says, closes, check, arrives } = all
  const row = mail => page.locator("[data-testid=invites] tr", { hasText: mail })
  const invite = async (mail, team) => {
    await open("people/invites")
    await press("Invite", page.locator(".page-head"))
    await field("The e-mail they sign in with", dialog).fill(mail)
    if (team) await dialog.getByLabel(team).check()
    await field("A word to them (optional)", dialog).fill("Welcome aboard")
    await press("Invite", dialog)
    await says(`Invited ${mail}`)
  }
  await open("people/teams")
  await press("New team")
  await field("Name", dialog).fill("Night shift")
  await press("Save", dialog)
  await open("people/invites")
  await closes("an invite", () => press("Invite", page.locator(".page-head")))
  await press("Invite", page.locator(".page-head"))
  const team = dialog.getByLabel("Night shift")
  await team.check()
  await team.uncheck()
  await check("a team can be taken back", async () => !await team.isChecked())
  await press("Cancel", dialog)
  await invite("carl@example.org", "Night shift")
  await press("Withdraw", row("carl@example.org"))
  await says("Withdrawn")
  await check("a withdrawn invite says so", async () => /Withdrawn/.test(await row("carl@example.org").innerText()))

  // somebody who declines, and who then says who they were
  await invite("bob@example.org")
  const bob = await arrives(), welcome = bob.page.getByTestId("welcome")
  await bob.open("people/invites")
  await signIn({ ...bob, base }, "Bob")
  await check("the invite says what it gives", async () => /Welcome aboard/.test(await welcome.innerText()))
  await bob.press("Decline", welcome)
  await bob.says("Declined")
  await check("a declined invite is gone", async () => !await bob.button("Accept", welcome).count())
  await open("people")
  await press("Add person", page.locator(".page-head"))
  await field("Name", dialog).fill("Bob Before")
  await press("Add person", dialog)
  const token = (await dialog.locator("code, input[readonly], pre").first().evaluate(e => e.value || e.textContent)).trim()
  await bob.field(/Did you work here with an access token before/).fill(token)
  await bob.press("That is me", welcome)
  await bob.page.locator(".rail .ident").waitFor()
  await check("Bob is who he was", async () => /Bob/.test(await bob.page.locator(".rail .ident").innerText()))

  // an invite to another workspace, seen from inside
  await page.reload()
  await open("people/workspaces")
  await press("Open", page.locator("tbody tr", { hasText: "Third office" }))
  await page.getByText("Third office").first().waitFor()
  for (const [answer, said] of [["Decline", "Declined"], ["Accept", "You are in Third office"]]) {
    await invite("bob@example.org")
    await bob.open("people/invites")
    await bob.page.reload()
    await bob.press(answer)
    await bob.says(said)
  }
  await bob.press("Workspaces")
  await check("Bob is in two workspaces", async () => await bob.page.locator("[data-testid=workspaces] tbody tr").count() === 2)
}

// ---- somebody who is in, but not in the workspace that opens ----
async function outside({ page, base, open, press, dialog, says, check, arrives }) {
  const carl = await arrives(), welcome = carl.page.getByTestId("welcome")
  await open("people/invites")
  await press("Invite", page.locator(".page-head"))
  await dialog.locator("input[type=email]").fill("carl@example.org")
  await press("Invite", dialog)
  await says("Invited carl@example.org")
  await carl.open("overview")
  await signIn({ ...carl, base }, "Carl")
  await carl.press("Accept", welcome)
  await carl.page.locator(".rail .ident").waitFor()
  await carl.page.evaluate(() => [localStorage, sessionStorage].forEach(s => s.clear()))
  await carl.page.goto(`${base}/?again`)
  await carl.press("Open", welcome)
  await carl.page.locator(".rail .ident").waitFor()
  await check("Open leads into the workspace", async () => !await welcome.count())
  await carl.page.evaluate(() => [localStorage, sessionStorage].forEach(s => s.clear()))
  await carl.page.goto(`${base}/?once-more`)
  await carl.press("Sign out")
  await check("and Sign out leads out", () => carl.link(/^Sign in with/).isVisible())

  // he is at work when somebody takes him out, and the workbench notices by itself
  await signIn({ ...carl, base }, "Carl")
  await carl.press("Open", welcome)
  await carl.page.locator(".rail .ident").waitFor()
  await carl.open("facts")
  const access = async (p, call, data) => {
    const r = await p.request.post(base + calls.address(`AccessService/${call}`), { data })
    await check(`${call} answers`, r.ok(), await r.text())
    return r.json()
  }
  const { user, workspaces: [{ id: tenant }] } = await access(carl.page, "Me", {})
  await access(page, "RemoveMember", { tenant, user_id: user.id })
  await welcome.waitFor({ timeout: 20000 }).catch(() => {})   // it asks every few seconds
  await check("whoever is taken out of the workspace sees the welcome screen", () => welcome.isVisible(), carl.here())
  await check("and nothing of the workspace", async () => !await carl.page.locator(".rail").count())
  await check("nor a way back into it", async () => /in no workspace yet/.test(await welcome.innerText()) && !await carl.button("Open", welcome).count())

  // the workspace goes, with its id typed
  await open("people/workspaces")
  await press("Open", page.locator("tbody tr").filter({ hasNotText: "Third office" }).first())
  await open("people/workspaces")
  await press("Delete", page.locator("tbody tr", { hasText: "Third office" }))
  await check("a workspace goes only with its id", () => press("Erase the workspace", dialog).then(() => false, () => true))
}

// ---- somebody new who may make a workspace ----
async function founder({ base, check, arrives }) {
  const dana = await arrives(), welcome = dana.page.getByTestId("welcome")
  await dana.open("overview")
  await signIn({ ...dana, base }, "Dana")
  await dana.closes("a first workspace", () => dana.press("New workspace", welcome))
  await dana.press("New workspace", welcome)
  await dana.field("Name", dana.dialog).fill("Harbour")
  await dana.press("Create", dana.dialog)
  await check("Dana is in the workspace that she made", async () => /Harbour/.test(await dana.page.locator(".rail .workspace").innerText()))
  await dana.leads("the name of the workspace", dana.page.locator(".rail .workspace"), /people\/workspaces/)
}

person(async all => {
  for (const part of [door, workspaces, invites, outside, founder]) {
    console.log(`     ${part.name}`)
    await part(all)
  }
}, { as: "", fine: /status of 4/ })
