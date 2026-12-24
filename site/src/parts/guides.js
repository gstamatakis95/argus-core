// What the guides do beyond text: pictures open large, and the interactive parts load on the pages that have one.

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

if (document.querySelector("argus-year, argus-ask, argus-dispute, argus-clocks")) import("./parts.js")
