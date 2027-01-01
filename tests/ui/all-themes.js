// Browser test of the screen Themes: the levels, the circles and the list, one theme with its findings and their
// sources, the finer themes inside, the themes on the page of an entity, and a list that has several pages.
//
//   ARGUS_DATABASE_URL=memory:// argus demo --team --set sign_in.open=true --addr 127.0.0.1:8767 &
//   node tests/ui/all-themes.js http://127.0.0.1:8767 [screenshot-dir]
const person = require("./lib/person.js")

person(async ({ page, here, open, press, button, link, links, pretend, check, rpc, snap }) => {
  const list = page.locator(".th-list li"), levels = page.getByRole("group", { name: "Level" }).locator("button")
  const all = await rpc("KnowledgeService/ListThemes", { limit: 50 })
  const big = [...all.items].sort((a, b) => b.size - a.size)[0]

  // ---- the list ----
  await open("themes")
  await check("the broadest themes come first", async () => await list.count() === all.items.length && /Broadest/.test(await levels.first().innerText()))
  await check("there is a circle for each", async () => await page.locator(".th-circle").count() === all.items.length)
  await snap("01-themes")
  await levels.last().click()
  await check("the finest level has its own themes", async () => here() === `#/themes?level=${all.levels.length - 1}` && await list.count() === Math.min(50, all.levels.at(-1)))
  await levels.first().click()
  await check("and back to the broadest", async () => here() === "#/themes" && await page.locator(`.th-circle[aria-label^="${big.title}, "]`).count() === 1)
  await page.locator(".th-circle").first().click()
  await check("a circle opens its theme", async () => here() === `#/themes/${big.id}` && await page.locator(".page h1").innerText() === big.title)
  await links(() => open("themes"))

  // ---- one theme ----
  const one = await rpc("KnowledgeService/GetTheme", { id: big.id }), findings = page.locator(".th-findings > li")
  await open(`themes/${big.id}`)
  await check("its findings are there", async () => await findings.count() === one.findings.length)
  await findings.first().getByRole("button").first().click()
  await check("a finding shows its quotes", () => findings.first().locator(".quote").first().isVisible())
  await snap("02-theme")
  await press("Hide the sources", findings.first())
  await check("and hides them again", async () => await findings.first().locator(".quote").count() === 0)
  await links(() => open(`themes/${big.id}`))

  // ---- more than fits ----
  const many = await pretend("**/*.KnowledgeService/GetTheme", d => ({
    ...d, size: 400, inside: d.inside.length ? d.inside : [d],
    members: Array.from({ length: 30 }, (_, i) => ({ ...d.members[0], name: `Member ${i + 1}` })),
  }))
  await open(`themes/${big.id}`)
  await page.reload()
  await press("Show 15 more")
  await check("all members are listed", async () => await page.getByText("Member 30", { exact: true }).isVisible() && await page.getByText("These are the most linked ones.").isVisible())
  await press("Show fewer")
  await check("and folded away", async () => await page.getByText("Member 30", { exact: true }).count() === 0)
  await page.locator(".th-circle").first().click()
  await check("a circle inside opens that theme", () => /^#\/themes\/./.test(here()))
  await links(() => open(`themes/${big.id}`))
  await many()
  const pages = await pretend("**/*.KnowledgeService/ListThemes", d => ({ ...d, total: 120 }))
  await open("themes?level=0")
  await page.reload()
  await press(/^Next/)
  await check("the next page has an address", () => here().includes("offset=50"))
  await pages()

  // ---- where else they are ----
  const thing = one.members[0]
  await open(`entities/${thing.id}`)
  await link(big.title).click()
  await check("the page of an entity leads to its theme", () => here() === `#/themes/${big.id}`)
  const none = await pretend("**/*.KnowledgeService/ListThemes", d => ({ ...d, items: [], levels: [], total: 0 }))
  await open("themes")
  await page.reload()
  await check("without themes it says what they need", () => page.getByText("No themes yet").isVisible())
  await none()
})
