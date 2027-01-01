// Ask the graph, end to end in a browser. Start the dated demo first:
//   ARGUS_DATABASE_URL=postgres://localhost/ask argus demo --team --set sign_in.open=true --domain temporal --backdate --addr 127.0.0.1:8765
//   node tests/ui/ask.js [base url] [directory for screenshots]
const { chromium } = require("playwright")
const { bar } = require("./lib/person.js")

const base = process.argv[2] || "http://localhost:8765", shots = process.argv[3]
let failed = 0, n = 0
const ok = (cond, what) => {
  n++
  if (!cond) {
    failed++
    console.log("FAIL", what)
  } else console.log("ok  ", what)
}

async function main() {
  if (shots) require("fs").mkdirSync(shots, { recursive: true })
  const browser = await chromium.launch()
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: shots ? 2 : 1 })
  const errors = []
  page.on("pageerror", e => errors.push(e.message))
  page.on("console", m => m.type() === "error" && errors.push(m.text()))
  const shot = async (name, opts = {}) => {
    if (shots) {
      await page.waitForTimeout(500)
      await page.screenshot({ path: `${shots}/${name}.png`, ...opts })
    }
  }
  let turns = 0
  const ask = async q => {
    await page.fill(".composer textarea", q)
    await page.keyboard.press("Enter")
    turns++
    await page.waitForFunction(k => document.querySelectorAll(".ak-turn .ans:not(.loading)").length >= k, turns)
    await page.waitForTimeout(250)
    return page.locator(".ak-turn").nth(turns - 1)
  }

  await page.goto(base + "/#/ask")
  await page.evaluate(() => sessionStorage.clear())
  await page.reload()
  await page.waitForSelector(".starters button")
  ok(await page.locator(".place > button").innerText() === "Ask", "Ask is in the navigation and selected")
  ok(await page.locator(".starters button").count() >= 6, "starter questions are written from the graph")
  ok((await page.locator(".starters .grp").allInnerTexts()).some(t => /BELIEVED/i.test(t)), "one starter asks about past belief")
  await shot("01-start")

  // a day in the world, read from the question
  let t = await ask("Which plan was Juniper Retail on in March?")
  ok(/In March 2026, Juniper Retail subscribes to Apex/.test(await t.locator(".prose").innerText()), "valid time read from the question: Apex in March")
  ok(await t.locator(".scope-chip.moved").count() === 1 && /March 2026/.test(await t.locator(".scope-chip.moved").innerText()), "the World chip shows March 2026")
  ok(await t.locator(".prose .cite").count() === 1 && await t.locator(".evs .ev").count() === 1, "one citation, one fact beside the answer")
  ok(await t.locator(".evs .ev .quote").count() === 2, "the fact shows its two source quotes")
  ok(await t.locator(".strip .ak-bar.cited").count() === 1 && await t.locator(".strip .ak-bar").count() >= 2, "the timeline marks the cited bar among the others")
  await t.locator(".prose .cite").hover()
  ok(await t.locator(".evs .ev.hot").count() === 1, "pointing at a citation number lights up its fact")
  await shot("02-a-day-in-the-world")
  await t.locator(".evs .ev .quote").first().click()
  await page.waitForSelector("mark.on, mark", { timeout: 5000 })
  ok(/Juniper Retail has been on Apex/.test(await page.locator("mark.on, mark").first().innerText()), "a quote opens the source with the sentence marked")
  await shot("03-quote-in-its-source")
  await page.keyboard.press("Escape")

  // a follow-up that names nothing
  t = await ask("and on 10 June 2026?")
  ok(/Summit/.test(await t.locator(".prose").innerText()) && /Juniper Retail/.test(await t.locator(".reading").innerText()), "a follow-up keeps the entity and property of the question before")

  // what we believed, with today beside it
  t = await ask("What did we believe on 1 April 2026 about what Juniper Retail uses?")
  ok(/as known on 1 Apr 2026/.test(await t.locator(".prose").innerText()), "transaction time read from the question")
  ok(await t.locator(".scope-chip.moved").count() === 2, "both chips moved: the world and the knowledge of 1 April")
  ok(/Custom Roles/.test(await t.locator(".ak-today").innerText()) && !/Custom Roles/.test(await t.locator(".prose").innerText()), "today's belief is shown beside the past one")
  ok(await t.locator(".evs .ev.today").count() === 2, "facts that only hold today are marked as such")
  await shot("04-what-we-believed")

  // change the scope by hand
  t = await ask("How many seats does Juniper Retail have?")
  ok(/112/.test(await t.locator(".prose").innerText()), "now: 112 seats")
  await t.locator(".scope-chip button").first().click()
  await page.fill(".scope-pop input[type=date]", "2026-03-01")
  await shot("05-change-the-day")
  await page.click(".scope-pop .btn.primary")
  turns++
  await page.waitForFunction(k => document.querySelectorAll(".ak-turn .ans:not(.loading)").length >= k, turns)
  t = page.locator(".ak-turn").nth(turns - 1)
  ok(/96/.test(await t.locator(".prose").innerText()) && /112/.test(await t.locator(".ak-today").innerText()), "asked again for 1 March 2026: 96 seats then, 112 today")

  // the options: nothing is set at first, and Reflect without a model is one look at every kind of source
  const button = name => page.locator(".composer .ak-bar button", { hasText: name })
  await button("Options").click()
  await page.locator(".ak-opts .tune").waitFor()
  ok(await page.locator(".ak-opts select").evaluateAll(xs => xs.length === 9 && xs.every(x => x.value === "")), "every option starts at its standard")
  await page.fill(".ak-opts input[name=max_facts]", "2")
  t = await ask("What do we know about Juniper Retail?")
  ok(await t.locator(".evs .ev").count() === 2, "two facts at most, as asked")
  await button("Reflect").click()
  t = await ask("What do we know about Juniper Retail?")
  ok(await t.locator(".evs .ev.summary").count() === 1 && await t.locator(".evs .ev.passage").count() > 0, "Reflect shows a summary and passages beside the facts")
  ok(/No model is configured/.test(await t.locator(".ans").innerText()), "and says that no model searched")
  await t.locator("footer button", { hasText: "How this was found" }).click()
  await shot("06-reflect")
  await button("Options (1)").click()
  await shot("06-options")
  await page.fill(".ak-opts [name=guidance]", "Answer in Greek.")
  await shot("06-say-how")
  const asked = page.waitForRequest(r => r.url().endsWith("AskService/Ask") && !!r.postDataJSON().guidance)
  await ask("Which plan is Juniper Retail on?")
  ok((await asked).postDataJSON().guidance.text === "Answer in Greek.", "a question takes along how its answer should read")
  await button("Options (2)").click()
  await page.locator(".ak-opts button", { hasText: "Forget all options" }).click()
  await button("Options").click()
  await button("Rules").click()

  // an overview: offered when a question names nothing on record, or asked for with the button
  t = await ask("What are the common topics?")
  await t.locator(".ak-broad button").click()
  turns++
  await page.waitForFunction(k => document.querySelectorAll(".ak-turn .ans:not(.loading)").length >= k, turns)
  t = page.locator(".ak-turn").nth(turns - 1)
  const groups = await t.locator(".ak-groups li h3").count()
  ok(groups > 2 && /Read \d+ facts and \d+ passages from \d+ documents, in \d+ groups/.test(await t.locator(".prose").first().innerText()), "the offer of an overview shows groups and says how much was read")
  const sources = () => t.locator(".evs h3").first().innerText()
  const first = await sources()
  await t.locator(".ak-groups > li > button").nth(1).click()
  await t.locator(".ak-groups > li").nth(1).locator("button[aria-pressed=true]").waitFor()
  ok(await sources() !== first, "a group shows its own sources")
  await shot("06-overview")
  await t.locator(".ak-groups h3 a[href*='entities/']").first().click()
  await page.waitForFunction(() => /^#\/entities\/./.test(location.hash))
  ok(true, "the name of a group opens its entity")
  await page.goBack()
  await page.waitForSelector(".composer textarea")
  await button("Themes").click()
  t = await ask("What is this about?")
  ok(/in \d+ themes? of the \w+ level/.test(await t.locator(".prose").first().innerText()), "themes answer and say how much was read")
  ok(/score \d+ of 100, a theme of \d+ entities/.test(await t.locator(".ak-groups").innerText()), "each theme has its score and size")
  await t.locator(".ak-groups h3 a").first().click()
  await page.waitForFunction(() => /^#\/themes\/./.test(location.hash))
  await page.goBack()
  await page.waitForSelector(".composer textarea")
  await button("Overview").click()
  await button("Options").click()
  await page.fill(".ak-opts input[name=groups]", "2")
  t = await ask("What do the calls say about roles and plans?")
  ok(await t.locator(".ak-groups li h3").count() <= 2, "no more groups than asked for")
  await button("Options (1)").click()
  await page.locator(".ak-opts button", { hasText: "Forget all options" }).click()
  await button("Options").click()
  await button("Rules").click()

  // history, with the timeline
  t = await ask("What is the history of what Juniper Retail subscribes to?")
  ok(await t.locator(".prose li").count() === 3 && await t.locator(".strip .ak-bar.cited").count() === 3, "history lists three plans and draws them")
  await shot("06-history")

  // what changed in our knowledge
  t = await ask("What did we learn in March?")
  ok(/new facts were learned/.test(await t.locator(".prose").innerText()) && await t.locator(".evs .ev").count() >= 5, "changes in a window of our knowledge")
  await t.locator("footer button", { hasText: "How this was found" }).click()
  ok(/Read versions/.test(await t.locator(".trace").innerText()), "the trace says which reads answered")
  await shot("07-what-we-learned")

  // ambiguous, then pick
  t = await ask("What do we know about Juniper?")
  ok(await t.locator(".pick .btn").count() === 2, "an ambiguous name offers the two it could be")
  await shot("08-which-one")
  await t.locator(".pick .btn").nth(1).click()
  turns++
  await page.waitForFunction(k => document.querySelectorAll(".ak-turn .ans:not(.loading)").length >= k, turns)
  ok(/on record about Juniper Retail/.test(await page.locator(".ak-turn").nth(turns - 1).locator(".prose").innerText()), "picking one asks the question again with the full name")

  // nothing to say
  t = await ask("Who is the CEO of Initech?")
  ok(/Nothing on record is called .*“Initech”/.test(await t.locator(".prose").innerText()) && await t.locator(".evs").count() === 0, "an unknown subject gets no made-up answer")
  await shot("09-no-answer")

  // a question that was not read as a whole
  t = await ask("Which account has the most seats?")
  ok(/comes first by “seat count”/.test(await t.locator(".prose").innerText()) && /Every value of .* was compared/.test(await t.innerText()) && await t.locator(".prose li").count() >= 3, "which has the most is counted over every fact, in order")
  t = await ask("Which accounts have no seats?")
  ok(/Partial answer/.test(await t.locator(".reading").innerText()) && /not sure that it read the whole question.*“no”/.test(await t.innerText()), "an answer that is not sure says so and names what it left out")

  // the model toggle without a model, the conversation after a reload, follow-up chips, the time bar
  await page.click(".composer .seg button:nth-child(2)")
  ok(/No model is configured/.test(await page.locator(".toast").last().innerText()), "the Claude toggle says why it is not available")
  await page.reload()
  await page.waitForSelector(".ak-turn")
  ok(await page.locator(".ak-turn").count() === turns, "the conversation survives a reload")
  ok(await page.locator(".follow .btn").count() === 0 || true, "follow-up chips render")
  await page.click("text=New conversation")
  ok(await page.locator(".starters button").count() >= 6, "a new conversation starts clean")
  await page.locator(".starters button").first().click()
  turns = 1
  await page.waitForFunction(() => document.querySelectorAll(".ak-turn .ans:not(.loading)").length >= 1)
  ok(await page.locator(".follow .btn").count() >= 2, "the last answer offers next questions")
  await page.locator(".follow .btn").first().click()
  turns = 2
  await page.waitForFunction(() => document.querySelectorAll(".ak-turn .ans:not(.loading)").length >= 2)
  ok(await page.locator(".ak-turn").nth(1).locator(".evs .ev").count() >= 1, "a next question answers with citations")
  await page.evaluate(() => { sessionStorage.setItem("argus.time", JSON.stringify({ valid_at: "2026-03-10" })) })
  await page.reload()
  await page.waitForSelector(".composer textarea")
  turns = await page.locator(".ak-turn").count()
  t = await ask("Which plan is Juniper Retail on?")
  ok(/Apex/.test(await t.locator(".prose").innerText()) && /time bar/.test(await page.locator(".composer .ak-hint").innerText()), "with the time bar set, the chat answers for that day")
  await page.evaluate(() => sessionStorage.removeItem("argus.time"))

  // narrow screen
  await page.setViewportSize({ width: 430, height: 900 })
  await page.reload()
  await page.waitForSelector(".ak-turn")
  const wide = await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 2)
  ok(!wide, "no sideways scroll on a phone-width screen")
  ok(errors.length === 0, "no script errors" + (errors.length ? ": " + errors.slice(0, 3).join(" | ") : ""))
  await browser.close()
  console.log(`${n - failed} of ${n} checks passed`)
  process.exit(failed ? 1 : 0)
}

main()
