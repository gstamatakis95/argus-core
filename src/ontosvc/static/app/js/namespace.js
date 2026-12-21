// Namespace picker: one tenant can keep several knowledge graphs apart (each with its own ontology, sources, review
// and history). The choice is a cookie, so every request of this browser, downloads and exports included, goes to the
// chosen namespace. On the hosted service the tenant comes from sign-in; here it is always the default one.
import { html, useState, useEffect, api } from "./ui.js";

const COOKIE = "ontosvc_ns";
export const currentNamespace = () => decodeURIComponent((document.cookie.match(/(?:^|; )ontosvc_ns=([^;]*)/) || [])[1] || "default");

function choose(name) {
  document.cookie = `${COOKIE}=${encodeURIComponent(name)}; path=/; SameSite=Lax; max-age=31536000`;
  sessionStorage.removeItem("ontosvc.time");  // a moment of another graph's history means nothing here
  location.hash = "#/overview";
  location.reload();
}

export function NamespacePicker() {
  const [data, setData] = useState(null);
  const [adding, setAdding] = useState(false);
  const [name, setName] = useState("");
  const [err, setErr] = useState("");
  useEffect(() => { api("/ui/namespaces").then(setData).catch(() => setData(null)); }, []);
  if (!data) return null;
  const add = async e => {
    e.preventDefault();
    const n = name.trim().toLowerCase().replace(/\s+/g, "-");
    try { await api("/ui/namespaces", { method: "POST", body: { name: n, title: name.trim() } }); choose(n); }
    catch (x) { setErr(x.message || "That name is not allowed"); }
  };
  return html`<div class="ns-picker" data-testid="namespace-picker">
    <label for="ns-select">Namespace</label>
    ${adding
      ? html`<form onSubmit=${add} class="ns-new">
          <input id="ns-select" data-testid="namespace-new" value=${name} placeholder="e.g. claims" autofocus
            onInput=${e => { setName(e.target.value); setErr(""); }}/>
          <button class="plain" type="submit">Create</button><button class="plain" type="button" onClick=${() => setAdding(false)}>Cancel</button>
          ${err && html`<span class="ns-err" role="alert">${err}</span>`}
        </form>`
      : html`<select id="ns-select" data-testid="namespace-select" value=${data.current}
          onChange=${e => e.target.value === "+" ? setAdding(true) : choose(e.target.value)}>
          ${data.namespaces.map(n => html`<option value=${n.name}>${n.title}</option>`)}
          <option value="+">New namespace…</option>
        </select>`}
  </div>`;
}
