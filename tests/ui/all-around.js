// Browser test: every control that is around the screens and in the setup: the menu, the search, the phone, connecting an
// agent, prompts and guidance, samples with their tour, the shared parts, discussions, and two people at the same time.
//
//   ARGUS_DATABASE_URL=memory:// argus demo --team --set sign_in.open=true --addr 127.0.0.1:8767 &
//   node tests/ui/all-around.js http://127.0.0.1:8767 [screenshot-dir]
const person = require("./lib/person.js")
const { bar } = require("./lib/person.js")

// ---- the menu and the search ----
async function menu({ page, here, open, links, field, arrives, check }) {
  const search = field("Search everything"), hits = page.locator(".search .results a")
  await open("overview")
  await page.keyboard.press("/")
  await check("the key / goes to the search", () => search.evaluate(e => e === document.activeElement))
  await search.fill("juniper")
  await hits.nth(1).waitFor()
  await hits.nth(1).hover()
  await check("pointing at a hit selects it", async () => await hits.nth(1).getAttribute("aria-selected") === "true")
  await search.press("ArrowUp")
  await check("the keys go on from there", async () => await hits.first().getAttribute("aria-selected") === "true")
  const to = await hits.nth(1).getAttribute("href")
  await search.press("ArrowDown")
  await search.press("Enter")
  await check("enter opens the selected hit", () => here() === to)
  await search.fill("juniper")
  const first = await hits.first().getAttribute("href")
  await hits.first().click()
  await check("a click opens a hit", () => here() === first)
  await search.fill("juniper")
  await hits.first().waitFor()
  await search.press("Escape")
  await check("Escape closes the hits", async () => !await hits.count())

  // the lists of the bar, and every link in them
  const { page: p, open: goes, settled } = await arrives("George"), menu = p.locator(".places"), ways = { "a click beside it": () => settled().then(() => p.mouse.click(900, 700)), Escape: () => bar.shut(p), "a choice": () => menu.getByRole("link", { name: "Facts" }).click() }
  await goes("overview")
  for (const [way, act] of Object.entries(ways)) {
    await bar.places(p)
    await act()
    await check(`the menu closes with ${way}`, async () => !await menu.count())
  }
  await check("and the screen is the chosen one", () => new URL(p.url()).hash === "#/facts")
  await p.getByRole("button", { name: "What this screen is for" }).click()
  await check("the bar says what the screen is for", () => p.locator(".about", { hasText: "Every statement the agents extracted" }).isVisible())
  await p.context().close()
  for (const show of [() => bar.places(page), () => bar.tabs(page), () => bar.you(page)]) await links(async () => {
    await open("alerts")
    await page.reload()
    await show()
  })

  // on a phone the menu fits too
  const phone = await arrives("George", { viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })
  await phone.open("overview")
  await check("the menu is as wide as the phone at most", async () => await (await bar.places(phone.page)).evaluate(m => m.getBoundingClientRect().right <= innerWidth))
  await phone.link("Facts", phone.page.locator(".places")).tap()
  await check("a tap opens a screen", () => phone.here() === "#/facts")
  await phone.page.context().close()
}

// ---- connect an agent ----
async function connect({ page, open, press, field, says, links, check }) {
  const paste = page.getByTestId("paste")
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"])
  await links(() => open("connect"))
  await open("connect")
  for (const name of ["Only answer", "Build the graph", "Another role"]) await field(new RegExp(name)).check()
  await field("Role").selectOption("reviewer")
  await field("Its name").fill("Night bot")
  await field("Where").selectOption({ label: "In every namespace" })
  await field("Its token works").selectOption({ index: 1 })
  await press("Add the agent")
  await says("Added Night bot")
  await press("Copy")
  await says("Copied")
  await check("the lines are in the clipboard, with a token", async () => {
    const text = await page.evaluate(() => navigator.clipboard.readText())
    return text === await paste.innerText() && /token=\S{12}/.test(text)
  })
  await links(async () => {
    if (await page.getByTestId("arrived").count()) return
    await open("connect")
    await field("Its name").fill(`Bot ${Date.now()}`)
    await press("Add the agent")
    await page.getByTestId("arrived").waitFor()
  })
  await open("connect")
  await page.reload()
  await field("Its name").fill("Day bot")
  await press("Add the agent")
  await press("Add another agent")
  await check("the next agent can be added", () => field("Its name").isVisible())
}

// ---- prompts and guidance ----
async function guidance({ page, open, press, button, field, dialog, says, closes, check, rpc }) {
  const parts = () => rpc("SettingsService/GetGuidance", {}).then(d => d.parts)
  await open("guidance")
  const one = (await parts()).find(p => p.standard && p.steps.length > 1) || (await parts()).find(p => p.standard)
  const head = page.locator(".guide-head", { has: page.locator("b", { hasText: one.title }) })
  if (await head.getAttribute("aria-expanded") !== "true") await head.click()
  const box = page.locator(".guide-body")
  await box.locator("textarea").fill("Write names in full")
  await press("Use only mine", box)
  await press("Add to the text below", box)
  await check("the text is added to the standard one", async () => await button("Add to the text below", box).getAttribute("aria-pressed") === "true")
  await press("Use only mine", box)
  await press("See the whole prompt", box)
  await box.locator(".guide-prompt").first().waitFor()
  const step = box.locator(".guide-whole select")
  if (await step.count()) await step.selectOption({ index: 1 })
  await check("the prompt holds the text", () => box.locator(".guide-prompt mark").first().isVisible())
  await press("Save", box)
  await says("Saved.")
  await check("the text is kept, alone", async () => (await parts()).find(p => p.part === one.part).own.replace === true)
  await press("Remove mine", box)
  await says("Back to the text without yours")

  // from another screen
  await open("sources")
  await closes("the prompts", () => press("Prompts"), "Close")
  await press("Prompts")
  await dialog.getByRole("link", { name: "All prompts" }).click()
  await check("all prompts are one click away", () => page.getByRole("heading", { name: "Prompts and guidance" }).isVisible())

  // a change in plain words, drafted and thrown away
  await field(/^For example: rename client/).fill("rename account to customer")
  await press("Draft the change")
  await press("Discard")
  await check("a draft can be thrown away", async () => !(await rpc("OntologyService/GetGraph")).classes.some(c => c.label === "customer"))

  // more rules than are shown at first
  const names = (await rpc("KnowledgeService/ListEntities", { limit: 30 })).items
  for (let i = 0; i < 8; i++) await rpc("KnowledgeService/KeepEntitiesApart", { a: names[i].id, b: names[i + 8].id }).catch(() => {})
  await page.route("**/*.ReviewService/ListRules", async route => {
    const r = await route.fetch(), one = (await r.json()).items[0] || { id: "rul_x", kind: "must_link", text: "A is B", by: "George", at: new Date().toISOString() }
    route.fulfill({ response: r, json: { items: Array.from({ length: 8 }, (_, i) => ({ ...one, id: `${one.id}${i}` })) } })
  })
  await open("guidance")
  await page.reload()
  const rows = button("Forget").locator("xpath=../..").getByRole("button", { name: "Forget" })
  await press("Show all")
  await check("all rules are shown", async () => await rows.count() === 8)
  await press("Show fewer")
  await check("and fewer again", async () => await rows.count() === 6)
  await closes("forgetting a rule", () => press("Forget"))
  await page.unroute("**/*.ReviewService/ListRules")
}

// ---- the shared parts ----
async function parts({ page, base, press, escape, button, dialog, says, check, settled }) {
  // The page shows what waiting looks like, so there is no end of it to wait for.
  await page.goto(`${base}/#/parts`)
  await button("Main action").waitFor()
  await settled()
  await page.keyboard.press("j")
  await says("You pressed j")
  for (const [name, text] of [["Second action", "The second action"], ["Main action", "The main action"], ["Something failed", "The service did not answer"]]) {
    await press(name)
    await says(text)
  }
  await press("With Undo")
  await says("Accepted")
  await page.locator(".toast button", { hasText: "Undo" }).last().click()
  await says("Undone")
  await press("Yes or no")
  await press("Delete the rule", dialog)
  await says("Answered: yes")
  await press("A line of text")
  await dialog.locator("input").fill("Mine")
  await page.keyboard.press("Enter")
  await says("Answered: Mine")
  await press("Type to confirm")
  await check("the word has to be typed", () => dialog.getByRole("button", { name: "Delete", exact: true }).isDisabled())
  await dialog.locator("input").fill("demo")
  await press("Delete", dialog)
  await says("Answered: demo")
  await press("More")
  await page.getByRole("menuitem", { name: "Export" }).click()
  await check("a choice closes the menu", async () => !await page.getByRole("menuitem").count())
  await press("Next")
  await bar.choose(page, "Accepted", "Status")
  await escape()
  await press(/^Keys/)
  await check("the keys are explained", () => dialog.getByText("Only an example").isVisible())
  await escape()
}

// ---- discussions ----
async function discussions({ page, choose, here, open, press, field, links, check, rpc }) {
  const f = (await rpc("KnowledgeService/ListFacts", { limit: 1 })).items[0]
  await rpc("TeamService/AddComment", { target_kind: "fact", target_id: f.id, body: "Is this right?" }).catch(e => console.log(e.message))
  await open("discussions")
  for (const name of [/^Resolved/, /^All/, /^Open/]) {
    await choose(name, "State")
    await check(`the discussions ${name}`, () => here().includes("state=") )
  }
  await field("Only ones I am in").check()
  await check("only mine", () => here().includes("who=me"))
  await links(() => open("discussions"))
}

// ---- two people at the same time ----
async function together({ page, open, press, escape, arrives, dialog, check, rpc, service }) {
  const lena = await arrives("Priya Nair"), e = (await rpc("KnowledgeService/ListEntities", { limit: 1, q: "Juniper" })).items[0]
  await lena.open("facts")
  await open("overview")
  await page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")))
  const mark = page.locator(".presence a").first()
  await check("somebody else is here", async () => await mark.count() > 0)
  await mark.click()
  await check("a click shows what they look at", () => page.url().includes("#/"))

  const rename = async (hands, name) => {
    await hands.page.locator("h1 .editable").click()
    await hands.page.locator("h1 input").fill(name)
    await hands.page.keyboard.press("Enter")
  }
  for (const [n, [answer, wins]] of [["Show me the latest", "theirs"], ["Save mine anyway", "mine"], ["Escape", "theirs"]].entries()) {
    await open(`entities/${e.id}`)
    await page.reload()
    await page.locator("h1").waitFor()
    await service("Priya Nair")("KnowledgeService/EditEntity", { id: e.id, name: `Theirs ${n}` })
    await rename({ page }, `Mine ${n}`)
    await dialog.getByText("Someone else changed this").waitFor()
    if (answer === "Escape") await escape()
    else await press(answer, dialog)
    await check(`${answer}: ${wins} counts`, async () => (await rpc("KnowledgeService/GetEntity", { id: e.id })).name === `${wins === "mine" ? "Mine" : "Theirs"} ${n}`)
    await check("the screen says the same", async () => (await page.locator("h1").innerText()).includes(`${wins === "mine" ? "Mine" : "Theirs"} ${n}`))
  }
  await lena.page.context().close()
}

// ---- samples ----
async function samples({ page, open, press, closes, dialog, check }) {
  await open("overview")
  const samples = async () => (await bar.namespace(page)).getByTestId("samples-open").click()
  await closes("the samples", samples, "Close")
  await samples()
  await dialog.getByTestId("sample-load").first().click()
  const stop = page.getByTestId("tour-stop"), title = () => stop.locator(".tour-title").innerText()
  page.setDefaultTimeout(60000)
  await stop.waitFor()
  page.setDefaultTimeout(8000)
  const first = await title()
  await page.locator(".tour-stops button").nth(1).click()
  await check("a number leads to its stop", async () => await title() !== first)
  await press("Back", stop)
  await check("Back leads to the one before", async () => await title() === first)
  await closes("deleting the sample", () => page.getByTestId("sample-delete").click(), "Keep it")
}

person(async all => {
  for (const part of [menu, connect, guidance, parts, discussions, together, samples]) {
    console.log(`     ${part.name}`)
    await part(all)
  }
}, { as: "George" })
