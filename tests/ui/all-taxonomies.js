// Browser test: everything a person does on the screen Taxonomies. Customers' letters come in, argus drafts a tree from
// them, the tree is changed and every change taken back, documents are filed by hand, a suggestion is accepted, and files
// go out and in.
//
//   ARGUS_DATABASE_URL=memory:// argus demo --team --set sign_in.open=true --addr 127.0.0.1:8767 &
//   node tests/ui/all-taxonomies.js http://127.0.0.1:8767 [screenshot-dir]
//
// Needs Node 18+ and Playwright.
const fs = require("fs")
const os = require("os")
const path = require("path")
const person = require("./lib/person.js")

// What customers write about, a few sentences for each reason.
const LETTERS = {
  refund: ["I am still waiting for my refund after three weeks.", "The refund was promised by Friday and nothing arrived.", "How long does a refund take to reach my bank?", "I sent the jacket back and want my money back.", "Your colleague confirmed the refund on the phone.", "The refund is smaller than the price I paid.", "Please pay the refund to my new bank account."],
  invoice: ["The VAT number on my invoice is wrong.", "Can you send the March invoice again as a PDF?", "Our bookkeeping needs an invoice with the company address.", "The invoice shows a price without the discount.", "I need a copy of every invoice of last year.", "The invoice went to an old address of our company.", "Please correct the VAT on the invoice before the audit."],
  parcel: ["My parcel never arrived, but the tracking says delivered.", "The courier left the parcel in the rain.", "Tracking has not moved since the parcel left the depot.", "The courier rang at the wrong door again.", "Can the parcel be delivered to a pickup point?", "The parcel is stuck at customs, says the tracking.", "I was at home and the courier did not ring."],
  password: ["The code to reset my password never reaches my phone.", "My account is locked after three attempts to sign in.", "The link to reset the password has expired.", "I cannot sign in since I changed my phone.", "The app asks for a code that I never get.", "Somebody tried to sign in to my account at night.", "My new password is refused when I sign in."],
}
const CARDS = ["My gift card shows no balance.", "The voucher code of the gift card is refused.", "Can I use two gift cards for one order?", "The gift card I bought for my sister never came by mail.", "How long is a gift card valid?", "The gift card voucher was used by somebody else."]
const START = ["Hello,", "Good morning,", "Dear team,", "Hi there,"], END = ["Thanks for your help.", "Please get back to me soon.", "Kind regards.", "I hope you can sort this out."]
const NAMES = ["Amara Okafor", "Bruno Costa", "Chen Wei", "Dalia Haddad", "Emil Novak", "Farid Aziz", "Greta Lind", "Hugo Marsh", "Ines Prado"]
const letter = (list, n) => `${START[n % 4]}\n${list[n % list.length]} ${list[(n + 1 + n % 3) % list.length]} ${list[(n + 4 + n % 2) % list.length]}\n${END[(n >> 2) % 4]}\n${NAMES[n % NAMES.length]}`


// The day of a letter in 2026. Refunds pile up in autumn, gift cards come before Christmas, the others all year.
const dated = (kind, i) => {
  const month = { refund: 7 + i % 5, card: 11 + i % 2 }[kind] || 1 + i % 12
  return `2026-${String(month).padStart(2, "0")}-${String(1 + i % 28).padStart(2, "0")}`
}

person(async ({ page, here, open, check, snap, press, button, link, field, dialog, says, closes, leads, links, undo, saved, unfold, pretend, calm, reloaded, arrives, post, base }) => {
  // A namespace of its own, so that the demo's documents are not in the tree.
  await post("/ui/namespaces", { name: "letters" })
  const cookie = [{ name: "argus_ns", value: "letters", url: base }]
  await page.context().addCookies(cookie)
  const send = async (at, body) => {
    const r = await fetch(base + at, { method: "POST", headers: { "content-type": "application/json", "argus-namespace": "letters", cookie: "argus_ns=letters", "x-argus-actor": "Maria%20Keller" }, body: JSON.stringify(body) })
    if (!r.ok) throw new Error(`${at}: ${r.status} ${await r.text()}`)
    return r.json()
  }
  const call = (method, body) => send(`/argus.taxonomies.v1.TaxonomiesService/${method}`, body)
  const add = (list, kind, n) => Promise.all(Array.from({ length: n }, (_, i) => send("/documents", { format: "text", content: letter(list, i), title: `Letter from ${NAMES[i % NAMES.length]}`, ref: `${kind}-${i}`, meta: { date: dated(kind, i) } })))
  for (const [kind, list] of Object.entries(LETTERS)) await add(list, kind, 24)
  const tree = page.locator(".tx-tree"), one = page.locator(".tx-one"), side = page.locator(".tx-side")
  const node = name => tree.getByRole("link", { name }).first()
  const has = name => tree.getByRole("link", { name }).count().then(n => n > 0)
  const count = async name => +(await node(name).locator(".num").innerText())
  const docs = one.locator(".tx-docs li"), more = name => press("More", one).then(() => page.getByRole("menuitem", { name }).click())

  // ---- a draft ----
  await open("taxonomies")
  await check("it says how a taxonomy starts", () => page.getByText("No taxonomy yet").isVisible())
  await closes("the dialog", () => press("New taxonomy"))
  await press("New taxonomy")
  await field("Name").fill("Reasons for contact")
  await field("What it is for").fill("Why customers write to us")
  await field("Most levels").selectOption("2")
  await dialog.locator("[name=upkeep]").selectOption("UPKEEP_ASK")
  await snap("01-new")
  await press("Create the taxonomy", dialog)
  await says("Created")
  await check("argus drafts a tree", () => tree.getByRole("link").count().then(n => n === 4))
  await check("and files the documents", () => page.getByText("96 of 96 documents filed").isVisible())
  const refund = /refund/i
  await node(refund).click()
  await check("a subject has its documents", () => docs.count().then(n => n === 24))
  await check("each with the sentence that says so", async () => refund.test(await one.locator(".tx-doc").first().innerText()))
  await one.locator(".tx-doc").first().click()
  await check("a document opens beside it", () => page.locator(".drawer").getByText("refund").first().isVisible())
  await page.keyboard.press("Escape")

  // ---- changing the tree ----
  await closes("the dialog to add a subject", () => press("Add a subject", tree))
  await press("Add a subject", tree)
  await field("Name").fill("Payments")
  await press("Add the subject", dialog)
  await says("Add Payments")
  await node(refund).click()
  await closes("the dialog to change a subject", () => press("Rename or move", one))
  await press("Rename or move", one)
  await field("Name").fill("Refunds")
  await field("What belongs there").fill("Money that a customer waits for")
  await field("Other names").fill("money back, reimbursement")
  await dialog.locator("[name=parent]").selectOption({ label: "Payments" })
  await press("Save the subject", dialog)
  await says("Move")
  await check("the subject is under the other one", () => one.getByText("Payments", { exact: true }).isVisible())
  await check("which counts its documents", () => count("Payments").then(n => n === 24))
  await undo()
  await check("undo puts it back", () => has("Refunds").then(yes => !yes))
  await press("Rename or move", one)
  await field("Name").fill("Refunds")
  await dialog.locator("[name=parent]").selectOption({ label: "Payments" })
  const taxonomy = here().split("/")[2].split("?")[0], refunds = (await call("GetTaxonomy", { id: taxonomy })).subjects.find(s => refund.test(s.label))
  await call("ChangeTaxonomy", { id: taxonomy, steps: [{ edit: { id: refunds.id, definition: "Money to send back" } }], author: { kind: "AUTHOR_KIND_HUMAN", id: "Priya Nair" } })
  await reloaded()
  await press("Save the subject", dialog)
  await says("Move")
  await check("what a colleague wrote meanwhile stays", () => one.getByText("Money to send back").isVisible())
  await press("Subjects under Payments", tree)
  await check("a branch folds in", () => has("Refunds").then(yes => !yes))
  await press("Subjects under Payments", tree)
  await node(/invoice/i).click()
  await press("Rename or move", one)
  await field("Name").fill("Invoices")
  await dialog.locator("[name=parent]").selectOption({ label: "Payments" })
  await press("Save the subject", dialog)
  await says("Move")
  for (const [was, now] of [[/parcel|courier|tracking/i, "Delivery"], [/password|sign|code/i, "Sign-in"]]) {
    await node(was).click()
    await press("Rename or move", one)
    await field("Name").fill(now)
    await press("Save the subject", dialog)
    await says("Rename")
  }
  await node("Payments").click()
  await more(/^Add a subject under it/)
  await field("Name").fill("Discounts")
  await press("Add the subject", dialog)
  await says("Add Payments > Discounts")
  await node("Discounts").click()
  await check("a subject without documents says how they come", () => one.getByText("No documents yet").isVisible())
  await closes("the dialog to merge", () => more(/^Merge it/))
  await more(/^Merge it/)
  await dialog.locator("[name=subject]").selectOption({ label: "Payments › Invoices" })
  await press("Merge the subjects", dialog)
  await says("Merge Discounts into Invoices")
  await check("its name stays with the other one", () => one.getByText("Also called Discounts").isVisible())
  await press("Add a subject", tree)
  await field("Name").fill("Nothing")
  await press("Add the subject", dialog)
  await node("Nothing").click()
  await more(/^Remove it/)
  await says("Remove Nothing")
  await check("a subject is gone", () => has("Nothing").then(yes => !yes))

  // ---- documents by hand ----
  await node("Refunds").click()
  await check("the documents are there", () => docs.count().then(n => n === 24))
  const refile = async (at, item) => {
    await docs.nth(at).getByRole("button", { name: /^Refile/ }).click()
    await page.getByRole("menuitem", { name: item }).click()
  }
  await closes("the dialog to refile", () => refile(0, /^Move it/))
  await refile(0, /^Move it/)
  await dialog.locator("[name=subject]").selectOption({ label: "Delivery" })
  await press("File it there", dialog)
  await says("Filed under Delivery")
  await check("the other subject has one more", () => count("Delivery").then(n => n === 25))
  await check("and this one has one less", () => count("Refunds").then(n => n === 23))
  await undo()
  await check("and undo takes it out again", () => count("Delivery").then(n => n === 24))
  await refile(0, /^It does not/)
  await says("Kept out of Refunds")
  await check("a document is kept out", () => count("Refunds").then(n => n === 23))
  await node("Sign-in").click()
  await refile(0, /^Put it under one more/)
  await dialog.locator("[name=subject]").selectOption({ label: "Payments › Refunds" })
  let filings = 0
  page.on("request", r => { if (/PlaceDocument/.test(r.url())) filings++ })
  await button("File it there", dialog).dblclick()
  await says("Filed under Refunds")
  await check("two quick clicks file it once", filings === 1, `${filings} times`)
  await check("the button of the menu has the focus again", () => page.evaluate(() => /^Refile/.test(document.activeElement.getAttribute("aria-label"))))
  await check("it is under both", async () => await count("Refunds") === 24 && await count("Sign-in") === 24)
  await node("Refunds").click()
  const mine = docs.filter({ hasText: "Filed by a person" })
  await check("it says who filed it", () => mine.count().then(n => n === 1))
  await mine.getByRole("button", { name: /^Refile/ }).click()
  await page.getByRole("menuitem", { name: /^Let argus/ }).click()
  await says("argus decides again")
  await check("argus files it again", () => mine.count().then(n => n === 0))

  // ---- what new documents call for ----
  await add(CARDS, "card", 24)
  const own = here().split("/")[2].split("?")[0]
  await check("argus looks at the new letters", async () => (await call("ListSuggestions", { taxonomy_id: own })).suggestions?.length > 0)
  await page.reload()
  await check("argus suggests a subject for letters that fit nowhere", () => side.getByText(/^Add .*(gift|card)/i).first().isVisible())
  await check("they wait where nothing fits", () => has(/Fits nowhere yet/))
  await node("Refunds").click()
  await calm()
  await snap("02-taxonomy")
  await tree.evaluate(e => scrollBy(0, e.getBoundingClientRect().top - 90))
  await snap("02-subject")
  await node(/Fits nowhere yet/).click()
  await check("they can be read there", () => one.locator(".tx-doc").first().innerText().then(t => /gift|voucher/i.test(t)))
  await press(/^Show in the tree/, side)
  await check("the tree shows what a suggestion would do", () => tree.locator(".tx-node.new").getByText("New").isVisible())
  await tree.evaluate(e => scrollBy(0, e.getBoundingClientRect().top - 90))
  await snap("03-preview")
  await call("ChangeTaxonomy", { id: own, steps: [{ add: { label: "Praise" } }], author: { kind: "AUTHOR_KIND_HUMAN", id: "Priya Nair" } })
  await reloaded()
  await check("a preview gives way when the tree changes", async () => await has("Praise") && await tree.locator(".tx-node.new").count() === 0)
  await press(/^Show in the tree/, side)
  await tree.locator(".tx-node.new").first().waitFor()
  await press(/^Hide in the tree/, side)
  await check("and hides it again", () => tree.locator(".tx-node.new").count().then(n => n === 0))
  await press(/^Accept: Add/, side)
  await says("Accepted")
  await check("an accepted subject has them", () => count(/gift|card|voucher/i).then(n => n >= 20))

  // ---- pictures, words and dragging ----
  const pictures = page.locator(".tx-pictures"), sentBy = async (from, to) => {
    await calm()
    await to.evaluate(x => x.scrollIntoView({ block: "center" }))
    await from.dragTo(to)
    await says(/Move|Filed under/)
  }
  const idOf = async name => (await call("GetTaxonomy", { id: own })).subjects.find(x => name.test(x.label)).id
  for (const [from, to, n] of [[/^Refunds/, /^Delivery/, 6], [/^Delivery/, /^Sign-in/, 3], [/gift|card|voucher/i, /^Refunds/, 5]]) {
    const at = { taxonomy_id: own, subject_id: await idOf(from) }, { documents } = await call("GetSubject", { ...at, limit: n })
    for (const d of documents) await call("PlaceDocument", { taxonomy_id: own, subject_id: await idOf(to), document_id: d.id, author: { kind: "AUTHOR_KIND_HUMAN", id: "Maria Keller" } })
  }
  await page.reload()
  await node("Refunds").click()
  await calm()
  await snap("04-tree")
  await pictures.getByRole("link", { name: /^Delivery: / }).click()
  await check("a click in the picture opens the subject", () => one.getByRole("heading", { name: "Delivery" }).isVisible())
  await press("Over time", pictures)
  await check("the picture over time has a row for each subject", () => pictures.locator(".tx-growth li").count().then(n => n >= 4))
  await snap("05-growth")
  const beside = pictures.locator(".tx-growth a:not([aria-current])").first(), its = await beside.locator("span").first().innerText()
  await beside.click()
  await check("a row over time opens its subject", () => one.getByRole("heading", { name: its, exact: true }).isVisible())
  await press("Overlap", pictures)
  await check("the overlap says how many are under both", () => pictures.locator("td[data-some=true]").count().then(n => n > 0))
  await snap("06-overlap")
  await pictures.locator(".tx-grid").getByRole("link", { name: "Delivery", exact: true }).click()
  await check("a row of the overlap opens its subject", () => one.getByRole("heading", { name: "Delivery" }).isVisible())
  await press("The whole tree", pictures)
  await page.getByLabel("Find a subject").fill("refu")
  await check("the tree shows what was searched for", async () => await has("Refunds") && !await has("Delivery"))
  await page.getByLabel("Find a subject").fill("zebra")
  await check("and says when there is nothing", () => tree.getByText("No subject has this name").isVisible())
  await page.getByLabel("Find a subject").fill("")
  await sentBy(node("Sign-in"), node("Payments"))
  await check("a dragged subject goes under another one", () => tree.locator("li li").getByRole("link", { name: "Sign-in" }).isVisible())
  await sentBy(node("Sign-in"), tree.getByText("Drag a subject to move it"))
  await check("and back to the top", () => tree.locator("li li").getByRole("link", { name: "Sign-in" }).count().then(n => n === 0))
  await node("Refunds").click()
  const some = await count("Delivery")
  await docs.first().waitFor()
  await sentBy(docs.first(), node("Delivery"))
  await check("a dragged document is filed there", () => count("Delivery").then(n => n === some + 1))
  await undo()
  await press("Take away the word refund", one)
  await says("without refund")
  await check("a wrong word is taken away", () => one.getByText("Taken away: refund").isVisible())
  await press("Put them back", one)
  await says("by all its words")
  await press("Look for changes now", side)
  await says(/The documents call for no change|new suggestion/)
  await node("Payments").click()
  await more(/^Split it/)
  await says(/do not fall into groups|new suggestion/)

  // ---- with a model ----
  await page.route("**/*TaxonomiesService/ListTaxonomies", async r => r.fulfill({ json: { taxonomies: [], model: true } }))
  const id = own
  const told = []
  await page.route("**/*TaxonomiesService/AskForChanges", async r => {
    told.push(r.request().postDataJSON())
    await r.fulfill({ json: { suggestions: told.length > 1 ? [] : [{ id: "sug_x", title: "Split", steps: [] }] } })
  })
  const { subjects } = await call("GetTaxonomy", { id }), sub = name => subjects.find(s => s.label === name).id
  const steps = [{ add: { label: "Lost", parent_id: sub("Delivery"), learn_from: ["a", "b"] } }, { add: { label: "Top" } }, { move: { id: sub("Refunds") } }, { move: { id: sub("Refunds"), parent_id: "new:Lost" } }, { merge: { ids: [sub("Sign-in")], into: sub("Delivery") } }, { remove: { id: "sbj_gone" } }, { edit: { id: sub("Sign-in"), label: "Login", definition: "Getting in", other_names: ["2FA"] } }]
  await page.route("**/*TaxonomiesService/ListSuggestions", async r => r.fulfill({ json: { suggestions: told.length ? [{ id: "sug_x", taxonomy_id: id, title: "Split Delivery", reason: "Customers write about two things.", steps, by_model: true }] : [] } }))
  await page.reload()
  await field("Ask for a change").fill("Split Delivery by carrier")
  await snap("07-ask")
  await press("Ask the model", side)
  await says("1 new suggestion")
  await check("a model gets the request", () => told[0].request === "Split Delivery by carrier" && told[0].kind === "KIND_REQUEST")
  await check("its suggestion lists every step in words", async () => (await side.locator(".tx-steps li").allInnerTexts()).join("|") === "Add Delivery › Lost for 2 documents|Add Top|Move Payments › Refunds to the top|Move Payments › Refunds under Lost|Merge Sign-in into Delivery|Remove a subject that is gone|Sign-in: call it Login, say what belongs there: Getting in, other names: 2FA", await side.innerText())
  await snap("08-suggested")
  await press("Check the tree", side)
  await says("The model has nothing to change")
  await press("Find better names", side)
  await says("The model has no better names")
  await page.route("**/*TaxonomiesService/DecideSuggestion", async r => r.fulfill({ json: {} }))
  await press("Turn down: Split Delivery", side)
  await says("Turned down")
  await page.unrouteAll({ behavior: "wait" })

  // ---- history, measures, files ----
  await page.reload()
  await unfold(page.getByText("What was changed"))
  const done = page.locator(".tx-done li")
  await check("every change is listed", () => done.count().then(n => n > 8))
  await press(/^Undo: /, done.first())
  await says("Undone")
  await check("a change is undone from the list", () => done.first().getByText(/Undone by Maria Keller/).isVisible())
  await unfold(page.getByText("How good the tree is"))
  await check("the measures are there", () => page.locator(".tx-measures").getByText("Repeated names").isVisible())
  const file = async kind => {
    await press("Export")
    return saved(page.getByRole("menuitem", { name: kind }))
  }
  const skos = await file(/^SKOS/), csv = await file(/^CSV/)
  await check("it goes out as SKOS", skos.name === "reasons-for-contact.ttl" && /skos:broader/.test(skos.text), skos.text.slice(0, 200))
  await check("and as CSV", csv.name === "reasons-for-contact.csv" && /Refunds/.test(csv.text), csv.text.slice(0, 200))

  // ---- settings, and the graph ----
  await closes("the settings", () => press("Settings"))
  await press("Settings")
  await field("Name").fill("Reasons to write")
  await field("What it is for").fill("What our customers need")
  await dialog.locator("[name=depth]").selectOption("3")
  await dialog.locator("[name=upkeep]").selectOption("UPKEEP_AUTO")
  await dialog.locator("[name=graph]").check()
  await press("Save the settings", dialog)
  await says("Saved")
  await check("the name changed", () => page.getByRole("heading", { name: "Reasons to write" }).isVisible())
  await node("Refunds").click()
  for (let i = 0; i < 40 && !await one.getByText("Show it in the graph").count(); i++) {
    await page.waitForTimeout(500)
    await page.reload()
    await calm()
  }
  await leads("the entity", link("Show it in the graph", one), /^#\/entities\//)
  await links(() => open(`taxonomies/${id}`))

  // ---- pages, states and what is not there ----
  const long = await pretend("**/*TaxonomiesService/GetSubject", d => { d.total = 120 })
  await open(`taxonomies/${id}?subject=${sub("Refunds")}`)
  await press("Next", one)
  await check("the next page", () => /offset=50/.test(here()), here())
  await press("Previous", one)
  await check("the page before", () => !/offset=/.test(here()), here())
  await long()
  const failed = await pretend("**/*TaxonomiesService/GetTaxonomy", d => { Object.assign(d, { state: "STATE_FAILED", note: "The disk is full." }) })
  await page.reload()
  await check("a draft that failed says why", () => page.getByText("The draft failed. The disk is full.").isVisible())
  await failed()
  await open(`taxonomies/${id}?subject=sbj_nothing`)
  await check("a subject that is gone says so", () => page.getByText("This subject is gone").isVisible())
  await open("taxonomies/tax_nothing")
  await check("a taxonomy that is gone says so", () => page.getByText("This taxonomy is gone").isVisible())

  // ---- from a file, and empty ----
  const at = path.join(fs.mkdtempSync(path.join(os.tmpdir(), "tax-")), "mine.csv")
  fs.writeFileSync(at, "subject,broader\nShop,\nReturns,Shop\n")
  await open("taxonomies")
  await press("New taxonomy")
  await field("Name").fill("From a file")
  await dialog.getByRole("radio", { name: /^Bring one in/ }).check()
  await dialog.locator("[name=file]").setInputFiles(at)
  await press("Create the taxonomy", dialog)
  await check("a file becomes a tree", async () => await has("Shop") && await has("Returns"))
  await closes("the question to delete", () => press("Delete"))
  await press("Delete")
  await press("Delete the taxonomy", dialog)
  await says("Deleted")
  await press("New taxonomy")
  await field("Name").fill("Mine")
  await dialog.getByRole("radio", { name: /^Start empty/ }).check()
  await press("Create the taxonomy", dialog)
  await check("an empty one says what to do", () => page.getByText("Add a subject, and argus files the documents under it.").isVisible())
  await open("taxonomies")
  await check("all taxonomies are listed", () => page.locator(".tx-all li").count().then(n => n === 2))
  await links(() => open("taxonomies"))

  // ---- somebody who only reads ----
  const reader = await arrives("Lena Fischer")
  await reader.page.context().addCookies(cookie)
  await reader.open(`taxonomies/${id}`)
  await reader.page.locator(".tx-docs li").first().waitFor()
  await check("somebody who only reads is offered no change", async () => await reader.button("Add a subject").count() === 0 && await reader.button("Settings").count() === 0 && await reader.button(/^Refile/).count() === 0)

  // ---- on a phone ----
  const phone = await arrives("Maria Keller", { viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })
  await phone.page.context().addCookies(cookie)
  for (const picture of ["", "growth", "overlap"]) {
    await phone.open(`taxonomies/${id}${picture && `?picture=${picture}`}`)
    await phone.page.locator(".tx-pictures").waitFor()
    await check(`on a phone nothing sticks out${picture && ` of ${picture}`}`, () => phone.page.evaluate(() => document.documentElement.scrollWidth <= innerWidth))
    await snap(`phone-${picture || "tree"}`, phone.page)
  }
  await phone.page.locator(".tx-tree").scrollIntoViewIfNeeded()
  await phone.page.locator(".tx-tree").getByRole("link").first().tap()
  await check("a tap opens a subject", () => phone.page.locator(".tx-one h2").isVisible())
  await phone.page.locator(".tx-one").scrollIntoViewIfNeeded()
  await snap("phone-subject", phone.page)
})
