// Browser test: every control of the screen Split, and of the screen that brings in another ontology. A class and a
// property are split with their undo, a part of the ontology moves into a namespace of its own, and it comes back.
//
//   ARGUS_DATABASE_URL=memory:// argus demo --team --set sign_in.open=true --addr 127.0.0.1:8767 &
//   node tests/ui/all-split.js http://127.0.0.1:8767 [screenshot-dir]
const person = require("./lib/person.js")

const FILE = `@prefix ex: <http://zoo.example/#> . @prefix owl: <http://www.w3.org/2002/07/owl#> .
@prefix rdfs: <http://www.w3.org/2000/01/rdf-schema#> . @prefix xsd: <http://www.w3.org/2001/XMLSchema#> .
ex:Animal a owl:Class . ex:Accounts a owl:Class . ex:Competition a owl:Class . ex:Ticket a owl:Class .
ex:eats a owl:DatatypeProperty ; rdfs:domain ex:Animal ; rdfs:range xsd:string .
ex:seatCount a owl:DatatypeProperty ; rdfs:label "seat count" ; rdfs:domain ex:Accounts ; rdfs:range xsd:string .`

person(async ({ arrives, snap, page, open, here, button, link, field, press, says, links, settled, check, rpc }) => {
  const graph = () => rpc("OntologyService/GetGraph")
  const cls = async label => (await graph()).classes.find(c => c.label === label && c.status === "accepted")
  const side = page.locator(".mg-side"), done = page.locator(".mg-done"), part = n => page.locator(".sp-part").nth(n)
  const list = name => page.getByRole("region", { name, exact: true }), told = () => side.innerText()
  const contact = await cls("contact"), account = await cls("account"), was = await graph()

  // ---- choosing ----
  await links(() => open("split"))
  await links(() => open("split/part"))
  await open("split")
  await field("Split this").fill("contact")
  await page.keyboard.press("Enter")
  await check("the class to split is chosen", async () => here() === `#/split/${contact.id}`)

  // ---- a class: names, parts, properties and entities ----
  await check("a split without names waits for them", async () => /Give each part a name/.test(await told()) && await button("Split into 2", side).isDisabled())
  await field("Name", part(0)).fill("buyer")
  await field("Meaning", part(0)).fill("Somebody who signs")
  await field("Name", part(1)).fill("user")
  await press("Add a part")
  await check("a third part can be added", async () => await page.locator(".sp-part").count() === 3)
  await press("Remove part 3")
  await check("and taken away", async () => await page.locator(".sp-part").count() === 2)
  const people = list("Entities"), props = list("Properties and kinds")
  const rows = people.locator("tbody tr"), first = rows.first().locator("select"), count = contact.instances
  await rows.first().waitFor()
  await first.selectOption({ label: "buyer" })
  await check("one that is given to a part goes there", async () => /1 entity goes to “buyer”/.test(await told()), await told())
  await field("Everything else goes to", side).selectOption({ label: "user" })
  await check("and the rest to another", async () => new RegExp(`${count - 1} entities go to “user”`).test(await told()), await told())
  await props.locator("select").first().selectOption({ label: "buyer" })
  await press("It stays", side)
  await check("the old one can stay", async () => /become kinds of it/.test(await told()))
  await press("Remove part 2")
  await check("then one part is enough", async () => await page.locator(".sp-part").count() === 1 && await button("Split into 1", side).isEnabled())
  await press("It goes away", side)
  await check("without it there are two again", async () => await page.locator(".sp-part").count() === 2)
  await field("Name", part(1)).fill("account")
  await check("a name that is taken is told at once", async () => /does not work yet/.test(await told()))
  await field("Name", part(1)).fill("user")
  await field("Everything else goes to", side).selectOption({ label: "user" })
  await check("it can be split again", () => button("Split into 2", side).isEnabled())
  await press("Split into 2", side)
  await done.waitFor()
  await check("the entities are shared out", async () => {
    const [a, b] = [await cls("buyer"), await cls("user")]
    return a?.instances === 1 && b?.instances === count - 1 && !await cls("contact")
  })
  await links(() => open("split"))
  await open(`split/${contact.id}`)
  await check("what is retired cannot be split", () => page.getByText("It is retired").isVisible())
  await links(() => open(`split/${contact.id}`))
  await rpc("OntologyService/RevertChange", { id: (await rpc("OntologyService/ListVersions")).items[0].changeset_id })
  await check("undone, all are contacts again", async () => (await cls("contact"))?.instances === count)

  // ---- a class at the top, whose properties need a part ----
  await open(`split/${account.id}`)
  await page.reload()
  await field("Name", part(0)).fill("customer")
  await field("Name", part(1)).fill("prospect")
  await check("a property without a part is told", async () => /need a part, because nothing is above/.test(await told()))
  await props.locator("select").nth(2).selectOption({ label: "customer" })
  await press("The rest to customer", props)
  await press("Take all suggestions", people)
  await check("the suggestions are taken", async () => !await button("Take all suggestions", people).count() && /entities go to “customer”/.test(await told()) && !/waits? in Review/.test(await told()))
  await press("Split into 2", side)
  await done.waitFor()
  await check("two classes stand in for one", async () => !!await cls("customer") && !!await cls("prospect"))
  await press("Undo", done)
  await says("Undone")
  await check("Undo brings the one back with all its entities", async () => (await cls("account"))?.instances === account.instances)

  // ---- a person becomes an employer or an employee, and they are merged back ----
  const ops = list => rpc("OntologyService/EditOntology", { ops: list }), people2 = {}
  await ops([{ op: "rename", target: (await cls("person")).id, label: "somebody" }])
  await ops([{ op: "add_class", id: "cls_person", label: "person", definition: "", parent: null, aliases: [] },
    { op: "add_property", id: "prp_works", label: "works for", kind: "object", domain: "cls_person", range: "cls_person", cardinality: "many", definition: "" },
    { op: "add_property", id: "prp_badge", label: "badge", kind: "data", domain: "cls_person", range: "string", cardinality: "one", definition: "" }])
  for (const name of ["Ann Lowe", "Bob Hill", "Cyd Moss", "Dee Park"]) people2[name] = (await rpc("KnowledgeService/AddEntity", { name, class_id: "cls_person" })).id
  for (const name of ["Bob Hill", "Cyd Moss"]) await rpc("KnowledgeService/AddFact", { subject_id: people2[name], property_id: "prp_works", object_id: people2["Ann Lowe"] })
  await rpc("KnowledgeService/AddFact", { subject_id: people2["Bob Hill"], property_id: "prp_badge", value: "17" })
  // Who is of which class, and what the two properties join, with their facts.
  const filed = async () => {
    const g = await graph(), all = (await rpc("KnowledgeService/ListEntities", { limit: 500 })).items.filter(e => people2[e.name] === e.id)
    const name = id => g.classes.find(c => c.id === id)?.label || id
    return [...all.map(e => `${e.name} is ${e.class}`).sort(), ...g.properties.filter(p => ["prp_works", "prp_badge"].includes(p.id)).map(p => `${p.label}: ${name(p.domain)} to ${name(p.range)}, ${p.facts}`).sort()].join("\n")
  }
  const whole = await filed(), split = ["Ann Lowe is employer", "Bob Hill is employee", "Cyd Moss is employee", "Dee Park is person", "badge: employee to string, 1", "works for: employee to employer, 2"].join("\n")
  for (const stays of [false, true]) {
    await open("entities?class_id=cls_person")
    await page.reload()
    if (stays) {
      await link("Merge “person”").click()
      await check("the list of a class leads to Merge", async () => /^#\/merge\?source=cls_person/.test(here()))
      await open("ontology/cls_person")
      await page.locator(".insp-title ~ .row a", { hasText: /^Split$/ }).click()
    } else await link("Split “person”").click()
    await check(`a class leads to its split${stays ? ", from the map" : ", from the list of entities"}`, async () => here() === "#/split/cls_person")
    await field("Name", part(0)).fill("employer")
    await field("Name", part(1)).fill("employee")
    if (stays) await press("It stays", side)
    await field("Where works for goes", props).selectOption({ label: "employee" })
    await field("What works for points to", props).selectOption({ label: "employer" })
    await field("Where badge goes", props).selectOption({ label: "employee" })
    await check("whom others work for looks like an employer", async () => /Ann Lowe\s*Looks like employer: “works for” points to it/.test(await people.innerText()), await people.innerText())
    await press("Take all suggestions", people)
    await check("the numbers follow", async () => /1 entity goes to “employer”[^]*2 entities go to “employee”/.test(await told()), await told())
    await press("Split into 2", side)
    await done.waitFor()
    await check(`everybody and every fact is where it belongs${stays ? ", and the person stays above" : ""}`, async () => await filed() === split && (await cls("employer")).parent === (stays ? "cls_person" : null), await filed())
    if (stays) break
    await press("Undo", done)
    await says("Undone")
    await check("Undo brings the person back as it was", async () => await filed() === whole && !await cls("employer"), await filed())
  }
  for (const label of ["employer", "employee"]) {
    await open(`merge?source=${(await cls(label)).id}&target=cls_person`)
    await press(/^Merge into/, side)
    await done.waitFor()
  }
  await check("merged back, they are persons again with the same facts", async () => await filed() === whole, await filed())

  // ---- a property, and a long list ----
  const from = was.properties.filter(p => p.status === "accepted" && p.kind === "object").sort((a, b) => b.facts - a.facts)[0]
  await open(`split/${from.id}`)
  await field("Name", part(0)).fill("first link")
  await field("Name", part(1)).fill("second link")
  const facts = list("Facts")
  await facts.locator("tbody tr").first().waitFor()
  await field("Find in facts", facts).fill("zzzz")
  await check("a search that finds nothing says so", () => facts.getByText("Nothing matches").isVisible())
  await field("Find in facts", facts).fill("")
  await press(/^Show all/, facts)
  await check("every fact is listed", async () => await facts.locator("tbody tr").count() === from.facts)
  const ends = part(1).locator("select"), before = await ends.nth(0).inputValue()
  await ends.nth(0).selectOption({ index: 0 })
  await ends.nth(0).selectOption(before)
  await ends.nth(1).selectOption({ index: 0 })
  await ends.nth(1).selectOption(from.range)
  await check("a property can be split", () => button("Split into 2", side).isEnabled())
  await press("Propose instead", side)
  await check("a proposal is made of it", async () => /#\/proposals\/./.test(here()))

  // ---- a part of the ontology ----
  await open("split")
  await link("Choose the classes").click()
  await check("nothing is chosen at first", async () => /Choose the classes that go/.test(await told()))
  const box = label => page.locator(".sp-tree li", { hasText: new RegExp(`^${label} `) }).locator("input")
  await box("competitor").click()
  await box("account").click()
  await check("a class takes what is below it along", async () => await box("competitor").isDisabled() && await box("competitor").isChecked())
  await box("account").click()
  await box("ticket").click()
  await field("Name of the new namespace", side).fill("Help desk")
  await check("the plan says what goes", async () => /help-desk/.test(await told()) && new RegExp(`${(await cls("ticket")).instances} entities`).test(await told()), await told())
  await press("It stays too", side)
  await check("a part can be copied", () => button("Copy the part", side).isVisible())
  await press("Copy the part", side)
  await done.waitFor()
  await check("a copy changes nothing here", async () => (await cls("ticket"))?.instances === was.classes.find(c => c.label === "ticket").instances)
  await open("split/part")
  await box("ticket").click()
  await field("Name of the new namespace", side).fill("Tickets")
  await press("It stays too", side)
  await press("The part leaves", side)
  await press("Split it off", side)
  await done.waitFor()
  await check("the part is gone from here", async () => !await cls("ticket"))
  await press("Undo", done)
  await says("Undone")
  await check("Undo brings it back", async () => !!await cls("ticket"))
  await open("split/part")
  await box("ticket").click()
  await field("Name of the new namespace", side).fill("Desk")
  await press("Split it off", side)
  await press("Open Desk", done)
  await check("the new namespace opens", async () => await page.locator("#ns-select").inputValue() === "desk")
  await page.locator("#ns-select").selectOption("default")
  await check("and the old one again", async () => await page.locator("#ns-select").inputValue() === "default")

  // ---- it comes back ----
  await open("merge")
  await link("Bring in another ontology").click()
  await field("From a namespace").selectOption("desk")
  await check("the two are compared", async () => /new here/.test(await told()), here())
  await links(() => open("merge/ontology?from=desk"))
  await open("merge/ontology?from=desk")
  const table = list("Class by class")
  await check("what is new stands beside what is the same", async () => /New here/.test(await table.innerText()))
  await snap("bring-in")
  for (const name of [/^New /, /^The same /, /^All /]) await press(name, table)
  const along = side.locator("input[type=checkbox]")
  await along.click()
  await check("only the classes and properties", async () => !/document/.test((await told()).replace(/.*stay there\./s, "")))
  await along.click()
  await check("or all of it", async () => /entities come in/.test(await told()))
  const fate = label => page.getByLabel(`What becomes of ${label}`, { exact: true })
  await fate("ticket").selectOption("leave")
  await check("one can be left out", async () => /You left it out/.test(await table.innerText()))
  await fate("ticket").selectOption("new")
  await press("Merge Desk in", side)
  await done.waitFor()
  await check("the tickets are back", async () => (await cls("ticket"))?.instances === was.classes.find(c => c.label === "ticket").instances)
  await press("Undo", done)
  await says("Undone")
  await check("and gone again", async () => !await cls("ticket"))
  await settled()
  await check("it can be merged again", () => button("Merge Desk in", side).isEnabled())
  await press("Merge Desk in", side)
  await done.waitFor()
  await link("Open the map", done).click()
  await check("the map is next", async () => here() === "#/ontology")

  // ---- a file ----
  await open("merge/ontology")
  await page.locator("input[type=file]").setInputFiles({ name: "zoo.ttl", mimeType: "text/turtle", buffer: Buffer.from(FILE) })
  await check("a near name is shown for a look", async () => /Looks like “competitor”/.test(await table.innerText()))
  await press("They are the same", table)
  await press(/^All /, table)
  await check("and can be said to be the same", async () => /You said so/.test(await table.innerText()))
  await press("Merge zoo.ttl in", side)
  await done.waitFor()
  await check("the new class of the file is here", async () => !!await cls("animal") && !await cls("competition"))
  await page.locator("input[type=file]").setInputFiles({ name: "notes.ttl", mimeType: "text/turtle", buffer: Buffer.from("these are notes") })
  await check("a file without an ontology is refused", () => page.locator(".empty.err").isVisible())

  // ---- somebody who may only look ----
  const lena = await arrives("Lena Fischer"), hers = lena.page
  for (const [where, act] of [[`split/${account.id}`, /^Split into/], ["split/part", "Split it off"], ["merge", "Bring in another ontology"]]) {
    await lena.open(where)
    await check(`a viewer reads ${where.split("?")[0]} and is offered no change`, async () => await hers.locator(".page h1").isVisible() && !await hers.getByRole("button", { name: act }).or(hers.getByRole("link", { name: act })).count())
  }
  await lena.open("merge/ontology")
  await check("and is told who can bring in an ontology", () => hers.getByText("Only editors can bring in an ontology").isVisible())
  await lena.links(() => lena.open("merge/ontology"))
})
