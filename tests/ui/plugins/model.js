// A stand-in for a language model, which speaks as OpenAI does over HTTP, so that the suites all-clusterlabels and
// all-models have one without a key and without costs. It answers as whichever model it is asked for. It labels tickets
// by the words in them, and words an answer or a document as the first facts it was sent. When it is asked to label
// slowly, each answer takes seconds, as those of a real model do.
//
//   node tests/ui/plugins/model.js 9200
const http = require("http")

const port = Number(process.argv[2] || 9200)
const WORDS = { refund: "Refunds", courier: "Delivery", password: "Sign-in" }
const wait = ms => new Promise(done => setTimeout(done, ms))

// The lines of a part of the message, each a JSON object.
const read = (text, head) => (text.split(head)[1] || "").split("\n\n")[0].split("\n").filter(l => l.startsWith("{")).map(l => JSON.parse(l))

const labels = names => names.map(name => ({ name, about: `Tickets about ${name}.` }))

function sort(text) {
  const known = new Map(read(text, "The labels there are:\n").map(l => [l.name, l.number]))
  return { documents: read(text, "The documents:\n").map(d => {
    const word = Object.keys(WORDS).find(w => d.text.toLowerCase().includes(w)), name = WORDS[word]
    if (!name || known.has(name)) return { number: d.number, label: known.get(name) || 0, new_label: "", about: "" }
    return { number: d.number, label: 0, new_label: name, about: `Tickets about ${name}.` }
  }) }
}

// Refunds and delivery are both about orders.
function tidy(text) {
  const orders = read(text, "The labels:\n").filter(l => ["Refunds", "Delivery"].includes(l.name)).map(l => l.number)
  return { groups: orders.length > 1 ? [{ name: "Orders", about: "Tickets about an order.", labels: orders }] : [] }
}

// Every group of an overview and every theme says its first fact. The first ones score best, and the third helps nothing.
function weigh(text) {
  return { points: text.split(/^Group (?=\d+: )/m).slice(1).flatMap(g => factsIn(g).slice(0, 1).map(f => {
    const group = parseInt(g)
    return { group, text: f.text, score: group === 3 ? 0 : Math.max(5, 95 - 10 * group), sources: f.sources }
  })) }
}

// The answer to a broad question is the best points.
const join = text => ({ enough: true, look_for: [], statements: [...text.matchAll(/^- score \d+, from ".*?": (.+?) \[(\d+)\]/gm)].slice(0, 2).map(([, said, n]) => ({ text: `${said}.`, sources: [+n], absent: false })) })

// The report of a theme tells its first two facts.
const report = () => ({ title: "What the stand-in read", summary: "These belong together.", rating: 7, why: "Many facts say so.", findings: [1, 2].map(n => ({ text: `Fact ${n} is here.`, facts: [n] })) })

function answer(text) {
  if (text.startsWith("The theme: ")) return report()
  if (/^Group \d+: /m.test(text)) return weigh(text)
  if (text.includes("\nPoints:\n")) return join(text)
  if (text.includes("A sample of the documents")) return { labels: labels(["Refunds"]) }
  if (text.includes("The labels there are:")) return sort(text)
  if (text.startsWith("Sorted by")) return tidy(text)
}

// The first facts among the sources of a question or a document, each as a statement with its number.
const factsIn = text => [...text.matchAll(/^\[(\d+)\] (.+?) \| (.+?) \| (.+?) \| held/gm)].slice(0, 3).map(([, n, ...words]) => ({ text: `${words.join(" ")}.`, sources: [+n], absent: false }))

// An answer of the form that is asked for, for every other step: the first of the choices, one line for a text, and
// nothing in a list but the statements of a text, which are the facts.
function plain(form = {}, name = "", facts = []) {
  const kind = [form.type].flat()[0]
  if (form.enum) return form.enum[0]
  if (form.anyOf) return plain(form.anyOf[0], name, facts)
  if (kind === "object") return Object.fromEntries(Object.entries(form.properties || {}).map(([k, v]) => [k, plain(v, k, facts)]))
  if (name === "statements" && facts.length) return facts.map(f => ({ ...plain(form.items), ...f }))
  return { array: [], boolean: true, integer: 1, number: 1, string: `The stand-in wrote this ${name}.` }[kind] ?? null
}

http.createServer(async (req, res) => {
  let body = ""
  for await (const part of req) body += part
  const { messages, model, response_format: form, tools = [] } = JSON.parse(body), text = messages.at(-1).content
  if (/by: slowly/i.test(text)) await wait(4000)
  // Where it may search with tools it answers at once, with the tool that ends the search.
  const end = tools.find(t => t.function.name === "answer")?.function, facts = factsIn(messages.map(m => m.content).join("\n"))
  const said = answer(text) || plain(end ? end.parameters : form?.json_schema?.schema, "", facts)
  const message = end ? { tool_calls: [{ id: "end", type: "function", function: { name: end.name, arguments: JSON.stringify(said) } }] } : { content: JSON.stringify(said) }
  res.setHeader("content-type", "application/json")
  res.end(JSON.stringify({ model, choices: [{ message, finish_reason: end ? "tool_calls" : "stop" }], usage: { prompt_tokens: 100, completion_tokens: 10 } }))
}).listen(port, "127.0.0.1")
