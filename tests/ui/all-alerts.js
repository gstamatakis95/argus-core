// Browser test: every control of the alerts that their own suite leaves out: the keys, an end date that is wrong in both
// ways, a fact that was ended by mistake, the settings on the right, the whole list at once, and the strip of an entity.
//
//   ARGUS_DATABASE_URL=memory:// argus demo --team --set sign_in.open=true --domain temporal --addr 127.0.0.1:8767 &
//   node tests/ui/all-alerts.js http://127.0.0.1:8767 [screenshot-dir]
const person = require("./lib/person.js")

const A = "AlertsService/"
const list = (rpc, state, more) => rpc(`${A}ListAlerts`, { state, ...more }).then(r => r.alerts)

// ---- the keyboard ----
async function keys({ page, here, open, calm, check, rpc }) {
  const all = (await list(rpc)), current = () => page.locator(".alert.current").getAttribute("data-alert")
  const key = async k => {
    await page.keyboard.press(k)
    await calm()
  }
  await open("alerts")
  await calm()
  await key("j")
  await key("ArrowDown")
  const third = await current()
  await key("k")
  await check("k goes one up", async () => await current() !== third)
  await key("ArrowUp")
  await key("ArrowUp")
  await check("and stops at the first", async () => await current() === all[0].id)
  await key("o")
  await check("o opens the entity", () => here() === `#/entities/${all[0].payload.entity.id}`)
  await page.goBack()
  await page.locator(".alert").first().waitFor()
  await calm()
  await key("j")
  const chosen = await current()
  await key("e")
  await check("e marks the selected one as done", async () => (await list(rpc, "done")).some(a => a.id === chosen))
  await check("and the next one is selected", async () => await current() !== chosen && await page.locator(".alert.current").count() === 1)
}

// ---- the buttons of a card ----
async function cards({ page, here, open, links, calm, escape, press, says, check, rpc, service }) {
  const card = event => page.locator(".alert", { has: page.locator(".ev", { hasText: event }) }).first()
  await Promise.all((await list(rpc, "done")).map(a => rpc(`${A}SetState`, { id: a.id, state: "open" })))
  await open("alerts")
  await page.reload()
  const soon = card("Ends soon"), id = await soon.getAttribute("data-alert"), fact = (await list(rpc)).find(a => a.id === id).fact_id
  await person.bar.alert(soon)
  await press("It still holds", soon)
  await press("Cancel", soon)
  await check("Cancel leaves the end as it is", async () => !await soon.locator(".extend").count())
  await press("It still holds", soon)
  await soon.getByLabel(/It holds until/).check()
  await check("an end needs a day", () => soon.getByRole("button", { name: "Keep it current" }).isDisabled())
  await soon.getByLabel("It has no end date").check()
  await check("no end needs none", () => soon.getByRole("button", { name: "Keep it current" }).isEnabled())
  await soon.getByLabel("New end date").fill("2031-05-06")
  await check("typing a day chooses the end", () => soon.getByLabel(/It holds until/).isChecked())
  await press("Keep it current", soon)
  await says("Kept as current until 6 May 2031")
  await check("the fact ends on the new day", async () => (await rpc("KnowledgeService/GetFact", { id: fact })).valid_to.startsWith("2031-05-06"))

  // A later call says again what an account had denied, which ends the denial.
  const denied = (await rpc("KnowledgeService/ListFacts", { limit: 500 })).items.filter(f => f.assertion_status === "negated" && f.state === "committed" && f.subject.name === "Lumen Freight")
    .sort((a, b) => a.valid_from.localeCompare(b.valid_from))[0]
  const doc = await rpc("IngestService/PutDocument", { format: "transcript_json", ref: "all-alerts", title: "A later call", content: { id: "all-alerts", date: new Date().toISOString().slice(0, 10), title: "A later call", turns: [{ speaker: "Dana Agent", role: "agent", text: `${denied.subject.name} uses ${denied.object.name}.` }] } })
  await rpc("ExtractionService/StartPopulation", { document_ids: [doc.id || doc.doc_id] })
  await rpc(`${A}Scan`, {})
  const wrong = (await list(rpc)).find(a => a.event === "retired" && a.payload.link_id), late = page.locator(`[data-alert="${wrong.id}"]`)
  await page.reload()
  await person.bar.alert(late)
  await press("It is still true", late)
  await says("The fact is current again")
  await check("the ended fact is current again", async () => (await rpc("KnowledgeService/GetFact", { id: wrong.fact_id })).state === "committed")

  // where each button of an alert leads
  const about = page.locator(".alert", { has: page.locator("footer", { hasText: "Decide which is right" }) }).first()
  await links(async () => {
    await open("alerts")
    await person.bar.alert(about)
  }, about.locator("footer"))

  // a colleague gives a watched account another name
  const account = wrong.payload.entity.id, name = `${wrong.payload.entity.name} Group`
  await service("Priya Nair")("KnowledgeService/EditEntity", { id: account, name })
  await rpc(`${A}Scan`, {})
  await page.reload()
  const renamed = card("Renamed")
  await renamed.locator("button.quote, .say").first().waitFor()
  await renamed.getByRole("link", { name }).first().click()
  await check("the new name leads to the account", () => here() === `#/entities/${account}`)
  await open("alerts")
  await person.bar.alert(page.locator(".alert:has(button.quote)").first())
  await page.locator(".alert.current button.quote").click()
  await check("the words open in their source", () => page.locator(".drawer").isVisible())
  await escape()

  const other = page.locator(".alert").first(), hidden = await other.getAttribute("data-alert")
  await person.bar.alert(other)
  await press("Snooze", other)
  await says("Hidden for 1 day")
  await check("it is gone until tomorrow", async () => (await list(rpc, "snoozed")).some(a => a.id === hidden))
  await calm()
}

// ---- the settings on the right ----
async function settings({ page, open, calm, field, press, says, check, rpc, links }) {
  const watches = () => rpc(`${A}ListWatches`, {}).then(r => r.watches), prefs = () => rpc(`${A}GetPrefs`, {})
  await open("alerts")
  const known = new Set((await watches()).map(w => w.target_id)), e = (await rpc("KnowledgeService/ListEntities", { limit: 200 })).items.find(x => !known.has(x.id) && x.class === "account")
  await field("Watch another entity").fill(e.name)
  await page.locator(".watch-add .results a").first().click()
  await says(`Watching ${e.name}`)
  const scope = field(`What to be told about ${e.name}`)
  await scope.selectOption("key")
  await check("the list narrows a watch", async () => (await watches()).find(w => w.target_id === e.id).scope === "key")
  for (const [label, name] of [[/a fact I confirmed or edited/, "reviewed"], [/something assigned to me/, "assigned"], [/contradictions and end dates in the classes I own/, "owned"]]) {
    const before = (await prefs())[name]
    await page.locator(".prefs").getByLabel(label).click()
    await check(`the choice ${name} is kept`, async () => (await prefs())[name] !== before)
    await calm()
  }
  await open(`entities/${e.id}`)
  await press(/^Watching/)
  await page.getByRole("link", { name: "My alerts" }).click()
  await check("My alerts leads to the alerts", () => page.locator(".alerts-page").isVisible())
  await links(() => open("alerts"))
}

// ---- the whole list, and the strip on the page of an entity ----
async function lists({ page, here, open, press, pretend, dialog, says, closes, links, check, rpc }) {
  await Promise.all((await list(rpc, "done")).map(a => rpc(`${A}SetState`, { id: a.id, state: "open" })))
  const one = (await list(rpc)).find(a => a.payload.entity), entity = one.payload.entity.id
  await page.route(`**${A}ListAlerts`, async route => {
    if (!route.request().postDataJSON().entity_id) return route.continue()
    const r = await route.fetch(), d = await r.json()
    route.fulfill({ response: r, json: { ...d, alerts: Array.from({ length: 6 }, () => d.alerts[0]).filter(Boolean) } })
  })
  const strip = page.locator(".alert-strip")
  await open(`entities/${entity}`)
  await strip.waitFor()
  await check("the strip shows four and says how many more", async () => await strip.locator("time").count() === 4 && /and 2 more/.test(await strip.innerText()))
  await strip.getByRole("link", { name: "and 2 more" }).click()
  await check("the rest is among the alerts", () => here() === "#/alerts")
  await page.goBack()
  await strip.getByRole("link", { name: "See all alerts" }).click()
  await check("so are all of them", () => here() === "#/alerts")
  await page.unroute(`**${A}ListAlerts`)
  await open(`entities/${entity}`)
  await page.reload()
  await strip.locator("a.grow").first().click()
  await check("an alert of the strip opens", () => here().startsWith("#/alerts/alr_"))
  await open(`entities/${entity}`)
  await strip.locator("time").first().waitFor()
  const left = await strip.locator("time").count()
  await press("Done", strip)
  await says("Done")
  await check("Done takes it off the strip", async () => await strip.locator("time").count() === left - 1)

  await open("alerts")
  await press("Mark all read")
  await check("nothing is unread", async () => (await rpc(`${A}Count`, {})).unread === 0)
  await press("Check now")
  await says("Nothing new since the last check")
  const later = await pretend(`**${A}Count`, d => ({ ...d, latest: [{ id: "alr_later", title: "Something changed" }, ...d.latest] }))
  await press("Check now")
  await says("1 new alert")
  await later()
  const long = "very long words ".repeat(400), ends = [await pretend(`**${A}ListAlerts`, d => d.alerts.forEach(a => { if (a.payload.before) a.payload.before.value = long })),
    await pretend("**/*.TeamService/GetInbox", d => ({ ...d, notifications: [{ id: "n", actor: "Ben Ito", text: long, link: "#/facts", read: false, created_at: "2026-12-01T00:00:00Z" }] }))]
  for (const [screen, what] of [["inbox", ".notes a"], ["alerts", ".alert .val"]]) {
    await open(screen)
    await check(`a long text is cut in ${screen}, with the whole of it in the title`, async () => {
      const cut = await page.locator(`${what}[title*="very long"], ${what} [title*="very long"]`).allInnerTexts()
      return cut.length > 0 && cut.every(t => t.length < 300)
    })
  }
  await page.evaluate(text => import("./app/js/ui.js").then(ui => ui.toast(text)), long)
  await check("and in a message at the bottom", async () => (await page.locator(".toast", { hasText: "very long" }).innerText()).length <= 300)
  for (const end of ends) await end()
  await open("alerts")
  await closes("marking all as done", () => press("Mark these done"))
  await press("Mark these done")
  await press("Mark as done", dialog)
  await says("All done")
  await check("the list is empty", () => page.getByText("You are all caught up").isVisible())

  // nobody is on the team yet
  await page.route("**/*.TeamService/GetMe", async route => {
    const r = await route.fetch()
    route.fulfill({ response: r, json: { ...await r.json(), setup: true, member: false } })
  })
  await page.route(`**${A}ListAlerts`, route => route.fulfill({ json: { alerts: [], member: false, watches: 0, counts: { done: 0, snoozed: 0, unread: 0, open: { all: 0, change: 0, contradiction: 0, expiry: 0 } } } }))
  await page.reload()
  await links(() => open("alerts"))
}

person(async all => {
  for (const part of [keys, cards, settings, lists]) {
    console.log(`     ${part.name}`)
    await part(all)
  }
}, { as: "George" })
