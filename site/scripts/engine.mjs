// Builds argus for the browser and starts it inside Node, to record from it what the pages show.
import fs from "node:fs"
import path from "node:path"
import { createRequire } from "node:module"
import { execFileSync } from "node:child_process"
import { CORE, MADE } from "./paths.mjs"

export const WASM = path.join(MADE, "argus.wasm")
const go = (args, env = {}) => execFileSync("go", args, { cwd: CORE, env: { ...process.env, ...env }, stdio: ["ignore", "pipe", "inherit"] })
export const support = () => path.join(go(["env", "GOROOT"]).toString().trim(), "lib/wasm/wasm_exec.js")

export function build() {
  fs.mkdirSync(MADE, { recursive: true })
  go(["build", "-trimpath", "-ldflags=-s -w", "-o", WASM, "./site/playground"], { GOOS: "js", GOARCH: "wasm" })
}

// Starts it and returns a function that makes a call, such as "/argus.ask.v1.AskService/Ask", and reads its answer.
export async function start() {
  createRequire(import.meta.url)(support())
  const runtime = new globalThis.Go()
  const { instance } = await WebAssembly.instantiate(fs.readFileSync(WASM), runtime.importObject)
  await new Promise((ready, failed) => {
    globalThis.argus = { ready, failed: m => failed(new Error(m)) }
    runtime.run(instance)
  })
  return (url, body = {}, namespace) => new Promise((resolve, reject) => {
    const headers = [["content-type", "application/json"], ...(namespace ? [["x-argus-namespace", namespace]] : [])]
    globalThis.argus.request({ method: "POST", url, headers, body: new TextEncoder().encode(JSON.stringify(body)) }, (status, _, bytes) => {
      const text = new TextDecoder().decode(bytes)
      if (status >= 300) reject(new Error(`${url}: ${status} ${text}`))
      else resolve(JSON.parse(text))
    })
  })
}

// Loads the sample and returns the namespace it is in.
export async function sample(request) {
  const spaces = "/argus.namespaces.v1.NamespacesService"
  await request(`${spaces}/LoadSample`, { id: "artemis" })
  for (let i = 0; i < 600; i++) {
    const s = (await request(`${spaces}/ListSamples`)).samples[0]
    if (s.state === "ready") return s.namespace
    if (s.error) throw new Error(s.error)
    await new Promise(done => setTimeout(done, 200))
  }
  throw new Error("the sample did not load")
}
