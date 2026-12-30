// The calls of the service for the browser suites. `calls(base)` gives a function that is told a call by its service and
// its name, such as "KnowledgeService/ListFacts", with what to send. `headers` gets what else a suite passes, most often
// who asks. An answer that is no success is an error.
const PACKAGE = { SourcesService: "knowledge", HistoryService: "knowledge", OntologyService: "registry", TeamService: "review" }
const address = call => {
  const service = call.split("/")[0]
  return `/argus.${PACKAGE[service] || service.replace("Service", "").toLowerCase()}.v1.${call}`
}
const as = name => name ? { "x-argus-actor": encodeURIComponent(name) } : {}

module.exports = (base, headers = as) => async (call, body = {}, ...more) => {
  const r = await fetch(base + address(call), { method: "POST", headers: { "content-type": "application/json", ...headers(...more) }, body: JSON.stringify(body) })
  if (!r.ok) throw Object.assign(new Error(`${call}: ${r.status} ${await r.text()}`), { status: r.status })
  return r.json()
}
module.exports.address = address
