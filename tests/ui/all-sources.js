// Browser test: every control of the sources, of the drawer that shows one beside any screen, of the files somebody adds,
// and of the overview.
//
//   ARGUS_DATABASE_URL=memory:// argus demo --team --set sign_in.open=true --addr 127.0.0.1:8767 &
//   node tests/ui/all-sources.js http://127.0.0.1:8767 [screenshot-dir]
const fs = require("fs")
const path = require("path")
const person = require("./lib/person.js")

// ---- the list ----
async function list({ page, here, open, calm, press, field, links, check, rpc }) {
  const rows = page.locator("table.list tbody tr"), total = (await rpc("SourcesService/ListSources", { limit: 1 })).total
  await open("sources")
  const second = await rows.nth(1).locator("a").first().getAttribute("href")
  await page.keyboard.press("j")
  await page.keyboard.press("o")
  await check("the keys go down the list and open what is picked", () => here() === second)
  await open("sources")
  const read = page.locator(".pane .read a").first(), where = await read.getAttribute("href")
  await read.click()
  await check("a fact in the pane opens the source at its words", () => here() === where)
  await open("sources")
  const search = field("Search the text of every source")
  await search.fill("Juniper")
  await search.press("Enter")
  await check("the search is in the address", () => here().includes("q=Juniper"))
  await check("every hit shows the word", async () => (await rows.allInnerTexts()).every(t => /Juniper/i.test(t)) && await rows.count() > 0)
  await links(() => open("sources?q=Juniper"))
  await open("sources")
  for (const [name, type] of [["Calls", "transcript"], ["Pages", "page"], ["All", ""]]) {
    await press(name)
    await calm()
    const want = (await rpc("SourcesService/ListSources", { limit: 1, source_type: type })).total
    await check(`${name} shows its ${want} sources`, async () => await rows.count() === Math.min(40, want), await rows.count())
  }
  if (total > 40) {
    const first = await rows.first().innerText()
    await press("Next")
    await check("the next page has other sources", async () => /offset=40/.test(here()) && await rows.first().innerText() !== first)
  }
}

// ---- one source ----
async function reading({ page, here, open, press, field, dialog, says, closes, links, check, rpc }) {
  const f = (await rpc("KnowledgeService/ListFacts", { limit: 200 })).items.find(x => x.object && x.evidence.length), doc = f.evidence[0].doc_id, on = page.locator(".reader mark.on")
  await links(() => open(`sources/${doc}`))
  await open(`sources/${doc}`)
  const marks = page.locator(".reader mark"), names = page.locator(".reader a.m"), facts = page.locator(".mfact"), all = await facts.count()
  await field("Evidence for facts").uncheck()
  await check("the evidence is not marked", async () => await marks.count() === 0)
  await field("Evidence for facts").check()
  await field("Entities").uncheck()
  await check("the entities are not marked", async () => await names.count() === 0)
  await field("Entities").check()
  await facts.first().hover()
  await check("pointing at a fact marks its words", async () => await on.count() > 0)
  await page.locator("h1").hover()
  await check("and leaving it takes the mark away", async () => await on.count() === 0)
  await page.locator(".reader mark:not(:has(a))").first().click()
  await check("a passage shows its facts", () => page.getByText(/from the selected passage/).isVisible())
  await press("Show all")
  await check("Show all shows them all", async () => await facts.count() === all)
  await facts.first().click({ position: { x: 3, y: 3 } })
  await check("a fact shows its passage", async () => await on.count() > 0)
  await press("Remove this source")
  await closes("removing a source", async () => {
    if (!await dialog.count()) await press("Remove this source")
  }, "Keep it")
  await press("Remove this source")
  await press("Remove the source", dialog)
  await says("Source removed")
  await page.goBack()
  await check("its old address says that it was removed", () => page.getByText("This source was removed.").isVisible())
  await open("sources")
  await check("the source is gone", async () => here() === "#/sources" && !(await rpc("SourcesService/ListSources", { limit: 200 })).items.some(d => d.id === doc))
}

// ---- the drawer ----
async function drawer({ page, here, open, press, escape, check, rpc }) {
  const f = (await rpc("KnowledgeService/ListFacts", { limit: 200 })).items.find(x => x.object && x.evidence.length && x.review === "UNREVIEWED"), box = page.locator(".drawer")
  const show = async () => {
    await open(`item/fact/${f.id}`)
    await page.locator("button.quote").first().click()
    await box.locator(".reader").waitFor()
  }
  const ways = { "Close": () => press("Close", box), "Escape": escape, "a click beside it": () => page.locator(".drawer-back").click({ position: { x: 5, y: 5 } }) }
  for (const [way, act] of Object.entries(ways)) {
    await show()
    await act()
    await check(`the source closes with ${way}`, async () => !await box.count())
  }
  await show()
  await box.locator(".status-pick, .menu-wrap").first().locator("button").first().click()
  await page.getByRole("menuitem", { name: /^Accepted/ }).click()
  await check("a fact is accepted beside its words", async () => (await rpc("KnowledgeService/GetFact", { id: f.id })).review === "ACCEPTED")
  await box.getByRole("link", { name: "Open the full page" }).click()
  await check("the full page opens at the fact", () => here().startsWith(`#/sources/${f.evidence[0].doc_id}`) && here().includes(f.id))
}

// ---- files ----
async function files({ page, here, open, press, links, check, rpc }) {
  const tray = page.locator(".tray"), text = "# Rollout notes\n\nJuniper Retail uses Audit Log.\n"
  await open("sources")
  const [chooser] = await Promise.all([page.waitForEvent("filechooser"), press("Add files")])
  await chooser.setFiles([{ name: "rollout.md", mimeType: "text/markdown", buffer: Buffer.from(text) }, { name: "tune.mp3", mimeType: "audio/mpeg", buffer: Buffer.from("x") }])
  await tray.locator('[data-state="ok"]').waitFor()
  await check("a file is read, one of another kind is refused", async () => await tray.locator('[data-state="bad"]').count() === 1)
  await press("Hide", tray)
  await check("the tray folds", async () => !await tray.locator("ul").count())
  await press("Show", tray)
  await links(async () => {
    await open("sources")
    await page.locator(".recent-uploads").waitFor()
  })
  await open("sources")
  await tray.getByRole("link", { name: "Open" }).click()
  await check("Open leads to the new source", async () => (await rpc("SourcesService/GetSource", { id: here().split("/")[2] })).body.includes("Juniper Retail uses Audit Log"))
  await press("Clear", tray)
  await check("Clear empties the tray", async () => !await tray.count())
}

// ---- a text without a file ----
async function pasted({ page, here, open, press, field, dialog, closes, check, rpc }) {
  const tray = page.locator(".tray"), words = fs.readFileSync(path.join(__dirname, "../../data/samples/drop/halcyon-freight-call.txt"), "utf8")
  await open("sources")
  await closes("adding a text", async () => press("Add text"))
  await press("Add text")
  await check("nothing can be added without words", () => dialog.getByRole("button", { name: "Add the text" }).isDisabled())
  await field("Text", dialog).fill(words)
  await press("Cancel", dialog)
  await press("Add text")
  await check("what was typed is still there", async () => await field("Text", dialog).inputValue() === words)
  await field("Title", dialog).fill("Call 12/03 with Lee")
  await field("The day it is from", dialog).fill("2026-12-03")
  await page.route("**/ui/uploads?*", r => r.fulfill({ status: 413, json: { detail: "This text is larger than 50 MB." } }))
  await press("Add the text", dialog)
  await check("a refusal is said in the dialog, and the words stay", async () => /larger than 50 MB/.test(await dialog.innerText()) && await field("Text", dialog).inputValue() === words && !await tray.count())
  await page.unroute("**/ui/uploads?*")
  await press("Add the text", dialog)
  await tray.locator('[data-state="ok"]').waitFor()
  await check("the dialog closes and the tray names the text", async () => !await dialog.count() && /1 text added/.test(await tray.innerText()) && /Call 12\/03 with Lee/.test(await tray.innerText()))
  await tray.getByRole("link", { name: "Open" }).click()
  const doc = await rpc("SourcesService/GetSource", { id: here().split("/")[2] })
  await check("the text is a call of its day, with its words and facts", () => doc.title === "Call 12/03 with Lee" && doc.meta.date === "2026-12-03" && doc.source_type === "transcript" && /Halcyon Freight/.test(doc.body) && Object.keys(doc.facts).length > 0, JSON.stringify(doc).slice(0, 300))
  await check("its page says who added it", async () => /Added by .+ as a text/.test(await page.locator(".page-head").innerText()))
  await press("Clear", tray)
  await open("sources")
  await press("Add text")
  await check("the next text starts empty", async () => await field("Text", dialog).inputValue() === "")
  await field("Text", dialog).fill("Juniper Retail moved to Oslo.\nMore will follow.")
  await press("Add the text", dialog)
  await tray.locator('[data-state="ok"]').waitFor()
  await check("a text without a title is called by its first line", async () => (await rpc("SourcesService/ListUploads", { limit: 1 })).items[0].title === "Juniper Retail moved to Oslo.")
  await press("Clear", tray)
}

// ---- the overview ----
async function overview({ page, open, press, says, unfold, links, check, rpc }) {
  await links(() => open("overview"))
  await open("overview")
  await press("Extract facts from new sources")
  await says("Read the new sources")
  await press("Look for new classes and properties")
  await says("Discovery")
  await press("Check consistency")
  await says(/consistent|problem/)

  // what only shows when it is there: suggestions of agents, and a change of the schema that waits
  await page.route("**/*.WorkbenchService/GetOverview", async route => {
    const r = await route.fetch(), d = await r.json(), changes = (await rpc("OntologyService/ListChanges")).items
    route.fulfill({ response: r, json: { ...d, suggestions: 2, changesets_to_review: d.changesets_to_review.length ? d.changesets_to_review : changes.slice(0, 1) } })
  })
  await links(async () => {
    await open("overview")
    await page.reload()
    await page.locator(".todo").first().waitFor()
  })
  await page.unroute("**/*.WorkbenchService/GetOverview")
}

person(async all => {
  for (const part of [list, drawer, reading, files, pasted, overview]) {
    console.log(`     ${part.name}`)
    await part(all)
  }
}, { as: "George" })
