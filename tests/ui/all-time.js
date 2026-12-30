// Browser test: every control of the Timeline, the clock in the top bar, the timeline of one entity, the Graph and History
// that their own suites leave out. Needs the demo in which things change over time.
//
//   ARGUS_DATABASE_URL=memory:// argus demo --team --set sign_in.open=true --domain temporal --backdate --addr 127.0.0.1:8767 &
//   node tests/ui/all-time.js http://127.0.0.1:8767 [screenshot-dir]
const person = require("./lib/person.js")

// Draws a line with the mouse button down.
async function drag(page, from, to) {
  await page.mouse.move(...from)
  await page.mouse.down()
  await page.mouse.move(...to, { steps: 5 })
  await page.mouse.up()
}

// ---- the Timeline: both sliders by button, mouse and key, the chart, and the story of an entity ----
async function timeline({ page, escape, calm, open, here, press, button, dialog, check, rpc }) {
  const film = await rpc("HistoryService/GetFilm"), n = film.steps.length
  const world = page.locator(".tl-axis.valid"), known = page.locator(".tl-axis.tx"), text = l => l.locator(".tl-value b").innerText()
  const moves = async (what, axis, act) => {
    const was = await text(axis)
    await act()
    await check(what, async () => await text(axis) !== was)
  }
  await open("timeline")
  await moves("the change in the world before", world, () => press("Previous change in the world"))
  await moves("the change before that", world, () => press("Previous change in the world"))
  await moves("the next change in the world", world, () => press("Next change in the world"))
  await press("Today", world)
  await check("Today comes back", async () => /today/.test(await world.innerText()))
  await moves("the step of knowledge before", known, () => press("Previous step of knowledge"))
  await moves("the step before that", known, () => press("Previous step of knowledge"))
  await moves("the next step", known, () => press("Next step of knowledge"))
  await press("Latest", known)
  await check("Latest knows everything", async () => /Everything known now/.test(await text(known)))
  for (const axis of [world, known]) {
    const box = await axis.locator("svg").nth(1).or(axis.locator(".tl-track svg")).last().boundingBox(), y = box.y + 36
    await moves("a slider is dragged with the mouse", axis, () => drag(page, [box.x + box.width * 0.8, y], [box.x + box.width * 0.4, y]))
    await moves("the arrows move it", axis, async () => {
      await axis.getByRole("slider").focus()
      await page.keyboard.press("ArrowRight")
    })
    await axis.getByRole("slider").press("End")
  }
  await press("Today", world).catch(() => {})
  await moves("play walks through the world", world, async () => {
    // further back than play comes in the time it gets
    for (let i = 0; i < 4; i++) await press("Previous change in the world")
    await press("Play through every change in the world")
    await page.waitForTimeout(1500)
    await press("Pause")
  })
  await page.locator(".tl-page h1").click()
  await page.keyboard.press("Space")
  await check("space plays", () => button("Pause").isVisible())
  await page.keyboard.press("Space")
  await check("and pauses", async () => !await button("Pause").count())
  await known.getByRole("slider").press("Home")

  // the picture
  const canvas = page.locator(".tl-stage canvas"), at = id => canvas.evaluate((c, i) => c.__stage.at(i), id)
  const busy = [...film.nodes].sort((a, b) => film.facts.filter(f => f.s === b.id).length - film.facts.filter(f => f.s === a.id).length)[0]
  await open("timeline")
  await page.reload()
  await canvas.waitFor()
  await page.waitForTimeout(900)
  await canvas.scrollIntoViewIfNeeded()
  const size = async () => {
    const [a, b] = [await at(film.nodes[0].id), await at(busy.id === film.nodes[0].id ? film.nodes[1].id : busy.id)]
    return Math.hypot(a[0] - b[0], a[1] - b[1])
  }
  const grows = async (what, act, up) => {
    const was = await size()
    await act()
    await check(what, async () => (up ? await size() > was : await size() < was), String(was))
  }
  await grows("+ draws nearer", () => press("Zoom in"), true)
  await grows("− goes farther away", () => press("Zoom out"), false)
  await grows("ctrl and the wheel draw nearer", async () => {
    const box = await canvas.boundingBox()
    await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2)
    await page.keyboard.down("Control")
    await page.mouse.wheel(0, -200)
    await page.keyboard.up("Control")
  }, true)
  await press("Fit")
  await page.waitForTimeout(500)
  await page.mouse.click(...await at(busy.id))
  const story = page.locator(".tl-story")
  await check("a click on an entity shows its story", async () => await story.locator("h2").innerText() === busy.name)
  await page.locator(".tl-page h1").click()
  await escape()
  await check("Escape puts the story away", async () => !await story.count())
  await canvas.scrollIntoViewIfNeeded()
  await page.mouse.dblclick(...await at(busy.id))
  await check("a double click follows it", async () => here().startsWith(`#/timeline/${busy.id}`))
  await story.locator(".bar").first().waitFor()
  await calm()
  const lanes = await story.locator(".tl-lanes svg").boundingBox()
  await moves("the chart of the story moves the day", world, () => page.mouse.click(lanes.x + lanes.width * 0.5, lanes.y + 6))
  await story.locator(".bar").first().focus()
  await page.keyboard.press("Enter")
  await check("enter on a bar opens its history", () => dialog.isVisible())
  await escape()
  await press("Back to the whole graph")
  await check("back to the whole graph", async () => !here().startsWith(`#/timeline/${busy.id}`))
  await calm()
  await page.getByPlaceholder("Follow one entity").fill(busy.name)
  await page.locator(".results a").first().click()
  await check("an entity is followed by its name", async () => here().startsWith("#/timeline/ent_"))
  await press("Back to the whole graph")
  await calm()
  await page.locator(".tl-stage canvas").dispatchEvent("pointercancel", { pointerId: 1 })
  await world.locator(".tl-track svg").first().dispatchEvent("pointercancel", { pointerId: 1 })

  // walking back through the knowledge until a change of another time, and a contradiction, are listed
  const side = page.locator(".tl-side"), seen = { elsewhere: false, conflict: false }
  await known.getByRole("slider").press("End")
  for (let i = 0; i < n && !(seen.elsewhere && seen.conflict); i++) {
    await press("Previous step of knowledge")
    await page.waitForTimeout(40)
    const day = button(/^Go to /, side), clash = side.locator(".tl-change.conflict .plain")
    if (!seen.conflict && await clash.count()) {
      await clash.first().click()
      seen.conflict = await story.isVisible()
    }
    if (!seen.elsewhere && await day.count()) {
      await moves("a change of another time leads to its day", world, () => day.click())
      seen.elsewhere = true
      await press("Today", world).catch(() => {})
    }
  }
  await check("what cannot both be true opens the story", seen.conflict)
  await check("a change of another time was there", seen.elsewhere)
  const other = button("Focus the timeline on it")
  if (await other.count()) {
    await other.click()
    await check("the timeline follows it", async () => here().startsWith("#/timeline/ent_"))
  }
}

// ---- the clock in the top bar, and the timeline on the page of an entity ----
async function clock({ page, escape, open, here, press, field, link, dialog, check, rpc }) {
  const banner = page.locator(".timebanner"), pop = page.locator(".timepop")
  await open("entities")
  await press("Now")
  await field(/^As we knew it on/).fill("2026-06-01T10:00")
  await check("the moment of knowledge is set", async () => /as we knew it/.test(await banner.innerText()))
  await press("Back to now", pop)
  await check("back to now", async () => !await banner.count())
  await field("Moment of knowledge").evaluate(e => {
    e.value = 1
    e.dispatchEvent(new Event("input", { bubbles: true }))
  })
  await check("the slider goes to the second moment", async () => /as we knew it/.test(await banner.innerText()))
  await link("Play back and compare", pop).click()
  await check("a link leads to the timeline, and the box closes", async () => here().startsWith("#/timeline") && !await pop.count())
  await press("Back to now", banner)
  await check("the banner comes back to now too", async () => !await banner.count())

  const film = await rpc("HistoryService/GetFilm"), graph = await rpc("OntologyService/GetGraph"), one = new Set(graph.properties.filter(p => p.cardinality === "one").map(p => p.id))
  const fact = film.facts.filter(f => one.has(f.p) && f.stance === "asserted" && f.versions.some(v => v.vf)).sort((a, b) => b.versions.length - a.versions.length)[0]
  await open(`entities/${fact.s}`)
  const line = page.locator("section.timeline")
  await line.locator(".bar").first().focus()
  await page.keyboard.press("Enter")
  await check("enter on a bar opens the history of the fact", () => dialog.locator(".fhist").isVisible())
  await escape()
  const grid = line.locator(".more").first()
  await grid.focus()
  await page.keyboard.press("Enter")
  const area = dialog.locator(".plane rect").first()
  await area.hover({ force: true })
  await check("pointing at an area says what was believed", () => dialog.getByText("We believed this from").isVisible())
  await page.mouse.move(5, 5)
  await check("and stops when the pointer leaves", async () => !await dialog.getByText("We believed this from").count())
  await press("Close", dialog)
  await check("Close closes it", async () => !await dialog.count())
}

// ---- the graph: every filter, the panels beside it, and the picture ----
async function graph({ page, open, here, press, button, field, check, rpc }) {
  const side = page.locator(".gside"), canvas = page.locator(".gstage canvas"), count = page.locator(".gcount")
  await open("graph")
  await count.waitFor()
  for (const [name, value, param] of [["Review status", "ACCEPTED", "review"], ["Confidence", "0.9", "conf"], ["How many entities to draw", "50", "limit"]]) {
    await field(name).selectOption(value)
    await check(`${name} is ${value}`, async () => here().includes(`${param}=${value}`))
    await open("graph")
  }
  await field("Relation").selectOption({ index: 1 })
  await check("one relation", async () => /property_id=\w/.test(here()))
  await press("Clear filters")
  await check("without filters", async () => !/property_id=\w/.test(here()))
  await field("Find an entity to focus on").fill((await rpc("KnowledgeService/ListEntities", { limit: 1 })).items[0].name)
  await page.locator(".results a").first().click()
  await check("an entity in the middle", async () => /focus=ent_/.test(here()))
  await press("2 steps")
  await check("two steps around it", async () => /depth=2/.test(here()))
  await press("1 step")
  await check("one step", async () => !/depth=2/.test(here()))
  await press(/^Remove .* from the focus/)
  await check("no focus", async () => !/focus=ent_/.test(here()))
  await page.reload()
  await count.waitFor()
  const top = side.locator(".gtop .plain"), title = () => side.locator("h2").innerText()
  const name = (await top.first().innerText()).trim()
  await top.first().click()
  await check("the most connected one opens beside the graph", async () => await title() === name)
  await press("Focus here", side)
  await check("the graph shows only it and its neighbours", async () => /focus=ent_/.test(here()))
  const neighbour = side.locator(".glinks button.plain").first(), next = (await neighbour.innerText()).trim()
  await neighbour.click()
  await check("a neighbour is chosen", async () => await title() === next)
  await press(/^(Add to focus|Show \d+ more)/, side)
  await check("two are in the middle", async () => decodeURIComponent(here()).split("focus=")[1].split("&")[0].includes(","))
  await open("graph")
  await page.reload()
  await top.nth(1).click()
  await press("Hide", side)
  await check("one is hidden", async () => /hide=ent_/.test(here()) && await side.locator(".gtop").isVisible())

  // the picture
  await open("graph")
  await page.reload()
  await count.waitFor()
  await page.waitForTimeout(600)
  const box = await canvas.boundingBox(), looks = () => canvas.evaluate(c => c.toDataURL())
  const changes = async (what, act) => {
    const was = await looks()
    await act()
    await check(what, async () => await looks() !== was)
  }
  await changes("+ draws nearer", () => press("Zoom in"))
  await changes("− goes farther away", () => press("Zoom out"))
  await changes("the wheel draws nearer", async () => {
    await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2)
    await page.mouse.wheel(0, -300)
  })
  await changes("Fit shows all of it", () => press("Fit"))
  // what is known with a source, and a link
  const film = await rpc("HistoryService/GetFilm"), value = film.facts.find(f => !f.o && f.versions.at(-1).state === "committed")
  await open(`graph?focus=${value.s}`)
  await page.reload()
  await count.waitFor()
  await side.locator(".gtop button", { hasText: film.nodes.find(x => x.id === value.s).name }).first().click()
  await button("source", side).click()
  await check("a value leads to the words it came from", async () => await page.locator(".drawer, .modal").count() > 0 || /sources/.test(here()))
}

// ---- history ----
async function history({ page, open, calm, here, press, field, check, rpc }) {
  const versions = (await rpc("OntologyService/ListVersions")).items, tabs = page.locator('.seg[aria-label="What to show"]')
  await open("history")
  await page.locator(".versions button").last().click()
  await check("a version has its own address", async () => here() === `#/history/${versions.at(-1).version}`)
  await press("Compare two versions", tabs)
  await field("From version").selectOption("0.0.0")
  await check("compared with the empty start", async () => /from=0\.0\.0/.test(here()))
  await field("To version").selectOption(versions.at(-1).version)
  await check("up to another version", async () => here().includes(`to=${versions.at(-1).version}`))
  if (versions.length > 1) await field("From version").selectOption(versions[0].version)
  const was = here()
  await press("Swap")
  await check("the two change places", async () => here() !== was || versions.length < 2)
  await press("All changes", tabs)
  const groups = page.locator(".log .g")
  await groups.first().waitFor()
  const all = await groups.count()
  await press("Entities and facts")
  await check("only entities and facts", async () => /layer=abox/.test(here()))
  await press("Ontology")
  await check("only the ontology", async () => /layer=tbox/.test(here()))
  await press("Everything")
  await field("Only changes made by people").check()
  await check("only what people did", async () => await page.locator(".log .agent-dot").count() === 0 && await groups.count() > 0)
  await field("Only changes made by people").uncheck()
  await calm()
  const earlier = page.getByRole("button", { name: "Show earlier changes" }), long = page.locator(".log summary")
  await earlier.click()
  await check("earlier changes are added", async () => await groups.count() > 40, String(all))
  for (let i = 0; i < 10 && !await long.count(); i++) {
    await earlier.click()
    await calm()
  }
  await long.first().click()
  await check("a long entry folds out", async () => await page.locator(".log details[open] li").count() > 4)
  await press("What people did", tabs)
  await field("Kind of activity").selectOption("edits")
  await check("only corrections", async () => /kind=edits/.test(here()))
  await field("Kind of activity").selectOption("")
  await page.locator(".toolbar select").first().selectOption("George")
  await check("only one person", async () => /member=George/.test(here()) && (await page.locator(".notes.wide b").allInnerTexts()).every(t => t === "George"))
}

person(async all => {
  for (const part of [timeline, clock, graph, history]) {
    console.log(`     ${part.name}`)
    await part(all)
  }
}, { as: "George" })
