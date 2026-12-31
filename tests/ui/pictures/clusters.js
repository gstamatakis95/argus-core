// The pictures of the guide to clusters: three months of made-up events of a company, with a payment gateway that was in
// trouble for two weeks of November.
let seed = 7
const random = () => (seed = seed * 48271 % 2147483647) / 2147483647
const int = (from, to) => from + Math.floor(random() * (to - from + 1))
const pick = list => list[int(0, list.length - 1)]
const PEOPLE = ["amara", "bruno", "chen", "dalia", "emil", "farid", "greta", "hugo", "ines", "jonas", "kavya", "liam"]
const user = () => pick(PEOPLE) + int(1, 99)
const source = () => `10.${int(1, 9)}.${int(1, 250)}.${int(1, 250)}`
const store = () => pick(["billing", "search", "orders", "catalog", "mail"])
const version = () => `${int(1, 9)}.${int(0, 30)}.${int(0, 9)}`

// How many events there are of each kind, their text, and the days between which most of them came in.
const EVENTS = [
  [167, () => `Payment gateway\njava.net.SocketTimeoutException: Read timed out after ${int(4, 40) * 250} ms\n  at com.example.payments.GatewayClient.charge(GatewayClient.java:118)\nOrder ${int(10000, 49999)} was not charged.`, [33, 46]],
  [69, () => `Payment gateway\njava.lang.IllegalStateException: Refund ${int(100, 9999)} is larger than the charge\n  at com.example.payments.RefundService.check(RefundService.java:77)\nOrder ${int(10000, 49999)} stays open.`],
  [224, () => `Sign-in service\nAccess denied for user ${user()} from ${source()}, the password was wrong ${int(3, 9)} times.\nThe account is locked for ${pick([15, 30, 45, 60])} minutes.`, [72, 88]],
  [84, () => `Second factor asked, user ${user()} must confirm\nA sign in came from a new country, ${pick(["Brazil", "Japan", "Canada", "Kenya", "Norway", "Peru"])}. The user was asked to confirm it with the second factor.`],
  [78, () => `Second factor asked, user ${user()} must confirm\nThe user was asked ${int(2, 6)} times and did not confirm with the second factor.`],
  [69, () => `Second factor asked, customer ${int(1000, 9999)} must confirm\nThe card is new, so the bank asked to confirm it with the second factor.`],
  [140, () => `Firewall edge-${int(1, 3)} blocked source ${source()}\nThe firewall blocked the source because of a port scan. It tried ${int(60, 900)} ports within ${int(4, 60)} seconds.`],
  [86, () => `Firewall edge-${int(1, 3)} blocked source ${source()}\nThe firewall blocked the source because it tried port ${pick([22, 23, 445, 3389])}, which stays closed.`],
  [130, () => `Nightly backup\nThe copy of database ${store()} finished after ${int(4, 59)} minutes, ${int(10, 900)} GB were written and checked.`],
  [52, () => `Nightly backup\nThe copy of database ${store()} stopped at ${int(5, 95)} percent, because the disk was full. It starts again at ${int(1, 5)} o'clock.`],
  [96, () => `Deployment\nVersion ${version()} of ${store()} was rolled out to ${int(3, 40)} machines. All health checks passed.`],
  [60, () => `Deployment\nVersion ${version()} of ${store()} was rolled back on ${int(3, 40)} machines. Health checks failed ${int(3, 60)} times.`],
  [90, () => `Mail filter\nThe filter held back a phishing message with ${int(1, 5)} links. It went to ${int(2, 80)} mailboxes.`],
  [55, () => `Mail filter\nSomebody named ${user()} reported a phishing message. ${int(2, 80)} copies were taken out of the mailboxes by the filter.`],
]
const NOTES = [
  "Customers tell us the payment hangs when the gateway is slow. The order stays open and is not charged.",
  "Somebody guessed passwords all night. Access was denied and most accounts were locked for an hour.",
  "A second factor should be asked at every sign in, and the user must confirm it within a minute.",
  "The firewall should keep a source that tried many ports blocked for a week.",
  "The nightly backup of a database needs twice the disk since the last copy.",
  "A deployment is rolled back too often because health checks are too strict.",
  "The mail filter lets some phishing messages through to the mailboxes.",
  "A bank asked our customer to confirm a card with the second factor two times.",
  "The order was not charged after a refund at the payment gateway.",
  "Which ports does the firewall keep closed, and which source was blocked by mistake?",
  "The backup copy of the orders database should be checked every night.",
]
const DAYS = 87, on = day => new Date(Date.UTC(2026, 9, 1 + day, int(0, 23), int(0, 59))).toISOString()

// Puts the events in a namespace of their own, once.
let loaded = false
async function load({ call, enter }) {
  if (loaded) return
  const documents = NOTES.map((content, n) => ({ ref: `note-${n}`, content, meta: { date: on(4 + n * 7) } }))
  for (const [kind, [many, text, busy]] of EVENTS.entries()) {
    for (let n = 0; n < many; n++) documents.push({ ref: `event-${kind}-${n}`, content: text(), meta: { date: on(busy && random() < 0.7 ? int(...busy) : int(0, DAYS)) } })
  }
  await call("NamespacesService/Create", { name: "events" })
  await enter("events")
  for (const d of documents) await call("IngestService/PutDocument", { format: "text", ...d })   // one by one, so that the topics are always the same
  loaded = true
}

// The screen of the clusters with the payment errors picked, showing one of its pictures from its list of pictures on.
async function shown(at, picture, height) {
  const { page, open, calm, below } = at
  await load(at)
  await page.setViewportSize({ width: 1440, height })
  await open("clusters")
  await page.locator(".cmap-topic[aria-label*=charge]").first().focus()
  await page.keyboard.press("Enter")
  await page.evaluate(() => document.activeElement.blur())
  if (picture) {
    const tab = page.locator('.choice[aria-label="Picture"]')
    await tab.locator(".now").click()
    await tab.getByRole("button", { name: picture, exact: true }).click()
    await below(tab, 90)
  }
  await calm()
}

module.exports = {
  "clusters/01-topics": at => shown(at, "", 1500),
  "clusters/03-over-time": at => shown(at, "Over time", 900),
  "clusters/04-number": at => shown(at, "Number of topics", 900),
  "clusters/02-pattern": async at => {
    await shown(at, "", 1300)
    await at.page.locator(".cl-pattern a", { hasText: "Timeout" }).first().click()
    await at.calm()
  },
}
