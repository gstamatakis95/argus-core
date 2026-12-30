// Browser test: labels that a language model gives the documents, on the screen Clusters. The number of calls is shown
// first, a limit stops it, and it goes on, is stopped by hand and deleted. The model is a stand-in, tests/ui/plugins/model.js.
//
//   node tests/ui/plugins/model.js 9200 &
//   ARGUS_DATABASE_URL=memory:// argus demo --team --set sign_in.open=true --addr 127.0.0.1:8767 --set 'models.providers=[...]' &
//   node tests/ui/all-clusterlabels.js http://127.0.0.1:8767 [screenshot-dir]
//
// How the program gets the model is in tools/ui-suites.sh. Needs Node 18+ and Playwright.
const person = require("./lib/person.js")
const sayYes = require("./lib/yes.js")

const TICKETS = ["The refund for order %s did not arrive.", "The courier left parcel %s at the wrong door.", "The password of account %s does not work."]
const PLACES = ["Lisbon", "Oslo", "Kyoto", "Quito", "Cairo", "Perth", "Turin", "Lagos", "Hanoi", "Boston", "Dublin", "Tunis"]
const TOPIC = ".cl-topic", BAR = ".cl-inside"

person(async ({ page, here, open, check, snap, press, button, field, dialog, says, closes, calm, links, rpc }) => {
  const topics = () => page.locator(`${TOPIC} > th > a`).allInnerTexts(), told = () => page.locator(BAR).innerText()
  const from = page.getByRole("group", { name: "Topics come from" }), fill = (name, value) => dialog.locator(`input[name=${name}]`).fill(value)
  const add = async (n, words) => rpc("IngestService/PutDocument", { format: "text", ref: `ticket-${n}`, content: `${TICKETS[n % 3].replace("%s", 1000 + n)} ${words}` })
  for (let n = 0; n < 36; n++) await add(n, `${PLACES[n % 12]} asks for an answer by ${PLACES[(n * 5 + 1) % 12]} ${"soon again today please ".repeat(1 + n % 4)}`)

  await sayYes(page)

  // ---- before it starts ----
  await open("clusters")
  const show = () => press("Label with a language model")
  await closes("the dialog", show)
  await show()
  const plan = dialog.locator("p.notice b")
  await check("it says how many calls it takes before it starts", async () => /^\d+ calls?$/.test(await plan.innerText()))
  const calls = parseInt(await plan.innerText())
  await dialog.getByRole("checkbox").check()
  await calm()
  await check("reading every document takes as many calls or more", async () => parseInt(await plan.innerText()) >= calls)
  await check("the limit is a little above the plan", async () => +await dialog.locator("input[name=most]").inputValue() > calls)
  await snap("01-start")
  await fill("criterion", "Which team has to act")
  await fill("labels", "Refunds, Sign-in")
  await fill("groups", "3")
  await fill("most", "1")
  await press("Start", dialog)
  await says("Started")
  await check("the labels are a source of topics", () => /by=label&of=/.test(here()), here())

  // ---- the limit, and going on ----
  await check("it stops at the limit", () => page.locator(BAR, { hasText: /It stopped\..*not labelled yet/ }).isVisible(), await told())
  await check("what is not labelled is a group of its own", async () => (await topics()).includes("Not labelled yet"), (await topics()).join())
  await snap("02-limit")
  await press("Go on")
  await says("It goes on")
  await check("then all are labelled", () => page.locator(BAR, { hasText: /All \d+ texts are labelled/ }).isVisible(), await told())
  await calm()
  await check("similar labels are under a broader one", async () => (await topics()).includes("Orders") && (await topics()).includes("Sign-in"), (await topics()).join())
  await page.locator("input[name=level]").fill("2")
  await calm()
  await check("a slider goes down to the narrow ones", async () => /level=2/.test(here()) && (await topics()).includes("Refunds") && (await topics()).includes("Delivery"), (await topics()).join())
  await snap("03-labels")
  await press("Levels")
  await check("a picture shows both levels", () => page.getByText("From the broadest to the narrowest").isVisible())
  await snap("04-levels")

  // ---- new documents wait ----
  await add(36, "Vienna wrote this one later than all of the others.")
  await page.reload()
  await check("a new document waits until somebody goes on", () => button("Go on").isVisible(), await told())

  // ---- another criterion, stopped by hand ----
  await press("Label by something else")
  await fill("criterion", "Slowly")
  await press("Start", dialog)
  await says("Started")
  await press("Stop")
  await says("Stopped")
  await check("it can be stopped", async () => await button("Stop").count() === 0 && await button("Go on").isVisible(), await told())
  await check("both can be chosen", async () => await field("Labelled by").locator("option").count() === 2)
  await press("Delete the labels")
  await says("Deleted")
  await check("deleted labels are gone", () => !/by=label/.test(here()), here())
  await press("Labels", from)
  await check("and the others are still there", async () => /by=label/.test(here()) && (await field("Labelled by").innerText()).includes("Which team has to act"), here())
  await field("Labelled by").selectOption({ index: 0 })
  const mine = here().slice(2)
  await links(() => open(mine))
})
