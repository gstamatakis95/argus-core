// Runs in the copy of the workbench that the browser suites open. Tells uicover which controls are used, each once a page.
const told = new Set()
const tell = id => {
  if (told.has(id)) return
  told.add(id)
  navigator.sendBeacon("ADDRESS", id)
}

// A handler or a key that tells when it runs. One function stays one function, so that it can be removed again.
const wrapped = new WeakMap()
const noteUse = (id, run) => {
  if (typeof run !== "function") return run
  const same = wrapped.get(run) || {}
  wrapped.set(run, same)
  return same[id] ||= function (...args) {
    tell(id)
    return run.apply(this, args)
  }
}
const remove = EventTarget.prototype.removeEventListener
EventTarget.prototype.removeEventListener = function (type, run, options) {
  for (const f of [run, ...Object.values(wrapped.get(run) || {})]) remove.call(this, type, f, options)
}

addEventListener("click", e => {
  const link = e.target.closest?.("[data-control]")
  if (link) tell(link.dataset.control)
}, true)
