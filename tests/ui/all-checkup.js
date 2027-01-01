// Browser test: the checkup of the ontology with every kind of answer to a problem, phasing a class and a property out,
// how long a value stays good, what uses something, what is not known yet about an entity, and old values in Review.
//
//   ARGUS_DATABASE_URL=memory:// argus demo --team --set sign_in.open=true --addr 127.0.0.1:8767 &
//   node tests/ui/all-checkup.js http://127.0.0.1:8767 [screenshot-dir]
const person = require("./lib/person.js")

// Stations of two kinds: half of them have a crew, half have a depth. All but the last have a grade, one of two words.
async function stations(rpc) {
  const named = async (kind, label) => (await rpc("OntologyService/GetGraph"))[kind].find(x => x.label === label)
  const edit = async op => {
    const r = await rpc("OntologyService/EditOntology", { ops: [op], rationale: "For the test" })
    if (r.failed.length) throw new Error(r.failed[0].error)
  }
  await edit({ op: "add_class", label: "station", definition: "A place that is staffed or sunk" })
  const station = await named("classes", "station")
  for (const [label, range] of [["crew size", "integer"], ["depth", "integer"], ["grade", "string"], ["old grade", "string"]]) {
    await edit({ op: "add_property", kind: "data", label, domain: station.id, range, cardinality: "one", definition: "" })
  }
  const props = Object.fromEntries(await Promise.all(["crew size", "depth", "grade", "old grade"].map(async l => [l, (await named("properties", l)).id])))
  const add = (subject_id, property_id, value) => rpc("KnowledgeService/AddFact", { subject_id, property_id, value, assertion_status: "asserted" })
  const made = []
  for (let i = 0; i < 24; i++) {
    const e = await rpc("KnowledgeService/AddEntity", { name: `Station ${String(i).padStart(2, "0")}`, class_id: station.id })
    made.push(e.id)
    await add(e.id, props[i % 2 ? "crew size" : "depth"], i + 3)
    if (i < 23) await add(e.id, props.grade, i % 3 ? "basic" : "deluxe")
  }
  return { station, props, last: made[23], named }
}

async function checkup({ rpc, page, open, here, button, press, says, leads, links, pane, pick, check, snap }, { station, props, named }) {
  const rows = page.locator("table.list tbody tr"), row = text => rows.filter({ hasText: text }).first()
  const found = async () => (await rpc("OntologyService/Checkup")).items.map(p => p.kind)
  await open("checkup")
  await row("holds two kinds").waitFor()
  await snap("checkup")
  await links(() => open("checkup"))
  await open("checkup")
  await check("the first problem is open beside the list", async () => (await pane.innerText()).includes(await rows.first().locator("td").first().innerText()))
  await check("the list keeps clear of the pane in a narrow window", async () => await person.under(page, 1240) === 0)
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.keyboard.press("j")
  await check("the next one is a key away", async () => await rows.nth(1).getAttribute("aria-current") === "true")
  await page.keyboard.press("k")
  await check("and so is the one before", async () => await rows.first().getAttribute("aria-current") === "true")

  await page.keyboard.press("o")
  await check("another key opens it", () => here().startsWith("#/ontology/"))
  await open("checkup")

  // ---- set aside, and back ----
  await pick(row("is a list of 2 values"))
  await check("a problem says why, and shows some of the facts", async () => /basic/.test(await pane.innerText()) && await pane.locator("a.line").count() > 1)
  await press("Set aside", pane)
  await says("Set aside. The checkup does not bring it up again.")
  await check("it is gone from the list", async () => await row("is a list of 2 values").count() === 0 && !(await found()).includes("short_list"))
  const aside = page.getByRole("region", { name: "Set aside" })
  await check("and kept below, with who said so", async () => /grade.*by Maria Keller/s.test(await aside.innerText()), await aside.innerText())
  await press("Bring it back", aside)
  await says("The checkup looks at it again")
  await check("it is back", () => row("is a list of 2 values").count())

  // ---- applied ----
  await pick(row("is a list of 2 values"))
  await press("Apply", pane)
  await says("Done: Allow only these values")
  await check("the property is a list now", async () => {
    const p = await named("properties", "grade")
    return p.range === "enum" && p.enum_values.length === 2
  })
  await check("and no problem any more", async () => await row("is a list of 2 values").count() === 0)

  // ---- the two groups go to Split ----
  await pick(row("holds two kinds"))
  await leads("the name in the pane", pane.getByRole("link", { name: "Open station" }), new RegExp(station.id))
  await pick(row("holds two kinds"))
  await pane.getByRole("link", { name: "Split it" }).click()
  await check("Split opens for the class", async () => here().startsWith(`#/split/${station.id}`))
  const goes = page.getByRole("region", { name: "Properties and kinds" }).locator("select")
  await check("with the properties of the two groups in two parts", async () => {
    const picked = await goes.evaluateAll(all => all.map(s => s.value))
    return picked.includes("a") && picked.includes("b")
  })
  await check("and every entity in one of them", async () => {
    const text = await page.locator(".mg-side").innerText()
    return (text.match(/12 entities go to/g) || []).length === 2
  })
  await rpc("OntologyService/EditOntology", { ops: [{ op: "lock", target: props.depth }], rationale: "" })
}

async function leaving({ rpc, page, open, button, field, dialog, press, says, closes, leads, pane, pick, check, snap }, { station, props, named }) {
  const inspector = page.locator(".inspector"), note = inspector.getByRole("note", { name: "Phasing out" })
  await open(`ontology/${props["old grade"]}`)
  await closes("phasing out", () => press("Phase out", inspector))
  await press("Phase out", inspector)
  await press("Phase out", dialog)
  await says("Say why it goes")
  await field("Why it goes", dialog).fill("The grade says the same")
  await field("What to use instead", dialog).selectOption({ label: "grade, of station" })
  await field("Gone by", dialog).fill("2099-01-31")
  await press("Phase out", dialog)
  await says("“old grade” is being phased out")
  await check("it says so, with the reason, the day and what to use", async () => /2099-01-31.*says the same.*Use grade instead/s.test(await note.innerText()), await note.innerText())
  await snap("phase-out")
  await leads("what replaces it", note.getByRole("link", { name: "grade" }), new RegExp(props.grade))
  await press("Change this", note)
  await check("the form has what was said", async () => await field("Why it goes", dialog).inputValue() === "The grade says the same")
  await field("Gone by", dialog).fill("2098-01-31")
  await press("Phase out", dialog)
  await says("“old grade” is being phased out")
  await check("the day has changed", async () => (await named("properties", "old grade")).phase_out.until === "2098-01-31")

  await open(`ontology/${props.grade}`)
  const uses = inspector.getByRole("region", { name: "What uses it" })
  await check("the replacement says what it replaces", async () => /old grade/.test(await uses.innerText()), await uses.innerText())
  await leads("a use", uses.getByRole("link", { name: "old grade" }), new RegExp(props["old grade"]))

  await open(`ontology/${station.id}`)
  await check("the class marks it, and says how much is known", async () => /old grade.*leaving/s.test(await inspector.locator(".plist").innerText()) && /known for 23 of 24/.test(await inspector.locator(".plist").innerText()), await inspector.locator(".plist").innerText())
  await press("Phase out", inspector)
  await field("Why it goes", dialog).fill("Too vague")
  await field("What to use instead", dialog).selectOption({ label: "account" })
  await press("Phase out", dialog)
  await says("“station” is being phased out")
  await check("the outline marks a class", async () => /leaving/.test(await page.locator(".outline .node", { hasText: "station" }).first().innerText()))
  await press("Keep it after all", note)
  await says("“station” stays")
  await check("it stays", async () => !(await named("classes", "station")).phase_out && !await note.count())

  await open("checkup")
  await pick(page.locator("table.list tbody tr", { hasText: "“old grade” can go" }))
  await press("Apply", pane)
  await check("what nothing is left under is taken out", async () => (await named("properties", "old grade")).status !== "accepted")
}

async function missing({ rpc, page, open, link, field, dialog, press, says, closes, pane, leads, pick, check, snap }, { last, props, station }) {
  await open(`entities/${last}`)
  const lacks = page.getByRole("region", { name: "Not known yet" })
  await check("an entity says what most others have", async () => /grade.*23 of 24/s.test(await lacks.innerText()))
  await snap("not-known-yet")
  await leads("the property", lacks.getByRole("link", { name: "grade" }), new RegExp(props.grade))
  await open(`entities?class_id=${station.id}&sort=name`)
  await pick(page.locator("table.list tbody tr", { hasText: "Station 23" }))
  await check("the pane of the list says it too", async () => /Not known yet\s+grade/.test(await pane.innerText()), await pane.innerText())
  await open(`entities/${last}`)
  await closes("adding what is missing", () => press("Add", lacks))
  await press("Add", lacks)
  await check("the property is chosen", async () => await field("Property", dialog).inputValue() === props.grade)
  await dialog.locator("input.field").fill("basic")
  await press("Add fact", dialog)
  await says("Added the fact")
  await check("then nothing is missing", async () => await lacks.count() === 0)
}

async function fresh({ rpc, page, open, press, says, choose, here, check, snap }, { named }) {
  const priority = await named("properties", "priority"), days = page.getByLabel("Days a value stays good")
  await open("review")
  await page.locator(".queue tbody tr").first().waitFor()
  await open(`ontology/${priority.id}`)
  await days.fill("1")
  await days.press("Enter")
  await says("Older values come back to Review for a fresh look")
  await check("the days are kept", async () => (await named("properties", "priority")).good_for === 1)
  await open("review")
  await choose("A fresh look", "Kind")
  const rows = page.locator(".queue tbody tr"), aged = async () => (await rpc("TeamService/ListWork", { kind: "aged" })).total
  await check("Review lists the old values", async () => here().includes("kind=aged") && await rows.count() > 0 && /priority/.test(await rows.first().innerText()))
  await check("and says why", async () => /not confirmed for/.test(await page.locator(".pane").innerText()))
  await snap("fresh-look")
  const n = await aged()
  await press(/^Accept/, page.locator(".pane"))
  await says("Accepted")
  await check("a value that is confirmed is fresh again", async () => await aged() === n - 1, `${await aged()} of ${n}`)
  await open(`ontology/${priority.id}`)
  await days.fill("")
  await days.press("Enter")
  await says("A value stays good for ever")
  await check("without days nothing is old", async () => await aged() === 0)
}

person(async all => {
  await all.open("checkup")
  await all.check("an ontology that fits says so", () => all.page.getByText("The ontology fits the facts").count())
  const made = await stations(all.rpc)
  for (const part of [checkup, leaving, missing, fresh]) {
    console.log(`     ${part.name}`)
    await part(all, made)
  }
})
