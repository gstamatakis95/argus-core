// Browser test: everything a person does with the help on the screen Clusters. What changed is read, suggestions are
// followed, topics are put into groups, a cluster is summed up, and a pattern is read once so that its fields become
// facts for all of its documents. The answers of a language model are made up here, because the demo has none.
//
//   ARGUS_DATABASE_URL=memory:// argus demo --team --set sign_in.open=true --addr 127.0.0.1:8767 &
//   node tests/ui/all-clusterhelp.js http://127.0.0.1:8767 [screenshot-dir]
//
// Needs Node 18+ and Playwright.
const person = require("./lib/person.js")

const USERS = ["amara", "bruno", "chen", "dalia", "emil", "farid", "greta", "hugo", "ines", "jonas", "kavya", "liam"]
// Made-up reports. Those of one kind differ in a few places only.
const REPORTS = {
  signin: n => `Sign-in service report\nAccess denied for user ${USERS[n % 12]}${n} from host edge-${n % 4 + 1}, the password was wrong ${n % 5 + 3} times.\nThe account is locked for ${n % 3 * 15 + 15} minutes.\nThe user can unlock it with a second factor.`,
  payment: n => `Payment gateway report\nThe charge of order ${88000 + n * 31} timed out after ${n * 250} ms at the payment gateway.\nThe checkout stays open and the customer was not charged.\nThe payment is tried again after ${n + 1} minutes.`,
  scan: n => `Firewall report\nThe firewall blocked a port scan from 203.0.113.${n * 9 % 250}.\nThe source tried ${n * 40 + 60} network ports within ${n + 4} seconds.\nIt is on the deny list of the network for ${n % 4 + 1} hours.`,
}
const PATTERN = ".cl-pattern a"

person(async ({ page, here, open, check, snap, press, button, link, field, dialog, says, leads, links, calm, closes, escape, undo, arrives, rpc }) => {
  for (const [kind, text] of Object.entries(REPORTS)) for (let n = 1; n <= 9; n++) await rpc("IngestService/PutDocument", { format: "text", content: text(n), ref: `${kind}-${n}` })
  const shown = text => page.getByText(text).first().isVisible()
  // A language model that is set up: the pages offer it, and it answers what `says` holds for a call.
  const model = async answers => {
    const all = "**/argus.clusters.v1.ClustersService/*"
    await page.route(all, async route => {
      const method = route.request().url().split("/").at(-1), body = route.request().postDataJSON() || {}
      if (body.use_model) {
        const said = answers[method]
        return route.fulfill(said ? { json: await said(body) } : { status: 503, json: { message: "The language model did not answer." } })
      }
      const r = await route.fetch(), d = await r.json()
      if (method === "GetClusters") d.can_name = true
      if (method === "GetCluster") d.can_ask = true
      await route.fulfill({ response: r, json: d }).catch(() => {})   // the page has gone on
    })
    return () => page.unroute(all)
  }
  const plain = (method, change) => async ({ use_model, ...body }) => change(await rpc(`ClustersService/${method}`, body))

  // ---- what changed ----
  await open("clusters?topics=3")
  await press("What changed")
  await check("it counts what came", () => shown(/documents came in the last 7 days/))
  await check("the patterns are new", async () => await page.locator(".cl-closer .tag", { hasText: "New" }).count() >= 3)
  await press("Last day")
  await check("a shorter time", () => shown(/documents came in the last day|documents came in the last 24 hours/))
  await press("Last 30 days")
  await check("a longer time", () => shown(/documents came in the last 30 days/))
  await snap("01-news")
  await leads("a cluster that changed", page.locator(".cl-closer td a").first(), /^#\/clusters\/(topic|pattern)/)
  let end = await model({ GetClusterNews: plain("GetClusterNews", d => ({ ...d, by_model: true, report: "Sign-ins fail more often." })) })
  await page.reload()
  await press("Have a language model report")
  await check("the report of the model says that it is one", async () => await shown("Sign-ins fail more often.") && await shown("By a language model"))
  await end()
  await press("What changed")
  await check("it folds away", async () => !await page.locator(".cl-closer .panel").count())

  // ---- what may be wrong ----
  // Which topics are found depends on the documents that were there at the first look, so the service is asked.
  let few = 2
  while (few < 9 && !(await rpc("ClustersService/CheckClusters", { view: { topics: few } })).suggestions?.some(a => a.advice === "ADVICE_SPLIT")) few++
  await open(`clusters?topics=${few}&look=check`)
  await page.reload()
  const checks = page.locator(".cl-closer .cl-list > li")
  await check("a topic of two things is to be split", async () => (await checks.allInnerTexts()).some(t => /may be more than one/.test(t)))
  await snap("02-check")
  await press("Show one topic more")
  await check("there is one topic more", () => here().includes(`topics=${few + 1}`), here())
  const all = await rpc("ClustersService/GetClusters", { view: { topics: 3 } }), patterns = all.topics.flatMap(t => t.patterns || []), one = patterns[0], two = patterns[1]
  const papers = (await rpc("ClustersService/GetCluster", { view: { topics: 3 }, id: one.id })).listed
  const about = (advice, more) => ({ advice, id: one.id, name: one.name, kind: "KIND_PATTERN", why: "The model looked at them.", ...more })
  let advice = [about("ADVICE_SPLIT", { parts: ["one wording", "another wording"] }), about("ADVICE_JOIN", { other_id: two.id, other_name: two.name }), about("ADVICE_MISFIT", { misfits: papers.slice(0, 2) })]
  end = await model({ CheckClusters: () => ({ suggestions: advice, dropped: 1, by_model: true }) })
  await page.route("**/*ClustersService/CheckClusters", (route, r) => r.postDataJSON().use_model ? route.fallback() : route.fulfill({ json: { suggestions: advice } }))
  await open("clusters?topics=3&look=check")
  await page.reload()
  await press("Have a language model look at them")
  await check("it says what the model dropped", () => shown("The model did not agree with 1 more suggestion"))
  await page.locator(".cl-closer .cl-values button").first().click()
  await check("a misfit opens beside it", () => page.locator(".drawer").isVisible())
  await escape()
  await links(() => open("clusters?topics=3&look=check"))
  await open("clusters?topics=3&look=check")
  await press("Be stricter about patterns")
  await check("the setting is stricter", () => /distance=0.30/.test(here()), here())
  await open("clusters?topics=3&look=check")
  await closes("the dialog to pin two", () => press("Pin the two as one"))
  const early = page.evaluate(() => new Promise(done => new MutationObserver((_, seen) => {
    if (!document.querySelector(".modal [name=name]")) return
    seen.disconnect()
    document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }))
    done()
  }).observe(document.body, { childList: true, subtree: true })))
  await press("Pin the two as one")
  await early
  await check("Escape closes it at the moment the form appears", async () => !await dialog.count())
  await page.route("**/*ClustersService/GetCluster", () => {})   // no answer
  await press("Pin the two as one")
  await dialog.waitFor()
  await escape()
  await check("it closes while the cluster is still being read", async () => !await dialog.count())
  await page.unroute("**/*ClustersService/GetCluster")
  await press("Pin the two as one")
  await field("Name").fill("Reports of two services")
  await press("Pin to the graph", dialog)
  await says("Pinned")
  await check("the pin has the documents of both", async () => (await rpc("ClustersService/GetClusters", {})).pins[0].documents === 18)
  await press("Unpin Reports of two services")
  await press("Unpin the cluster", dialog)
  await says("Unpinned")
  await press("Pin it without them")
  await field("Name").fill("Reports without two")
  await press("Pin to the graph", dialog)
  await says("Pinned")
  const pin = async () => (await rpc("ClustersService/GetClusters", {})).pins[0]
  await check("the pin has two documents less", async () => (await pin()).documents === 7 && (await pin()).left_out === 2)
  advice = [about("ADVICE_MISFIT", { misfits: papers.slice(2, 3), pin_id: (await pin()).id })]
  await page.reload()
  await press("Take them out of the pin")
  await says("Taken out of the pinned cluster")
  await check("another one less", async () => (await pin()).documents === 6)
  advice = []
  await page.reload()
  await check("nothing wrong is said too", () => shown("Nothing looks wrong"))
  await page.unroute("**/*ClustersService/CheckClusters")
  await end()
  await rpc("ClustersService/UnpinCluster", { pin_id: (await pin()).id })
  let down = true
  await page.route("**/*ClustersService/CheckClusters", route => down ? route.fulfill({ status: 400, json: { message: "Not now." } }) : route.continue())
  await page.reload()
  await says("Not now.")
  down = false
  await press("Try again")
  await check("it tries again", async () => !await button("Try again").count())
  await page.unroute("**/*ClustersService/CheckClusters")

  // ---- groups by one's own words ----
  const topicWords = [...new Set((await rpc("ClustersService/GetClusters", { view: { topics: 12 } })).topics.map(t => (t.words || [])[0]).filter(Boolean))]
  let wish = ""
  for (const word of topicWords.slice(1)) {
    if (wish) break
    const two = `${topicWords[0]}, ${word}`, r = await rpc("ClustersService/RegroupClusters", { view: { topics: 12 }, wish: two })
    if (r.groups?.length === 2 && r.rest?.length) wish = two
  }
  await open("clusters?topics=12&look=groups")
  await page.reload()
  await field("How to group the topics").fill(wish)
  await press("Group by these words")
  await check("each word is a group, and the rest is said", async () => await page.locator(".cl-closer .cl-list > li").count() === 3 && await shown("In no group"))
  await snap("03-groups")
  await links(async () => {
    await open("clusters?topics=12&look=groups")
    await field("How to group the topics").fill(wish)
    await press("Group by these words")
    await page.locator(".cl-closer .cl-list").waitFor()
  })
  end = await model({ RegroupClusters: async ({ view }) => {
    const d = await rpc("ClustersService/GetClusters", { view }), part = t => ({ id: t.id, name: t.words[0], documents: t.documents })
    return { view: d.view, by_model: true, groups: [{ name: "Outside attacks", summary: "Somebody tries to get in.", documents: d.topics[0].documents + d.topics[1].documents, topics: d.topics.slice(0, 2).map(part) }], rest: d.topics.slice(2).map(part) }
  } })
  await open("clusters?topics=12&look=groups")
  await page.reload()
  await field("How to group the topics").fill("by who causes it")
  await press("Let a language model group them")
  await check("the model makes a group", () => shown("Somebody tries to get in."))
  await press("Pin the group Outside attacks")
  await check("the group gives the pin its name", async () => await field("Name", dialog).inputValue() === "Outside attacks")
  await press("Pin to the graph", dialog)
  await says("Pinned")
  await check("a group is one pinned topic", async () => (await pin()).documents > 10 && (await pin()).kind === "KIND_TOPIC")
  await end()
  await rpc("ClustersService/UnpinCluster", { pin_id: (await pin()).id })

  // ---- one pattern, summed up ----
  await open("clusters")
  await page.reload()
  await page.locator(PATTERN, { hasText: "Access denied" }).first().click()
  await press("Sum it up")
  await check("it says what can be counted", () => shown(/^9 documents came in/))
  const pattern = here().slice(2)
  const explained = { by_model: true, about: "People are locked out.", cause: "Wrong passwords.", next: ["Look at the hosts"], read: papers.slice(0, 1), points: ["9 documents came in."] }
  const answers = { ExplainCluster: () => explained }
  end = await model(answers)
  await page.reload()
  await press("Have a language model explain it")
  await check("the model says more", async () => await shown("People are locked out.") && await shown("Wrong passwords.") && await shown("Look at the hosts"))
  await snap("04-explained")
  await page.locator(".cl-explained .cl-values button").first().click()
  await check("what the model read opens", () => page.locator(".drawer").isVisible())
  await escape()

  // ---- facts from the pattern ----
  await press("Pin it first")
  await field("Name").fill("Locked accounts")
  await press("Pin to the graph", dialog)
  await says("Pinned")
  await check("it can be read now", () => button("Read the pattern").isVisible())
  await press("Let a language model name the fields")
  await says("The language model did not answer.")
  await end()
  await page.reload()
  const row = page.locator(".cl-docs li").first()
  await row.getByRole("button", { name: /does not belong here$/ }).click()
  await says("Taken out of the pinned cluster")
  await check("the row says so", () => row.getByText("Taken out").isVisible())
  await undo()
  await check("undone, it belongs again", () => row.getByRole("button", { name: /does not belong here$/ }).isVisible())
  await row.getByRole("button", { name: /does not belong here$/ }).click()
  await row.getByRole("button", { name: /^Put .* back$/ }).click()
  await says("Put back")
  await press("Read the pattern")
  await says("Read. Check the fields")
  await check("the fields open", () => /^#\/records\/knd_/.test(here()), here())
  const kind = here().slice(2)
  await check("it says where they come from", async () => await shown("Read from a pattern of texts") && await shown("Not in the graph yet."))
  await check("a field has a name and its values", () => page.locator(".rec-map tbody tr", { hasText: "user" }).first().isVisible())
  await snap("05-fields")
  await press("Put it into the graph")
  await says("On")
  const facts = async () => (await rpc("KnowledgeService/ListFacts", { limit: 200, state: "all" })).items.filter(f => (f.evidence || []).some(e => /password was wrong/.test(e.quote)))
  await check("the documents gave facts, with their words", async () => (await facts()).length > 0)
  await open("clusters")
  await leads("the pin", link("See its fields"), /^#\/records\/knd_/)
  await open(pattern)
  await leads("the pattern", link("See the fields"), /^#\/records\/knd_/)
  await closes("the question to read again", () => press("Read it again"))
  await press("Read it again")
  await press("Read it again", dialog)
  await says("Read. Check the fields")
  await check("it has new fields", () => /^#\/records\/knd_/.test(here()) && here().slice(2) !== kind, here())
  await page.locator("[name=name]").fill("Locked account")
  await press("Save and put it into the graph")
  await says("Saved")
  await check("saving puts it into the graph", () => button("Take it out of the graph").isVisible())

  // ---- the sources of a fact that are alike ----
  const known = (await rpc("KnowledgeService/ListFacts", { limit: 200, state: "live" })).items.find(f => f.evidence_count > 0)
  await page.route("**/*.KnowledgeService/GetFact", async route => {
    const r = await route.fetch(), d = await r.json()
    d.evidence = papers.slice(0, 4).map(p => ({ ...d.evidence[0], doc_id: p.id }))
    await route.fulfill({ response: r, json: d })
  })
  await open(`item/fact/${known.id}`)
  await check("a fact says that its sources are alike", () => shown("4 of 4 sources"))
  await snap("06-alike")
  await leads("their pattern", page.locator(".cl-parts a").first(), /^#\/clusters\/pattern/)

  // ---- somebody who only reads, and a phone ----
  const reader = await arrives("Lena Fischer")
  await reader.open("clusters?topics=3&look=groups")
  await reader.field("How to group the topics").fill("payment")
  await reader.press("Group by these words")
  await reader.page.locator(".cl-closer .cl-list").waitFor()
  await check("who only reads is offered no pin of a group", async () => !await reader.button(/^Pin the group/).count())
  await reader.open(pattern)
  await reader.page.locator(".cl-docs").waitFor()
  await check("and no change of a pattern", async () => !await reader.page.locator(".cl-facts button, .cl-docs .btn").count())
  const phone = await arrives("Maria Keller", { viewport: { width: 390, height: 844 } })
  for (const at of ["clusters?look=news", "clusters?look=check&topics=1", pattern]) {
    await phone.open(at)
    await phone.page.locator(".cl-text, .cl-docs").first().waitFor()
    await check(`${at.slice(0, 22)} fits a phone`, () => phone.page.evaluate(() => document.documentElement.scrollWidth <= innerWidth))
  }
}, { fine: /status of [45]/ })
