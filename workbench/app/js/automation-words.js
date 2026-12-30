// The words of automations: how kinds of change, conditions, states and changes read, and the values that a step can use.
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

export function startsWhen(f) {
  const kinds = f.kinds || [], thing = f.class ? `a ${words(f.class)}` : "anything", out = []
  const verbs = kinds.filter(k => k.startsWith("argus.fact.")).map(k => VERB[k.slice(11)])
  if (verbs.length) out.push(`${f.property ? `“${words(f.property)}” of ${thing}` : f.class ? `a fact about ${thing}` : "any fact"} ${verbs.join(" or ")}`)
  if (kinds.includes("argus.entity.added")) out.push(`${f.class ? thing : "a thing"} is new`)
  return `When ${out.join(", or ")}${f.conditions?.length ? `, and ${f.conditions.map(conditionText).join(", and ")}` : ""}.`
}

// plainly puts the kinds of change in a reason into words.
export const plainly = why => why.replace(/argus\.\w+\.\w+/g, t => {
  const k = KINDS.find(x => x[0] === t)
  return k ? `“${k[1]}”` : t
})
export const upper = s => s && s[0].toUpperCase() + s.slice(1)

// changeText says what happened, from the event a rule gets.
const valueText = v => v == null ? "" : typeof v === "object" ? v.name || (v.amount != null ? `${v.amount.toLocaleString()} ${v.currency || ""}`.trim() : JSON.stringify(v)) : typeof v === "string" && /^\d{4}-\d\d-\d\dT00:00:00Z$/.test(v) ? v.slice(0, 10) : factValue({ value: v })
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

// ---- values and conditions ------------------------------------------------------------------------------------------
export const OPERATORS = [["is", "is"], ["is_not", "is not"], ["over", "is more than"], ["under", "is less than"], ["empty", "is missing"], ["not_empty", "is there"]]
const NAMED = { "subject.name": "the thing", "subject.classes": "the class of the thing", "before.value": "the old value", "after.value": "the new value", "after.from": "the day it begins" }
const pathText = path => NAMED[path] || words(path.replace(/\./g, ", "))
const comparisonText = is => (OPERATORS.find(o => o[0] === is) || [is, is])[1]
export const conditionText = c => `${pathText(c.path)} ${comparisonText(c.is)}${c.value == null || /empty/.test(c.is) ? "" : ` ${c.value}`}`

// valuesFor lists the values that a step can use: those of the change, and the answers earlier steps kept. Each is its
// path, its name, and the property that says what it can be.
export function valuesFor(f, i, catalog) {
  const has = side => f.kinds.some(k => k.startsWith("argus.fact.") && !(side === "before" ? ["added"] : ["ended", "withdrawn"]).includes(k.slice(11)))
  const property = catalog.properties.find(p => p.id === f.property), out = []
  if (has("after")) out.push(["after.value", "new value", property])
  if (has("before")) out.push(["before.value", "old value", property])
  out.push(["subject.name", "name of the thing"])
  if (has("after")) out.push(["after.from", "since when", { value: "time" }])
  for (const s of f.steps.slice(0, i)) {
    if (!s.keep) continue
    if (/^(ask-model|investigate)$/.test(s.tool)) out.push([`${s.keep}.summary`, `what “${s.name}” found`], [`${s.keep}.unsure`, `whether “${s.name}” is unsure`, { value: "bool" }])
    else if (s.tool === "graph-facts") for (const p of catalog.properties.filter(x => !f.class || !x.domain || x.domain === f.class)) out.push([`${s.keep}.${p.id}`, `“${words(p.id)}” now`, p])
    else out.push([s.keep, `answer of “${s.name}”`])
  }
  return out
}

// stepText says in words what a step does.
export function stepText(s, action) {
  const only = s.conditions?.length ? `If ${s.conditions.map(conditionText).join(" and ")}: ` : ""
  const n = /^PT?(\d+)([SMHD])$/.exec(s.wait || ""), length = n ? `${n[1]} ${{ S: "seconds", M: "minutes", H: "hours", D: "days" }[n[2]]}` : s.wait
  if (!s.tool) return upper(`${only}wait ${s.before ? `until ${length} before ${pathText(s.before)}` : length}`)
  const said = Object.entries(s.with || {}).map(([k, v]) => `${words(k)} “${typeof v === "string" ? v : JSON.stringify(v)}”`).join(", ")
  return upper(`${only}${action.toLowerCase()}${said ? `, ${said}` : ""}`)
}
