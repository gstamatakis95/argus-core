// Follows every link of the built site. It fails on an address that is not there, on an anchor that no heading has, and
// on an em dash or a semicolon in the words of the site's own pages (tools/prose does the same for the guides).
import fs from "node:fs"
import path from "node:path"
import { BASE, SITE } from "./paths.mjs"

const DIST = path.join(SITE, "dist")
const pages = fs.readdirSync(DIST, { recursive: true }).filter(f => f.endsWith(".html") && !f.startsWith(`live${path.sep}app`))
const text = new Map(pages.map(f => [f, fs.readFileSync(path.join(DIST, f), "utf8")]))
const bad = []

// The file an address of the site leads to.
const target = address => {
  const file = address.slice(BASE.length)
  return file === "" || file.endsWith("/") ? path.join(file, "index.html") : file
}

for (const [file, html] of text) {
  for (const [, raw] of html.replace(/<script[\s\S]*?<\/script>/g, "").matchAll(/(?:href|src)="([^"]+)"/g)) {
    if (/^[a-z]+:/.test(raw)) continue
    const [address, anchor] = raw.replace(/\?[^#]*/, "").split("#")
    if (address && !address.startsWith(BASE)) {
      bad.push(`${file}: ${raw} is outside ${BASE}`)
      continue
    }
    const to = address ? target(address) : file
    if (!fs.existsSync(path.join(DIST, to))) bad.push(`${file}: ${raw} is not there`)
    else if (anchor && text.has(to) && !text.get(to).includes(`id="${decodeURIComponent(anchor)}"`)) bad.push(`${file}: ${raw} has no such heading`)
  }
  if (file.startsWith("docs")) continue
  const words = html.replace(/<(script|style|pre)[\s\S]*?<\/\1>/g, "").replace(/<[^>]+>/g, " ").replace(/&#?\w+;/g, "")
  for (const [near] of words.matchAll(/.{0,40}[;—].{0,20}/g)) bad.push(`${file}: reword "${near.trim()}"`)
}
const origin = /\((https?:\/\/[^)]*?)llms-full\.txt\)/.exec(fs.readFileSync(path.join(DIST, "llms.txt"), "utf8"))[1]
for (const file of fs.readdirSync(DIST, { recursive: true }).filter(f => /^llms.*\.txt$/.test(f) || /^docs.*\.md$/.test(f)))
  for (const [, to] of fs.readFileSync(path.join(DIST, file), "utf8").matchAll(/\]\((http[^)\s]+)\)/g))
    if (to.startsWith(origin) && !fs.existsSync(path.join(DIST, to.slice(origin.length).split("#")[0]))) bad.push(`${file}: ${to} is not there`)
if (bad.length) {
  console.error([...new Set(bad)].join("\n"))
  process.exit(1)
}
console.log(`${pages.length} pages, every link leads somewhere`)
