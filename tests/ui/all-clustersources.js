// Browser test: what the topics on the screen Clusters come from. Tickets are grouped by one of their fields and by the
// subjects of a taxonomy, a group is looked into and left again, and the levels of the tree are gone through.
//
//   ARGUS_DATABASE_URL=memory:// argus demo --team --set sign_in.open=true --addr 127.0.0.1:8767 &
//   node tests/ui/all-clustersources.js http://127.0.0.1:8767 [screenshot-dir]
//
// Needs Node 18+ and Playwright.
const person = require("./lib/person.js")

// Made-up tickets of a help desk, by what they are about.
const TICKETS = {
  refund: ["The refund for my order did not arrive on my card.", "Please check the refund, I sent the parcel back last week.", "I want my refund as money and not as a voucher.", "The refund was smaller than the price of the order."],
  delivery: ["The courier left the parcel in front of the wrong door.", "The delivery is late and the courier does not answer.", "Tracking says that the delivery came, and there is no parcel.", "The courier rang once and took the delivery away again."],
  password: ["The password reset link does not work any more.", "My account is locked after the wrong password.", "I cannot sign in to my account with the new password.", "The account asks for a password that I never set."],
}
const KINDS = Object.keys(TICKETS), TOPIC = ".cl-topic", IN = ".cl-inside"

person(async ({ page, here, open, check, snap, press, button, field, link, pretend, calm, leads, links, post }) => {
  const count = what => page.locator(what).count(), topics = () => page.locator(`${TOPIC} > th > a`).allInnerTexts()
  const rpc = (method, body) => post(`/argus.taxonomies.v1.TaxonomiesService/${method}`, body)
  const from = page.getByRole("group", { name: "Topics come from" })
  for (let n = 0; n < 36; n++) {
    const kind = KINDS[n % 3], text = `${TICKETS[kind][n % 4]} ${TICKETS[kind][(n >> 2) % 4]}`
    await post("/documents", { format: "json", ref: `ticket-${n}`, content: JSON.stringify({ ticket: `T-${1000 + n}`, priority: ["high", "low", "low", "normal"][n % 4], text }) })
  }

  // ---- a field ----
  await open("clusters")
  await check("without a taxonomy it says what subjects need", () => link("make a taxonomy first").isVisible())
  await leads("the way there", link("make a taxonomy first"), /^#\/taxonomies/)
  await check("and what meaning needs", () => link("set up an embedding model").isVisible())
  await press("A field")
  await check("topics can come from a field", () => /by=field&of=/.test(here()), here())
  await field("Field").selectOption({ label: "priority, 3 values" })
  await check("each value is a topic", async () => /priority/.test(here()) && (await topics()).slice(0, 3).sort().join() === "high,low,normal", (await topics()).join())
  await check("there is no number to choose", async () => await count("input[name=topics]") === 0 && await button("Number of topics").count() === 0)
  await snap("01-field")
  await press("Look inside low")
  await check("only the documents of one value", () => page.locator(IN, { hasText: /Only the 18 documents of low, out of \d+/ }).isVisible(), await page.locator(IN).innerText())
  await check("they are grouped anew", async () => /within=field/.test(here()) && await count("input[name=topics]") === 1 && await count(TOPIC) > 1)
  await page.locator("input[name=topics]").fill("2")
  await calm()
  await check("into as many topics as one likes", async () => /topics=2/.test(here()) && await count(TOPIC) === 2, here())
  await snap("02-inside")
  await page.locator(`${TOPIC} a`).first().click()
  await page.locator(".cl-stats").waitFor()
  await check("a topic inside a group is not pinned", async () => await button("Pin to the graph").count() === 0)
  await page.goBack()
  await press("Show all documents")
  await check("the way back to all values", async () => /by=field/.test(here()) && !/within/.test(here()) && await count(IN) === 0, here())
  await page.locator(`${TOPIC} > th > a`).first().click()
  await page.locator(".cl-stats").waitFor()
  await leads("a value leads inside too", link("Look inside"), /within=field/)

  // ---- the subjects of a taxonomy ----
  await rpc("CreateTaxonomy", { name: "Reasons for contact", purpose: "Why customers write", depth: 2, upkeep: "UPKEEP_ASK", author: { kind: "AUTHOR_KIND_HUMAN", id: "Maria Keller" } })
  const drafted = async () => (await rpc("ListTaxonomies", {})).taxonomies?.[0]
  for (let i = 0; i < 80 && !((await drafted())?.filed > 0); i++) await page.waitForTimeout(500)
  await open("clusters")
  await page.reload()
  await check("the subjects come first once there is a taxonomy", async () => await from.locator("button").first().innerText() === "Subjects" && await button("Subjects", from).getAttribute("aria-pressed") === "true")
  await check("a document counts once, and the taxonomy is a click away", () => page.getByText("Each document counts once here").isVisible())
  await leads("the taxonomy", link("See the taxonomy"), /^#\/taxonomies\/tax/)
  await check("the taxonomy can be chosen", async () => /Reasons for contact/.test(await field("Taxonomy").innerText()))
  await field("Taxonomy").selectOption({ index: 0 })
  await snap("03-subjects")
  await press("Shared words")
  await check("topics that argus finds stay a choice", async () => /by=words/.test(here()) && await count("input[name=topics]") === 1, here())
  await press("Subjects")
  await check("and the subjects are back", () => /by=subject/.test(here()), here())
  await page.locator(TOPIC).getByRole("button", { name: /^Look inside/ }).first().click()
  await check("a subject can be looked into", () => /within=subject/.test(here()), here())
  await press("Show all documents")

  // ---- a tree with levels, which is made up here ----
  const deep = await pretend("**/*ClustersService/GetClusters", d => { d.levels = 3 })
  const flows = await pretend("**/*ClustersService/GetClusterLevels", d => {
    d.levels = [{ level: 1, groups: [{ name: "Orders", documents: 24 }, { name: "Accounts", documents: 12 }] }, { level: 2, groups: [{ name: "Refunds", documents: 12 }, { name: "Delivery", documents: 12 }, { name: "Accounts", documents: 12 }] }]
    d.flows = [{ from: 0, to: 0, documents: 12 }, { from: 0, to: 1, documents: 12 }, { from: 1, to: 2, documents: 12 }]
  })
  await open("clusters")
  await page.reload()
  await page.locator("input[name=level]").fill("2")
  await calm()
  await check("a slider goes down the tree", () => /level=2/.test(here()), here())
  await press("Levels")
  await check("a picture shows how the subjects split", () => page.getByText("From the broadest subjects to the narrowest").isVisible())
  await snap("04-levels")
  await page.locator(".pic-heads button").first().click()
  await check("the head of a column sets the level", () => /level=1/.test(here()), here())
  await flows()
  await page.reload()
  await deep()

  // ---- the suggestions, where the groups are given ----
  await open("clusters?look=check&by=field&of=field:priority")
  const low = (await post("/argus.clusters.v1.ClustersService/GetClusters", { view: { by: "BY_FIELD", of: "field:priority" } })).topics[0]
  const split = await pretend("**/*ClustersService/CheckClusters", d => { d.suggestions = [{ advice: "ADVICE_SPLIT", kind: "KIND_TOPIC", id: low.id, name: low.name, reason: "Two kinds of text are in it." }] })
  await page.reload()
  await page.locator(".cl-closer").getByRole("button", { name: "Look inside" }).click()
  await check("a suggestion to split a value leads inside", () => /within=field/.test(here()), here())
  await split()
  await links(() => open("clusters?by=field&of=field:priority"))
})
