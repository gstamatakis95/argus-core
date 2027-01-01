// Browser test for Connect an agent: the choices, the lines to paste for each program, that an agent with such a line
// gets in with the role it was given and no more, and that the screen sees it arrive.
//
//   ARGUS_DATABASE_URL=memory:// argus demo --team --set sign_in.open=true --addr 127.0.0.1:8766 &     (a throwaway database: this test edits it)
//   node tests/ui/connect.js http://127.0.0.1:8766 [screenshot-dir]
//
// Needs Node 18+ and Playwright.
const { chromium } = require("playwright")
const fs = require("fs")

const base = process.argv[2] || "http://127.0.0.1:8766"
const shots = process.argv[3]
let failed = 0
const check = (name, ok, detail = "") => {
  console.log(`${ok ? "ok  " : "FAIL"} ${name}${ok ? "" : " " + detail}`)
  if (!ok) failed++
}
const access = async (name, token = "") => {
  const res = await fetch(`${base}/argus.access.v1.AccessService/${name}`, { method: "POST", body: JSON.stringify({ tenant: "default" }),
    headers: { "content-type": "application/json", ...(token && { authorization: `Bearer ${token}` }) } })
  return res.json()
}

// One tool call over MCP with the address and headers that somebody pasted.
async function tool(url, headers, name, args = {}) {
  const send = async (body, more = {}) => {
    const res = await fetch(url, { method: "POST", body: JSON.stringify({ jsonrpc: "2.0", ...body }),
      headers: { "content-type": "application/json", accept: "application/json, text/event-stream", ...headers, ...more } })
    const text = await res.text()
    const line = text.split("\n").find(l => l.startsWith("data: "))
    return { session: res.headers.get("mcp-session-id"), body: line ? JSON.parse(line.slice(6)) : text && res.ok ? JSON.parse(text) : text }
  }
  const hello = await send({ id: 1, method: "initialize", params: { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: "test", version: "1" } } })
  const session = hello.session ? { "mcp-session-id": hello.session } : {}
  await send({ method: "notifications/initialized" }, session)
  const { result = {} } = (await send({ id: 2, method: "tools/call", params: { name, arguments: args } }, session)).body
  return { ok: !!result.content && !result.isError, text: JSON.stringify(result) }
}

async function main() {
  const browser = await chromium.launch()
  const page = await browser.newPage({ viewport: { width: 1440, height: 1040 }, deviceScaleFactor: shots ? 2 : 1 })
  const errors = []
  page.on("pageerror", e => errors.push(e.message))
  const snap = async name => {
    if (!shots) return
    fs.mkdirSync(shots, { recursive: true })
    await page.screenshot({ path: `${shots}/${name}.png` })
  }
  const program = name => page.click(`[aria-label=Program] button:has-text("${name}")`)
  const lines = () => page.textContent("[data-testid=paste]")

  await page.goto(`${base}/#/people`)
  await page.click("a:has-text('Connect an agent') >> nth=-1")
  await page.waitForSelector(".picks")
  check("an agent that builds the graph is what is offered first", (await page.textContent(".picks label.on")).includes("Build the graph"))
  check("no lines before there is an agent", (await page.locator("[data-testid=paste]").count()) === 0)
  await fetch(`${base}/argus.namespaces.v1.NamespacesService/Create`, { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify({ name: "hollow", title: "Hollow" }) })
  await page.reload()
  await page.waitForSelector(".picks")
  const where = page.locator("label:has-text('Where') select"), nothing = page.locator("[data-testid=nothing-there]")
  await where.selectOption("hollow")
  await nothing.waitFor()
  check("it says that a namespace is empty", (await nothing.textContent()).includes("nothing in hollow"))
  await snap("00-empty")
  await where.selectOption("default")
  await nothing.waitFor({ state: "detached" })
  check("it says nothing about one with facts", (await nothing.count()) === 0)
  await page.fill("input[placeholder='Support bot']", "Hermes")
  await snap("01-choose")
  await page.click("text=Add the agent")
  await page.waitForSelector("[data-testid=paste]")

  // ---- what to paste ----
  const claude = await lines()
  const token = (/token=(argus_\S+)/.exec(claude) || [])[1]
  check("Claude Code gets the plugin with the address and the token", claude.includes("claude plugin install argus-knowledge-base ") && claude.includes(`url=${base}`) && !!token, claude)
  await snap("02-paste")
  await program("Cursor")
  const cursor = JSON.parse(await lines()).mcpServers.argus
  check("Cursor gets JSON with the same token", cursor.url === `${base}/mcp` && cursor.headers.Authorization === `Bearer ${token}`)
  await program("Codex")
  check("Codex gets TOML", (await lines()).startsWith("[mcp_servers.argus]") && (await lines()).includes(token))
  await program("Without a server")
  check("without a server there is no token", (await lines()).includes("-- argus mcp") && !(await lines()).includes("argus_"))
  await program("Claude Code")

  // ---- the agent gets in, with its role and no more ----
  check("it waits for the agent", (await page.textContent("[data-testid=arrived]")).includes("Waiting for Hermes"))
  const read = await tool(cursor.url, cursor.headers, "get_ontology")
  check("the agent reads", read.ok, read.text.slice(0, 300))
  const write = await tool(cursor.url, cursor.headers, "change_operation", { operation: "edit_ontology", arguments: { ops: [{ op: "add_class", label: "Renewal", definition: "An extended contract." }] } })
  check("the agent shapes the ontology", write.ok, write.text.slice(0, 300))
  const invite = await tool(cursor.url, cursor.headers, "change_operation", { operation: "create_team", arguments: { tenant: "default", name: "Bots" } })
  check("the agent cannot manage teams", !invite.ok, invite.text.slice(0, 300))
  const told = await tool(cursor.url, cursor.headers, "report_wrong_answer", { question: "Who is the customer?", answer: "Nobody", why: "It is in the sources.", agent: "Hermes" })
  check("the agent may report a mistake", told.ok, told.text.slice(0, 300))
  await page.waitForSelector("text=Hermes is connected", { timeout: 10000 })
  await snap("03-connected")
  const hermes = (await access("ListMembers")).members.find(m => m.handle === "Hermes")
  check("it is a member who works in one namespace", hermes.user.kind === "agent" && hermes.role === "member" && (await access("ListGrants")).grants.some(g => g.subject.id === hermes.user.id && g.role === "editor" && g.namespace === "default"))

  // ---- somebody who may not add agents, and a phone ----
  const low = await browser.newPage({ viewport: { width: 390, height: 844 } })
  low.on("pageerror", e => errors.push(e.message))
  await low.goto(base)
  await low.evaluate(t => sessionStorage.setItem("argus.token", t), token)
  await low.goto(`${base}/#/connect`)
  await low.reload()
  await low.waitForSelector("[data-testid=paste]")
  check("without the right the lines have a gap for a token", (await low.textContent("[data-testid=paste]")).includes("YOUR_TOKEN") && (await low.locator(".picks").count()) === 0)
  check("nothing is wider than a phone", await low.evaluate(() => document.documentElement.scrollWidth <= innerWidth), String(await low.evaluate(() => document.documentElement.scrollWidth)))
  if (shots) await low.screenshot({ path: `${shots}/04-phone.png`, fullPage: true })

  check("no script errors", errors.length === 0, errors.join("; "))
  await browser.close()
  console.log(failed ? `${failed} failed` : "all passed")
  process.exit(failed ? 1 : 0)
}
main().catch(e => {
  console.error(e)
  process.exit(1)
})
