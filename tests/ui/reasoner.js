// Browser test for the Reasoner screen: adding statements with a preview, a question with its proof and reasons, what
// would make it so, what rules it out, a question about an entity, taking a statement back, the SHACL check, an OWL
// import, and the past being read-only.
//
//   argus demo --team --set sign_in.open=true --addr 127.0.0.1:8768 &
//   node tests/ui/reasoner.js http://127.0.0.1:8768 [screenshot-dir]
//
// Needs Node 18+ and Playwright, and a fresh demo database (the test adds statements).
const { chromium } = require("playwright")
const fs = require("fs")

const base = process.argv[2] || "http://127.0.0.1:8768"
const shots = process.argv[3]
let failed = 0
const check = (name, ok, detail = "") => {
  console.log(`${ok ? "ok  " : "FAIL"} ${name}${ok ? "" : " " + detail}`)
  if (!ok) failed++
}
const rpc = require("./lib/calls.js")(base)
const OWL = `@prefix : <http://x.test/> . @prefix owl: <http://www.w3.org/2002/07/owl#> . @prefix rdfs: <http://www.w3.org/2000/01/rdf-schema#> .
:Boat a owl:Class ; rdfs:label "Boat" . :SailBoat a owl:Class ; rdfs:label "Sail boat" ; rdfs:subClassOf :Boat .
:Trio a owl:Class ; owl:equivalentClass [ a owl:Restriction ; owl:onProperty :mast ; owl:minCardinality 3 ] . :mast a owl:ObjectProperty .`
const CLASH = `@prefix : <http://x.test/> . @prefix owl: <http://www.w3.org/2002/07/owl#> . @prefix rdfs: <http://www.w3.org/2000/01/rdf-schema#> .
:inside a owl:ObjectProperty, owl:TransitiveProperty, owl:FunctionalProperty ; rdfs:label "inside of" .`

async function main() {
  const browser = await chromium.launch()
  const page = await browser.newPage({ viewport: { width: 1440, height: 940 }, deviceScaleFactor: shots ? 2 : 1 })
  const errors = []
  page.on("pageerror", e => errors.push(e.message))
  // the browser logs refused calls: 404 for a name nobody has used yet, 400 for the shapes that are not Turtle
  page.on("console", m => m.type() === "error" && !/status of 40[04]/.test(m.text()) && errors.push(m.text()))
  const settle = (ms = 300) => page.waitForTimeout(ms)
  const snap = async name => {
    if (shots) {
      fs.mkdirSync(shots, { recursive: true })
      await page.locator(".toasts").evaluate(e => { e.style.display = "none" })
      await settle(250)
      await page.screenshot({ path: `${shots}/${name}.png` })
    }
  }
  const text = sel => page.locator(sel).innerText().then(s => s.replace(/\s+/g, " "))
  const tab = async name => {
    await page.locator(".rs .seg button", { hasText: name }).click()
    await page.waitForSelector(`.rs .seg button[aria-pressed="true"]:text("${name}")`)
    await settle()
  }
  const fill = async (s, r, o) => {
    await page.getByLabel("A class or an entity").fill(s)
    await page.getByLabel("Relation").selectOption(r)
    await page.locator(".rs-name input").nth(1).fill(o)
    await page.locator("h1").click()
  }
  const add = async (s, r, o) => {
    await fill(s, r, o)
    await page.locator(".rs-builder .btn.primary").click()
    await page.waitForSelector(".modal .rs-said")
    const seen = await text(".modal")
    await page.locator(".modal .btn.primary").click()
    await page.waitForSelector(".modal", { state: "detached" })
    await settle(400)
    return seen
  }
  const ask = async (s, r, o) => {
    await fill(s, r, o)
    await page.locator(".rs-builder .btn.primary").click()
    await settle(200)
    await page.waitForSelector(".rs-answer")
    await page.waitForSelector(".rs-two.busy", { state: "detached" })
  }

  const team = (await rpc("TeamService/ListMembers")).items
  const steward = (Array.isArray(team) ? team : team.members || []).find(m => ["Steward", "Admin"].includes(m.role))
  await page.goto(base + "/")
  await page.evaluate(n => localStorage.setItem("argus.reviewer", n), steward ? steward.name : "Dana Okafor")

  // ---- statements ----
  await page.goto(base + "/#/reasoner/statements")
  await page.reload()
  await page.waitForSelector(".rs-builder")
  check("Reasoner is a tab of Ontology", await page.locator('.tabs a[aria-current="page"]').innerText() === "Reasoner")
  await page.waitForSelector(".rs .empty")
  check("a new namespace has no statements", /No statements yet/.test(await text(".rs .empty")))
  check("new names are pointed out", /New names: Piston, Engine/.test(await add("Piston", "part_of", "Engine")))
  check("the preview says what follows", /every Piston is part of some Car/.test(await add("Engine", "part_of", "Car")))
  await add("Car", "is_a", "Vehicle")
  await add("Vehicle", "apart", "Song")
  check("the statements are listed", await page.locator(".rs table.list tbody tr").count() === 4)
  check("each says who added it", (await text(".rs table.list tbody tr >> nth=0")).includes(steward ? steward.name : "Dana Okafor"))

  // ---- a question that follows ----
  await tab("Question")
  await ask("Piston", "part_of", "Vehicle")
  check("a part of a part is a part", /^Yes Every Piston is part of some Vehicle\./.test(await text(".rs-verdict")))
  check("the proof ends in statements", await page.locator(".rs-proof .leaf .tag", { hasText: "added" }).count() === 3)
  await page.getByText("Find every reason").click()
  await page.waitForSelector(".rs-reasons")
  check("reasons are found", await page.locator(".rs-reasons > li").count() === 1)
  check("the question is in the address", /s=Piston/.test(page.url()))
  await snap("01-yes")
  await page.locator(".rs-about li button", { hasText: "some Car" }).click()
  await settle(600)
  check("a conclusion opens with its proof", /^Yes Every Piston is part of some Car\./.test(await text(".rs-verdict")))

  // ---- one that is ruled out, one that is not known ----
  await ask("Car", "is_a", "Song")
  check("a contradiction is a no", /^No It cannot be that/.test(await text(".rs-verdict")) && await page.locator(".rs-proof").count() === 1)
  await snap("02-no")
  await ask("Vehicle", "is_a", "Machine")
  check("the rest is not known", /^Not known/.test(await text(".rs-verdict")))
  check("something would make it so", await page.locator(".rs-repairs li").count() >= 1)
  await snap("03-unknown")
  await page.locator(".rs-repairs .btn").first().click()
  await page.waitForSelector(".modal .rs-said")
  await page.locator(".modal .btn.primary").click()
  await page.waitForSelector(".modal", { state: "detached" })
  await settle(700)
  check("adding it changes the answer", /^Yes/.test(await text(".rs-verdict")))

  // ---- an entity of the graph, picked from the list ----
  const graph = await rpc("OntologyService/GetGraph"), cls = graph.classes.find(c => c.instances > 0)
  const entity = (await rpc("KnowledgeService/ListEntities", { class_id: cls.id, limit: 1 })).items[0]
  await page.getByLabel("A class or an entity").fill(entity.name)
  await page.locator(".rs-name .results a", { hasText: entity.name }).first().click()
  await page.getByLabel("Relation").selectOption("is_a")
  await page.locator(".rs-name input").nth(1).fill(cls.label)
  await page.locator(".rs-name .results a").first().click()
  await page.locator(".rs-builder .btn.primary").click()
  await settle(900)
  check("the graph's entities can be asked about", /^Yes/.test(await text(".rs-verdict")) && (await text(".rs-verdict")).includes(entity.name), await text(".rs-verdict"))

  // ---- take one back ----
  await tab("Statements")
  await page.waitForSelector(".rs table.list")
  await page.locator(".rs tr", { hasText: "every Engine is part of some Car" }).getByText("Take back").click()
  await page.waitForSelector(".rs-gained.lost")
  check("taking back shows what is lost", /every Piston is part of some Vehicle/.test(await text(".modal")))
  await page.locator(".modal .btn.primary").click()
  await page.waitForSelector(".modal", { state: "detached" })
  await settle(600)
  check("the statement is gone", await page.locator(".rs table.list tbody tr").count() === 4)

  // ---- check ----
  await tab("Check")
  await page.waitForSelector(".rs-verdict.small")
  check("the ontology's own shapes are checked first", /\d+ shapes, checked \d+ times/.test(await text(".rs-verdict.small")))
  await page.getByLabel("Your SHACL shapes in Turtle").fill(`[] a sh:NodeShape ; sh:targetClass ont:${cls.id} ; sh:property [ sh:path rdfs:label ; sh:minLength 500 ; sh:message "Too short" ] .`)
  await page.locator(".rs-ask .btn.primary").click()
  await page.waitForSelector(".rs-verdict.is-no")
  check("shapes of one's own find problems", await page.locator(".rs table.list tbody tr").count() >= 1 && /Too short/.test(await text(".rs table.list tbody")))
  await snap("04-check")
  await page.getByLabel("Your SHACL shapes in Turtle").fill("not turtle")
  await page.locator(".rs-ask .btn.primary").click()
  await page.waitForSelector(".rs .empty.err")
  check("shapes that cannot be read are refused in words", /could not run/.test(await text(".rs .empty.err")))

  // ---- import ----
  await tab("Import")
  await page.getByLabel("An OWL document").fill(OWL)
  await page.getByText("Look at it").click()
  await page.waitForSelector(".rs-plan")
  check("an import is shown before it is written", /Ready to import/.test(await text(".rs-plan .rs-verdict")) && /3 to add/.test(await text(".rs-plan .rs-verdict")), await text(".rs-plan .rs-verdict"))
  check("what is left out has a reason", /counts above one/.test(await text(".rs-listed >> nth=0")))
  await snap("05-import")
  await page.locator(".rs-plan .btn.primary").click()
  await settle(900)
  check("the import is written", /^Imported/.test(await text(".rs-plan .rs-verdict")) && (await rpc("OntologyService/GetGraph")).classes.some(c => c.label === "Sail boat"))
  await page.getByText("Look at it").click()
  await settle(900)
  check("a second time adds nothing", /already here/.test(await text(".rs-plan .rs-verdict")))

  // ---- rules that do not go together ----
  await page.getByLabel("An OWL document").fill(CLASH)
  await page.getByText("Look at it").click()
  await page.waitForSelector(".rs-warnings")
  check("an import warns about rules that do not go together", /"is inside of" can be followed step by step but leads to one thing/.test(await text(".rs-warnings")) && /Ready to import/.test(await text(".rs-plan .rs-verdict")), await text(".rs-plan"))
  await page.locator(".rs-plan .btn.primary").click()
  await settle(900)
  await tab("Statements")
  await page.waitForSelector(".rs-warnings summary")
  await page.locator(".rs-warnings summary").first().click()
  check("the statements show the warning and its reasons", await page.locator(".rs-warnings li").count() === 2)
  await snap("06-warning")

  // ---- the past ----
  await page.evaluate(() => sessionStorage.setItem("argus.time", JSON.stringify({ tx_at: "2020-01-01T00:00:00Z" })))
  await page.goto(base + "/#/reasoner/statements")
  await page.reload()
  await page.waitForSelector(".rs .panel.empty")
  check("the past knows none of it and cannot be changed", /No statements yet/.test(await text(".rs .panel.empty")) && await page.locator(".rs-builder .btn.primary").isDisabled())

  check("no script errors", errors.length === 0, errors.join(" | "))
  await browser.close()
  console.log(failed ? `${failed} failed` : "all passed")
  process.exit(failed ? 1 : 0)
}

main().catch(e => {
  console.error(e)
  process.exit(1)
})
