// Browser test: what goes wrong around a person who does nothing wrong: another tab, a colleague at the same thing, an
// answer that comes late or never, a key pressed twice, a save that is refused, and an address that means nothing.
//
//   ARGUS_DATABASE_URL=memory:// argus demo --team --set sign_in.open=true --addr 127.0.0.1:8767 &
//   node tests/ui/all-trouble.js http://127.0.0.1:8767 [screenshot-dir]
const person = require("./lib/person.js")

const status = async (rpc, id) => (await rpc("KnowledgeService/GetFact", { id })).review
// Holds back the answers to some requests until it is told to let them go.
async function held(page, address, which) {
  let go
  const gate = new Promise(done => { go = done })
  await page.route(address, async route => {
    if (which(route.request().postDataJSON())) await gate
    await route.continue().catch(() => {})
  })
  return go
}

// ---- two tabs, and two people ----
async function together({ page, open, press, says, field, dialog, calm, check, rpc, service, base }) {
  await rpc("NamespacesService/Create", { name: "second" })
  await open("ontology")
  await page.context().addCookies([{ name: "argus_ns", value: "second", url: base }])
  await press("Add class")
  await field("Name", dialog).fill("made in the first tab")
  await press("Add class", dialog)
  await dialog.waitFor({ state: "detached" })
  await check("a tab writes where it was opened", async () => (await rpc("OntologyService/GetGraph")).classes.some(c => c.label === "made in the first tab"))
  await page.context().clearCookies()
  await page.reload()

  const { items: [e] } = await rpc("KnowledgeService/ListEntities", { limit: 1 }), name = page.locator("h1 .editable"), box = page.locator("h1 input")
  await open(`entities/${e.id}`)
  await name.click()
  await box.fill("Name of George")
  await service("Priya Nair")("KnowledgeService/EditEntity", { id: e.id, name: "Name of Priya" })
  const search = field("Search everything")
  await page.evaluate(async () => (await import("/app/js/ui.js")).knowledgeCall("ListEntities", { q: "a", limit: 8 }))
  await box.press("Enter")
  await check("a save over somebody's change asks first, whatever else was loaded", () => dialog.getByText("Name of Priya").isVisible())
  await press("Show me the latest", dialog)
  await check("theirs is kept", async () => (await rpc("KnowledgeService/GetEntity", { id: e.id })).name === "Name of Priya")
  await search.fill("")
  await name.click()
  await box.fill("Name of George")
  await service("Priya Nair")("KnowledgeService/EditEntity", { id: e.id, name: "Another name of Priya" })
  await page.evaluate(async () => (await import("/app/js/ui.js")).bus.emit("changed"))
  await says("Somebody changed this to “Another name of Priya”")
  await check("what is being typed stays when the list loads again", async () => await box.inputValue() === "Name of George")
  await box.press("Escape")
  await check("and Escape shows theirs", async () => /Another name of Priya/.test(await name.innerText()))

  await open("timeline")
  await calm()
  const slider = page.locator(".tl-track [role=slider]").first(), at = () => slider.getAttribute("aria-valuetext")
  await slider.focus()
  for (let i = 0; i < 4; i++) await page.keyboard.press("ArrowLeft")
  const chosen = await at()
  await page.evaluate(async () => (await import("/app/js/ui.js")).bus.emit("changed"))
  await calm()
  await check("the timeline stays at the chosen day when something changes", await at() === chosen, await at())
}

// ---- keys ----
async function keys({ page, open, undo, says, settled, calm, check, rpc }) {
  const drawer = page.locator(".drawer")
  await open("facts?review=UNREVIEWED")
  const { items } = await rpc("KnowledgeService/ListFacts", { review: "UNREVIEWED", limit: 9 })
  await settled()
  await page.keyboard.press("a")
  await page.keyboard.press("a")
  await says("Accepted")
  await undo()
  await check("Undo after a key pressed twice takes it back", async () => await status(rpc, items[0].id) === "UNREVIEWED")

  await page.reload()
  await page.locator("table.list tbody tr").first().waitFor()
  await settled()
  await page.keyboard.press("Enter")
  await drawer.waitFor()
  await settled()
  await check("the focus is in the drawer", () => page.evaluate(() => !!document.activeElement.closest(".drawer")))
  await page.keyboard.press("x")
  await calm()
  await check("a key does nothing to the row behind the drawer", async () => await status(rpc, items[0].id) === "UNREVIEWED")
  const mark = drawer.locator(".st-btn").first()
  await mark.click()
  await page.locator(".menu button", { hasText: "Accepted" }).click()
  await says("Accepted")
  await check("the drawer shows the new status", async () => /Accepted/.test(await mark.innerText()))
  await undo()
  await check("and the old one after Undo", async () => /Unreviewed/.test(await mark.innerText()))
}

// ---- answers that come late, or not at all ----
async function late({ page, open, press, field, calm, check, rpc }) {
  const search = field("Search everything"), hits = page.locator(".search .results")
  await open("overview")
  let go = await held(page, "**/*.WorkbenchService/SearchAll", m => m.q === "Jun")
  await search.fill("Jun")
  await page.waitForTimeout(400)
  await search.fill("Northwind")
  await hits.getByText("Northwind").first().waitFor()
  go()
  await calm()
  await check("the answer to an earlier search is dropped", async () => /Northwind/.test(await hits.innerText()) && !/Juniper/.test(await hits.innerText()))
  await page.unroute("**/*.WorkbenchService/SearchAll")
  await page.route("**/*.WorkbenchService/SearchAll", route => route.fulfill({ status: 504, json: { code: "deadline_exceeded", message: "The search was stopped, because it took longer than 10 seconds." } }))
  await search.fill("Juniper")
  await check("a search that took too long says so", () => hits.getByText("took longer than 10 seconds").isVisible())
  await page.unroute("**/*.WorkbenchService/SearchAll")
  await page.keyboard.press("Escape")

  const docs = await rpc("SourcesService/ListSources"), [a, b] = docs.items || docs
  go = await held(page, "**/*.SourcesService/GetSource", m => m.id === a.id)
  await page.evaluate(async ids => {
    const { openSource } = await import("/app/js/ui.js")
    openSource(ids[0])
    setTimeout(() => openSource(ids[1]), 100)
  }, [a.id, b.id])
  await page.locator(".drawer h2", { hasText: b.title }).waitFor()
  go()
  await calm()
  await check("the drawer shows what was opened last", async () => (await page.locator(".drawer h2").first().innerText()).includes(b.title))
  await page.unroute("**/*.SourcesService/GetSource")
  await page.keyboard.press("Escape")

  await open("facts")
  await page.route("**/*.KnowledgeService/ListFacts", route => route.fulfill({ status: 500, json: { detail: "broken" } }))
  await open("facts?q=zzznothing")
  await check("a filter that fails says so and shows no old rows", async () => await page.getByText("broken").first().isVisible() && !await page.locator("table.list tbody tr").count())
  await page.unroute("**/*.KnowledgeService/ListFacts")

  // the same list again, which cannot be loaded this time
  const old = page.getByText("This may be out of date")
  await open("facts")
  await page.locator("table.list tbody tr").first().waitFor()
  await page.route("**/*.KnowledgeService/ListFacts", route => route.fulfill({ status: 500, json: { detail: "broken" } }))
  await page.evaluate(async () => (await import("/app/js/ui.js")).bus.emit("changed"))
  await check("a list that could not be loaded again says that it may be old", async () => await old.isVisible() && await page.locator("table.list tbody tr").count() > 0)
  await page.unroute("**/*.KnowledgeService/ListFacts")
  await press("Try again")
  await check("Try again brings it up to date", async () => !await old.count())
}

// ---- a model that is still writing when the reader leaves ----
async function asking({ page, open, pretend, press, check }) {
  const end = await pretend("**/argus.ask.v1.AskService/Suggest", d => ({ ...d, writer: { ...d.writer, available: true, ready: true, why: "" } }))
  const plain = await page.evaluate(async () => (await import("/app/js/ui.js")).askCall("Ask", { question: "Who works at Northwind Health?" }))
  let go
  const gate = new Promise(done => { go = done })
  await page.route("**/argus.ask.v1.AskService/Ask", async route => {
    if (route.request().postDataJSON().mode) await gate
    await route.fulfill({ json: plain }).catch(() => {})
  })
  const writing = page.locator(".rewriting")
  await page.evaluate(() => localStorage.setItem("argus.ask.writer", "model"))
  await open("ask")
  await page.reload()
  await page.locator(".composer textarea").fill("Who works at Northwind Health?")
  await page.keyboard.press("Enter")
  await writing.waitFor()
  await open("facts")
  go()
  await page.waitForTimeout(200)
  await open("ask")
  await check("the answer arrived while the reader was away", async () => !await writing.count() && await page.locator(".ak-thread").getByText("Who works at Northwind Health?").first().isVisible())
  await page.unroute("**/argus.ask.v1.AskService/Ask")

  // somebody who does not want to wait, for the model and then for any answer
  const ask = async q => {
    await page.locator(".composer textarea").fill(q)
    await page.keyboard.press("Enter")
  }
  await page.route("**/argus.ask.v1.AskService/Ask", route => route.request().postDataJSON().mode ? null : route.fulfill({ json: plain }))
  await ask("Who works there?")
  await writing.waitFor()
  await press("Stop")
  await check("the answer by rules stays when the model is stopped", async () => !await writing.count() && !await page.locator(".ak-turn").last().getByText("Stopped").count())
  await page.unroute("**/argus.ask.v1.AskService/Ask")
  await page.route("**/argus.ask.v1.AskService/Ask", () => {})
  await ask("Who else?")
  await press("Stop")
  await check("a question that is stopped says so", () => page.locator(".ak-turn").last().getByText("Stopped", { exact: true }).isVisible())
  await page.unroute("**/argus.ask.v1.AskService/Ask")
  await page.route("**/argus.ask.v1.AskService/Ask", route => route.fulfill({ status: 504, json: { code: "deadline_exceeded", message: "The question was stopped, because it took longer than 2 minutes." } }))
  await ask("And who left?")
  await check("the end of the time is said", () => page.locator(".ak-turn").last().getByText("Time ran out").isVisible())
  await page.unroute("**/argus.ask.v1.AskService/Ask")
  await end()
  await page.evaluate(() => localStorage.removeItem("argus.ask.writer"))

  // the point in time goes with an export
  await page.evaluate(() => sessionStorage.setItem("argus.time", JSON.stringify({ tx_at: "2020-01-01" })))
  await page.reload()
  await open("facts")
  const [file] = await Promise.all([page.waitForEvent("download"), (async () => {
    await press("Export")
    await page.locator(".menu button", { hasText: "CSV" }).click()
  })()])
  await check("an export holds what was known then", async () => require("fs").readFileSync(await file.path(), "utf8").trim().split("\n").length === 1)
  await page.evaluate(() => sessionStorage.removeItem("argus.time"))
  await page.reload()
}

// ---- refusals, and addresses that mean nothing ----
async function refused({ page, open, here, press, field, dialog, says, check, rpc, base }) {
  const { items: [e] } = await rpc("KnowledgeService/ListEntities", { limit: 1 })
  await open(`entities/${e.id}`)
  await page.route("**/*.KnowledgeService/RetypeEntities", route => route.fulfill({ status: 403, json: { detail: "not yours" } }))
  const kind = page.locator("main select[aria-label=Class]").first(), was = await kind.inputValue()
  await kind.selectOption({ index: await kind.evaluate(s => [...s.options].findIndex(o => o.value && o.value !== s.value)) })
  await check("a list goes back when its choice is refused", async () => await kind.inputValue() === was)
  await says("not yours")
  await page.unroute("**/*.KnowledgeService/RetypeEntities")

  await page.evaluate(() => Object.defineProperty(navigator, "clipboard", { value: { writeText: () => Promise.reject(new Error("denied")) }, configurable: true }))
  await page.evaluate(() => { location.hash = "#/people" })
  await press("Add person")
  await field("Name", dialog).fill("Tess Token")
  await press("Add person", dialog)
  const token = dialog.locator("code.token")
  await token.waitFor()
  await press("Copy and close", dialog)
  await check("a token that was not copied stays, and is selected", async () => await token.isVisible() && await page.evaluate(() => getSelection().toString().length > 20))
  await page.reload()

  await page.goto(`${base}/?opened-with#/entities/%`)
  await page.locator(".page h1, .page .empty").first().waitFor()
  await check("a broken address says so", async () => (await page.locator(".page").innerText()).trim().length > 10)
  await open("ontology?version=9.9.9")
  await check("a version that never was says so", async () => !await page.locator(".page .skeleton").count() && /9\.9\.9|Could not|no version/i.test(await page.locator(".page").innerText()))

  await open("clusters?within=%25")
  await check("a cut off link to clusters says something", () => page.locator(".page h1").first().isVisible())
  const lone = await rpc("IngestService/PutDocument", { format: "text", ref: "lone-bar", title: "Lone bar", content: "Minutes\n\n|\n\nThey will call again." })
  await open(`sources/${lone.id || lone.document.id}`)
  await check("a text with a lonely bar can be read", () => page.locator(".reader").getByText("They will call again.").isVisible())
  await page.evaluate(() => sessionStorage.setItem("argus.time", JSON.stringify({ valid_at: "2020-01-01" })))
  await page.reload()
  await open("taxonomies")
  await check("a screen of the present says so when the clock is set back", () => page.getByText("This screen always shows the present.").isVisible())
  for (const screen of ["review", "review?tab=conflicts", "quality", "inbox", "alerts", "discussions"]) {
    await open(screen)
    await check(`so does ${screen}`, () => page.getByText("This screen always shows the present.").isVisible())
  }
  await open("entities")
  await check("a screen that goes back in time does not say so, and it says what is saved all the same", async () => /Comments, hand-overs and watches are saved/.test(await page.locator(".timebanner").innerText()) && !await page.getByText("This screen always shows the present.").count())
  await open("taxonomies")
  await press("New taxonomy")
  await field("Name").fill("Too late")
  await press("Create the taxonomy", dialog)
  await says("You are looking at another point in time")
  await page.keyboard.press("Escape")
  await press("Back to now")

  await open("glossary")
  const before = await page.evaluate(() => history.length)
  await field("Find a term or a word in a definition").pressSequentially("customer", { delay: 20 })
  await check("a filter that is typed is in the address", () => /q=customer/.test(here()))
  await check("and is no step for every letter", await page.evaluate(() => history.length) - before <= 1)
}

// ---- an Argus that was given no key to keep secrets with ----
async function keyless({ open, press, field, dialog, check, snap }) {
  await open("models")
  await press("Add a provider")
  await check("the form says that no key can be kept, and what is missing", () => dialog.getByText("ARGUS_SECRETS_KEY is not set").isVisible())
  await check("and takes none", () => field("Key", dialog).isDisabled())
  await snap("keyless")
  await press("Cancel", dialog)
}

person(async all => {
  for (const part of [together, keys, late, asking, refused, keyless]) {
    console.log(`     ${part.name}`)
    await part(all)
  }
}, { as: "George", fine: /status of [45]/ })
