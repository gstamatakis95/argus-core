// Runs argus away from the page, so that the page stays quick while argus reads. Messages in: {start: address} once,
// then {id, method, url, headers, body}. Messages out: {got, of} while loading, {ready}, {failed}, and {id, status,
// headers, body} for each request.
importScripts("wasm_exec.js")

// Loads the program. It is stored packed, because hosts limit the size of a file. A server that unpacks it on the way
// is fine too: the first two bytes tell.
async function load(address) {
  const res = await fetch(address)
  if (!res.ok) throw new Error(`The program did not load (${res.status})`)
  const parts = []
  let got = 0
  for (const reader = res.body.getReader(); ;) {
    const { done, value } = await reader.read()
    if (done) break
    parts.push(value)
    postMessage({ got: got += value.length })
  }
  const packed = parts[0][0] === 0x1f && parts[0][1] === 0x8b
  const bytes = new Blob(parts).stream()
  const body = packed ? bytes.pipeThrough(new DecompressionStream("gzip")) : bytes
  return new Response(body, { headers: { "content-type": "application/wasm" } })
}

async function start(address) {
  const go = new Go()
  const { instance } = await WebAssembly.instantiateStreaming(load(address), go.importObject)
  self.argus = { ready: () => postMessage({ ready: true }), failed: failed => postMessage({ failed }) }
  go.run(instance)
}

onmessage = ({ data }) => {
  if (data.start) {
    start(data.start).catch(e => postMessage({ failed: e.message }))
    return
  }
  self.argus.request({ ...data, body: new Uint8Array(data.body) }, (status, headers, body) =>
    postMessage({ id: data.id, status, headers, body }, [body.buffer]))
}
