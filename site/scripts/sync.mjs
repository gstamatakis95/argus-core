// Turns the guides in docs/ of argus-knowledge-base, and of argus-platform when ARGUS_PLATFORM names a checkout, into
// pages of the site. The files in docs/pages stay the one source: this only finds the title and the summary, points
// links at the pages of the site or at GitHub, makes the pictures small and draws every diagram for light and for dark.
//
// docs/site.json of each repository says which guides there are and in what order. A guide that is not in it, or an
// entry without a file, stops the build.
import { execFileSync } from "node:child_process"
import fs from "node:fs"
import path from "node:path"
import sharp from "sharp"
import { BASE, CORE, MADE, PLATFORM, SITE, readJSON, write } from "./paths.mjs"

const GITHUB = "https://github.com/gstamatakis95"
const PAGES = "docs/pages"
const PICTURES = path.join(SITE, "public/guides")
const repos = [
  { name: "argus-knowledge-base", root: CORE, prefix: "docs/" },
  ...(PLATFORM ? [{ name: "argus-platform", root: PLATFORM, prefix: "docs/platform/" }] : []),
]
const jobs = []

// Every page there will be, by repository and file, so that links between the two repositories find each other.
function plan(repo) {
  const { groups } = readJSON(path.join(repo.root, "docs/site.json"))
  const listed = groups.flatMap(g => g.pages.map(p => p.file))
  const there = fs.readdirSync(path.join(repo.root, PAGES)).filter(f => f !== "index.html")
  const missing = there.filter(f => !listed.includes(f))
  const gone = listed.filter(f => !there.includes(f))
  if (missing.length || gone.length)
    throw new Error(`${repo.name}/docs/site.json: add ${missing.join(", ") || "nothing"}, remove ${gone.join(", ") || "nothing"}`)
  repo.groups = groups
  repo.pages = new Map(listed.map(f => [`${PAGES}/${f}`, `${repo.prefix}${f.replace(/\.html$/, "")}/`]))
  repo.pages.set(`${PAGES}/index.html`, "docs/")
}

// The address of a file of a repository: its page on the site, or the file on GitHub.
function address(repo, file, hash) {
  const page = repo.pages.get(file)
  if (page) return `${BASE}${page}${hash}`
  const full = path.join(repo.root, file)
  if (!fs.existsSync(full)) throw new Error(`${repo.name}: a guide links to ${file}, which does not exist`)
  return `${GITHUB}/${repo.name}/${fs.statSync(full).isDirectory() ? "tree" : "blob"}/main/${file}${hash}`
}

// Where a link in a guide leads from the site.
function link(repo, from, target) {
  const [to, anchor] = target.split("#")
  const hash = anchor ? `#${anchor}` : ""
  const other = repos.find(r => to.startsWith(`${GITHUB}/${r.name}/blob/main/`))
  if (other) return address(other, to.slice(`${GITHUB}/${other.name}/blob/main/`.length), hash)
  if (!to || /^[a-z]+:/.test(to)) return target
  return address(repo, path.posix.normalize(path.posix.join(path.posix.dirname(from), to)), hash)
}

// A screenshot, as WebP at most 1600 wide.
async function screenshot(repo, file, alt) {
  const out = `${repo.name}/${file.replace(/^docs\//, "").replace(/\.\w+$/, ".webp")}`
  const image = sharp(path.join(repo.root, file)).resize({ width: 1600, withoutEnlargement: true })
  const { data, info } = await image.webp({ quality: 82 }).toBuffer({ resolveWithObject: true })
  write(path.join(PICTURES, out), data)
  return `<figure class="shot" data-zoom><img src="${BASE}guides/${out}" width="${info.width}" height="${info.height}" alt="${escape(alt)}" loading="lazy" decoding="async"></figure>`
}

const escape = s => s.replace(/&(?!\w+;)/g, "&amp;").replace(/"/g, "&quot;").replace(/</g, "&lt;")
const DARK = /@media \(prefers-color-scheme:dark\)\{(:root\{[^}]*\})\}/

// A diagram in its four shapes. The page shows the one that fits its width and its light or dark mode.
function diagram(repo, file, alt) {
  const images = []
  for (const [shape, source] of [["wide", file], ["phone", file.replace(/\.svg$/, "-phone.svg")]]) {
    const svg = fs.readFileSync(path.join(repo.root, source), "utf8")
    const [, width, height] = /viewBox="0 0 (\S+) (\S+)"/.exec(svg)
    if (!DARK.test(svg)) throw new Error(`${source} has no dark colours`)
    for (const mode of ["light", "dark"]) {
      const out = `${repo.name}/${path.basename(source, ".svg")}-${mode}.svg`
      write(path.join(PICTURES, out), svg.replace(DARK, mode === "dark" ? "$1" : ""))
      images.push(`<img class="${shape} ${mode}" src="${BASE}guides/${out}" width="${width}" height="${height}" alt="${escape(alt)}" loading="lazy" decoding="async">`)
    }
  }
  return `<figure class="diagram" data-zoom>${images.join("")}</figure>`
}

// Replaces what a pattern matches with what an async function makes of it.
async function replace(text, pattern, make) {
  const parts = await Promise.all([...text.matchAll(pattern)].map(m => make(...m)))
  return text.replace(pattern, () => parts.shift())
}

// The words of some HTML, with its entities as characters. The & comes last.
const plain = s => s.replace(/<[^>]+>/g, "").replaceAll("&lt;", "<").replaceAll("&gt;", ">").replaceAll("&quot;", '"').replaceAll("&amp;", "&")

// The body of a guide with its pictures and links as the site needs them. Code blocks become Markdown, for the colours
// and the copy button that Starlight gives them, and so do headings, for the list of them beside the page.
async function body(repo, file, text) {
  const here = p => path.posix.normalize(path.posix.join(path.posix.dirname(file), p))
  const blocks = text.split(/^(<pre>[\s\S]*?<\/pre>)$/m)
  for (let i = 0; i < blocks.length; i++) {
    const code = /^<pre><code(?: class="language-(\w+)")?>([\s\S]*?)\n?<\/code><\/pre>$/.exec(blocks[i])
    if (code) {
      blocks[i] = `\n\`\`\`${code[1] || ""}\n${plain(code[2])}\n\`\`\`\n`
      continue
    }
    let b = blocks[i].replace(/<picture>[\s\S]*?<img src="([^"]+)" alt="([^"]*)"><\/picture>/g, (_, src, alt) => diagram(repo, here(src), alt))
    b = await replace(b, /<img src="([^"]+)" alt="([^"]*)">/g, (_, src, alt) => screenshot(repo, here(src), alt))
    b = b.replace(/<(argus-(?!guides)[a-z]+)><\/\1>/g, '<div class="play">$&</div>')
    b = b.replace(/ href="([^"]+)"/g, (_, to) => ` href="${link(repo, file, to)}"`)
    blocks[i] = b.replace(/^<h([23]) id="[^"]*">(.*)<\/h\1>$/gm, (_, level, words) => `\n${"#".repeat(level)} ${words}\n`)
  }
  return blocks.join("")
}

// The title and the first sentence of a guide.
function head(text) {
  const [, title, rest] = /^<h1>(.+)<\/h1>\n([\s\S]*)$/.exec(text)
  const first = plain(/<p>(.*?)<\/p>/s.exec(rest)[1])
  return { title: plain(title), rest, summary: (/^.{40,}?[.?!](?= |$)/.exec(first) || [first])[0] }
}

// Writes one guide as a page.
async function page(repo, entry) {
  const file = `${PAGES}/${entry.file}`
  const { title, rest, summary } = head(fs.readFileSync(path.join(repo.root, file), "utf8"))
  entry.title = title
  entry.summary = summary
  entry.slug = repo.pages.get(file).slice(0, -1)
  const front = { title, description: summary, editUrl: `${GITHUB}/${repo.name}/edit/main/${file}`, live: entry.live }
  write(path.join(MADE, "pages", `${entry.slug}.md`), `---\n${JSON.stringify(front)}\n---\n\n${await body(repo, file, rest)}`)
}

// The page that lists every guide, by what a reader wants to do.
async function index() {
  const parts = []
  for (const repo of repos)
    for (const g of repo.groups)
      parts.push(`## ${g.label}\n\n<dl class="guides">\n${g.pages.map(p =>
        `<dt><a href="${BASE}${p.slug}/">${p.label || p.title}</a></dt><dd>${escape(p.summary)}</dd>`).join("\n")}\n</dl>`)
  const file = `${PAGES}/index.html`
  const { title, rest, summary } = head(fs.readFileSync(path.join(CORE, file), "utf8"))
  const front = { title, description: summary, editUrl: `${GITHUB}/argus-knowledge-base/edit/main/${file}` }
  const text = (await body(repos[0], file, rest)).replace("<argus-guides></argus-guides>", () => `\n${parts.join("\n\n")}\n`)
  write(path.join(MADE, "pages/docs/index.md"), `---\n${JSON.stringify(front)}\n---\n\n${text}`)
}

fs.rmSync(path.join(MADE, "pages"), { recursive: true, force: true })
fs.rmSync(PICTURES, { recursive: true, force: true })
repos.forEach(plan)
for (const repo of repos) for (const g of repo.groups) for (const p of g.pages) jobs.push(page(repo, p))
// The same guides for agents: llms.txt, llms-full.txt and each guide as Markdown.
const origin = new URL(BASE, process.env.SITE_URL || "http://localhost:4321").href
fs.rmSync(path.join(SITE, "public/docs"), { recursive: true, force: true })
execFileSync("go", ["run", "./tools/llmstxt", "-out", path.join(SITE, "public"), "-origin", origin, ...(PLATFORM ? ["-platform", PLATFORM] : [])], { cwd: CORE, stdio: "inherit" })
await Promise.all(jobs)
await index()
const sidebar = repos.flatMap(r => r.groups.map(g => ({ label: g.label, items: g.pages.map(p => ({ label: p.label || p.title, slug: p.slug })) })))
write(path.join(MADE, "sidebar.json"), JSON.stringify(sidebar, null, 1))
console.log(`${jobs.length} guides from ${repos.map(r => r.name).join(" and ")}`)
