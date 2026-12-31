// Browser test for what agents suggest: an agent calls the tools over MCP, nothing changes in the graph, and a person
// accepts, rejects, or changes their mind on the Review screen.
//
//   argus demo --team --set sign_in.open=true --addr 127.0.0.1:8769 &
//   node tests/ui/suggestions.js http://127.0.0.1:8769 [screenshot-dir]
//
// Needs Node 18+ and Playwright, and a fresh demo database (the test changes facts).
const { chromium } = require("playwright")
const { bar } = require("./lib/person.js")
const fs = require("fs")

const base = process.argv[2] || "http://127.0.0.1:8769"
const shots = process.argv[3]
let failed = 0
const check = (name, ok, detail = "") => {
  console.log(`${ok ? "ok  " : "FAIL"} ${name}${ok ? "" : " " + detail}`)
  if (!ok) failed++
}
const rpc = require("./lib/calls.js")(base)
// An agent's call, as an MCP client sends it.
const tool = async (name, args) => {
  const res = await fetch(base + "/mcp", { method: "POST", headers: { accept: "application/json, text/event-stream", "content-type": "application/json" },
    body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/call", params: { name, arguments: args } }) })
  return JSON.parse((await res.json()).result.content[0].text)
}

async function main() {
  // ---- what the agents send ----
  const facts = (await rpc("KnowledgeService/ListFacts", { limit: 400 })).items.filter(f => f.state === "committed" && f.assertion_status === "asserted" && f.subject)
  const of = label => facts.filter(f => f.property.label === label)
  const plans = [...new Set(of("subscribes to").map(f => f.object.name))]
  const [plan, ...rest] = of("subscribes to").filter((f, i, all) => all.findIndex(x => x.subject.id === f.subject.id) === i)
  // The second customer is one that never had some plan, which depends on the order the facts come in.
  let other, had
  for (other of rest) {
    had = (await rpc("KnowledgeService/GetEntity", { id: other.subject.id })).facts.map(f => f.object?.name)
    if (plans.some(p => !had.includes(p))) break
  }
  const day = back => new Date(Date.now() - back * 864e5).toISOString().slice(0, 10), later = day(0), newPlan = plans.find(p => p !== plan.object.name), seats = of("seat count").find(f => ![plan, other].some(p => p.subject.id === f.subject.id))
  const quoted = other.evidence[0]
  const before = (await rpc("WorkbenchService/GetOverview")).suggestions
  const add = await tool("suggest_fact", { subject: plan.subject.id, property: "subscribes to", object: newPlan, valid_from: later, agent: "Billing agent",
    why: "The signed order form of December names the new plan.", source: "Order form 2211, page 1" })
  await tool("suggest_fact", { subject: plan.subject.id, property: "subscribes to", object: newPlan, valid_from: later, agent: "Billing agent", why: "Seen again." })
  const old = await tool("suggest_fact", { subject: other.subject.id, property: "subscribes to", object: plans.find(p => !had.includes(p)), valid_from: day(500), agent: "Billing agent", why: "An old order form names this plan." })
  const contact = await tool("suggest_fact", { subject: "Nora Example", subject_class: "contact", property: "from", object: other.subject.id, agent: "Inbox agent",
    why: "She signed the last three mails for this account.", quote: "Nora Example, Head of Operations" })
  const wrong = await tool("report_wrong_answer", { fact_id: seats.id, correct_to: 12345, agent: "Support agent", why: "The admin page of the account shows another number.",
    quote: quoted.quote, doc_id: quoted.doc_id })
  const gone = await tool("report_wrong_answer", { fact_id: other.id, agent: "Support agent", why: "The account says it never had this plan." })
  const answer = await tool("report_wrong_answer", { question: "Which account is the largest?", answer: "None of them.", agent: "Support agent", why: "Seat counts are known, so this can be answered." })
  check("every call is told to wait", [add, old, contact, wrong, gone, answer].every(r => r.status === "waiting"), JSON.stringify([add, old, contact, wrong, gone, answer]))
  check("the summary counts them", before === 0 && (await rpc("WorkbenchService/GetOverview")).suggestions === 6)
  check("nothing changed in the graph", (await rpc("KnowledgeService/ListFacts", { limit: 400 })).items.every(f => !f.suggested_by) && (await rpc("KnowledgeService/ListEntities", { q: "Nora Example" })).items.length === 0)

  const browser = await chromium.launch()
  const page = await browser.newPage({ viewport: { width: 1440, height: 1000 }, deviceScaleFactor: shots ? 2 : 1 })
  const errors = []
  page.on("pageerror", e => errors.push(e.message))
  page.on("console", m => m.type() === "error" && errors.push(m.text()))
  const settle = (ms = 500) => page.waitForTimeout(ms)
  const snap = async name => {
    if (shots) {
      fs.mkdirSync(shots, { recursive: true })
      await page.locator(".toasts").evaluate(e => { e.style.display = "none" })
      await settle(250)
      await page.screenshot({ path: `${shots}/${name}.png` })
      await page.locator(".toasts").evaluate(e => { e.style.display = "" })
    }
  }
  const card = r => page.locator(`.sg[data-id="${r.id}"]`)
  const text = async l => (await l.innerText()).replace(/\s+/g, " ")
  const press = async (r, name) => {
    await card(r).getByRole("button", { name, exact: true }).click()
    await settle(800)
  }
  await page.goto(base + "/")
  await page.evaluate(() => localStorage.setItem("argus.reviewer", "Dana Okafor"))

  // ---- the list ----
  await page.goto(base + "/#/review")
  await page.reload()
  const tab = (await bar.tabs(page)).locator("a", { hasText: "Suggested by agents" })
  await tab.waitFor()
  await settle(800)
  check("the tab shows how many wait", /6$/.test(await text(tab)))
  await tab.click()
  await page.waitForSelector(".sg")
  check("all six are listed", await page.locator(".sg").count() === 6)
  check("the page says they are not in the graph", /not in the graph/.test(await text(page.locator(".lede"))))
  const first = await text(card(add))
  check("a suggestion names its agent, why and how often", /from Billing agent/.test(first) && /signed order form/.test(first) && /sent 2 times/.test(first), first)
  check("it shows the value it would replace", first.includes("In place of") && first.includes(plan.object.name), first)
  check("the source an agent names is text", /Order form 2211/.test(first) && await card(add).locator(".sg-source a").count() === 0)
  check("a new entity is marked", /Nora Example new contact/.test(await text(card(contact))))
  check("a quote nobody checked says so", /Not checked/.test(await text(card(contact))))
  check("a checked quote opens its source", await card(wrong).locator("button.quote").count() === 1)
  check("a correction shows both values", /Change to/.test(await text(card(wrong))) && (await text(card(wrong))).includes("12345"))
  check("an older value is shown with the one that ended it", /Until/.test(await text(card(old))) && !/In place of/.test(await text(card(old))), await text(card(old)))
  await snap("01-waiting")

  // ---- the person decides ----
  await press(add, "Accept")
  const live = (await rpc("KnowledgeService/ListFacts", { limit: 400, q: plan.subject.name })).items.find(f => f.suggested_by === "Billing agent")
  check("accepting puts the fact in the graph, locked", !!live && live.state === "committed" && live.object.name === newPlan && live.locked && live.review === "ACCEPTED", JSON.stringify(live))
  await press(contact, "Accept")
  check("accepting makes the new entity", (await rpc("KnowledgeService/ListEntities", { q: "Nora Example" })).items.length === 1)
  await press(wrong, "Accept")
  const seat = (await rpc("KnowledgeService/ListFacts", { limit: 400, q: seats.subject.name })).items.filter(f => f.state === "committed" && f.assertion_status === "asserted" && f.property.label === "seat count" && f.subject.id === seats.subject.id)
  check("accepting a correction changes the value", seat.length === 1 && String(seat[0].value) === "12345", JSON.stringify(seat.map(f => f.value)))
  await card(gone).getByRole("button", { name: "Add a note" }).click()
  await card(gone).getByLabel("Note").fill("The contract says otherwise")
  await press(gone, "Reject")
  check("rejecting keeps the fact", (await rpc("KnowledgeService/ListFacts", { limit: 400, q: other.subject.name })).items.some(f => f.id === other.id && f.state === "committed"))
  const again = await tool("report_wrong_answer", { fact_id: other.id, agent: "Support agent", why: "Still wrong." })
  check("the agent reads the answer and cannot ask again", again.status === "rejected" && again.note === "The contract says otherwise", JSON.stringify(again))
  await press(old, "Accept")
  check("an accepted older value leaves the current one", (await rpc("KnowledgeService/ListFacts", { limit: 400, q: other.subject.name })).items.some(f => f.id === other.id && f.state === "committed"))
  await press(answer, "Handled")
  check("an empty list explains itself", /No suggestions are waiting/.test(await text(page.locator(".panel.empty"))))

  // ---- afterwards ----
  await bar.choose(page, "Accepted", "State")
  await page.waitForSelector(".sg")
  check("accepted ones say who decided", await page.locator(".sg").count() === 5 && /Accepted by Dana Okafor/.test(await text(card(add))))
  await bar.choose(page, "Rejected", "State")
  await card(gone).waitFor()
  check("a rejected one keeps the note", /The contract says otherwise/.test(await text(card(gone))))
  await snap("02-rejected")
  await page.goto(`${base}/#/entities/${plan.subject.id}`)
  await page.locator(".tag", { hasText: "suggested by Billing agent" }).first().waitFor()
  check("the fact names the agent on the entity page", true)
  await snap("03-entity")
  await page.goto(`${base}/#/review?tab=suggestions&state=rejected`)
  await card(gone).waitFor()
  await press(gone, "Accept after all")
  check("a person can change their mind", !(await rpc("KnowledgeService/ListFacts", { limit: 400, q: other.subject.name })).items.some(f => f.id === other.id && f.state === "committed"))

  check("no script errors", errors.length === 0, errors.join(" | "))
  await browser.close()
  console.log(failed ? `${failed} failed` : "all passed")
  process.exit(failed ? 1 : 0)
}

main().catch(e => {
  console.error(e)
  process.exit(1)
})
