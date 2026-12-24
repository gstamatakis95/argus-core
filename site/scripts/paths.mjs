// Where things are, for every script of the site and for its configuration.
import fs from "node:fs"
import path from "node:path"
import { fileURLToPath } from "node:url"

export const SITE = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..")
export const CORE = path.resolve(process.env.ARGUS_CORE || path.join(SITE, ".."))
// The checkout of argus-platform whose guides the site shows too. Without it the site is about core alone.
export const PLATFORM = process.env.ARGUS_PLATFORM ? path.resolve(process.env.ARGUS_PLATFORM) : ""
// The folder of the address the site is served from, "/" or "/something/".
export const BASE = `/${(process.env.SITE_BASE || "").replace(/^\/+|\/+$/g, "")}/`.replace("//", "/")
export const MADE = path.join(SITE, ".argus")

export const readJSON = file => JSON.parse(fs.readFileSync(file, "utf8"))

export function write(file, data) {
  fs.mkdirSync(path.dirname(file), { recursive: true })
  fs.writeFileSync(file, data)
}
