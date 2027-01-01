// Takes the pictures of the guides and the README again, so that they show the workbench of today: make pictures.
//
//   node tests/ui/pictures/take.js                                    all of them
//   node tests/ui/pictures/take.js workbench/entity active/03-queue   some of them
//
// Most pictures show the sample that every new user finds, and are set up here. Pictures of what a guide explains with
// an example of its own come from the browser suite that acts it out (SUITES). Each lands in docs/img under its name.
// Look at them before you commit. Needs Go, Node 18+ and Playwright.
const { chromium } = require("playwright")
const { execFileSync, spawn } = require("child_process")
const fs = require("fs")
const os = require("os")
const path = require("path")
const { address } = require("../lib/calls.js")
const clusters = require("./clusters.js")

const ROOT = path.join(__dirname, "../../..")
const IMG = path.join(ROOT, "docs/img")
// Pictures by the suite and the screenshot they come from. `wide` is their width, 1800 when it says nothing.
const SUITES = {
  "models/ask": { from: "all-models/01-ask" },
  "models/everybody": { from: "all-models/06-everybody" },
  "active/03-queue": { from: "learning/03-queue" },
  "active/04-suggestions": { from: "suggestions/01-waiting" },
  "automations/form": { from: "automations/trial", wide: 1600 },
  "automations/why": { from: "automations/why", wide: 1600 },
  "drop/02-progress": { from: "uploads/02-progress" },
  "livedocs/02-out-of-date": { from: "livedocs/live-stale" },
  "records/01-records": { from: "all-records/01-records" },
  "records/04-mapping": { from: "all-records/04-mapping" },
  "taxonomies/01-tree": { from: "all-taxonomies/02-taxonomy" },
  "taxonomies/02-subject": { from: "all-taxonomies/02-subject" },
  "taxonomies/03-preview": { from: "all-taxonomies/03-preview" },
  "workbench/connect-agent": { from: "connect/01-choose" },
  "workbench/graph-folded": { from: "graph/graph-folded-panel" },
  "workbench/merge": { from: "merge/02-compare" },
  "workbench/bring-in": { from: "all-split/bring-in" },
}

// Writes a screenshot as a picture of a guide, no wider than `wide`.
async function save(browser, name, png, wide = 1800) {
  const width = Math.min(wide, png.readUInt32BE(16)), height = Math.round(png.readUInt32BE(20) * width / png.readUInt32BE(16))
  const page = await browser.newPage({ viewport: { width, height } })
  await page.setContent(`<body style="margin:0"><img style="display:block;width:${width}px;height:${height}px" src="data:image/png;base64,${png.toString("base64")}">`)
  await page.waitForFunction(() => document.images[0].complete)
  await page.screenshot({ path: path.join(IMG, `${name}.png`) })
  await page.close()
  console.log(`${name} ${width}x${height}`)
}

// What a scene works with: a person who signed in to the demo at `base`, and what the API says about its sample.
async function visitor(browser, base) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2, locale: "en-US", timezoneId: "UTC" })
  const page = await context.newPage()
  page.setDefaultTimeout(15000)
  page.on("pageerror", e => console.log("     error on the page: " + e.message))
  let space = "default"
  const call = async (name, body = {}) => {
    const r = await context.request.post(base + address(name), { data: body, headers: { "x-argus-namespace": space } })
    if (!r.ok()) throw Error(`${name}: ${r.status()} ${await r.text()}`)
    return r.json()
  }
  // Waits until everything is loaded, the messages are gone and the pointer is out of the way.
  const calm = async () => {
    await page.mouse.move(2, 2)
    await page.waitForLoadState("networkidle")
    await page.waitForFunction(() => !document.querySelector(".page .skeleton, .toast"))
    await page.waitForTimeout(700)
  }
  const open = async screen => {
    await page.goto(`${base}/#/${screen}`)
    await page.reload()
    await calm()
  }
  const enter = async name => {
    space = name
    await context.addCookies([{ name: "argus_ns", value: name, url: base }])
  }
  // Scrolls so that `what` stands so many pixels below the top of the window.
  const below = (what, top) => what.evaluate((el, top) => window.scrollBy(0, el.getBoundingClientRect().top - top), top)
  return { page, call, calm, open, enter, below, base }
}

// Each picture that is set up here: brings the page to where it shows the picture, and gives the part to take when it is
// not all of the window.
const button = (page, name) => page.getByRole("button", { name, exact: true }).first()
const thing = async (call, name) => (await call("KnowledgeService/ListEntities", { q: name })).items.find(e => e.name === name).id
// One part of a screen, with some room around it.
const framed = async (page, selector) => {
  await page.addStyleTag({ content: `${selector} { padding: 16px !important; background: var(--sheet, #fff) }` })
  return page.locator(selector)
}
// Two providers of one company as people register them. Nobody asks them anything, so the keys are none.
const registered = async call => {
  const opus = { id: "claude-opus-5-6", stands_for: ["strong"], answer_tokens: 64000, context_tokens: 1000000, input_usd: 4, output_usd: 20, features: ["FEATURE_TOOLS", "FEATURE_IMAGES", "FEATURE_REASONING"] }
  const haiku = { id: "claude-haiku-5-5", stands_for: ["fast"], description: "Quick and cheap", context_tokens: 1000000, input_usd: 0.1, output_usd: 0.5, features: ["FEATURE_TOOLS"] }
  for (const provider of [{ name: "team", kind: "anthropic", requests_per_minute: 1000, models: [haiku, opus] },
    { name: "long-runs", kind: "anthropic", requests_per_minute: 50, tokens_per_minute: 400000, models: [{ ...opus, name: "careful", description: "For merges and hard questions", effort: "high", requests_per_minute: 20 }, haiku] }])
    await call("LLMGatewayService/PutProvider", { provider, key: "made up" })
}
const SCENES = {
  "workbench/sign-in": async ({ page, base }) => {
    await page.setViewportSize({ width: 500, height: 470 })
    await page.goto(base)
    await page.getByLabel("Username").waitFor()
  },
  "workbench/sample-tour": async ({ page, open, calm }) => {
    await open("overview")
    await page.getByTestId("tour-do").click()
    await calm()
  },
  "ask/02-a-day-in-the-world": async ({ page, open }) => {
    await page.setViewportSize({ width: 1440, height: 1000 })
    await open("ask?q=" + encodeURIComponent("What did we believe the launch date of Artemis III was in 2021?"))
  },
  "ask/overview": async ({ page, open }) => {
    await page.setViewportSize({ width: 1440, height: 1000 })
    await open("ask?mode=overview&q=" + encodeURIComponent("What do the releases say about companies and contracts?"))
    await page.locator(".ak-groups").waitFor()
  },
  "themes/list": async ({ page, open }) => {
    await page.setViewportSize({ width: 1440, height: 1000 })
    await open("themes?level=1")
    await page.locator(".th-circle").first().waitFor()
  },
  "themes/one": async ({ page, open }) => {
    await page.setViewportSize({ width: 1440, height: 1000 })
    await open("themes")
    await page.locator(".th-list a").first().click()
    await page.locator(".th-findings button").first().click()
  },
  "ask/search-options": async ({ page, open }) => {
    await page.setViewportSize({ width: 1440, height: 800 })
    await open("search?q=Christina%20Koch&kind=fact")
    await page.getByRole("button", { name: "Options", exact: true }).click()
    await page.locator(".tune").waitFor()
  },
  "pipeline/01-stages": async ({ page, open }) => {
    await page.setViewportSize({ width: 1440, height: 1000 })
    await open("pipeline?stage=graph")
  },
  "pipeline/02-explain": async ({ page, open }) => {
    await page.setViewportSize({ width: 1440, height: 1100 })
    await open("explain?q=Why%20was%20the%20launch%20of%20Artemis%20II%20delayed%3F&src=the%20flow%20of%20helium%20to%20the%20rocket")
  },
  "pipeline/03-walk": async ({ open }) => open("walk?q=Who%20is%20the%20commander%20of%20Artemis%20III%3F"),
  "pipeline/04-document": async ({ open }) => open("reading"),
  "pipeline/05-ontology": async ({ page, open, calm }) => {
    await page.setViewportSize({ width: 1440, height: 1000 })
    await open("formed")
    await page.locator(".pl-class").first().click()
    await calm()
  },
  "pipeline/06-groups": async ({ page, open, calm }) => {
    await open("grouping")
    await page.locator(".pl-bubbles g[role=button]").first().click()
    await calm()
  },
  "pipeline/07-levels": async ({ open }) => open("levels"),
  "pipeline/08-same": async ({ open }) => open("same"),
  "pipeline/09-compare": async ({ page, open }) => {
    await page.setViewportSize({ width: 1440, height: 1000 })
    await open("compare")
  },
  "timeline/timeline-world": async ({ page, open, call }) => {
    await page.setViewportSize({ width: 1440, height: 1000 })
    await open("timeline/" + await thing(call, "Artemis III"))
  },
  "timeline/changelog": async ({ page, open, call }) => {
    const id = await thing(call, "Artemis II")
    const fact = (await call("KnowledgeService/ListFacts", { limit: 100, q: "launch date" })).items.find(f => f.subject.id === id)
    await page.setViewportSize({ width: 960, height: 2000 })
    await open("item/fact/" + fact.id)
    await page.addStyleTag({ content: ".clog li:nth-child(n+6) { display: none }" })   // the newest are enough
    return framed(page, ".clog")
  },
  "workbench/graph-whole": async ({ open }) => open("graph"),
  "workbench/entity": async ({ page, open, call, calm, below }) => {
    await open("entities/" + await thing(call, "Artemis III"))
    await below(page.locator(".quote").first(), 150)
    await calm()
  },
  "workbench/ontology-map": async ({ open }) => open("ontology/Mission"),
  "workbench/split": async ({ page, open, call, calm }) => {
    await page.setViewportSize({ width: 1440, height: 1240 })
    await open("split/" + (await call("OntologyService/GetGraph")).classes.find(c => c.label === "facility").id)
    for (const [n, name] of [[0, "test stand"], [1, "high bay"]]) await page.locator(".sp-part input").nth(n).fill(name)
    await button(page, "Take all suggestions").click()
    await button(page, "The rest to test stand").click()
    await calm()
  },
  "workbench/split-part": async ({ page, open, calm }) => {
    await open("split/part")
    await page.locator(".sp-tree li", { hasText: /^space vehicle / }).locator("input").click()
    await page.getByPlaceholder("for example: Product usage").fill("Spacecraft")
    await calm()
  },
  "workbench/evidence-needed": async ({ page, open, calm }) => {
    await open("ontology")
    await page.getByRole("button", { name: "Evidence needed" }).click()
    await page.locator(".evidence [name=document_share]").fill("0.05")
    await page.locator(".evidence", { hasText: "have to say so." }).waitFor()
    await calm()
    return page.locator(".modal")
  },
  "workbench/checkup": async ({ open }) => open("checkup"),
  "workbench/phase-out": async ({ page, open, call }) => {
    await open("ontology/" + (await call("OntologyService/GetGraph")).properties.find(p => p.phase_out).id)
    await page.getByRole("note", { name: "Phasing out" }).waitFor()
  },
  "workbench/fresh-look": async ({ open }) => open("review?kind=aged"),
  "workbench/glossary": async ({ open }) => open("glossary"),
  "workbench/source-drawer": async ({ page, open, call, calm }) => {
    await open("entities/" + await thing(call, "Artemis III"))
    await page.locator(".quote").first().click()
    await calm()
  },
  "workbench/whole-prompt": async ({ page, open, calm }) => {
    await page.setViewportSize({ width: 1300, height: 2600 })
    await open("guidance")
    await page.locator(".guide-head", { hasText: "Facts" }).first().click()
    await button(page, "See the whole prompt").click()
    await page.locator(".guide-prompt mark, .guide-prompt b").first().evaluate(mine => mine.scrollIntoView({ block: "center" }))
    await calm()
    return page.locator(".guide-body")
  },
  "drop/add-text": async ({ page, open }) => {
    await open("sources")
    await page.getByRole("button", { name: "Add text" }).click()
    const dialog = page.locator(".modal")
    await dialog.locator("[name=words]").fill("# Visit to Michoud\n\nThe core stage of Artemis III is built at the Michoud Assembly Facility in New Orleans.\n\n- Boeing builds the core stage.\n- Northrop Grumman builds the boosters.\n")
    await dialog.locator("[name=title]").fill("Notes from the visit to Michoud")
    await dialog.locator("[name=day]").fill("2026-12-03")
  },
  "drop/spreadsheet": async ({ open, call }) => open("sources/" + (await call("SourcesService/ListSources")).items.find(d => d.title === "nasa facilities").id),
  "livedocs/01-a-document": async ({ page, open, calm }) => {
    await page.setViewportSize({ width: 1440, height: 1000 })
    await open("live")
    await page.getByText("Artemis III, as planned today").click()
    await calm()
  },
  "checks/01-progress": async ({ open }) => open("quality"),
  "checks/02-trust": async ({ open }) => open("trust"),
  "checks/03-history": async ({ page, open, calm }) => {
    await page.setViewportSize({ width: 1440, height: 700 })
    await open("history")
    await page.getByText("1.0.0", { exact: true }).first().click()
    await calm()
  },
  ...clusters,
  "models/providers": async ({ page, open, call }) => {
    await registered(call)
    await page.setViewportSize({ width: 1440, height: 760 })
    await open("models")
  },
  "models/provider": async ({ page, open, call, calm }) => {
    await registered(call)
    await page.setViewportSize({ width: 1440, height: 1300 })
    await open("models")
    await page.locator('[data-provider="long-runs"]').getByRole("button", { name: "Change" }).click()
    await page.getByText("Limits, prices and more").first().click()
    await calm()
    return page.locator(".modal")
  },
}

// Runs the browser suites that some pictures come from, and keeps what they show.
async function fromSuites(browser, names, argus, work) {
  const suites = [...new Set(names.map(name => SUITES[name].from.split("/")[0]))]
  if (!suites.length) return
  execFileSync("tools/ui-suites.sh", ["--db", "memory://", "--argus", argus, "--shots", work, ...suites], { cwd: ROOT, stdio: "inherit" })
  for (const name of names) await save(browser, name, fs.readFileSync(path.join(work, SUITES[name].from + ".png")), SUITES[name].wide)
}

// Starts an Argus as a new user does, signs in and sets up every scene. Gives back how many did not work out.
async function fromSample(browser, names, argus) {
  if (!names.length) return 0
  const base = "http://127.0.0.1:8789"
  const demo = spawn(argus, ["demo", "--addr", base.slice(7)], { cwd: os.tmpdir(), stdio: "ignore", env: { ...process.env, ARGUS_DATABASE_URL: "memory://" } })
  try {
    return await scenes(await visitor(browser, base), browser, names)
  } finally {
    demo.kill()
  }
}

async function scenes(at, browser, names) {
  const { page, call, enter, base } = at
  let failed = 0
  const take = async name => {
    if (!names.includes(name)) return
    await page.setViewportSize({ width: 1440, height: 900 })
    try {
      const part = await SCENES[name](at)
      await save(browser, name, await (part || page).screenshot(), name === "workbench/sign-in" ? 800 : undefined)
    } catch (e) {
      failed++
      console.log(`FAIL ${name}: ${e.message}`)
    }
  }
  for (let n = 0; n < 60 && !await fetch(base + "/health").then(r => r.ok, () => false); n++) await page.waitForTimeout(1000)
  await take("workbench/sign-in")
  await page.goto(base)
  await page.getByLabel("Username").fill("admin")
  await page.getByLabel("Password").fill("admin")
  await button(page, "Sign in").click()
  // the sample is there a few seconds after the start
  await page.locator(".page-title").waitFor()
  let sample
  while (!sample || sample.state !== "ready") {
    await page.waitForTimeout(500)
    sample = (await call("NamespacesService/ListSamples")).samples.find(s => s.id === "artemis")
  }
  await enter(sample.namespace)
  await page.reload()
  await page.getByTestId("tour-toggle").waitFor()
  // the tour is open in its own picture only
  await take("workbench/sample-tour")
  await page.getByTestId("tour-toggle").click()
  for (const name of Object.keys(SCENES)) if (!["workbench/sign-in", "workbench/sample-tour"].includes(name)) await take(name)
  return failed
}

async function main() {
  const wanted = process.argv.slice(2), all = [...Object.keys(SUITES), ...Object.keys(SCENES)]
  const unknown = wanted.filter(name => !all.includes(name))
  if (unknown.length) throw Error(`no picture ${unknown.join(", ")}. There are ${all.join(", ")}`)
  const some = names => Object.keys(names).filter(name => !wanted.length || wanted.includes(name))
  const work = fs.mkdtempSync(path.join(os.tmpdir(), "argus-pictures-")), argus = path.join(work, "argus")
  execFileSync("go", ["build", "-o", argus, "./cmd/argus"], { cwd: ROOT, stdio: "inherit" })
  const browser = await chromium.launch()
  await fromSuites(browser, some(SUITES), argus, work)
  const failed = await fromSample(browser, some(SCENES), argus)
  await browser.close()
  fs.rmSync(work, { recursive: true })
  process.exit(failed ? 1 : 0)
}

main().catch(e => {
  console.error(e)
  process.exit(1)
})
