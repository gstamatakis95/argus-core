// Browser test: what goes wrong around a person who does nothing wrong: another tab, a colleague at the same thing, an
// answer that comes late or never, a key pressed twice, a save that is refused, and an address that means nothing.
//
//   ARGUS_DATABASE_URL=memory:// argus demo --team --set sign_in.open=true --addr 127.0.0.1:8767 &
//   node tests/ui/all-trouble.js http://127.0.0.1:8767 [screenshot-dir]
const person = require("./lib/person.js")

const status = async (get, id) => (await get(`/ui/facts/${id}`)).review
// Holds back the answers to some requests until it is told to let them go.
async function held(page, address, which = () => true) {
  let go
  const gate = new Promise(done => { go = done })
  await page.route(address, async route => {
    if (which(decodeURIComponent(route.request().url()))) await gate
    await route.continue().catch(() => {})
  })
  return go
}

// ---- two tabs, and two people ----
async function together({ page, open, press, says, field, dialog, calm, check, get, post, service, base }) {
  await post("/ui/namespaces", { name: "second" })
  await open("ontology")
  await page.context().addCookies([{ name: "argus_ns", value: "second", url: base }])
  await press("Add class")
  await field("Name", dialog).fill("made in the first tab")
  await press("Add class", dialog)
  await dialog.waitFor({ state: "detached" })
  await check("a tab writes where it was opened", async () => (await get("/ui/graph")).classes.some(c => c.label === "made in the first tab"))
  await page.context().clearCookies()
  await page.reload()

  const { items: [e] } = await get("/ui/entities?limit=1"), name = page.locator("h1 .editable"), box = page.locator("h1 input")
  await open(`entities/${e.id}`)
  await name.click()
  await box.fill("Name of George")
  await service("Priya Nair").patch(`/ui/entities/${e.id}`, { name: "Name of Priya", reviewer: "Priya Nair" })
  const search = field("Search everything")
  await page.evaluate(async () => (await import("/app/js/ui.js")).api("/ui/entities", { params: { q: "a", limit: 8 } }))
  await box.press("Enter")
  await check("a save over somebody's change asks first, whatever else was loaded", () => dialog.getByText("Name of Priya").isVisible())
  await press("Show me the latest", dialog)
  await check("theirs is kept", async () => (await get(`/ui/entities/${e.id}`)).name === "Name of Priya")
  await search.fill("")
  await name.click()
  await box.fill("Name of George")
  await service("Priya Nair").patch(`/ui/entities/${e.id}`, { name: "Another name of Priya", reviewer: "Priya Nair" })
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
async function keys({ page, open, undo, says, settled, calm, check, get }) {
  const drawer = page.locator(".drawer")
  await open("facts?review=UNREVIEWED")
  const { items } = await get("/ui/facts?review=UNREVIEWED&limit=9")
  await settled()
  await page.keyboard.press("a")
  await page.keyboard.press("a")
  await says("Accepted")
  await undo()
  await check("Undo after a key pressed twice takes it back", async () => await status(get, items[0].id) === "UNREVIEWED")

  await page.reload()
  await page.locator("table.list tbody tr").first().waitFor()
  await settled()
  await page.keyboard.press("Enter")
  await drawer.waitFor()
  await settled()
  await check("the focus is in the drawer", () => page.evaluate(() => !!document.activeElement.closest(".drawer")))
  await page.keyboard.press("x")
  await calm()
  await check("a key does nothing to the row behind the drawer", async () => await status(get, items[0].id) === "UNREVIEWED")
  const mark = drawer.locator(".st-btn").first()
  await mark.click()
  await page.locator(".menu button", { hasText: "Accepted" }).click()
  await says("Accepted")
  await check("the drawer shows the new status", async () => /Accepted/.test(await mark.innerText()))
  await undo()
  await check("and the old one after Undo", async () => /Unreviewed/.test(await mark.innerText()))
}

// ---- answers that come late, or not at all ----
async function late({ page, open, press, field, calm, check, get }) {
  const search = field("Search everything"), hits = page.locator(".search .results")
  await open("overview")
  let go = await held(page, "**/ui/search?*", url => /q=Jun(&|$)/.test(url))
  await search.fill("Jun")
  await page.waitForTimeout(400)
  await search.fill("Northwind")
  await hits.getByText("Northwind").first().waitFor()
  go()
  await calm()
  await check("the answer to an earlier search is dropped", async () => /Northwind/.test(await hits.innerText()) && !/Juniper/.test(await hits.innerText()))
  await page.unroute("**/ui/search?*")

  const docs = await get("/ui/documents"), [a, b] = docs.items || docs
  go = await held(page, `**/ui/documents/${a.id}*`)
  await page.evaluate(async ids => {
    const { openSource } = await import("/app/js/ui.js")
    openSource(ids[0])
    setTimeout(() => openSource(ids[1]), 100)
  }, [a.id, b.id])
  await page.locator(".drawer h2", { hasText: b.title }).waitFor()
  go()
  await calm()
  await check("the drawer shows what was opened last", async () => (await page.locator(".drawer h2").first().innerText()).includes(b.title))
  await page.unroute(`**/ui/documents/${a.id}*`)
  await page.keyboard.press("Escape")

  await open("facts")
  await page.route("**/ui/facts?*", route => route.fulfill({ status: 500, json: { detail: "broken" } }))
  await open("facts?q=zzznothing")
  await check("a filter that fails says so and shows no old rows", async () => await page.getByText("broken").first().isVisible() && !await page.locator("table.list tbody tr").count())
  await page.unroute("**/ui/facts?*")

  // the same list again, which cannot be loaded this time
  const old = page.getByText("This may be out of date")
  await open("facts")
  await page.locator("table.list tbody tr").first().waitFor()
  await page.route("**/ui/facts?*", route => route.fulfill({ status: 500, json: { detail: "broken" } }))
  await page.evaluate(async () => (await import("/app/js/ui.js")).bus.emit("changed"))
  await check("a list that could not be loaded again says that it may be old", async () => await old.isVisible() && await page.locator("table.list tbody tr").count() > 0)
  await page.unroute("**/ui/facts?*")
  await press("Try again")
  await check("Try again brings it up to date", async () => !await old.count())
}

// ---- a model that is still writing when the reader leaves ----
async function asking({ page, open, pretend, press, check }) {
  const end = await pretend("**/ask/suggest*", d => ({ ...d, writer: { ...d.writer, available: true, ready: true, why: "" } }))
  const plain = await page.evaluate(async () => (await fetch("/ask?q=" + encodeURIComponent("Who works at Northwind Health?"))).json())
  let go
  const gate = new Promise(done => { go = done })
  await page.route("**/ask?*", async route => {
    if (/mode=/.test(route.request().url())) await gate
    await route.fulfill({ json: plain }).catch(() => {})
  })
  const writing = page.locator(".rewriting")
  await page.evaluate(() => localStorage.setItem("argus.ask.writer", "claude"))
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
  await page.unroute("**/ask?*")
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
async function refused({ page, open, here, press, field, dialog, says, check, get, post, base }) {
  const { items: [e] } = await get("/ui/entities?limit=1")
  await open(`entities/${e.id}`)
  await page.route("**/ui/entities/retype", route => route.fulfill({ status: 403, json: { detail: "not yours" } }))
  const kind = page.locator("main select[aria-label=Class]").first(), was = await kind.inputValue()
  await kind.selectOption({ index: await kind.evaluate(s => [...s.options].findIndex(o => o.value && o.value !== s.value)) })
  await check("a list goes back when its choice is refused", async () => await kind.inputValue() === was)
  await says("not yours")
  await page.unroute("**/ui/entities/retype")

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
  const lone = await post("/documents", { format: "text", ref: "lone-bar", title: "Lone bar", content: "Minutes\n\n|\n\nThey will call again." })
  await open(`sources/${lone.id || lone.document.id}`)
  await check("a text with a lonely bar can be read", () => page.locator(".reader").getByText("They will call again.").isVisible())
  await page.evaluate(() => sessionStorage.setItem("argus.time", JSON.stringify({ valid_at: "2020-01-01" })))
  await page.reload()
  await open("taxonomies")
  await check("a screen of the present says so when the clock is set back", () => page.getByText("This screen always shows the present.").isVisible())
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

person(async all => {
  for (const part of [together, keys, late, asking, refused]) {
    console.log(`     ${part.name}`)
    await part(all)
  }
}, { as: "George", fine: /status of [45]/ })
