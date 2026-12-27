// Browser test: what a person does in one go, over many screens: a queue with the keyboard alone, the same screens as
// somebody who may only look, a day's work on a phone, and a walk that uses whatever is there in an order of chance.
//
//   ARGUS_DATABASE_URL=memory:// argus demo --team --set sign_in.open=true --addr 127.0.0.1:8767 &
//   node tests/ui/all-combined.js http://127.0.0.1:8767 [screenshot-dir]
//
// UI_SEED repeats a walk, and UI_STEPS makes it longer. The seed of a walk is in its output.
const person = require("./lib/person.js")

const SCREENS = ["overview", "ask", "entities", "facts", "graph", "timeline", "sources", "live", "ontology", "glossary", "merge", "standards", "reasoner",
  "inbox", "alerts", "discussions", "review", "review?tab=suggestions", "review?tab=conflicts", "review?tab=schema", "proposals", "automations", "quality",
  "trust", "tests", "history", "people", "connect", "guidance"]

// ---- the keyboard alone ----
async function keyboard({ page, here, open, settled, says, check, get }) {
  const key = async k => {
    await settled()
    await page.keyboard.press(k)
  }
  // Goes on with Tab until the control with these words has the focus.
  const reach = async words => {
    const focused = () => page.evaluate(() => (document.activeElement.innerText || document.activeElement.getAttribute("aria-label") || "").trim())
    for (let i = 0; i < 120; i++) {
      if (words.test(await focused())) return true
      await page.keyboard.press("Tab")
    }
    return false
  }
  await open("overview")
  await key("/")
  await page.keyboard.type("juniper")
  await page.locator(".search .results a").first().waitFor()
  await key("Enter")
  await check("the search leads to a hit", () => here().length > "#/overview".length && !here().startsWith("#/overview"))

  await open("review?kind=fact")
  const cards = page.locator(".next")
  await cards.first().waitFor()
  for (const [k, said, verdict] of [["a", "Accepted", "ACCEPTED"], ["x", "Rejected", "REJECTED"], ["a", "Accepted", "ACCEPTED"]]) {
    await page.reload()
    await cards.first().waitFor()
    const { items } = await get("/ui/team/queue?limit=15&order=active&kind=fact")
    await key("j")
    await key(k)
    await says(said)
    await check(`${k} on the second card is ${verdict.toLowerCase()}`, async () => (await get(`/ui/facts/${items[1].id}`)).review === verdict)
    await check("and the first card still waits", async () => (await get(`/ui/facts/${items[0].id}`)).review === "UNREVIEWED")
  }
  await check("Undo is reached with Tab", () => reach(/^Undo$/))
  await key("Enter")
  await says("Undone")
  await key("o")
  await check("o opens the current card", () => here().startsWith("#/item/fact/"), here())

  await open("entities")
  await check("Add entity is reached with Tab", () => reach(/^Add entity$/))
  await key("Enter")
  await page.locator(".modal").waitFor()
  await settled()
  await check("the focus is in the dialog", () => page.evaluate(() => !!document.activeElement.closest(".modal")))
  for (let i = 0; i < 25; i++) await page.keyboard.press("Tab")
  await check("and Tab stays in it", () => page.evaluate(() => !!document.activeElement.closest(".modal")))
  await key("Escape")
  await check("the focus is back on Add entity", () => page.evaluate(() => /Add entity/.test(document.activeElement.innerText)))
}

// ---- somebody who may only look ----
async function looks({ arrives, service, check, get }) {
  const lena = await arrives("Lena Fischer"), api = service("Lena Fischer"), { page } = lena
  const [fact] = (await get("/ui/facts?limit=1&review=UNREVIEWED")).items, refused = /40[13]/
  const [client, other] = (await get("/ui/entities?limit=2")).items
  const writes = {
    "accept a fact": () => api.post("/review/tags", { kind: "fact", id: fact.id, review: "ACCEPTED", reviewer: "Lena Fischer" }),
    "rename an entity": () => api.patch(`/ui/entities/${client.id}`, { name: "Hers", reviewer: "Lena Fischer" }),
    "merge two entities": () => api.post("/ui/entities/merge", { target: client.id, sources: [other.id], reviewer: "Lena Fischer" }),
    "change the ontology": () => api.post("/ontology/ops", { ops: [{ op: "add_class", label: "hers", definition: "", parent: null, aliases: [] }], reviewer: "Lena Fischer", rationale: "" }),
  }
  for (const [what, write] of Object.entries(writes)) {
    await check(`a viewer cannot ${what}`, await write().then(() => false, e => refused.test(e.message)))
  }
  for (const screen of SCREENS) {
    await lena.open(screen)
    await check(`a viewer reads ${screen}`, async () => !/Could not load this|Could not reach the service/.test(await page.locator(".page").innerText()))
  }
  await lena.open("review?kind=fact")
  await page.locator(".next, .empty").first().waitFor()
  await lena.settled()
  await page.keyboard.press("a")
  await lena.calm()
  await check("the key a accepts nothing", async () => !await page.locator(".toast", { hasText: /^Accepted/ }).count())
  await check("the fact is as it was", async () => (await get(`/ui/facts/${fact.id}`)).review === "UNREVIEWED")
  await page.context().close()
}

// ---- a phone ----
async function phone({ arrives, check, get }) {
  const her = await arrives("Maria Keller", { viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true }), { page } = her
  const wide = () => page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)
  for (const screen of SCREENS) {
    await her.open(screen)
    await check(`${screen} is not wider than a phone`, async () => await wide() <= 1, `${await wide()} px too wide`)
  }
  await her.open("review?kind=fact")
  await page.locator(".next").first().waitFor()
  const [first] = (await get("/ui/team/queue?limit=15&order=active&kind=fact")).items
  await page.locator(".next").first().getByRole("button", { name: "Accept" }).tap()
  await her.says("Accepted")
  await check("a tap accepts", async () => (await get(`/ui/facts/${first.id}`)).review === "ACCEPTED")
  await her.undo()
  await check("and a tap takes it back", async () => (await get(`/ui/facts/${first.id}`)).review === "UNREVIEWED")
  await her.open("entities")
  await her.button("Add entity").tap()
  await her.dialog.waitFor()
  await check("a dialog fits", async () => {
    const box = await her.dialog.boundingBox()
    return box.x >= 0 && box.x + box.width <= 391
  })
  await her.field("Name", her.dialog).fill("Made on a phone")
  await her.field(/^Class/, her.dialog).selectOption({ label: "account" })
  await her.dialog.getByRole("button", { name: "Add entity" }).tap()
  await check("what is made on a phone is there", async () => (await get("/ui/entities?q=Made on a phone")).items.length === 1)
  await page.context().close()
}

// ---- a walk of chance ----
// The same numbers for the same seed, so that a walk that found something can be walked again.
function chance(seed) {
  let n = seed
  return max => {
    n = (Math.imul(n, 1664525) + 1013904223) >>> 0
    return Math.floor(n / 2 ** 32 * max)
  }
}

// Uses one control: types into a field, chooses from a list, or clicks.
async function use(control, page, pick) {
  const kind = await control.evaluate(e => e.tagName === "INPUT" && /^(checkbox|radio|file)$/.test(e.type) ? e.type : e.tagName)
  const text = ["juniper", "", "2024-03-01", "12", "<b>x</b>"][pick(5)]
  if (kind === "file") return
  if (kind === "SELECT") return control.selectOption({ index: pick(await control.locator("option:not([disabled])").count()) }, { timeout: 400 })
  if (kind !== "INPUT" && kind !== "TEXTAREA") return control.click({ timeout: 400 })
  await control.pressSequentially(text, { timeout: 400 })
  await page.keyboard.press(["Enter", "Tab", "Escape"][pick(3)])
}

async function walk({ arrives, check, open }) {
  const seed = Number(process.env.UI_SEED) || 20261227, steps = Number(process.env.UI_STEPS) || 150, pick = chance(seed)
  const him = await arrives("George"), { page } = him, trail = []
  page.on("dialog", d => d.dismiss())
  const broken = []
  page.on("response", r => r.status() >= 500 && broken.push(`${r.status()} ${r.url()} after ${trail.slice(-4).join(", ")}`))
  page.on("pageerror", e => broken.push(`${e.message} after ${trail.slice(-4).join(", ")}`))
  for (let i = 0; i < steps; i++) {
    if (i % 12 === 0) await him.open(SCREENS[pick(SCREENS.length)])
    const top = await page.locator(".modal, .drawer").count() ? ":is(.modal, .drawer)" : "#root"
    const controls = page.locator(`${top} :is(button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea, summary, a[href^='#']):visible`)
    // the list of keys has no control of its own
    if (!await controls.count()) await page.keyboard.press("Escape")
    const at = pick(await controls.count() || 1), control = controls.nth(at)
    trail.push(`${him.here()} ${(await control.evaluate(e => (e.getAttribute("aria-label") || e.innerText || e.placeholder || e.tagName).trim().slice(0, 30), null, { timeout: 400 }).catch(() => "gone"))}`)
    await use(control, page, pick).catch(() => trail.push("could not"))
    await page.waitForTimeout(40)
    const blank = !(await page.locator("#root").innerText()).trim()
    if (blank) broken.push(`nothing on the screen after ${trail.slice(-4).join(", ")}`)
    if (broken.length > 4) break
  }
  const missed = trail.filter(t => t === "could not").length
  await check(`${steps} steps of seed ${seed} broke nothing, ${missed} found nothing to use`, !broken.length, `\n     ${broken.join("\n     ")}`)
  for (const screen of SCREENS) {
    await him.open(screen)
    await check(`${screen} still opens after them`, async () => !/Could not load this|There is no such screen/.test(await page.locator(".page").innerText()))
  }
  await page.context().close()
  await open("overview")
}

person(async all => {
  for (const part of [keyboard, looks, phone, walk]) {
    console.log(`     ${part.name}`)
    await part(all)
  }
}, { fine: /status of 4/ })
