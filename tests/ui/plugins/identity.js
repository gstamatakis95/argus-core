// An identity provider in another language than Go: it serves argus.identity.v1.ProviderService as JSON over HTTP, and a
// sign-in page that asks for a name and believes it. The suite signin runs Argus with it as ARGUS_IDENTITY_PLUGINS.
//
//   node tests/ui/plugins/identity.js 9100
const http = require("http")

const port = Number(process.argv[2] || 9100)
const visits = new Map()   // the code of a visit, and who came
const refuse = message => ({ status: 401, body: { code: "unauthenticated", message } })
const CALLS = {
  Describe: () => ({ body: { name: "campus", title: "Campus", browser: true } }),
  Identify: () => ({ status: 404, body: { code: "not_found", message: "nobody comes with headers" } }),
  Start: ({ callback }) => {
    const visit = Math.random().toString(36).slice(2)
    return { body: { redirect: `http://127.0.0.1:${port}/door?visit=${visit}&back=${encodeURIComponent(callback)}`, keep: Buffer.from(visit).toString("base64") } }
  },
  Finish: ({ answer = {}, keep = "" }) => {
    const visit = Buffer.from(keep, "base64").toString()
    const name = answer.code && answer.code.values[0] === visit && visits.get(visit)
    if (!name) return refuse("no such visit")
    visits.delete(visit)
    return { body: { login: { subject: name.toLowerCase(), name, email: `${name.toLowerCase()}@example.org`, emailVerified: true, groups: { names: ["staff"] } } } }
  },
}

http.createServer((req, res) => {
  const url = new URL(req.url, `http://127.0.0.1:${port}`)
  if (url.pathname === "/door") {
    const name = url.searchParams.get("name")
    if (!name) {
      const hidden = ["visit", "back", "state"].map(k => `<input type="hidden" name="${k}" value="${encodeURI(url.searchParams.get(k))}">`).join("")
      res.setHeader("content-type", "text/html")
      return res.end(`<h1>Campus</h1><form>${hidden}<label>Name <input name="name"></label><button>Sign in</button></form>`)
    }
    visits.set(url.searchParams.get("visit"), name)
    const back = new URL(decodeURI(url.searchParams.get("back")))
    back.searchParams.set("code", url.searchParams.get("visit"))
    back.searchParams.set("state", url.searchParams.get("state"))
    res.writeHead(302, { location: back.href })
    return res.end()
  }
  let raw = ""
  req.on("data", d => { raw += d })
  req.on("end", () => {
    const call = CALLS[url.pathname.replace("/argus.identity.v1.ProviderService/", "")]
    const { status = 200, body } = call ? call(JSON.parse(raw || "{}")) : { status: 404, body: { code: "unimplemented" } }
    res.writeHead(status, { "content-type": "application/json" })
    res.end(JSON.stringify(body))
  })
}).listen(port, "127.0.0.1")
