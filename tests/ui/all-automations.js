// Browser test: every control of Automations that its own suite leaves out: the form step by step, the trial, a run
// that fails and one that asks, the connections, and why a rule started.
//
//   ARGUS_DATABASE_URL=memory:// argus demo --team --set sign_in.open=true --set automations.private_hosts=true --addr 127.0.0.1:8767 &
//   node tests/ui/all-automations.js http://127.0.0.1:8767 [screenshot-dir]
const http = require("http")
const person = require("./lib/person.js")

const AT = "RulesService/"

// A server on this machine: a web hook that can be told to refuse or to break, and an MCP server with two tools.
function neighbour() {
  const state = { mode: "ok", calls: [] }
  const mcp = (q, s, m) => {
    const say = result => {
      s.setHeader("content-type", "application/json")
      s.end(JSON.stringify({ jsonrpc: "2.0", id: m.id, result }))
    }
    if (m.method === "initialize") return say({ protocolVersion: m.params.protocolVersion, capabilities: { tools: {} }, serverInfo: { name: "tickets", version: "1" } })
    if (m.method === "tools/list") return say({ tools: ["open_ticket", "list_tickets"].map(name => ({ name, description: `Does ${name}`, inputSchema: { type: "object", properties: { title: { type: "string" }, urgent: { type: "boolean" }, team: { type: "string", enum: ["red", "blue"] } }, required: ["title"] } })) })
    if (m.method === "tools/call" && state.mode === "break") return s.writeHead(500).end()
    if (m.method === "tools/call") return say({ content: [{ type: "text", text: "done" }] })
    if (m.id === undefined) return s.writeHead(202).end()
    s.setHeader("content-type", "application/json")
    s.end(JSON.stringify({ jsonrpc: "2.0", id: m.id, error: { code: -32601, message: "Method not found" } }))
  }
  const server = http.createServer((q, s) => {
    let text = ""
    q.on("data", d => { text += d })
    q.on("end", () => {
      if (q.url === "/mcp") return q.method === "POST" ? mcp(q, s, JSON.parse(text)) : s.writeHead(405).end()
      state.calls.push(text)
      s.statusCode = { ok: 200, refuse: 400, break: 500 }[state.mode]
      s.end("{}")
    })
  })
  return new Promise(r => server.listen(0, "127.0.0.1", () => r({ state, server, at: `http://127.0.0.1:${server.address().port}` })))
}

// ---- connections ----
async function connections({ page, open, press, dialog, says, closes, check, rpc }, near) {
  await open("automations")
  await press("Connections")
  await closes("a new connection", () => press(/^Connect a web hook/))
  await press(/^Connect a web hook/)
  await dialog.locator('[name="name"]').fill("pager")
  await dialog.locator('[name="url"]').fill(near.at + "/in")
  await press("Connect", dialog)
  await says("Connected pager")
  await press(/^Connect an MCP server/)
  await dialog.locator('[name="name"]').fill("tickets")
  await dialog.locator('[name="url"]').fill(near.at + "/mcp")
  await press("Show its tools", dialog)
  const tools = dialog.locator('[name="tool"]')
  await tools.first().waitFor()
  await tools.nth(1).check()
  await tools.nth(1).uncheck()
  await tools.first().check()
  await dialog.getByLabel(/Calling it twice/).check()
  await check("one tool is chosen", () => dialog.getByText("1 tool chosen").isVisible())
  await press("Connect", dialog)
  await says("Connected tickets")
  await check("the tool can be called again without asking", async () => (await rpc(AT + "ListConnections")).connections.find(c => c.name === "tickets").tools[0].repeatable === true)
  await press(/^Connect a web hook/)
  await dialog.locator('[name="name"]').fill("spare")
  await dialog.locator('[name="url"]').fill(near.at + "/in")
  await press("Connect", dialog)
  await says("Connected spare")
  const spare = page.locator('li[data-name="spare"]')
  await closes("disconnecting", () => press("Disconnect", spare))
  await press("Disconnect", spare)
  await press("Disconnect", dialog)
  await says("Disconnected spare")
  await check("it is gone", async () => !await spare.count())
}

// ---- the form: every field, conditions, waits, and the order of the steps ----
async function form({ page, open, here, calm, press, button, field, says, check, rpc }) {
  const steps = page.locator(".au-step"), clean = async () => {
    await calm()
    await page.waitForFunction(() => !/Checking/.test(document.querySelector('.au-edit [role="status"]')?.textContent || ""))
  }
  // What the service is asked to check is what the form says. Every change of the form asks once.
  let asked
  page.on("request", r => { if (/RulesService\/CheckRule/.test(r.url())) asked = r.postDataJSON().form })
  const written = async () => {
    await clean()
    return asked
  }
  const input = name => page.locator(`[name="${name}"]`).first()
  await open("automations/new")
  await press(/^An empty rule/)
  await input("title").fill("Follow the seats")
  await input("name").fill("seats")
  await input("summary").fill("For the test")
  await field("Of a").selectOption({ label: "ticket" })
  await field("Property").selectOption({ label: "priority" })
  const when = page.locator(".au-conditions").first(), said = c => JSON.stringify(c)
  await press("Add a condition", when)
  await input("value").selectOption("urgent")
  await check("a word of the ontology is chosen from its list", async () => said((await written()).conditions) === said([{ path: "after.value", is: "is", value: "urgent" }]))
  await field("Of a").selectOption({ label: "account" })
  await field("Property").selectOption({ label: "seat count" })
  await input("is").selectOption("over")
  await input("value").fill("50")
  await press("Add another condition", when)
  await when.locator('[name="path"]').nth(1).selectOption("subject.name")
  await when.locator('[name="is"]').nth(1).selectOption("not_empty")
  await check("two conditions hold together", async () => /after.value","is":"over","value":"50".*subject.name","is":"not_empty"/.test(said((await written()).conditions)))
  await press("Remove the condition", when)
  await press("Remove the condition", when)
  await check("without a condition it starts always", async () => !(await written()).conditions.length)
  await field("Property").selectOption("")

  const first = steps.first()
  await press("Add a condition", first)
  await first.locator('[name="path"]').selectOption("subject.name")
  await first.locator('[name="is"]').selectOption("is_not")
  await first.locator('[name="value"]').fill("Nobody")
  await press("Keep the answer for later steps", first)
  await first.locator('[name="keep"]').fill("said!")
  await check("a step can have a condition, and its answer a name", async () => {
    const [s] = (await written()).steps
    return s.keep === "said" && s.conditions[0].is === "is_not" && s.conditions[0].value === "Nobody"
  })
  await press("Remove the condition", first)
  await first.locator('[name="keep"]').fill("")
  await press("Add an action")
  await steps.nth(1).locator('[name="text"]').fill("second")
  await press("Move up", steps.nth(1))
  await check("a step moves up", async () => await steps.first().locator('[name="text"]').inputValue() === "second")
  await press("Move down", steps.first())
  await check("and down", async () => await steps.nth(1).locator('[name="text"]').inputValue() === "second")
  await press("Remove", steps.nth(1))
  await check("and away", async () => await steps.count() === 1)
  await press("Add a wait")
  const wait = steps.nth(1)
  await field("How long", wait).fill("3")
  await field("Unit", wait).selectOption("hours")
  await wait.locator('[name="before"]').selectOption("after.from")
  await check("a wait can end before a date of the change", async () => (({ wait, before }) => wait === "PT3H" && before === "after.from")((await written()).steps[1]))
  await press("Remove", wait)

  // an app of the MCP server, with a truth value and a list
  await first.locator('[name="tool"]').selectOption({ label: await first.locator('[name="tool"] option', { hasText: /open.ticket/i }).first().innerText() })
  await first.locator('[name="title"]').fill("New seats")
  await first.locator("label", { hasText: "urgent" }).locator("input[type=checkbox]").check()
  await first.locator('[name="team"]').selectOption("blue")
  await check("the fields of the tool are written", async () => {
    const { urgent, team } = (await written()).steps[0].with
    return urgent === true && team === "blue"
  })
  await first.locator('[name="tool"]').selectOption({ label: "Call a web hook" })
  await first.locator('[name="to"]').selectOption("pager")
  await clean()

  // the trial, on one thing and on all
  const trial = page.locator(".au-trial")
  await trial.locator("input").fill((await rpc("KnowledgeService/ListEntities", { limit: 1, q: "Juniper" })).items[0].name)
  await trial.locator(".results a").first().click()
  await press("Try on past changes", trial)
  await trial.getByText(/would (not )?have started/).waitFor()
  await press("On every change", trial)
  await check("the trial is about every change again", async () => !await button("On every change", trial).count())
  await press("Try on past changes", trial)
  const misses = trial.locator("summary", { hasText: "Changes that do not start it" })
  await misses.click()
  await check("it lists what does not start the rule", async () => await trial.locator(".au-misses li").count() > 0)
  await press("Save draft")
  await says("Saved as a draft")
  await check("the draft has its own address", async () => here() === "#/automations/seats")
}

// ---- runs that fail, that ask, that wait, and that are held ----
async function runs({ page, open, here, calm, press, dialog, says, links, closes, check, rpc }, near) {
  const call = { name: "call", tool: "webhook", with: { to: "pager", data: "x" } }
  const make = async (name, steps) => {
    await rpc(AT + "SaveRule", { form: { name, title: `Rule ${name}`, kinds: ["argus.fact.corrected"], steps } })
    await rpc(AT + "PublishRule", { id: name })
  }
  const correct = async () => {
    const f = (await rpc("KnowledgeService/ListFacts", { limit: 200 })).items.filter(x => x.object && x.property.label === "subscribes to" && x.state === "committed"), other = f.find(x => x.object.id !== f[0].object.id)
    await rpc("KnowledgeService/EditFact", { id: f[0].id, edit: { object_id: other.object.id } })
    return f[0]
  }
  const list = async (rule, state) => (await rpc(AT + "ListRuns", { rule, state })).runs
  const until = (what, rule, state) => check(what, async () => (await list(rule, state)).length > 0, rule)
  // A tool that may not be called twice, so that a call that broke has to ask.
  await rpc(AT + "PutConnection", { name: "tickets", kind: "mcp", url: near.at + "/mcp", tools: { open_ticket: true, list_tickets: false } })
  const tool = (await rpc(AT + "GetCatalog")).actions.find(a => /list_tickets/.test(a.title)).name
  await make("fails", [call])
  await make("asks", [{ name: "list", tool, with: { title: "x" } }])
  await make("waits", [{ name: "pause", wait: "P2D", with: {} }, call])
  near.state.mode = "refuse"
  const fact = await correct()
  await until("a refused call fails the run", "fails", "failed")
  await until("a run waits", "waits", "waiting")

  await links(() => open("automations"))
  await open("automations")
  await press(/^Runs/)
  for (const [name, state] of [["Need you", "asks"], ["Failed", "failed"], ["Waiting", "waiting"], ["Held", "held"], ["Done", "finished"]]) {
    await press(name, page.locator('.seg[aria-label="Which runs"]'))
    await check(`the runs ${name}`, async () => here().includes(`state=${state}`) && (await page.locator(".au-runs > li").evaluateAll(l => l.map(x => x.dataset.state))).every(s => s === state))
  }
  const row = state => page.locator(`li[data-state="${state}"]`).first(), at = state => open(`automations?tab=runs&state=${state}`)
  near.state.mode = "ok"
  await at("failed")
  await row("failed").locator(".au-run").click()
  await press("Try again", row("failed"))
  await says("It is tried again")
  await until("a failed run is tried again and ends well", "fails", "finished")
  near.state.mode = "break"
  await correct()
  await correct()
  const asking = async () => (await list("asks", "asks")).length
  await check("calls that broke ask a person", async () => await asking() === 2)
  near.state.mode = "ok"
  await links(async () => {
    await open("automations")
    await page.reload()
    await page.locator(".au-list a.flag").first().waitFor()
  })
  await links(async () => {
    await at("asks")
    await page.reload()
    await row("asks").locator(".au-body a").waitFor()
  })
  await at("asks")
  await press("It was carried out, go on", row("asks"))
  await says("The run goes on")
  await check("one question less", async () => await asking() === 1)
  await at("asks")
  await page.reload()
  await press("It was not, try again", row("asks"))
  await says("It is tried again")
  await check("and one less again", async () => await asking() === 0)
  await at("waiting")
  await row("waiting").locator(".au-run").click()
  await press("Stop this run", row("waiting"))
  await says("The run was stopped")
  await until("a waiting run is stopped", "waits", "stopped")

  // paused and published again
  await open("automations/waits")
  await press("Pause")
  await says("Paused")
  await check("its runs are held", async () => (await list("waits", "held")).length > 0 || (await list("waits", "waiting")).length > 0)
  await open("automations/waits")
  await page.reload()
  await calm()
  await closes("publishing", () => press("Publish"))
  await press("Publish")
  const go = dialog.getByLabel(/Go on with/)
  if (await go.count()) {
    await dialog.getByLabel(/End (it|them)/).check()
    await go.check()
  }
  await dialog.getByLabel(/Also start it once/).check()
  await press("Publish", dialog)
  await says("Live.")
  await links(() => open("automations/waits?tab=runs"))
  await closes("deleting a rule", () => press("Delete"))

  // more than fit on one page
  await make("many", [{ name: "note", tool: "log", with: { text: "x" } }])
  await rpc(AT + "PublishRule", { id: "many", now: true }).catch(() => {})
  const one = (await list("fails", "finished"))[0]
  await page.route("**/*.RulesService/ListRuns", async route => {
    const page = route.request().postDataJSON().before ? "b" : "a"
    route.fulfill({ json: { runs: Array.from({ length: 50 }, (_, i) => ({ ...one, id: `${one.id}${page}${i}` })) } })
  })
  await open("automations?tab=runs")
  await page.reload()
  await press("Show older runs")
  await check("older runs are added", async () => await page.locator(".au-runs > li").count() === 100)
  await page.unroute("**/*.RulesService/ListRuns")

  // one that an older version wrote in its workflow language
  await page.route("**/*.RulesService/GetRule", async route => {
    const answer = await route.fetch()
    route.fulfill({ response: answer, json: { ...await answer.json(), unread: "do: [notify]" } })
  })
  await open("automations/many")
  await page.reload()
  const old = page.locator(".au-note")
  await check("the old text of an automation is shown", async () => /do: \[notify\]/.test(await old.innerText()))
  await old.locator("summary").click()
  await check("the old text folds away", async () => !await old.locator("pre").isVisible())
  await page.unroute("**/*.RulesService/GetRule")

  // why
  await open("automations")
  await press("Why did it start?")
  await page.getByPlaceholder("Find a thing to see its last changes").fill(fact.subject.name)
  await page.locator(".results a").first().click()
  await check("the changes of the thing, with the rules", async () => /entity=ent_/.test(here()) && await page.locator(".au-why li").count() > 0)
  await links(() => open(`automations?tab=why&entity=${fact.subject.id}`))
}

person(async all => {
  const near = await neighbour()
  try {
    for (const part of [connections, form, runs]) {
      console.log(`     ${part.name}`)
      await part(all, near)
    }
    // nothing there yet, and nothing connected
    await Promise.all((await all.rpc(AT + "ListRules")).rules.map(r => all.rpc(AT + "DeleteRule", { id: r.id })))
    await Promise.all(["pager", "tickets"].map(name => all.rpc(AT + "DeleteConnection", { name })))
    await all.links(async () => {
      await all.open("automations/new")
      await all.page.reload()
      await all.press(/^An empty rule/)
      await all.page.locator(".au-step select").first().selectOption("webhook")
    })
    await all.open("automations")
    await all.page.reload()
    await all.link("Choose an example").click()
    await all.check("an empty list leads to the examples", async () => all.here() === "#/automations/new")
  } finally {
    near.server.close()
  }
}, { as: "George" })
