// A person at the workbench, for the suites all-*.js. They use every control of a screen the way a person would, and
// then look at the screen or ask the service what came of it. `person(run)` opens a browser, hands `run` the helpers
// below, and ends with a check that the browser reported no errors.
//
// Nothing here sleeps. A check that takes a function asks again until the answer is yes, or gives up after some seconds.
const { chromium } = require("playwright")
const fs = require("fs")
const calls = require("./calls.js")

const base = process.argv[2] || "http://127.0.0.1:8767"
const shots = process.argv[3]
const PATIENCE = 8000
let failed = 0

const wait = ms => new Promise(done => setTimeout(done, ms))

// Notes one result. `ok` is a value, or a function that is asked until it says yes.
async function check(name, ok, detail = "") {
  let last = ok
  const until = Date.now() + PATIENCE
  if (typeof ok === "function") {
    do {
      try {
        last = await ok()
      } catch (e) {
        last = false
        detail = e.message.split("\n")[0]
      }
      if (last) break
      await wait(80)
    } while (Date.now() < until)
  }
  console.log(`${last ? "ok  " : "FAIL"} ${name}${last ? "" : " " + detail}`)
  if (!last) failed++
  return !!last
}

// The service as one of the team sees it, by the same calls as the workbench makes.
const service = name => {
  const rpc = calls(base)
  return (call, body) => rpc(call, body, name)
}

// The links that the page shows now, with every part that folds out open. A link is of the same kind as another when the
// same line of the source draws it, or else when the two look alike.
const linksOf = () => {
  document.querySelectorAll("#root details:not([open]) > summary").forEach(s => s.click())
  return [...document.querySelectorAll("#root a[href]:not([href='#'])")].map((a, at) => ({
    at, seen: a.getClientRects().length > 0,
    kind: a.dataset.control || `${a.className} ${a.parentElement.className} ${a.getAttribute("href").split(/[/?]/)[1]}`,
  })).filter(l => l.seen)
}
const NOWHERE = /There is no such screen|Could not load this|Could not reach the service/

// Gives a function that follows every link on the page of a kind that it has not followed before. `show` brings the page
// back to the state it was in. A link has to lead to the address it promises, and to a screen that has something to say.
function follower(page, here, ready) {
  const seen = new Set(), missed = {}
  const follow = async ({ at, kind }) => {
    seen.add(kind)
    const link = page.locator("#root a[href]:not([href='#'])").nth(at)
    // Read at the click itself, for a list can be sorted anew or get another link a moment before it.
    await page.evaluate(() => document.addEventListener("click", e => {
      const a = e.target.closest("a[href]")
      window.followed = a?.getAttribute("href")
      window.used = a?.dataset.control
    }, { once: true, capture: true }))
    let to = await link.getAttribute("href")
    if (!to.startsWith("#")) {
      await link.evaluate(a => a.addEventListener("click", e => e.preventDefault(), { once: true }))
      await link.click()
      return check(`the link to ${to} answers`, to.startsWith("http") || (await fetch(base + to)).ok)
    }
    await link.click()
    to = await page.evaluate(() => window.followed) || to
    // The click met a neighbour, so this one is still to be followed. Three times at most.
    const used = await page.evaluate(() => window.used)
    if (used && used !== kind && (missed[kind] = (missed[kind] || 0) + 1) <= 3) seen.delete(kind)
    if (!await check(`a link leads to ${to}`, () => decodeURIComponent(here()).startsWith(decodeURIComponent(to)), here())) return
    await ready()
    const text = await page.locator(".page").innerText()
    await check(`${to} is a screen`, !NOWHERE.test(text), text.slice(0, 200))
  }
  return async show => {
    for (;;) {
      await show()
      await page.waitForLoadState("networkidle")
      const next = (await page.evaluate(linksOf)).find(l => !seen.has(l.kind))
      if (!next) return seen.size
      await follow(next)
      await page.waitForTimeout(100)
      if (await page.locator(".drawer, .modal").count()) await page.reload()
    }
  }
}

// The bar at the top, whose lists open with a click. Each of these opens one and gives what is in it.
const opened = async (page, name, what) => {
  const list = page.locator(what)
  if (!await list.count()) await page.getByRole("button", { name, exact: true }).first().click()
  await list.waitFor()
  return list
}
const bar = {
  places: page => opened(page, "Go to a screen", ".places"),
  tabs: page => opened(page, "In this place", ".topbar .tabs .pop"),
  you: page => opened(page, "You and this workspace", ".topbar .who"),
  namespace: page => opened(page, "More about this namespace", ".ns-picker .menu"),
  shut: async page => {
    await page.evaluate(() => new Promise(done => setTimeout(done, 40)))
    await page.keyboard.press("Escape")
  },
  // A click where nothing is: what was open closes, and a field is left.
  away: page => page.locator("main.page").click({ position: { x: 3, y: 3 } }),
  // Who is in, by the text of the list behind the picture.
  who: async page => {
    const text = await (await bar.you(page)).innerText()
    await bar.shut(page)
    return text
  },
  become: async (page, name) => {
    await (await bar.you(page)).locator("select").selectOption(name)
    await bar.shut(page)
  },
  // An alert says all it has to say once it is picked.
  alert: async card => {
    if (!/current/.test(await card.getAttribute("class"))) await card.locator("time").click()
    return card
  },
  // Picks one of a choice that is folded into a button. `label` names the choice when a screen has several.
  choose: async (page, name, label) => {
    const one = label ? page.locator(`.choice[aria-label="${label}"]`) : page.locator(".choice").first()
    if (!await one.locator(".options").count()) await one.locator(".now").click()
    await one.locator(".options button", { hasText: name }).first().click()
  },
}

// What a person does on one page.
function hands(page) {
  const here = () => new URL(page.url()).hash
  const ready = async () => {
    await page.locator(".page h1, .gate h1, .page .empty").first().waitFor()
    await page.waitForFunction(() => !document.querySelector(".page .skeleton"))
  }
  const open = async hash => {
    await page.goto(`${base}/#/${hash}`)
    await ready()
  }
  const button = (name, scope = page) => scope.getByRole("button", { name, exact: typeof name === "string" }).first()
  const link = (name, scope = page) => scope.getByRole("link", { name, exact: typeof name === "string" }).first()
  // A field by its label or by what stands in it while it is empty. The words of a label around a list are its first ones,
  // the rest are the choices.
  const field = (name, scope = page) => {
    const exact = typeof name === "string", ways = scope.getByLabel(name, { exact }).or(scope.getByPlaceholder(name, { exact }))
    const around = scope.locator(`xpath=.//label[normalize-space(text()[1])=${JSON.stringify(name)}]//*[self::input or self::select or self::textarea]`)
    return (exact ? ways.or(around) : ways).first()
  }
  const dialog = page.locator(".modal")
  // What just appeared listens to keys a moment later, which no person is quick enough to notice.
  const settled = () => page.evaluate(() => new Promise(done => requestAnimationFrame(() => setTimeout(done, 40))))
  // Presses a button. One that is folded into a choice is looked up there first, the way a person opens the list.
  const press = async (name, scope = page) => {
    const it = button(name, scope), choices = scope.locator("xpath=descendant-or-self::*[contains(concat(' ', @class, ' '), ' choice ')]")
    if (!await it.count()) await settled()   // the list of the choice before may still be closing
    for (let i = 0; !await it.count() && i < await choices.count(); i++) {
      const one = choices.nth(i), now = one.locator(".now")
      if (!await one.locator(".options").count()) await now.click()
      if (await button(name, one).count()) return button(name, one).click()
      await now.click()
    }
    return it.click()
  }
  // Waits for the message at the bottom, and marks it as heard so that the next one is not taken for it.
  const says = async text => {
    const toast = page.locator(".toast:not([data-heard])", { hasText: text }).last()
    const ok = await check(`it says “${text}”`, () => toast.count(), "")
    if (!ok) console.log("     it said: " + (await page.locator(".toast").allInnerTexts()).join(" | "))
    await page.evaluate(() => document.querySelectorAll(".toast").forEach(t => { t.dataset.heard = "yes" }))
    return ok
  }
  // Follows a link, looks where it went, and comes back the way the browser does.
  const leads = async (what, to, where, back = true) => {
    const from = page.url()
    await to.click()
    await check(`${what} leads to ${where}`, () => where.test(here()), here())
    if (!back) return
    await page.goBack()
    await page.waitForURL(from)
    await page.waitForFunction(() => !document.querySelector(".page .skeleton"))
  }
  // A dialog that was opened by mistake closes in every way there is, and does nothing. `show` opens it.
  const closes = async (what, show, name = "Cancel") => {
    const ways = { [`the button ${name}`]: () => press(name, dialog), Escape: () => page.keyboard.press("Escape"), "a click beside it": () => page.locator(".modal-back").click({ position: { x: 5, y: 5 } }) }
    for (const [way, act] of Object.entries(ways)) {
      await show()
      await dialog.waitFor()
      await settled()
      await act()
      await check(`${what} closes with ${way}`, async () => !await dialog.count())
    }
  }
  // Clicks what starts a download and gives its name and text.
  const saved = async what => {
    const [file] = await Promise.all([page.waitForEvent("download"), what.click()])
    return { name: file.suggestedFilename(), text: fs.readFileSync(await file.path(), "utf8") }
  }
  // Opens a part that folds out, when it is not open yet.
  const unfold = async summary => {
    if (!await summary.evaluate(s => s.parentElement.open)) await summary.click()
  }
  // Waits until the answer to the last click is on the screen, where nothing says that it is.
  const calm = async () => {
    await page.waitForTimeout(150)
    await page.waitForLoadState("networkidle")
    await settled()
  }
  // What the workbench does when somebody else changed something: every screen loads again.
  const reloaded = async () => {
    await page.evaluate(() => import("./app/js/ui.js").then(ui => ui.bus.emit("changed")))
    await calm()
  }
  // Escape, once what just opened listens to it.
  const escape = async () => {
    await settled()
    await page.keyboard.press("Escape")
  }
  // Changes what the service answers, for what a demo never has. Gives back what ends it.
  const pretend = async (address, change) => {
    await page.route(address, async route => {
      const r = await route.fetch(), d = await r.json()
      await route.fulfill({ response: r, json: change(d) || d }).catch(() => {})   // the page has gone on
    })
    return () => page.unroute(address)
  }
  const undo = async () => {
    await page.locator(".toast button", { hasText: "Undo" }).last().click()
    await says("Undone")
  }
  const choose = (name, label) => bar.choose(page, name, label)
  // Picks a row of a list, and gives the pane beside the list, which then has all about it.
  const pane = page.locator(".pane"), pick = async row => {
    await calm()   // the list of the address before stays until the new one is there
    await row.locator("td").nth(-2).click()
    await check("the row is picked", async () => await row.getAttribute("aria-current") === "true")
    return pane
  }
  return { page, choose, pane, pick, here, settled, open, button, link, field, dialog, press, says, leads, closes, saved, undo, unfold, escape, calm, reloaded, pretend, links: follower(page, here, ready) }
}

// Runs one suite. `as` is who sits at the workbench, `fine` are errors that the suite causes on purpose.
module.exports = async (run, { as = "Maria Keller", fine = /status of 4/ } = {}) => {
  const browser = await chromium.launch()
  const errors = []
  // Somebody opens the workbench in a browser of their own.
  const arrives = async (name, options = {}) => {
    const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: shots ? 2 : 1, ...options })
    const page = await context.newPage()
    page.setDefaultTimeout(PATIENCE)
    if (name) await page.addInitScript(n => localStorage.getItem("argus.reviewer") || localStorage.setItem("argus.reviewer", n), name)
    page.on("pageerror", e => errors.push(e.message))
    page.on("console", m => m.type() === "error" && !fine.test(m.text()) && errors.push(m.text()))
    return hands(page)
  }
  const me = await arrives(as)
  const snap = async (name, p = me.page) => {
    if (shots) await p.screenshot({ path: `${shots}/${name}.png` })
  }
  try {
    await run({ ...me, rpc: service(as), check, service, arrives, snap, base })
  } catch (e) {
    failed++
    console.error(e.stack)
    console.error("on " + me.here())
    if (shots) await me.page.screenshot({ path: `${shots}/failed.png` })
  }
  await check("no errors in the browser", !errors.length, errors.slice(0, 5).join(" | "))
  await browser.close()
  console.log(failed ? `${failed} check(s) failed` : "all checks passed")
  process.exit(failed ? 1 : 0)
}
// How many parts of a list run under the pane beside it, in a window of that width.
module.exports.under = async (page, width) => {
  await page.setViewportSize({ width, height: 900 })
  await page.locator(".beside .pane").waitFor()
  return page.evaluate(() => {
    const pane = document.querySelector(".beside .pane").getBoundingClientRect().left
    return [...document.querySelectorAll(".beside .slim table, .beside .slim th")].filter(e => e.getBoundingClientRect().right > pane).length
  })
}
module.exports.bar = bar
