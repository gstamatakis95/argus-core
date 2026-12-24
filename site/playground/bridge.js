// Stands in for the network inside the workbench of the live demo: what the workbench would fetch from a server goes
// to the argus that the page around it runs.
{
  const ask = window.parent.argusRequest
  const real = window.fetch
  window.fetch = async (input, init) => {
    const request = new Request(input, init)
    const url = new URL(request.url)
    if (url.origin !== location.origin) return real(input, init)
    const headers = [...request.headers]
    const namespace = /(?:^|; )argus_ns=([^;]*)/.exec(document.cookie)
    if (namespace && !request.headers.has("x-argus-namespace")) headers.push(["x-argus-namespace", decodeURIComponent(namespace[1])])
    const answer = await ask({ method: request.method, url: url.pathname + url.search, headers, body: await request.arrayBuffer() })
    const empty = [204, 304].includes(answer.status)
    return new Response(empty ? null : answer.body, { status: answer.status, headers: answer.headers })
  }

  // The little of XMLHttpRequest that the upload of a file uses.
  window.XMLHttpRequest = class {
    upload = {}
    headers = {}
    open(method, url) { Object.assign(this, { method, url }) }
    setRequestHeader(name, value) { this.headers[name] = value }
    async send(body) {
      try {
        const res = await window.fetch(this.url, { method: this.method, headers: this.headers, body })
        this.responseText = await res.text()
        this.status = res.status
      } catch (e) {
        this.onerror?.(e)
        return
      }
      this.onload?.()
    }
  }
}
