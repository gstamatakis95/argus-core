// What the guides do beyond text: pictures open large, long tables can be searched, and the interactive parts load on
// the pages that have one.

// Opens the picture that is showing, a diagram at least as large as it was drawn.
function zoom(figure) {
  const img = [...figure.querySelectorAll("img")].find(i => i.offsetParent)
  const dialog = document.createElement("dialog")
  dialog.className = "zoom"
  const close = Object.assign(document.createElement("button"), { type: "button", textContent: "Close" })
  const scroll = Object.assign(document.createElement("div"), { className: "scroll" })
  const big = Object.assign(document.createElement("img"), { src: img.src, alt: img.alt })
  const w = Number(img.getAttribute("width")), h = Number(img.getAttribute("height"))
  const fit = Math.min(innerWidth * .96 - 32, (innerHeight * .94 - 70) * w / h)
  big.style.width = `${Math.max(Math.min(w, 960), fit)}px`
  scroll.append(big)
  dialog.append(close, scroll)
  dialog.addEventListener("click", e => { if (e.target !== big) dialog.close() })
  dialog.addEventListener("close", () => dialog.remove())
  document.body.append(dialog)
  dialog.showModal()
}

for (const figure of document.querySelectorAll("figure[data-zoom]")) {
  const open = Object.assign(document.createElement("button"), { type: "button", className: "open", ariaLabel: "Show larger" })
  open.addEventListener("click", () => zoom(figure))
  figure.append(open)
}

// One search field over all tables of a page that lists settings.
const tables = [...document.querySelectorAll(".sl-markdown-content table")]
const rows = tables.flatMap(t => [...t.querySelectorAll("tbody tr")])
if (rows.length > 40) {
  const label = Object.assign(document.createElement("label"), { className: "find-setting" })
  const input = Object.assign(document.createElement("input"), { type: "search", ariaLabel: "Find a setting" })
  const count = document.createElement("output")
  input.placeholder = "Find a setting, for example budget"
  for (const t of tables) t.classList.add("settings")
  const filter = () => {
    const words = input.value.toLowerCase().split(/\s+/).filter(Boolean)
    for (const r of rows) r.hidden = !words.every(w => r.textContent.toLowerCase().includes(w))
    for (const t of tables) t.hidden = words.length > 0 && [...t.querySelectorAll("tbody tr")].every(r => r.hidden)
    count.textContent = `${rows.filter(r => !r.hidden).length} of ${rows.length}`
  }
  input.addEventListener("input", filter)
  label.append(input, count)
  tables[0].before(label)
  filter()
}

if (document.querySelector("argus-year, argus-ask, argus-dispute, argus-clocks")) import("./parts.js")
