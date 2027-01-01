// Searching like a person does: from the box in the bar to the whole list, one kind after the other, with the controls
// for how far to walk the graph and what counts how much, and making those the standard of the namespace.
//
//   node tests/ui/all-search.js http://127.0.0.1:8767 [screenshot-dir]
const person = require("./lib/person.js")

person(async ({ page, open, press, check, rpc, snap }) => {
  const { items } = await rpc("KnowledgeService/ListFacts", { limit: 50 }), name = items.find(f => f.object).subject.name
  const hits = page.locator(".hits li"), sent = is => page.waitForRequest(r => /SearchService\/Search$/.test(r.url()) && is(r.postDataJSON().ranking)).then(r => r.postDataJSON())
  const slide = async (knob, value, standard) => {
    const asked = sent(k => standard ? !(knob in k) : knob in k)
    await page.locator(`.tune [name=${knob}]`).evaluate((el, v) => {
      el.value = v
      el.dispatchEvent(new Event("input", { bubbles: true }))
      el.dispatchEvent(new Event("change", { bubbles: true }))
    }, String(value))
    return (await asked).ranking
  }
  const choose = async (knob, value) => {
    const asked = sent(k => k[knob] === value)
    await page.locator(`.tune [name=${knob}]`).selectOption(value)
    return (await asked).ranking
  }

  await open("search")
  await check("an empty search says what to do", () => page.getByText("Search everything", { exact: true }).isVisible())
  await page.getByLabel("Search everything").fill(name)
  await page.locator(".results a", { hasText: "Search by meaning and links" }).click()
  await hits.first().waitFor()
  await check("the box in the bar leads to the whole list", async () => await page.getByLabel("What to look for").inputValue() === name && await hits.count() > 3)
  await check("each result says why it is there", async () => /by (words|meaning)/.test(await hits.first().locator(".why").innerText()) && (await page.locator(".why").allInnerTexts()).some(t => /(about|from) /.test(t)))

  await page.getByRole("group", { name: "Show" }).locator("button.now").click()
  await page.getByRole("button", { name: "entities", exact: true }).click()
  await check("only entities are left", async () => (await page.locator(".hits .tag").allInnerTexts()).every(t => t === "entity"))
  const near = await hits.count()

  await press(/^Options/)
  await check("the links to follow go along", (await slide("max_hops", 0)).max_hops === 0)
  await check("fewer are near without a link", async () => await hits.count() < near)
  await check("it says that it is changed", () => page.getByRole("button", { name: "Options (1)" }).isVisible())
  await check("what the recipe says itself is not sent", !("max_hops" in await slide("max_hops", 2, true)))
  await check("being close counts", (await slide("graph_weight", 1)).graph_weight === 1)
  await check("and shows as a reason", async () => (await page.locator(".why").allInnerTexts()).some(t => t.includes("by closeness")))
  await check("words alone", (await slide("vector_weight", 0)).vector_weight === 0)
  await page.locator(".tune summary").click()
  await check("where it starts", (await slide("anchors", 1)).anchors === 1)
  await check("links out of each thing", (await slide("fan_out", 0)).fan_out === 1)
  await check("results of each method", (await slide("candidates", 100)).candidates === 100)
  await check("what is left out", (await choose("keep_near", "none")).keep_near === "none")
  await check("the last order", (await choose("reranker", "near")).reranker === "near")
  await snap("01-tuned")
  await press("Back to the standard")
  await check("nothing is changed any more", () => page.getByRole("button", { name: "Options", exact: true }).isVisible())
  await check("another recipe", (await choose("recipe", "flat")).recipe === "flat")
  await check("says that it walks nowhere", () => page.getByText("This search does not walk the graph").isVisible())
  await press("Back to the standard")

  await slide("max_hops", 4)
  await press("Make this the standard here")
  await check("the namespace has the new standard", async () => (await rpc("SettingsService/Get")).settings.search.max_hops === 4)
  await check("and the controls show it", async () => await page.locator(".tune [name=max_hops]").inputValue() === "4" && await page.getByRole("button", { name: "Options", exact: true }).isVisible())
  await press("Use the standard of Argus")
  await check("the standard of Argus is back", async () => (await rpc("SettingsService/Get")).settings.search?.max_hops == null)
  await check("in the controls too", async () => await page.locator(".tune [name=max_hops]").inputValue() === "2")
  await press(/^Options/)

  // where each kind of result leads
  for (const [kind, address] of [["entity", /^#\/entities\//], ["fact", /^#\/item\/fact\//], ["term", /^#\/ontology\//], ["document", /^#\/sources\//]]) {
    await page.reload()
    await open(`search?q=${encodeURIComponent(kind === "term" ? "plan" : name)}&kind=${kind}`)
    await hits.first().locator("a").click()
    await check(`a result of the kind ${kind} opens`, () => page.evaluate(() => location.hash).then(h => address.test(h)))
  }
  await page.reload()
  await open(`search?q=${encodeURIComponent(name)}&kind=passage`)
  await hits.first().locator("a").click()
  await check("a passage opens its source beside the list", () => page.locator(".drawer").first().isVisible())
  await page.keyboard.press("Escape")
  await page.reload()
  await page.getByLabel("What to look for").fill("zzqx")
  await page.keyboard.press("Enter")
  await check("the address follows", () => page.evaluate(() => location.hash.includes("zzqx")))
})
