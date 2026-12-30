// Browser test: every control of the Merge screen that the suite merge leaves out: choosing with the mouse, the wording of
// one's own, what is merged along, saying that two are different, two that do not go together, and many merges.
//
//   ARGUS_DATABASE_URL=memory:// argus demo --team --set sign_in.open=true --addr 127.0.0.1:8767 &
//   node tests/ui/all-merge.js http://127.0.0.1:8767 [screenshot-dir]
const person = require("./lib/person.js")

person(async ({ page, open, here, button, link, field, dialog, press, says, links, settled, check, rpc }) => {
  const ops = list => rpc("OntologyService/EditOntology", { ops: list })
  const cls = async label => (await rpc("OntologyService/GetGraph")).classes.find(c => c.label === label && c.status === "accepted")
  const account = await cls("account"), side = page.locator(".mg-side")
  const adds = (id, label, definition, props) => [{ op: "add_class", id, label, definition, parent: null, aliases: [] },
    ...props.map((p, i) => ({ op: "add_property", id: `${id}_${i}`, label: p, kind: "data", domain: id, range: "string", cardinality: "one", definition: "" }))]
  const eight = ["seat count", "renewal date", "annual contract value", "one", "two", "three", "four", "five"]
  await ops(adds("cls_client", "client", "A company that pays us", eight))
  for (const name of ["Juniper Labs", "Saffron Labs"]) await rpc("KnowledgeService/AddEntity", { class_id: "cls_client", name })
  for (let i = 0; i < 8; i++) await ops(adds(`cls_a${i}`, `odd thing ${i}`, "", []))
  for (let i = 1; i < 8; i++) await ops([{ op: "merge", source: `cls_a${i}`, target: "cls_a0" }])

  // ---- the list, its links, and the merges made so far ----
  await open("merge")
  const made = page.locator(".mg-made > div")
  await check("the last merges are listed", async () => await made.count() === 7)
  await press("Show all 7")
  await check("and all of them on demand", async () => await made.count() === 7 && !await button("Show all 7").count())
  await press("Undo", made.first())
  await says("Undone")
  await check("a merge from the list is undone", async () => !!await cls("odd thing 7"))
  await links(() => open("merge"))
  await links(() => open("ontology/cls_a1"))

  // ---- two that do not go together, and two that are gone ----
  const property = (await rpc("OntologyService/GetGraph")).properties.find(p => p.label === "seat count" && p.domain === account.id)
  await open(`merge?source=${account.id}&target=${property.id}`)
  await links(() => open(`merge?source=${account.id}&target=${property.id}`))
  await links(() => open(`merge?source=${account.id}&target=nothing`))
  const competitor = await cls("competitor")
  await links(() => open(`merge?source=${account.id}&target=${competitor.id}`))

  // ---- chosen with the mouse and the arrows ----
  await open("merge")
  const pick = page.locator(".mg-pick input")
  await pick.nth(0).fill("client")
  await page.locator(".mg-pick .results a", { hasText: "client" }).first().click()
  await check("a click chooses the one to merge", async () => /source=cls_client/.test(here()))
  await settled()
  await pick.nth(1).fill("zzz")
  await check("a name that nothing has says so", () => page.getByText("Nothing here can be merged with it").isVisible())
  await page.keyboard.press("Escape")
  await check("Escape closes the choices", async () => !await page.locator(".mg-pick .results").count())
  await pick.nth(1).fill("account")
  await page.keyboard.press("ArrowDown")
  await page.keyboard.press("ArrowUp")
  await page.keyboard.press("Enter")
  await check("the two stand side by side", async () => /target=/.test(here()) && await page.locator(".mg-table").isVisible())
  await press(/^\d+ more$/, page.locator(".mg-table"))
  await check("every property is shown", async () => /five/.test(await page.locator(".mg-table").innerText()))
  await field("Meaning", side).fill("Whoever pays us")
  await press("Use this name", page.locator(".mg-table"))
  await check("the name of the other one can stay", async () => /client/i.test(await field("Name", side).inputValue()))
  const along = side.locator(".mg-along input")
  await along.first().waitFor()
  const both = await along.first().isChecked()
  await along.first().click()
  await check("what is merged along can be chosen", async () => await along.first().isChecked() !== both)
  await along.first().click()
  await press("They are different", side)
  await says("stay apart")
  await check("the pair is not offered any more", async () => /#\/merge$/.test(here()) && !await page.locator(".mg-pair", { hasText: "client" }).count())
  await open(`merge?source=cls_client&target=${account.id}`)
  await field("Meaning", side).fill("Whoever pays us")
  await along.first().click()
  await press(/^Merge into/, side)
  await page.locator(".mg-done").waitFor()
  await check("the words are kept, and what was left out of the merge came along on its own", async () => {
    const g = await rpc("OntologyService/GetGraph"), now = g.classes.find(c => c.id === account.id)
    return now.definition === "Whoever pays us" && g.properties.filter(p => p.domain === account.id && p.status === "accepted" && p.label === "seat count").length >= 1
  })
  await link("account", page.locator(".mg-done")).click()
  await check("the message leads to the class", async () => here() === `#/ontology/${account.id}`)
  if (await dialog.count()) await press("Cancel", dialog)
})
