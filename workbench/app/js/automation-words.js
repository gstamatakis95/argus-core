// The words of automations: how kinds of change, states and changes read, and the two small languages of the form. A text
// with values in it is written {.subject.name} on the screen and ${ "\(.subject.name)" } in the file.
import { factValue } from "./ui.js"

export const KINDS = [
  ["argus.fact.added", "A fact is new", "The thing had no value for the property before"],
  ["argus.fact.replaced", "A value is replaced", "A newer value takes the place of the old one"],
  ["argus.fact.ended", "A fact ends", "It is not true any more, and nothing takes its place"],
  ["argus.fact.disputed", "A source disagrees", "A source says something else than a value people confirmed, or than another source on the same day"],
  ["argus.fact.corrected", "A person corrects a fact", "The old value was a mistake"],
  ["argus.fact.withdrawn", "A fact is withdrawn", "It was never true, or its source is gone"],
  ["argus.entity.added", "A thing is new", "A new entity in the graph"],
]
export const allOf = list => KINDS.map(k => k[0]).filter(k => list.includes(k))
const VERB = { added: "is new", replaced: "is replaced", ended: "ends", disputed: "is disputed by a source", corrected: "is corrected by a person", withdrawn: "is withdrawn" }

export const STATES = { live: ["good", "Live"], draft: ["", "Draft"], paused: ["warn", "Paused"] }
export const RUNS = {
  waiting: ["blue", "Waiting", ""], held: ["warn", "Held", "The rule is paused. The run goes on when you publish the rule again."],
  asks: ["warn", "Needs you", "The connection broke during this step, so argus cannot tell whether it was carried out. Look at the other side, then say which it is."],
  failed: ["bad", "Failed", ""], finished: ["good", "Done", ""], stale: ["", "Not needed", "The change was not true any more when the wait was over, so the rule ended."],
  stopped: ["", "Stopped", "Someone stopped it, or the rule was deleted."],
}

// words turns a name of the ontology back into words: subscribesTo becomes "subscribes to".
export const words = id => String(id).replace(/([a-z0-9])([A-Z])/g, "$1 $2").replace(/_/g, " ").toLowerCase()

export function startsWhen(on) {
  return (on || []).map(d => {
    const fits = new RegExp(`^(?:${d.type})$`), kinds = KINDS.map(k => k[0]).filter(k => fits.test(k)), thing = d.class ? `a ${words(d.class)}` : "anything", out = []
    const verbs = kinds.filter(k => k.startsWith("argus.fact.")).map(k => VERB[k.slice(11)])
    if (verbs.length) out.push(`${d.property ? `“${words(d.property)}” of ${thing}` : d.class ? `a fact about ${thing}` : "any fact"} ${verbs.join(" or ")}`)
    if (kinds.includes("argus.entity.added")) out.push(`${d.class ? thing : "a thing"} is new`)
    return `When ${out.join(", or ")}${d.when ? " and its condition holds" : ""}.`
  }).join(" ")
}

// plainly puts the kinds of change in a reason into words.
export const plainly = why => why.replace(/argus\.(?:\w+\.)?\([^)]*\)|argus\.\w+\.\w+/g, t => {
  const re = new RegExp(`^(?:${t})$`)
  return KINDS.filter(k => re.test(k[0])).map(k => `“${k[1]}”`).join(" or ") || t
})
export const upper = s => s && s[0].toUpperCase() + s.slice(1)

// changeText says what happened, from the event a rule gets.
const valueText = v => v == null ? "" : typeof v === "object" ? v.name || (v.amount != null ? `${v.amount.toLocaleString()} ${v.currency || ""}`.trim() : JSON.stringify(v)) : typeof v === "string" && /^\d{4}-\d\d-\d\dT00:00:00Z$/.test(v) ? v.slice(0, 10) : factValue({ value: v })
const part = property => ({ thing: ".name", money: ".amount" })[property?.value] || ""   // where the plain value of a property is
export function changeText(e) {
  if (!e) return ""
  const who = e.subject?.name || "Something", kind = (e.kind || "").split(".").pop()
  if (e.kind === "argus.entity.added") return `${who} is new`
  const p = words(e.property || ""), a = valueText(e.before?.value), b = valueText(e.after?.value)
  const how = { added: `${b}`, replaced: `from ${a} to ${b}`, corrected: `corrected from ${a} to ${b}`, disputed: `${a}, but a source says ${b}`, ended: `${a}, which ended`, withdrawn: `${a}, which was withdrawn` }
  return `${who}, ${p}: ${how[kind] || kind}`
}

export function waitText(s, trial) {
  const until = s.until && new Date(s.until)
  if (!until) return ""
  const text = until.toLocaleString([], { day: "numeric", month: "short", year: "numeric", hour: "2-digit", minute: "2-digit" })
  return trial ? `until ${text}, skipped in a trial` : `until ${text}`
}

// ---- texts with values ----------------------------------------------------------------------------------------------
const PART = /\{(\.[^{}]*)\}/g

// toText shows a value of the file. An expression that is not a text with values in it is shown as it is.
export function toText(v) {
  if (v == null) return ""
  if (typeof v !== "string") return String(v)
  const m = /^\$\{\s*([\s\S]*?)\s*\}$/.exec(v)
  if (!m) return v
  if (/^\.[\w.]+$/.test(m[1])) return `{${m[1]}}`
  if (!/^"[\s\S]*"$/.test(m[1])) return v
  let out = "", i = 1
  const src = m[1]
  while (i < src.length - 1) {
    if (src[i] === '"') return v                      // more than one text: an expression of its own
    if (src[i] !== "\\") {
      if (src[i] === "{" && src[i + 1] === ".") return v
      out += src[i++]
      continue
    }
    if (src[i + 1] !== "(") {
      const n = src[i + 1] === "u" ? 6 : 2
      try { out += JSON.parse(`"${src.slice(i, i + n)}"`) } catch { return v }
      i += n
      continue
    }
    let depth = 1, k = i + 2
    while (k < src.length && depth) {
      if (src[k] === '"' || src[k] === "{" || src[k] === "}") return v
      depth += src[k] === "(" ? 1 : src[k] === ")" ? -1 : 0
      k++
    }
    const inside = src.slice(i + 2, k - 1).trim()
    if (!inside.startsWith(".")) return v
    out += `{${inside}}`
    i = k
  }
  return out
}

// toValue writes what a person typed as a value of the file.
export function toValue(text) {
  if (/^\s*\$\{[\s\S]*\}\s*$/.test(text)) return text.trim()
  const one = /^\{(\.[\w.]+)\}$/.exec(text)
  if (one) return "${ " + one[1] + " }"
  if (!text.match(PART)) return text
  let out = "", at = 0
  const quote = s => JSON.stringify(s).slice(1, -1)
  for (const m of text.matchAll(PART)) {
    out += quote(text.slice(at, m.index)) + `\\(${m[1].trim()})`
    at = m.index + m[0].length
  }
  return '${ "' + out + quote(text.slice(at)) + '" }'
}

// valuesFor lists the values a step can use: those of the change, and the answers earlier steps kept.
export function valuesFor(f, i, property) {
  const has = side => f.kinds.length > 0 && f.kinds.every(k => (side === "before" ? ["replaced", "ended", "disputed", "corrected", "withdrawn"] : ["added", "replaced", "disputed", "corrected"]).includes(k.split(".").pop()) && k.startsWith("argus.fact."))
  const inner = part(property), out = [[".subject.name", "name of the thing"]]
  if (property && has("before")) out.push([`.before.value${inner}`, "old value"])
  if (property && has("after")) out.push([`.after.value${inner}`, "new value"])
  if (has("after")) out.push([".after.from", "since when"])
  for (const s of f.steps.slice(0, i)) if (s.keep && /ask-model|investigate/.test(s.tool || "")) out.push([`.${s.keep}.summary`, `what “${s.name}” found`])
  return out
}

// ---- conditions -----------------------------------------------------------------------------------------------------
export const OPERATORS = [
  { op: "after ==", side: "after", label: "The new value is" }, { op: "after !=", side: "after", label: "The new value is not" },
  { op: "after >", side: "after", label: "The new value is more than", number: true }, { op: "after <", side: "after", label: "The new value is less than", number: true },
  { op: "before ==", side: "before", label: "The old value was" }, { op: "before !=", side: "before", label: "The old value was not" },
]

// conditionOf reads one comparison of the old or the new value, and gives null for anything else.
export function conditionOf(src) {
  const m = /^\.(before|after)\.value(?:\.name|\.amount)? (==|!=|>|<) ("(?:[^"\\]|\\.)*"|-?\d+(?:\.\d+)?|true|false)$/.exec((src || "").trim())
  return m ? { op: `${m[1]} ${m[2]}`, value: String(JSON.parse(m[3])) } : null
}

export function writeCondition(op, value, property) {
  const [side, cmp] = op.split(" "), kind = property?.value
  const plain = kind === "number" || kind === "money" || cmp === ">" || cmp === "<" ? String(+value || 0) : kind === "bool" ? String(value === "true" || value === "yes") : JSON.stringify(value)
  return `.${side}.value${part(property)} ${cmp} ${plain}`
}
