// Browser test for the samples: the one that a new user finds, every stop of its guided tour with something to see at
// each, the offer under the namespace picker, deleting the sample, and loading it again from an empty Overview.
//
//   ARGUS_DATABASE_URL=postgres://localhost/samples argus demo --team --set sign_in.open=true --addr 127.0.0.1:8767 &
//   node tests/ui/samples.js http://127.0.0.1:8767 [screenshot-dir]
//
// Needs Node 18+ and Playwright. The test changes data: run it against a fresh demo database.
const { chromium } = require("playwright")
const { bar } = require("./lib/person.js")
const fs = require("fs")

const base = process.argv[2] || "http://127.0.0.1:8767"
const shots = process.argv[3]
let failed = 0
const check = (name, ok, detail = "") => {
  console.log(`${ok ? "ok  " : "FAIL"} ${name}${ok ? "" : " " + detail}`)
  if (!ok) failed++
}
const rpc = require("./lib/calls.js")(base, (ns = "default") => ({ cookie: `argus_ns=${ns}`, "argus-namespace": ns }))
const spaces = () => rpc("NamespacesService/List")

async function main() {
  const browser = await chromium.launch()
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: shots ? 2 : 1 })
  await context.addCookies([{ name: "argus_ns", value: "fresh", url: base }])
  const page = await context.newPage()
  const errors = []
  page.on("pageerror", e => errors.push(e.message))
  page.on("console", m => m.type() === "error" && !/status of 4/.test(m.text()) && errors.push(m.text()))
  const snap = async (name, full) => {
    if (shots) {
      fs.mkdirSync(shots, { recursive: true })
      await page.waitForTimeout(350)
      await page.screenshot({ path: `${shots}/${name}.png`, fullPage: !!full })
    }
  }
  const id = v => page.locator(`[data-testid="${v}"]`)
  // the title of the tour once it is the wanted one, else the one it stays at
  const title = async want => {
    await page.locator(".tour-title").getByText(want, { exact: true }).waitFor({ timeout: 5000 }).catch(() => {})
    return page.locator(".tour-title").innerText()
  }
  const text = async v => (await id(v).innerText()).replace(/\s+/g, " ")
  const here = async () => decodeURIComponent((await context.cookies()).find(c => c.name === "argus_ns").value)

  // ---- a new user finds a sample beside an empty workspace ----
  const before = await rpc("WorkbenchService/GetOverview")
  await rpc("NamespacesService/Create", { name: "fresh" })
  await page.goto(`${base}/#/overview`)
  await id("sample-card").waitFor()
  check("an empty workspace offers a sample", /Artemis program/.test(await text("sample-card")))
  check("a workspace that is no sample has no tour", await id("tour").count() === 0)
  await page.locator('[data-testid="sample-card"][data-state="ready"]').waitFor({ timeout: 60000 })
  check("nobody had to load it", /Open the sample/.test(await text("sample-card")), await text("sample-card"))
  await snap("01-offer")
  await id("sample-load").click()
  await id("tour").waitFor()
  const ns = await here()
  check("it opens in a namespace of its own", /^artemis-/.test(ns), ns)
  await page.locator(".page-title h1 a").first().waitFor()
  check("it is full of facts", /\d{3} facts? about/.test(await page.locator(".page-title h1").innerText()))
  await snap("03-overview")

  // ---- the tour: what each stop has to show, by its title ----
  const shows = {
    "Ask what is true now": /Randy Bresnik/, "Ask about an earlier day": /lunar South Pole/,
    "Ask what was known back then": /no earlier than 2025/, "Follow a change over time": /April 1, 2026/,
    "Find everything of a kind": /Christina Hammock Koch[^]*Christina Koch|Christina Koch[^]*Christina Hammock Koch/,
    "Ask by date": /Artemis IV's launch date is 2028/, "Ask what is not in there": /Nothing on record is called “Apollo 11”/,
    "Ask about everything at once": /Read \d+ facts? and \d+ passages from \d+ documents, in \d+ groups/,
    "Ask which has the most": /NASA comes first by number of astronauts/,
    "See what hangs together": /Finest[^]*themes of \d+ linked entities/, "Ask the themes": /in \d+ themes of the \w+ level/,
    "See a mission as a timeline": /Jun 1, 2024[^]*September 2026/, "See who led NASA, and when": /Jim Bridenstine[^]*Bill Nelson[^]*Jared Isaacman/,
    "See how two flights connect": /Neighbourhood of\s*Artemis II\b[^]*Artemis III[^]*Andre Douglas/, "See who builds what": /9 entities[^]*Blue Moon/,
    "Search along the links": /1 link from Christina/, "Walk through the graph": /Most connected[^]*Artemis II/, "Read a page that writes itself": /Artemis III, as planned today[^]*Up to date/,
    "Get what nobody wrote down": /Launch Pad 39B is part of NASA[^]*Kennedy Space Center/,
    "Take it with you": /Export/, "Look at the files": /nasa-photos\.jsonl[^]*nasa-facilities\.csv/,
    "Read a release with its facts": /NASA Names Astronauts[^]*Commander Reid Wiseman/,
    "See a spreadsheet as facts": /Test Stand A-1/, "Filter records by any field": /121 records/,
    "See the words that the texts use": /space agency/, "Check where a fact comes from": /commander\s+Reid Wiseman/,
    "Open the page of a thing": /Artemis III[^]*Found by the agents[^]*Randy Bresnik/, "Keep codes out of the way": /with a number or a code for a name/,
    "Find what belongs together": /\d+ patterns[^]*Close together means alike/, "See what was written about when": /Documents of all topics, by month/,
    "Look under a subject": /The whole tree[^]*Coming home/, "See the subjects grow": /one bar for each year/,
    "Check the facts that matter most": /likely wrong/, "See what is missing": /Not known yet[^]*\d+ of \d+/, "Ask again after a year": /Jim Free[^]*not confirmed for/,
    "Let the facts check the words": /“works for” starts from “astronaut”[^]*Set aside/, "Phase a word out": /On its way out[^]*launch date[^]*instead/,
    "Keep a list closed": /not on the fixed list/, "Answer an agent": /release-reader/,
    "Settle a disagreement": /sept\. 3[^]*sept\. 4/i, "Join two names of one person": /Christina Hammock Koch/,
    "Undo the merge of two words": /Nasa photo into Photo/, "Split a word that covers two things": /Split “facility”[^]*Part 2[^]*Properties and kinds/,
    "Give a part a place of its own": /They move into a namespace of their own/, "Vote on a change": /Lena Fischer/,
    "Join a discussion": /Tomás Ortiz/, "Agree on the words": /The person at the head of a space agency/,
    "See what changed": /low Earth orbit/, "Let something happen by itself": /Note each new launch date[^]*[1-9]\d* runs?/,
    "See how much is checked": /facts checked by a person/, "See how far to trust the rest": /verdicts taken in/, "Test the answers": /7 right/,
    "See why an answer was found": /The source is \d+/, "See every step on one page": /Everything is standard/, "Try other settings on twelve questions": /sources given/,
    "Say what matters to you": /What this is about[^]*yours added/, "Take something back": /Maria Keller/, "Compare two versions": /follows pattern new property/,
    "Connect your agent": /Where does it run/,
  }
  const pictures = ["See what hangs together", "Ask what is true now", "Ask what was known back then", "Find everything of a kind", "Settle a disagreement",
    "Join two names of one person", "See what changed", "Test the answers", "See a mission as a timeline", "See who led NASA, and when", "See how two flights connect",
    "See who builds what", "Read a release with its facts", "Find what belongs together", "See what was written about when", "Look under a subject", "See the subjects grow",
    "See how far to trust the rest", "Compare two versions"]
  const tour = (await rpc("NamespacesService/ListSamples", {}, ns)).current.tour
  check("every stop is expected to show something", tour.length > 0 && tour.every(s => shows[s.title]) && Object.keys(shows).length === tour.length)
  // a new user starts with the highlights, and the last of them leads on to what they have not seen
  const short = tour.filter(s => s.highlight), stops = page.locator(".tour-stops button")
  check("the tour starts with the highlights", short.length > 0 && await stops.count() === short.length && await id("tour-part").count() === 0)
  await snap("04-highlights")
  for (const [i, stop] of short.entries()) {
    check(`highlight ${i + 1} is ${stop.title}`, (await title(stop.title)) === stop.title)
    await id("tour-do").click()
    if (i < short.length - 1) await id("tour-next").click()
  }
  check("every highlight is done", await page.locator(".tour-stops .done").count() === short.length)
  await id("tour-more").click()
  const fresh = tour.find(s => !s.highlight).title
  check("the long tour goes on with what is new", (await title(fresh)) === fresh)
  await id("tour-length").getByText("Highlights", { exact: true }).click()
  check("the highlights are still there", await stops.count() === short.length)
  await id("tour-length").getByText("Every feature", { exact: true }).click()
  await stops.first().click()
  for (const [i, stop] of tour.entries()) {
    check(`stop ${i + 1} is ${stop.title}`, (await title(stop.title)) === stop.title)
    await id("tour-do").click()
    const said = shows[stop.title] || /./
    const all = () => page.evaluate(() => [document.querySelector("main.page").innerText, ...[...document.querySelectorAll("main.page input, main.page textarea")].map(x => x.value)].join("\n"))
    // two looks in a row, because the first may still see the screen of the stop before
    let seen = ""
    for (let n = 0, hits = 0; n < 60 && hits < 2; n++) {
      await page.waitForTimeout(250)
      seen = await all()
      hits = said.test(seen) ? hits + 1 : 0
    }
    check(`${stop.title}: it has something to show`, said.test(seen), seen.replace(/\s+/g, " ").slice(0, 3000))
    if (stop.open?.look_at) {
      const box = await page.locator(`main [aria-label="${stop.open.look_at}"]`).boundingBox()
      check(`${stop.title}: the picture is in view`, box && box.y > 0 && box.y + Math.min(box.height, 440) <= 900, JSON.stringify(box))
    }
    if (pictures.includes(stop.title)) await snap(`04-${String(i + 1).padStart(2, "0")}`)
    if (stop.title === "Look at the files") check("each file has a kind that people know", /Page/.test(seen) && !/Wiki page|JSONL#/.test(seen))
    if (stop.title === "Keep a list closed") {
      await page.locator(".next", { hasText: "Launch Complex 39B" }).locator("td").nth(1).click()
      await page.getByRole("button", { name: "Another name for Launch Pad 39B" }).click()
      await page.getByText("“Launch Complex 39B” is another name").waitFor()
      const named = (await rpc("KnowledgeService/ListEntities", { q: "39B", class_id: "LaunchPad" }, ns)).items
      check("the launch site has both names", named.length === 1 && named[0].aliases.includes("Launch Complex 39B"), JSON.stringify(named))
    }
    if (stop.ask) {
      const box = await id("tour").boundingBox()
      check("the tour stays in view beside an answer", box && box.y >= 0 && box.y < 100, JSON.stringify(box))
    }
    if (i < tour.length - 1) await id("tour-next").click()
  }
  const parts = await id("tour-part").allInnerTexts()
  check("every part is done", parts.length === 5 && parts.every(p => /(\d+) of \1$/.test(p.trim())), parts.join(", "))
  await page.reload()
  await id("tour").waitFor()
  check("the tour is remembered", (await id("tour-part").allInnerTexts()).join() === parts.join())
  await id("tour-part").nth(1).click()
  check("a part starts at its first stop", (await title("Look at the files")) === "Look at the files")
  await page.locator(".tour-stops button").nth(3).click()
  check("a stop can be picked", (await title("Filter records by any field")) === "Filter records by any field")
  await page.locator(".tour-go").getByText("Back", { exact: true }).click()
  check("the way goes back too", (await title("See a spreadsheet as facts")) === "See a spreadsheet as facts")
  await id("tour-toggle").click()
  check("the tour can be hidden", await id("tour-stop").count() === 0)
  await page.setViewportSize({ width: 390, height: 844 })
  await id("tour-toggle").click()
  await page.goto(`${base}/#/overview`)
  const wide = await page.evaluate(() => document.querySelector(".tour").scrollWidth - document.querySelector(".tour").clientWidth)
  check("the tour fits a phone", wide <= 0, String(wide))
  check("and says what to do on one", (await id("tour-stop").locator(".dim").first().innerText()).length > 20 && await id("tour-stop").locator(".dim").first().isVisible())
  await snap("09-phone")
  await page.setViewportSize({ width: 1440, height: 900 })

  // ---- a sample that an older version of Argus loaded ----
  await page.route("**/*.NamespacesService/ListSamples", async route => {
    const r = await route.fetch(), d = await r.json(), { tour, ...current } = d.current
    route.fulfill({ response: r, json: { samples: d.samples.map(({ namespace, state, ...s }) => s), current: { ...current, old: true } } })
  })
  await page.reload()
  await page.getByText("This is the sample of an older version").waitFor()
  check("an old sample has no tour of what it never had", await id("tour-part").count() === 0 && await id("tour-toggle").count() === 0)
  await snap("10-old-sample")
  await page.getByRole("button", { name: "See the new sample" }).click()
  check("the new one can be loaded beside it", await page.locator('.modal [data-testid="sample-load"]').innerText() === "Explore this sample")
  await page.locator(".modal").getByRole("button", { name: "Close", exact: true }).last().click()
  await page.unroute("**/*.NamespacesService/ListSamples")
  await page.reload()
  await id("tour-stop").waitFor()

  // ---- the picker offers it too, and opens the one that is there ----
  await id("namespace-select").selectOption("default")
  await page.waitForFunction(() => /default/.test(document.cookie) && !document.querySelector('[data-testid="tour"]'))
  await bar.namespace(page)
  await id("samples-open").click()
  await page.locator('.modal [data-testid="sample-card"]').waitFor()
  check("the picker offers the sample that is loaded", /Open the sample/.test(await page.locator(".modal").innerText()))
  await snap("10-dialog")
  await page.locator('.modal [data-testid="sample-load"]').click()
  await id("tour").waitFor()
  check("it is not loaded twice", await here() === ns)

  // ---- deleting ----
  const second = await context.newPage(), third = await context.newPage(), word = `There is no namespace ${ns} here. You are in default now.`
  for (const tab of [second, third]) {
    tab.on("pageerror", e => errors.push(e.message))
    await tab.goto(`${base}/#/overview`)
    await tab.locator('[data-testid="tour"]').waitFor()
  }
  await id("sample-delete").click()
  await id("sample-delete-yes").waitFor()
  await snap("11-delete")
  await id("sample-delete-yes").click()
  await page.waitForFunction(() => /argus_ns=default/.test(document.cookie) && !document.querySelector('[data-testid="tour"]') && document.querySelector(".page-title h1"))
  check("whoever deleted it is told nothing more", !await page.locator(".toast").count())
  const wrote = await second.evaluate(() => import("/app/js/ui.js").then(ui => ui.ontologyCall("EditOntology", { ops: [{ op: "add_class", label: "Late" }] })).then(() => "saved", e => e.message))
  check("a second tab cannot write into it any more, which would make it again", /is not here/.test(wrote), wrote)
  for (const [which, tab] of [["that tab", second], ["one that only waits", third]]) {
    await tab.locator(".toast", { hasText: word }).waitFor({ timeout: 20000 })
    check(`${which} lands in the default namespace with a word`, await tab.locator("#ns-select").inputValue() === "default")
    await tab.close()
  }
  const left = await spaces()
  check("the sample is gone from the list", !left.namespaces.some(n => n.name === ns))
  check("nothing of it is left", (await rpc("WorkbenchService/GetOverview", {}, ns)).counts.documents === 0)
  const after = await rpc("WorkbenchService/GetOverview")
  check("the other data is untouched", JSON.stringify(after.counts) === JSON.stringify(before.counts))
  check("its answer tests are gone too", !((await rpc("AnswerTestsService/ListDatasets")).datasets || []).length)

  // ---- loading it again ----
  await context.addCookies([{ name: "argus_ns", value: "fresh", url: base }])
  await page.goto(`${base}/#/overview`)
  await page.reload()
  await id("sample-card").waitFor()
  check("one that was deleted is only offered", /Explore this sample/.test(await text("sample-card")))
  await id("sample-load").click()
  await id("tour").waitFor({ timeout: 60000 })
  check("it opens by itself once it is loaded", /^artemis-/.test(await here()) && await here() !== ns)

  check("no errors on the page", !errors.length, errors.join(" | "))
  await browser.close()
  console.log(failed ? `${failed} failed` : "all passed")
  process.exit(failed ? 1 : 0)
}

main().catch(e => {
  console.error(e)
  process.exit(1)
})
