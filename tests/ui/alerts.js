// Browser test for change alerts: the alerts screen, filters, read / done / snooze, the keyboard, keeping an ended
// fact, the watch control and its scope, the strip on an entity page, a live alert after a new call, and what
// another person sees. Drives the real UI and checks every write through the API.
//
//   ARGUS_DATABASE_URL=postgres://localhost/alerts argus demo --team --set sign_in.open=true --domain temporal --addr 127.0.0.1:8767 &     (a throwaway database: this test edits it)
//   node tests/ui/alerts.js http://127.0.0.1:8767 [screenshot-dir]
//
// Needs Node 18+ and Playwright. It is not part of the pytest run.
const { chromium } = require("playwright")
const { bar } = require("./lib/person.js")
const sayYes = require("./lib/yes.js")
const fs = require("fs")

const base = process.argv[2] || "http://127.0.0.1:8767"
const shots = process.argv[3]
const as = name => ({ "x-argus-actor": encodeURIComponent(name), "content-type": "application/json" })
const rpc = require("./lib/calls.js")(base, (who = "George") => as(who))
const A = "AlertsService/"
const alerts = (state, who) => rpc(A + "ListAlerts", { state }, who)
const watches = () => rpc(A + "ListWatches", {}).then(r => r.watches)
let failed = 0
const check = (name, ok, detail = "") => {
  console.log(`${ok ? "ok  " : "FAIL"} ${name}${ok ? "" : " " + detail}`)
  if (!ok) failed++
}

async function main() {
  const browser = await chromium.launch()
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: shots ? 2 : 1 })
  const page = await ctx.newPage()
  const errors = []
  page.on("pageerror", e => errors.push(e.message))
  page.on("console", m => m.type() === "error" && !/403|404|409/.test(m.text()) && errors.push(m.text()))
  await sayYes(page)
  const settle = (ms = 700) => page.waitForTimeout(ms)
  const open = async hash => {
    await page.goto(`${base}/#/${hash}`)
    await settle(900)
  }
  const snap = async (name, opts = {}) => {
    if (shots) {
      fs.mkdirSync(shots, { recursive: true })
      await settle(300)
      await page.screenshot({ path: `${shots}/${name}.png`, ...opts })
    }
  }
  const count = sel => page.locator(sel).count()

  await page.goto(base)
  await page.evaluate(() => localStorage.setItem("argus.reviewer", "George"))
  await page.reload()
  await settle(1200)

  // ---- the screen -------------------------------------------------------------------------------------
  const first = await alerts()
  check("the demo opens with alerts of all three kinds", first.alerts.length >= 5 && first.counts.open.contradiction >= 1 && first.counts.open.expiry >= 1 && first.counts.open.change >= 1, JSON.stringify(first.counts))
  await page.goto(base + "/#/alerts")
  check("the tab shows the unread count", (await (await bar.tabs(page)).locator('a[href="#/alerts"] .n').innerText()) === String(first.counts.unread))
  await open("alerts")
  check("every open alert is a card", (await count(".alert")) === first.alerts.length)
  check("each card says why you got it", (await count(".alert .why")) >= first.alerts.length)
  check("each card shows the words that caused it", (await count(".alert .quote")) === first.alerts.length)
  check("a changed value shows before and after", (await count(".alert .val.was")) >= 2 && (await count(".alert .val.now")) >= 2)
  if (shots) {
    await page.setViewportSize({ width: 1440, height: 1560 })
    await snap("01-alerts")
    await page.setViewportSize({ width: 1440, height: 900 })
  }

  await bar.choose(page, "Contradictions", "Kind of alert")
  await settle()
  check("the kind filter narrows the list", (await count(".alert")) === first.counts.open.contradiction && (await count(".alert.k-contradiction")) === first.counts.open.contradiction)
  check("an open contradiction offers to decide it", (await count('.alert a:has-text("Decide which is right")')) === 1)
  await snap("02-contradictions")
  await bar.choose(page, "All", "Kind of alert")
  await settle()

  // ---- read, done, snooze, keyboard -------------------------------------------------------------------
  const changed = page.locator(".alert.k-change").first()
  const cid = await changed.getAttribute("data-alert")
  await bar.alert(changed)
  await settle()
  check("opening a card marks it read", (await alerts()).alerts.find(a => a.id === cid).read === true)
  check("the inbox bell follows", (await rpc("TeamService/GetInbox")).notifications.find(n => n.link === `#/alerts/${cid}`).read === true)
  await changed.locator(".done-btn").click()
  await settle()
  check("Done takes it off the list", (await count(`[data-alert="${cid}"]`)) === 0 && (await alerts()).counts.done === 1)
  await page.keyboard.press("j")
  await page.keyboard.press("j")
  const cur = await page.locator(".alert.current").getAttribute("data-alert")
  await page.keyboard.press("s")
  await settle()
  check("j moves and s snoozes the selected alert", (await alerts("snoozed")).alerts.some(a => a.id === cur) && (await count(`[data-alert="${cur}"]`)) === 0)
  await bar.choose(page, "Snoozed", "State")
  await settle()
  await (await bar.alert(page.locator(".alert").first())).locator('button:has-text("Wake up")').click()
  await settle()
  check("a snoozed alert can be woken", (await alerts("snoozed")).alerts.length === 0)
  await bar.choose(page, "Done", "State")
  await settle()
  await (await bar.alert(page.locator(".alert").first())).locator('button:has-text("Reopen")').click()
  await settle()
  check("a done alert can be reopened", (await alerts()).counts.done === 0)
  await bar.choose(page, "Open", "State")
  await settle()

  // ---- an ended fact that still holds -------------------------------------------------------------------
  const ended = page.locator('.alert:has(.ev:text-is("Ended"))').first()
  const eid = await ended.getAttribute("data-alert")
  const fid = (await alerts()).alerts.find(a => a.id === eid).fact_id
  await bar.alert(ended)
  await ended.locator('button:has-text("It still holds")').click()
  await settle(300)
  await snap("03-still-holds")
  await ended.locator('button:has-text("Keep it current")').click()
  await settle()
  const kept = await rpc("KnowledgeService/GetFact", { id: fid })
  check("keeping an ended fact makes it current again, with no end", kept.state === "committed" && kept.valid_to === null && kept.locked === true, JSON.stringify([kept.state, kept.valid_to]))
  check("and the alert is done", (await alerts("done")).alerts.some(a => a.id === eid))

  // ---- the watch control ----------------------------------------------------------------------------------
  const accounts = (await rpc("KnowledgeService/ListEntities", { q: "", limit: 200 })).items.filter(e => e.class === "account")
  const mine = new Set((await watches()).map(w => w.target_id))
  const fresh = accounts.find(e => !mine.has(e.id))
  await open(`entities/${fresh.id}`)
  check("an entity nobody watches offers Watch", (await page.locator(".btn.watch").innerText()).trim() === "Watch")
  await page.click(".btn.watch")
  await settle()
  check("one click starts watching and opens the choices", (await count(".watch-pop")) === 1 && (await watches()).some(w => w.target_id === fresh.id && w.scope === "all"))
  await page.click('.watch-scope label:has-text("Key details only")')
  await settle()
  check("the watch can be narrowed to key details", (await watches()).find(w => w.target_id === fresh.id).scope === "key")
  await page.click('.watch-scope label:has-text("Only what I pick")')
  await settle()
  check("or to chosen details", (await count(".watch-props input")) >= 2 && (await watches()).find(w => w.target_id === fresh.id).scope === "custom")
  await snap("04-watch")
  await page.click('.watch-scope label:has-text("Every change")')
  await settle()

  // ---- live: a new call about a watched account ---------------------------------------------------------------
  const before = (await alerts()).counts.open.all
  const doc = await rpc("IngestService/PutDocument", { format: "transcript_json", ref: "ui-alerts-1", title: `Call with ${fresh.name}`, content: { id: "ui-alerts-1", date: new Date().toISOString().slice(0, 10), title: `Call with ${fresh.name}`, turns: [{ speaker: "Dana Agent", role: "agent", text: `${fresh.name} has 4321 seats.` }] } })
  const run = await rpc("ExtractionService/StartPopulation", { document_ids: [doc.id || doc.doc_id] })
  check("a new call is read", run.state === "done", JSON.stringify(run).slice(0, 200))
  await page.waitForSelector('.toast:has-text("New alert")', { timeout: 15000 }).catch(() => {})
  check("a toast announces the new alert without a reload", (await count('.toast:has-text("4321")')) === 1)
  await page.waitForSelector('.alert-strip:has-text("4321")', { timeout: 15000 }).catch(() => {})
  check("the entity page lists it", (await count(".alert-strip")) === 1 && (await page.locator(".alert-strip").innerText()).includes("4321"))
  check("the count went up by one", (await alerts()).counts.open.all === before + 1)
  await snap("05-entity")
  if (!(await count(".watch-pop"))) {
    await page.click(".btn.watch")
    await settle(300)
  }
  await page.click('.watch-pop button:has-text("Stop watching")')
  await settle()
  check("Stop watching removes the watch", !(await watches()).some(w => w.target_id === fresh.id))

  // ---- a class, from the ontology -------------------------------------------------------------------------
  const g = await rpc("OntologyService/GetGraph")
  const plan = g.classes.find(c => c.label === "plan")
  await open(`ontology/${plan.id}`)
  await page.click(".btn.watch")
  await settle()
  check("a class can be watched", (await watches()).some(w => w.target_id === plan.id && w.target_kind === "class"))
  await page.keyboard.press("Escape")

  // ---- the side panel ----------------------------------------------------------------------------------------
  await open("alerts")
  check("the watch list shows what I watch", (await count(".watch-list li")) === (await watches()).length)
  await page.locator(".prefs input[type=checkbox]").nth(2).click()
  await settle()
  check("a preference is saved", (await rpc(A + "GetPrefs", {})).owned === false)
  await page.selectOption(".prefs select", "3")
  await settle()
  check("and so is the notice period", (await rpc(A + "GetPrefs", {})).soon_days === 3)
  await page.locator(`.watch-list li:has-text("plan") .x`).click()
  await settle()
  check("a watch can be removed from the list", !(await watches()).some(w => w.target_id === plan.id))

  // ---- from the inbox, and as someone else ---------------------------------------------------------------------
  await open("inbox")
  const link = page.locator('.notes a[href^="#/alerts/"]').first()
  const target = (await link.getAttribute("href")).split("/").pop()
  await link.click()
  await settle(900)
  check("a notification opens its alert, selected", (await page.locator(".alert.current").getAttribute("data-alert")) === target)
  await bar.become(page, "Maria Keller")
  await settle(1500)
  await open("alerts")
  const maria = await alerts("", "Maria Keller")
  check("another person sees her own alerts", (await count(".alert")) === maria.alerts.length && maria.alerts.length > 0)
  check("with her own reasons", (await page.locator(".alert .why").allInnerTexts()).some(t => /You own/.test(t)))
  await snap("06-owner")

  // ---- dark -------------------------------------------------------------------------------------------------------
  if (shots) {
    await bar.become(page, "George")
    await page.emulateMedia({ colorScheme: "dark" })
    await open("alerts")
    await page.setViewportSize({ width: 1440, height: 1200 })
    await snap("07-dark")
  }
  check("no errors in the browser console", errors.length === 0, errors.join(" | "))
  await browser.close()
  console.log(failed ? `${failed} check(s) failed` : "all checks passed")
  process.exit(failed ? 1 : 0)
}

main()
