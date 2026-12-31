// Browser test: choosing the model on each screen that asks one, and which model gave an answer. The choice is that of the
// person, and goes with their calls only. On the screen Prompts and guidance it is one of the namespace. The model is a
// stand-in that answers as small, medium or large, tests/ui/plugins/model.js. tools/ui-suites.sh says how it is set up.
//
//   node tests/ui/all-models.js http://127.0.0.1:8767 [screenshot-dir]
//
// Needs Node 18+ and Playwright.
const person = require("./lib/person.js")

person(async ({ page, open, check, snap, press, field, dialog, says, calm, unfold, arrives, pretend, rpc }) => {
  const pick = (label = "Model", scope = page) => scope.locator("label.model-pick", { hasText: label }).locator("select").first()
  const choose = async (model, label, scope) => {
    const list = pick(label, scope)
    await list.waitFor()
    const at = (await list.locator("option").allInnerTexts()).findIndex(t => t.startsWith(model))
    await list.selectOption({ index: at })
  }
  const chosen = async (label, scope) => pick(label, scope).evaluate(s => s.selectedOptions[0].text)
  const kept = () => page.evaluate(() => Object.entries(localStorage).filter(([k]) => k.startsWith("argus.models")).map(([, v]) => v).join())
  // The model named in the settings of the next call of a method.
  const asked = async (method, act) => {
    const [r] = await Promise.all([page.waitForRequest(`**/*/${method}`), act()])
    return JSON.parse(r.headers()["argus-settings"] || "{}").llm?.models.steps
  }

  // ---- a question ----
  await open("ask")
  await press("Rules, free")
  await check("rules ask no model, so there is nothing to choose", async () => await pick().count() === 0)
  await press("Model")
  await check("the first choice is the standard", async () => await chosen() === "Standard: small", await chosen())
  await check("each has its price", async () => (await pick().innerText()).includes("large, $5 in, $25 out"), await pick().innerText())
  await choose("large")
  await snap("01-ask")
  await choose("Standard")
  const ask = async () => {
    await page.locator(".composer textarea").fill("What does Lumen Freight subscribe to?")
    await press("Ask")
  }
  await ask()
  await check("the answer says which model wrote it", () => page.getByText("written by small").first().isVisible())
  await choose("large")
  await ask()
  await check("the chosen one writes the next answer", () => page.getByText("written by large").first().isVisible())
  await page.reload()
  await check("the choice is there after a reload", async () => (await chosen()).startsWith("large"), await chosen())
  await press("Reflect")
  await check("another step has a choice of its own", async () => await chosen() === "Standard: small", await chosen())
  await press("Model")
  const ben = await arrives("Ben Ito")
  await ben.open("ask")
  await ben.press("Model")
  await check("it is nobody else's choice", async () => (await pick("Model", ben.page).locator("option").first().evaluate(o => o.selected)))
  await page.evaluate(() => Object.keys(localStorage).filter(k => k.startsWith("argus.models")).forEach(k => localStorage.setItem(k, '{"answer":{"provider":"stand-in","model":"gone"}}')))
  await page.reload()
  await check("a model that is no longer on offer is forgotten", async () => await chosen() === "Standard: small" && await kept() === "{}", await kept())

  // ---- clusters ----
  await open("clusters?look=news")
  await choose("medium", "Model", page.locator(".cl-closer"))
  await press("Have a language model report")
  await check("a report says which model wrote it", () => page.locator(".tag", { hasText: "By medium" }).isVisible())
  await snap("02-clusters")
  await press("Label with a language model")
  await choose("large", "Model that reads them", dialog)
  await calm()
  await press("Start", dialog)
  await check("the labels say which model gave them", () => page.getByText("Labelled by large").isVisible())

  // ---- taxonomies ----
  const { id } = await rpc("TaxonomiesService/CreateTaxonomy", { name: "Reasons" })
  await open(`taxonomies/${id}`)
  await choose("medium", "Model", page.getByLabel("Suggested changes"))
  await field("Ask for a change").fill("Split it by carrier")
  await press("Ask the model")
  await says("Asked medium")

  // ---- live documents ----
  await open("live/new")
  await field("Name").fill("Lumen Freight")
  await field("What is it about?").fill("What Lumen Freight subscribes to")
  await unfold(page.getByText("When it is written, and from what"))
  await choose("large", "Model that writes it")
  await press("Preview")
  await check("a section says which model wrote it", () => page.getByText("Written by large").isVisible())
  await snap("03-live")
  await press("Save")
  await check("the document keeps its model", async () => (await rpc("LiveDocsService/ListDocuments", {})).documents[0].definition.models.steps.document.model === "claude-fable-5-2")
  await page.getByRole("link", { name: "Describe it differently" }).click()
  await unfold(page.getByText("When it is written, and from what"))
  await check("and shows it again", async () => (await chosen("Model that writes it")).startsWith("large"))
  await choose("Standard", "Model that writes it")
  await press("Save")
  await check("it can go back to the standard", async () => !(await rpc("LiveDocsService/ListDocuments", {})).documents[0].definition.models?.steps?.document)

  // ---- answer tests ----
  const set = await rpc("AnswerTestsService/PutDataset", { name: "Plans" })
  await rpc("AnswerTestsService/PutQuestions", { dataset_id: set.id, questions: [{ text: "What does Lumen Freight subscribe to?", checks: { answer: "Apex" } }] })
  await open(`tests/${set.id}`)
  await press(/^Run/)
  await choose("medium", "Model that grades", dialog)
  await dialog.getByLabel("Let a model word the answers of argus").check()
  await choose("large", "Model that answers", dialog)
  await choose("Standard", "Model that answers", dialog)
  await snap("04-tests")
  await press("Start the run", dialog)
  await check("the run is graded by the chosen model", async () => (await rpc("AnswerTestsService/ListRuns", { dataset_id: set.id })).runs?.[0]?.grader_model === "medium", JSON.stringify((await rpc("AnswerTestsService/ListRuns", { dataset_id: set.id })).runs))

  // ---- the agents, once a model does their work ----
  await rpc("SettingsService/Put", { merge: true, settings: { extraction: { backend: "model" } } })
  await open("overview")
  await choose("medium", "Model that reads sources")
  await choose("large", "Model that looks for classes")
  await check("a run reads with the chosen model", async () => (await asked("StartPopulation", () => press("Extract facts from new sources"))).extract.model === "medium")
  await snap("05-overview")

  // ---- for everybody ----
  await open("guidance")
  const panel = page.locator("#models")
  await choose("large", "Writing a document", panel)
  await says("large does this from now on")
  const saved = async () => (await rpc("SettingsService/Get", {})).settings.llm?.models?.steps?.document?.model
  await check("it is a setting of the namespace", async () => /fable|opus/.test(await saved()), await saved())
  await check("a live document has it as its standard", async () => (await rpc("LLMGatewayService/Models", { steps: ["document"] })).steps[0].standard.id === "large")
  await panel.scrollIntoViewIfNeeded()
  await snap("06-everybody")
  await choose("Standard", "Writing a document", panel)
  await says("The standard model does this again")
  await check("and it goes back", async () => !await saved())
  const plain = page.locator("section.panel", { hasText: "Ask for a change in plain words" })
  await choose("medium", "Model", plain)
  await plain.locator("textarea").fill("rename client to customer")
  await check("a change in plain words goes to the chosen model", async () => (await asked("CreateDraft", () => press("Draft the change", plain))).curate.model === "medium")

  // ---- answer tests ----
  const author = { kind: "AUTHOR_KIND_HUMAN", id: "Maria Keller" }, plans = await rpc("AnswerTestsService/PutDataset", { name: "Plans", author })
  await rpc("AnswerTestsService/PutQuestions", { dataset_id: plans.id, author, questions: [{ text: "What does Lumen Freight subscribe to?", checks: { answer: "Summit" } }] })
  await open(`tests/${plans.id}`)
  await press("Run")
  await choose("large", "Model that grades", dialog)
  await press("Start the run", dialog)
  await page.getByText("Graded by").waitFor()
  await check("a run names the model that graded it as the list did", () => page.getByText("Graded by large.").isVisible())
  const down = "the last try did not work, because the language model did not answer"
  const run = await pretend("**/*.AnswerTestsService/GetRun", d => ({ ...d, state: "RUN_STATE_RUNNING", totals: { questions: 1 } }))
  const results = await pretend("**/*.AnswerTestsService/ListResults", d => { d.results.forEach(r => Object.assign(r, { done: false, error: down })) })
  await page.reload()
  await check("a run says that the model does not answer while it tries again", () => page.getByText(`1 question: ${down}. It is tried again soon.`).isVisible())
  await check("and nobody graded it yet", async () => !await page.getByText("Graded by").count())
  await run()
  await results()

  // ---- limits ----
  await open("people/workspaces")
  await press("Model limits")
  await press("Add a limit", dialog)
  await field("Model", dialog).fill("no-such-model")
  await field("Requests a minute", dialog).fill("30")
  await press("Save", dialog)
  await check("a model that nobody knows is asked about", () => dialog.getByText(/No model here is called no-such-model[^]*claude-haiku-5-5/).isVisible())
  await field("Model", dialog).fill("claude-haiku-5-5")
  await press("Save", dialog)
  await says("Saved 1 limit")
}, { fine: /status of 4/ })
