// Says yes to every question the workbench puts in a dialog of its own (parts.js), the way a person in a hurry would.
// A question that wants one certain text gets that text, one that wants a new name gets the name given here.
module.exports = (page, name = "Renamed") => page.addInitScript(name => {
  const answer = () => {
    const yes = document.querySelector("[data-yes]")
    if (!yes) return
    const line = document.querySelector(".question input")
    if (line) {
      line.value = line.placeholder || name
      line.dispatchEvent(new Event("input", { bubbles: true }))
    }
    setTimeout(() => yes.isConnected && !yes.disabled && yes.click(), 50)
  }
  setInterval(answer, 150)
}, name)
