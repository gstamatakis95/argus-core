// Connect an agent: choose the program and what the agent may do, get its token once, paste one thing, and see that it
// has arrived. The token is made by argus.access.v1.AccessService, so an agent added here is under People too.
import { html, useState, useEffect, act, useData, href, toast, Loading } from "./ui.js"
import { PageHead } from "./parts.js"
import { useTeam } from "./team.js"
import { amount, currentNamespace } from "./namespace.js"
import { call, load, roleOf, givable, Days, RoleSelect } from "./people.js"

// The live demo of the website runs in the tab, where no agent can reach it. Its page answers the requests.
const inTab = (() => {
  try {
    return parent !== window && !!parent.argusRequest
  } catch {
    return false
  }
})()
const address = inTab ? "http://127.0.0.1:8080" : location.origin
const json = x => JSON.stringify(x, null, 2)

// The programs, each with where its lines go and the lines themselves.
const PROGRAMS = {
  claude: { label: "Claude Code", where: "Run this in a terminal. It installs the plugin, which brings the tools and a skill that teaches Claude to use them.",
    lines: (token, space) => `claude plugin install argus-knowledge-base --marketplace gstamatakis95/argus-knowledge-base \\
  --config url=${address} \\
  --config namespace=${space}${token && ` \\
  --config token=${token}`}` },
  cursor: { label: "Cursor", where: html`Put this in <code>~/.cursor/mcp.json</code>. If the file has other servers, add only the <code>argus</code> part.`,
    lines: (token, space) => json({ mcpServers: { argus: { url: `${address}/mcp`, headers: { ...(token && { Authorization: `Bearer ${token}` }), "X-Argus-Namespace": space } } } }) },
  codex: { label: "Codex", where: html`Add this at the end of <code>~/.codex/config.toml</code>.`,
    lines: (token, space) => `[mcp_servers.argus]
url = "${address}/mcp"
http_headers = { ${token && `"Authorization" = "Bearer ${token}", `}"X-Argus-Namespace" = "${space}" }` },
  other: { label: "Another program", where: "Any program that speaks MCP over HTTP can connect. Give it this address and these headers.",
    lines: (token, space) => `${address}/mcp
${token && `Authorization: Bearer ${token}
`}X-Argus-Namespace: ${space}` },
  local: { label: "Without a server", where: html`For Claude Code on the machine that has the database. It starts Argus by itself, and needs the program <code>argus</code> and your <code>ARGUS_DATABASE_URL</code>.`,
    lines: (token, space) => `claude mcp add argus -e ARGUS_DATABASE_URL="$ARGUS_DATABASE_URL" -- argus mcp --namespace ${space}` },
}

// What an agent may do, by the job it has.
const MAY = [
  ["editor", "Build the graph", "It reads documents, adds facts with quotes and shapes the ontology. Its work counts at once, and what a person confirmed stays."],
  ["contributor", "Answer and suggest", "It answers questions, suggests facts and reports mistakes. Nothing changes until a person accepts."],
  ["viewer", "Only answer", "It answers questions and changes nothing."],
  ["", "Another role", "One of your own, or one that manages more."],
]

const copy = text => navigator.clipboard ? navigator.clipboard.writeText(text).then(() => toast("Copied"), () => toast("Select the text and copy it", true)) : toast("Select the text and copy it", true)

function Step({ n, title, children }) {
  return html`<section class="step"><span class="n" aria-hidden="true">${n}</span><div><h2>${title}</h2>${children}</div></section>`
}

// Says so when an agent would start in a namespace with nothing in it, such as the one beside a sample.
function Nothing({ space, children }) {
  const has = useData(() => amount(space), [space])
  return html`<div role="status">${has.data && !has.old && !has.data.documents && !has.data.facts && html`<p class="note" data-testid="nothing-there">There is nothing in ${space} yet. That is fine for an agent that builds a new graph. ${children}</p>`}</div>`
}

// Asks for a name, a role and a place, and makes the agent.
function Make({ d, onMade }) {
  const spaces = d.spaces.length ? d.spaces : [currentNamespace()], can = id => !id || givable(d, true).some(r => r.id === id)
  const [name, setName] = useState(""), [may, setMay] = useState(["editor", "contributor"].find(can) || "viewer"), [other, setOther] = useState("reviewer")
  const [space, setSpace] = useState(spaces.includes(currentNamespace()) ? currentNamespace() : spaces[0]), [days, setDays] = useState("0")
  const save = async e => {
    e.preventDefault()
    const role = may || other, who = name.trim()
    const r = await act(() => call("AddMember", { tenant: d.tenant, kind: "agent", name: who, token_expires_in_days: Number(days),
      ...(space ? { role: "member", grants: [{ namespace: space, role }] } : { role }) }), `Added ${who}`)
    if (r) onMade({ id: r.member.user.id, name: who, role: roleOf(d, role), space, token: r.token })
  }
  return html`<form onSubmit=${save}><fieldset class="picks"><legend class="help">What it may do</legend>${MAY.filter(([id]) => can(id)).map(([id, label, text]) => html`<label class=${may === id ? "on" : ""}>
      <input type="radio" name="may" checked=${may === id} onChange=${() => setMay(id)}/><span><b>${label}</b><span class="help">${text}</span></span></label>`)}</fieldset>
    <div class="editor"><div class="cols">
      ${!may && html`<label>Role<${RoleSelect} d=${d} value=${other} onChange=${setOther} label="Role" agent=${true}/></label>`}
      <label>Its name<input class="field" required maxlength="80" placeholder="Support bot" value=${name} onInput=${e => setName(e.target.value)}/></label>
      <label>Where<select class="field" value=${space} onChange=${e => setSpace(e.target.value)}>${spaces.map(n => html`<option value=${n}>Only in ${n}</option>`)}<option value="">In every namespace</option></select></label>
      <label>Its token works<${Days} value=${days} onChange=${setDays}/></label></div>
      <p class="help">What it does is recorded under its name, with yours as whom it works for.</p>
      <${Nothing} space=${space || currentNamespace()}>${space ? spaces.length > 1 && "To ask about what you have, choose another one under Where." : "It may work in all of them, and starts in this one."}<//></div>
    <div class="row mt3"><button class="btn primary" disabled=${!name.trim()}>Add the agent</button></div></form>`
}

// Says when the agent has used its token. It asks every few seconds while the page is looked at, for ten minutes.
function Arrived({ tenant, agent }) {
  const [seen, setSeen] = useState(false)
  useEffect(() => {
    let left = 200
    const timer = setInterval(async () => {
      if (document.hidden) return
      if (--left < 0) return clearInterval(timer)
      const r = await call("ListTokens", { tenant, user_id: agent.id }).catch(() => ({}))
      if ((r.tokens || []).some(t => t.last_used_at)) {
        clearInterval(timer)
        setSeen(true)
      }
    }, 3000)
    return () => clearInterval(timer)
  }, [agent.id])
  return html`<div role="status" data-testid="arrived">${seen ? html`<p><b class="yes">${agent.name} is connected.</b> Ask it something, such as “What do you know about our customers?”</p>`
    : html`<p class="dim">Waiting for ${agent.name} to call for the first time. Start your program again after you paste.</p>`}
    <p class="help">Its role and its tokens are under <a class="link" href=${href("people")}>People</a>. What it changed is in <a class="link" href="/docs/agents.html#try-a-change-and-undo-it" target="_blank" rel="noopener">a list you can undo from</a>.</p></div>`
}

export function ConnectView() {
  const t = useTeam(), tenant = t.me && t.me.tenant
  const state = useData(() => tenant ? load(tenant) : new Promise(() => {}), [tenant, t.me && t.me.name])
  const [kind, setKind] = useState("claude"), [agent, setAgent] = useState(null)
  const program = PROGRAMS[kind], local = kind === "local"
  return html`<div><${PageHead} title="Connect an agent" lede="Your agent gets a name, a role and a token of its own, and you paste one thing into the program it runs in."/>
    ${inTab && html`<div class="panel mb4"><div class="body">This demo runs in your browser, where no agent can reach it. The lines below are for an Argus on your own machine.</div></div>`}
    <${Loading} state=${state}>${d => {
      const manage = d.mine.has("members.manage"), space = (agent && agent.space) || currentNamespace(), ready = local || agent || !manage
      const lines = program.lines(local ? "" : agent ? agent.token : manage ? "" : "YOUR_TOKEN", space)
      return html`<div class="panel walk">
        <${Step} n="1" title="Where does it run?"><div class="seg" role="group" aria-label="Program">${Object.entries(PROGRAMS).map(([id, p]) => html`<button type="button" aria-pressed=${kind === id} onClick=${() => setKind(id)}>${p.label}</button>`)}</div><//>
        <${Step} n="2" title=${agent && !local ? `${agent.name} is added` : "Who is it?"}>${local ? html`<p>It needs no token. Whoever can open the database can read all of it, so an agent that starts Argus itself may do everything.</p>`
          : agent ? html`<p>${agent.role} ${agent.space ? `in ${agent.space}` : "in every namespace"}. <button class="link" onClick=${() => setAgent(null)}>Add another agent</button></p>`
          : manage ? html`<${Make} d=${d} onMade=${setAgent}/>` : html`<p>Ask somebody who manages people for the token of an agent. You cannot make one with your role.</p>`}<//>
        <${Step} n="3" title="Paste this">${ready ? html`${(local || !manage) && html`<${Nothing} space=${currentNamespace()}>To ask about what you have, open another namespace first.<//>`}<p>${program.where}</p><pre class="paste" data-testid="paste">${lines}</pre>
            <div class="row"><button class="btn primary" onClick=${() => copy(lines)}>Copy</button>${agent && !local && html`<span class="help">The token in it is shown this one time. Argus keeps only a hash of it.</span>`}</div>`
          : html`<p class="faint">Your lines appear here once the agent is added.</p>`}<//>
        ${agent && !local && html`<${Step} n="4" title="Is it there?"><${Arrived} tenant=${d.tenant} agent=${agent} key=${agent.id}/><//>`}</div>
        ${d.me.open && !local && html`<p class="help mt2 lede">Nobody signs in to this Argus, and an agent that comes without a token may do everything. With its token it keeps to its role. Take <code>sign_in.open</code> out of <code>argus.yaml</code> to let nobody in without one.</p>`}`
    }}<//></div>`
}
