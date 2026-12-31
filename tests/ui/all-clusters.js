// Browser test: everything a person does on the screen Clusters. Security events come in, the settings of the view change
// how they are grouped, a pattern is read and pinned to the graph, a new event is added to it, and it is unpinned.
//
//   ARGUS_DATABASE_URL=memory:// argus demo --team --set sign_in.open=true --addr 127.0.0.1:8767 &
//   node tests/ui/all-clusters.js http://127.0.0.1:8767 [screenshot-dir]
//
// Needs Node 18+ and Playwright.
const person = require("./lib/person.js")

const USERS = ["amara", "bruno", "chen", "dalia", "emil", "farid", "greta", "hugo", "ines", "jonas", "kavya", "liam"]
const user = n => `${USERS[n % USERS.length]}${n}`
// The made-up events, by kind. Those of one kind differ in a few places only.
const EVENTS = {
  signin: n => `Sign-in service, event ${41000 + n * 17}\nAccess denied for user ${user(n)} from 10.4.${n}.${n * 7 % 250}, the password was wrong ${n % 5 + 3} times.\nThe account is locked for ${n % 3 * 15 + 15} minutes.\nThe user can unlock it with a second factor.`,
  payment: n => `Exception in thread "worker-${n}" java.net.SocketTimeoutException: Read timed out after ${n * 250} ms\n  at com.example.payments.GatewayClient.charge(GatewayClient.java:118)\n  at com.example.payments.RetryPolicy.run(RetryPolicy.java:54)\n  at com.example.orders.Checkout.submit(Checkout.java:${201 + n % 2})\nOrder ${88000 + n * 31} was not charged.`,
  refund: n => `Exception in thread "worker-${n}" java.lang.IllegalStateException: Refund ${5100 + n * 13} is larger than the charge\n  at com.example.payments.RefundService.check(RefundService.java:77)\n  at com.example.payments.RefundService.refund(RefundService.java:41)\n  at com.example.orders.Returns.accept(Returns.java:${90 + n % 2})\nThe refund was not paid out.`,
  scan: n => `Firewall edge-${n % 3 + 1} blocked a port scan\nSource 203.0.113.${n * 9 % 250} tried ${n * 40 + 60} ports within ${n + 4} seconds.\nThe source is on the deny list for ${n % 4 + 1} hours, and the network team was told.`,
}
const NOTES = [
  "Somebody guessed passwords all night. Most accounts were locked by the sign-in service, and two people asked how to get back in.",
  "We should ask for a second factor at every sign-in, because a stolen password alone still opens an account.",
  "Customers tell us the checkout hangs when the payment gateway is slow. The order stays open and nothing is charged.",
  "The network team wants the firewall to keep a source that scans ports on the deny list for a week.",
]
const TOPIC = ".cl-topic", PATTERN = ".cl-pattern"

person(async ({ page, here, open, check, snap, press, button, link, field, dialog, says, closes, escape, leads, links, pretend, calm, arrives, rpc }) => {
  const add = (content, ref) => rpc("IngestService/PutDocument", { format: "text", content, ref })
  for (const [kind, text] of Object.entries(EVENTS)) for (let n = 1; n <= 9; n++) await add(text(n), `${kind}-${n}`)
  for (const [n, text] of NOTES.entries()) await add(text, `note-${n}`)
  const count = what => page.locator(what).count()
  const slide = async (name, value) => {
    await page.locator(`input[name=${name}]`).fill(String(value))
    await calm()
  }

  // ---- the settings ----
  await open("clusters")
  await check("it shows topics and patterns", async () => await count(TOPIC) > 1 && await count(PATTERN) >= 4)
  await check("the patterns are the four kinds of event", async () => {
    const names = await page.locator(`${PATTERN} a`).allInnerTexts()
    return ["Access denied for user […]", "SocketTimeoutException", "IllegalStateException", "port"].every(w => names.some(n => n.includes(w)))
  }, (await page.locator(PATTERN).allInnerTexts()).join(" | "))
  await snap("01-clusters")
  await slide("topics", 4)
  await check("the slider sets the number of topics", async () => /topics=4/.test(here()) && await count(TOPIC) === 4, here())
  await press(/^Use the suggested/)
  await check("the suggested number comes back", () => !/topics=/.test(here()), here())
  await slide("distance", 0.05)
  await check("a strict setting breaks patterns up", async () => /distance=0.05/.test(here()) && !(await page.locator(PATTERN).allInnerTexts()).some(t => /\t9\t|\n9\n/.test(t)))
  await slide("distance", 0.4)
  await field("Fewest documents in a pattern").fill("10")
  await page.keyboard.press("Tab")
  await check("a pattern needs so many documents", async () => /min=10/.test(here()) && await count(PATTERN) === 0)
  await field("Fewest documents in a pattern").fill("2")
  await page.keyboard.press("Tab")
  await check("the patterns are back", async () => await count(PATTERN) >= 4)
  await page.getByText("How to read this").click()
  await check("it says how to read the measures", () => page.getByText("compare a topic with topics").isVisible())

  // ---- the pictures ----
  const map = page.locator(".cmap-frame"), picked = page.locator(".cl-picked"), circles = page.locator(".cmap-topic")
  const place = () => map.locator("svg > g").getAttribute("transform"), now = label => page.locator(`.choice[aria-label="${label}"] .now`).innerText()
  await open("clusters?topics=3")
  await page.reload()
  await check("the map has a circle for each topic, with its patterns inside", async () => await circles.count() === 3 && await count(".cmap-pattern") >= 4)
  await circles.first().focus()
  await page.keyboard.press("Enter")
  await check("a circle can be picked with the keys", async () => /on=topic/.test(here()) && await picked.getByText("Has the most in common with").isVisible())
  const first = await picked.locator("h3").innerText()
  await check("what is picked has its growth and its measures", async () => await picked.locator(".pic-spark").count() === 1 && await picked.locator("dd").count() === 3)
  await snap("05-map")
  await picked.locator(".cl-near button").first().click()
  await check("the closest topic can be picked from there", async () => await picked.locator("h3").innerText() !== first)
  const whole = await place()
  await press("Zoom in")
  await check("the map comes closer", async () => await place() !== whole)
  const box = await map.boundingBox(), middle = [box.x + box.width / 2, box.y + box.height / 2], near = await place()
  await page.mouse.move(...middle)
  await page.mouse.down()
  await page.mouse.move(middle[0] + 60, middle[1] + 30, { steps: 4 })
  await page.mouse.up()
  await check("it can be dragged, which picks nothing", async () => await place() !== near && await picked.locator("h3").innerText() !== first)
  await press("Zoom out")
  await press("Whole map")
  await check("and seen as a whole again", async () => await place() === whole)
  await page.mouse.move(...middle)
  await page.keyboard.down("Control")
  await page.mouse.wheel(0, -200)
  await page.keyboard.up("Control")
  await check("the wheel zooms with Ctrl held", async () => await place() !== whole)
  await press("Whole map")
  await field("Shade shows").selectOption({ label: "How clearly apart" })
  await check("the shade shows a measure, and says which", async () => /tone=apart/.test(here()) && await page.locator(".cmap").getByText("1, clearly apart").isVisible())
  await field("Shade shows").selectOption({ label: "Nothing" })
  await page.locator(".cmap-topic:not(.leaf):not(.on)").or(page.locator(".cmap-topic.on:not(.leaf)")).first().focus()
  if (!await page.locator(".cmap-topic.on:not(.leaf)").count()) await page.keyboard.press("Enter")
  await press("Look inside on the map")
  await check("the map shows what is inside", async () => /in=topic/.test(here()) && await count(".cmap-pattern") === 0 && await circles.count() > 0)
  await circles.first().dblclick()
  await check("a double click goes further in", () => /in=pattern/.test(here()), here())
  await page.locator(".cmap-path button").nth(1).click()
  await check("the way back to the topic", () => /in=topic/.test(here()), here())
  await press("All topics")
  await check("and to all of them", async () => !/in=/.test(here()) && await circles.count() === 3)
  await page.locator(".cmap-pattern").first().dblclick()
  await check("a double click on a pattern goes into it", () => /in=pattern/.test(here()), here())
  await press("All topics")
  await circles.first().focus()
  if (!/on=topic/.test(here())) await page.keyboard.press("Enter")
  await leads("what is picked", link("Open the topic", picked), /^#\/clusters\/topic/)
  await page.locator(".cmap-pattern").first().click()
  await check("a pattern can be picked too", () => picked.getByText("Pattern", { exact: true }).isVisible())
  const loose = await pretend("**/*ClustersService/GetClusterMap", d => { d.dots = [{ id: "nowhere", title: "A single report", documents: 1, x: .2, y: .1, far: .4 }] })
  await open("clusters?topics=4")
  await page.locator(".cmap-dot").first().click()
  await check("a dot opens its document", () => page.locator(".drawer").isVisible())
  await escape()
  await loose()
  await open("clusters?topics=3&show=time")
  await press("Each its own")
  await check("each row has its own scale", async () => /rows=own/.test(here()) && await button("Each its own").getAttribute("aria-pressed") === "true")
  await press("One scale")
  for (const name of ["90 days", "7 days", "All time"]) {
    await press(name)
    await check(`the time is ${name}`, async () => await now("Time") === name && await count(".cl-picture .pic-row") === 3)
  }
  await page.locator(".cl-picture .pic-row").nth(1).click()
  await check("a row can be picked", async () => await count(".pic-row.on") === 1 && /on=topic/.test(here()))
  await page.locator(".cl-picture .pic-room").nth(3).hover()
  await check("a column says its day and its number", () => page.locator(".pic-tip").getByText(/document/).first().isVisible())
  await snap("06-over-time")
  await press("How alike")
  await check("what is picked stays picked in the next picture", async () => await count(".pic-row.on") === 1 && await count(".cl-picture .pic-self") === 3)
  await page.locator(".cl-picture .pic-row").nth(2).click()
  await snap("07-alike")
  await press("Number of topics")
  await page.locator(".pic-point").first().click()
  await check("a point sets the number of topics", () => /topics=2/.test(here()), here())
  await page.locator(".pic-bar").first().hover()
  const faded = () => page.locator(".pic-band").evaluateAll(all => all.filter(b => b.style.opacity === "0.05").length)
  await check("a bar brings its own bands forward", async () => await faded() > 0)
  await page.mouse.move(5, 5)
  await check("and lets them go", async () => await faded() === 0)
  await page.locator(".pic-heads button").last().click()
  await check("the head of a column does too", () => !/topics=2(&|$)/.test(here()) && /topics=/.test(here()), here())
  await snap("08-number")
  await press("Map")
  await check("back on the map", () => map.isVisible())

  // ---- topics by meaning ----
  let reading = { done: 20, total: 120 }
  const real = await pretend("**/*ClustersService/GetClusters", d => {
    d.can_read_meaning = true
    if (reading) d.reading = reading
  })
  const ready = await pretend("**/*ClustersService/ListClusterSources", d => { delete d.sources.find(x => x.by === "BY_MEANING").missing })
  await open("clusters?topics=3")
  await check("it says how far the model is", () => page.getByText("has read 20 of 120 documents").isVisible())
  reading = { done: 60, total: 120, note: "The model did not answer." }
  await check("it asks again by itself, and says why it stopped", () => page.getByText("stopped after 60 of 120 documents. The model did not answer.").isVisible())
  reading = null
  await page.reload()
  await press("Shared words")
  await check("topics can come from words", () => /by=words/.test(here()), here())
  await press("Meaning")
  await check("topics can come from meaning", () => /by=meaning/.test(here()), here())
  await real()
  await ready()
  const many = await pretend("**/*ClustersService/GetClusters", d => {
    if (!d.topics) return   // the answer to by meaning, which this service refuses without a model
    const t = d.topics[0], one = d.topics.flatMap(x => x.patterns || [])[0]
    Object.assign(t, { patterns: Array.from({ length: 8 }, (_, i) => ({ ...one, id: `${one.id}${i}` })), more_patterns: 3 })
    d.left_out = 12
  })
  await open("clusters?topics=5")
  await press("Show all 8 patterns")
  await check("all patterns of a topic", () => count(PATTERN).then(n => n >= 8))
  await press("Show fewer patterns")
  await check("what is not listed is said", async () => await page.getByText("3 smaller patterns not listed").isVisible() && await page.getByText("12 more documents still to be taken in.").isVisible())
  await many()

  // ---- names by a language model ----
  let naming = { done: 1, total: 3 }
  const named = await pretend("**/*ClustersService/GetClusters", d => {
    d.can_name = true
    if (!d.names_on && naming === null) d.names_on = true
    const [a, b] = d.topics
    if (naming) d.naming = naming
    Object.assign(a, { name: "Locked accounts", summary: "People are locked out after wrong passwords.", same_as_id: b.id })
  })
  await open("clusters?topics=3&by=words")
  await check("a topic has the name and the sentence of the model", async () => {
    const told = await page.locator(TOPIC).first().innerText()
    return ["Locked accounts", "People are locked out after wrong passwords.", "Looks like the same subject as"].every(w => told.includes(w))
  })
  await check("it says how far the names are", () => page.getByText("has named 1 of 3 topics").isVisible())
  naming = { done: 1, total: 3, note: "No credit." }
  await check("and why they stopped", () => page.getByText("stopped after 1 of 3 topics. No credit.").isVisible())
  naming = undefined
  const same = page.locator(".cl-told a").first()
  await leads("the topic that looks the same", same, /^#\/clusters\/topic/)
  await open("clusters?topics=3&by=words")
  await press("Language model")
  await says("A language model names the topics from now on")
  naming = null
  await page.reload()
  await press("Telling words")
  await says("Topics are named by their telling words again")
  await named()
  await page.reload()
  await check("without a language model it says what one could do", () => page.getByText("A language model could give them a name and a sentence.").isVisible())

  // ---- the map of one topic ----
  for (const [what, go] of [["a click", s => s.click()], ["a double click", s => s.dblclick()]]) {
    // One of the two topics may have single documents only. The page is loaded anew, for the list of the settings before
    // stays until the new one is there.
    for (const n of [0, 1]) {
      await open("clusters?topics=2")
      await page.reload()
      await page.locator(TOPIC).nth(n).locator("a").first().click()
      await page.locator(".cl-stats").waitFor()
      await page.locator(".cmap-topic, .cmap-dot").first().waitFor()
      if (await count(".cmap-topic")) break
    }
    await go(page.locator(".cmap-topic").first())
    await check(`${what} on its map opens a pattern`, () => /^#\/clusters\/pattern/.test(here()), here())
  }

  // ---- one pattern ----
  await open("clusters")
  await page.reload()
  const denied = page.locator(`${PATTERN} a`, { hasText: "Access denied" }).first()
  await denied.click()
  await check("a pattern has its documents", () => count(".cl-docs li").then(n => n === 9))
  await check("and the places where they differ", async () => await count(".cl-places > li") > 2 && await count(".cl-example mark") > 2)
  await page.locator(".cl-example mark").first().hover()
  await check("a marked place lights up in the list too", () => count(".cl-places > li.near").then(n => n === 1))
  await check("the usual document reads as it is written", async () => /Access denied for user \w+/.test(await page.locator(".cl-example").innerText()))
  await press("30 days")
  await check("the days of a pattern", async () => /days=30/.test(here()) && await count(".pic svg .pic-bar") > 0)
  await snap("02-pattern")
  await page.locator(".cl-docs button").first().click()
  await check("a document opens beside it", () => page.locator(".drawer").getByText("Access denied for user").first().isVisible())
  await escape()
  await closes("the dialog to pin", () => press("Pin to the graph"))
  await press("Pin to the graph")
  await field("Name").fill("Locked out after wrong passwords")
  const choices = await dialog.locator("[name=link] option").count()
  if (choices > 1) await dialog.locator("[name=link]").selectOption({ index: 1 })
  await dialog.locator("[name=link]").selectOption("")
  await snap("03-pin")
  await press("Pin to the graph", dialog)
  await says("Pinned")
  await check("it says that it is pinned", () => page.locator(".page-head .tag", { hasText: "Pinned" }).isVisible())
  await leads("the way back", link("Clusters", page.locator(".crumbs")), /^#\/clusters/, false)

  // ---- a pinned cluster ----
  const pin = page.locator(".cl-pins li")
  await check("the pin is in the list", () => pin.getByText("Pattern, 9 documents").isVisible())
  await add(EVENTS.signin(30), "signin-30")
  // argus looks at new documents every half minute, which is longer than a check waits.
  const added = async () => (await rpc("ClustersService/GetClusters")).pins[0].added === 1
  for (let i = 0; i < 90 && !await added(); i++) await page.waitForTimeout(500)
  await page.reload()
  await check("a new event that fits is added to it", async () => (await pin.innerText()).includes("10 documents, 1 of them added since"))
  await snap("04-pinned")
  await leads("a pin", link("Locked out after wrong passwords", pin), /^#\/entities\//)
  await links(() => open("clusters"))
  await links(async () => {
    await open("clusters")
    await page.locator(`${TOPIC} a`).first().click()
    await page.locator(".cl-stats").waitFor()
  })
  const ask = button("Unpin Locked out after wrong passwords", pin)
  await open("clusters")
  await closes("the question to unpin", () => ask.click())
  await ask.click()
  await press("Unpin the cluster", dialog)
  await says("Unpinned")
  await check("nothing is pinned", () => count(".cl-pins").then(n => n === 0))
  await check("and its entity is gone", async () => !(await rpc("KnowledgeService/ListEntities", { q: "Locked out" })).items.some(e => e.status === "active"))

  // ---- a topic, pages and what is not there ----
  await page.locator(`${TOPIC} a`).first().click()
  await check("a topic has its measures", () => page.getByText(/^Topic of \d+ documents/).isVisible())
  const long = await pretend("**/*ClustersService/GetCluster", d => { d.documents = 120 })
  await page.reload()
  await press("Next")
  await check("the next page", () => /offset=50/.test(here()), here())
  await press("Previous")
  await check("the page before", () => !/offset=/.test(here()), here())
  await long()
  const summed = await pretend("**/*ClustersService/GetCluster", d => { d.summary = "Payments that time out." })
  await page.reload()
  await check("a topic has the sentence of the model", () => page.locator(".cl-summary", { hasText: "Payments that time out." }).isVisible())
  await summed()
  await open("clusters/pattern%3Anothing")
  await check("a cluster that is gone says so", () => page.getByText("This cluster is gone").isVisible())
  const none = await pretend("**/*ClustersService/GetClusters", () => ({ view: {} }))
  await open("clusters")
  await check("without documents it says how they come", () => page.getByText("No documents yet").isVisible())
  await leads("the button", link("Go to the sources"), /^#\/sources/)
  await none()

  // ---- somebody who may not pin ----
  const reader = await arrives("Lena Fischer")
  await reader.open("clusters")
  await reader.page.locator(`${PATTERN} a`).first().click()
  await reader.page.locator(".cl-stats").waitFor()
  await check("somebody who only reads is offered no pin", async () => await reader.button("Pin to the graph").count() === 0)
})
