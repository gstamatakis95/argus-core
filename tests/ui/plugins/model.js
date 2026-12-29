// A stand-in for a language model, which speaks as OpenAI does over HTTP. It labels tickets by the words in them, so that
// the suite all-clusterlabels can have documents labelled without a key and without costs. When it is asked to label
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

function answer(text) {
  if (text.includes("A sample of the documents")) return { labels: labels(["Refunds"]) }
  if (text.includes("The labels there are:")) return sort(text)
  return text.startsWith("Sorted by") ? tidy(text) : {}
}

http.createServer(async (req, res) => {
  let body = ""
  for await (const part of req) body += part
  const text = JSON.parse(body).messages.at(-1).content
  if (/by: slowly/i.test(text)) await wait(4000)
  res.setHeader("content-type", "application/json")
  res.end(JSON.stringify({ model: "stand-in", choices: [{ message: { content: JSON.stringify(answer(text)) }, finish_reason: "stop" }], usage: { prompt_tokens: 100, completion_tokens: 10 } }))
}).listen(port, "127.0.0.1")
