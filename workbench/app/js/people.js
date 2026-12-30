// People: who is in the workspace, in which teams, with which roles on what, what they look after, who was invited, and
// who changed any of it. Every button here is one call of argus.access.v1.AccessService, which an agent makes the same way.
import { html, useState, useRef, api, act, toast, useData, useRoute, href, go, when, plural, Menu, Modal, Loading, af, Empty } from "./ui.js"
import { PageHead, askFirst, askText } from "./parts.js"
import { useTeam, Avatar } from "./team.js"
import { enter, askPassword } from "./signin.js"
import { currentNamespace } from "./namespace.js"
import { LimitsDialog } from "./limits.js"

export const call = (name, body = {}) => api(`/argus.access.v1.AccessService/${name}`, { method: "POST", body })
const TABS = [["people", "People"], ["teams", "Teams"], ["roles", "Roles"], ["invites", "Invites"], ["log", "Access log"], ["workspaces", "Workspaces"]]
const byName = (a, b) => a.name.localeCompare(b.name)

// Everything the tabs show about one workspace, with the rights of whoever looks.
export async function load(tenant) {
  const [me, work, members, teams, roles, grants, spaces] = await Promise.all([call("Me"), api("/ui/team/members").catch(() => []),
    ...["ListMembers", "ListTeams", "ListRoles", "ListGrants", "ListNamespaces"].map(n => call(n, { tenant }))])
  const here = (me.workspaces || []).find(w => w.id === tenant) || {}
  const busy = Object.fromEntries(work.map(w => [w.id, w]))
  const people = (members.members || []).map(m => ({ id: m.user.id, name: m.handle || m.user.name || m.user.email || "Owner", email: m.user.email,
    agent: m.user.kind === "agent", username: m.username, role: m.role, by: m.invited_by, work: busy[m.user.id] || { owns: [] } })).sort(byName)
  return { tenant, me, people, here, mine: new Set(here.my_actions || []), teams: (teams.teams || []).map(t => ({ ...t, member_ids: t.member_ids || [] })).sort(byName),
    roles: roles.roles || [], actions: roles.actions || [], grants: (grants.grants || []).filter(g => g.namespace), spaces: (spaces.namespaces || []).map(n => n.name) }
}

export const roleOf = (d, id) => (d.roles.find(r => r.id === id) || {}).name || id
// The roles somebody may give away: those with no right that they lack themselves.
export const givable = (d, agent) => d.roles.filter(r => (r.actions || []).every(a => d.mine.has(a)) && !(agent && r.id === "owner"))

export function RoleSelect({ d, value, onChange, label, agent, none }) {
  const list = givable(d, agent)
  return html`<select class="field" value=${value} aria-label=${label} onChange=${e => onChange(e.target.value)}>
    ${none && html`<option value="">${none}</option>`}
    ${value && !list.some(r => r.id === value) && html`<option value=${value}>${roleOf(d, value)}</option>`}
    ${list.map(r => html`<option value=${r.id}>${r.name}</option>`)}</select>`
}

function SpaceSelect({ d, value, onChange }) {
  return html`<select class="field" value=${value} aria-label="Namespace" onChange=${e => onChange(e.target.value)}>
    ${d.spaces.map(n => html`<option value=${n}>${n}</option>`)}</select>`
}

// The roles of a person, an agent or a team on single namespaces.
function Grants({ d, kind, id, name, edit }) {
  const list = d.grants.filter(g => g.subject.kind === kind && g.subject.id === id)
  const drop = g => act(() => call("Revoke", { tenant: d.tenant, id: g.id }), `${name} is no longer ${roleOf(d, g.role)} on ${g.namespace}`)
  return html`<span class="row g1">${list.map(g => html`<span class="chip" key=${g.id}>${g.namespace}: ${roleOf(d, g.role)}
    ${edit && html`<button aria-label=${`Take away ${roleOf(d, g.role)} on ${g.namespace} from ${name}`} onClick=${() => drop(g)}>×</button>`}</span>`)}
    ${!list.length && html`<span class="faint">none</span>`}</span>`
}

function GiveRole({ d, kind, who, onClose }) {
  const [role, setRole] = useState("viewer"), [space, setSpace] = useState(d.spaces.includes(currentNamespace()) ? currentNamespace() : d.spaces[0])
  const save = async e => {
    e.preventDefault()
    if (await act(() => call("Grant", { tenant: d.tenant, subject: { kind, id: who.id }, role, namespace: space }), `${who.name} is now ${roleOf(d, role)} on ${space}`)) onClose()
  }
  return html`<${Modal} title=${`A role for ${who.name} on one namespace`} onClose=${onClose}><form onSubmit=${save}>
    <div class="editor m0"><div class="cols"><label>Namespace<${SpaceSelect} d=${d} value=${space} onChange=${setSpace}/></label>
      <label>Role<${RoleSelect} d=${d} value=${role} onChange=${setRole} label="Role" agent=${who.agent}/></label></div>
      <p class="help">One role for each namespace: this replaces the one they had there. It comes on top of what they may do everywhere.</p></div>
    <div class="row mt3"><button class="btn primary">Give the role</button><button type="button" class="btn quiet" onClick=${onClose}>Cancel</button></div></form><//>`
}

function AddPerson({ d, onClose, onToken }) {
  const [name, setName] = useState(""), [email, setEmail] = useState(""), [role, setRole] = useState("member"), [here, setHere] = useState("viewer")
  const [space, setSpace] = useState(d.spaces.includes(currentNamespace()) ? currentNamespace() : d.spaces[0]), [days, setDays] = useState("0")
  const [username, setUsername] = useState(null), [password, setPassword] = useState("")
  const short = username === null ? name.trim().split(/\s+/)[0].normalize("NFD").toLowerCase().replace(/[^a-z0-9._-]/g, "") : username   // the first name, until somebody types another
  const save = async e => {
    e.preventDefault()
    const body = { tenant: d.tenant, name: name.trim(), role, ...(d.me.passwords ? { username: short, password } : { token_expires_in_days: Number(days) }) }
    if (email.trim()) body.email = email.trim()
    if (role === "member" && here) body.grants = [{ namespace: space, role: here }]
    const r = await act(() => call("AddMember", body), `Added ${name.trim()}`)
    if (r) {
      onClose()
      if (r.token) onToken({ name: name.trim(), secret: r.token })
    }
  }
  return html`<${Modal} title="Add a person" onClose=${onClose}><form onSubmit=${save}>
    <div class="editor m0"><label>Name<input class="field" ref=${af} required value=${name} onInput=${e => setName(e.target.value)}/></label>
      <label>E-mail (optional)<input class="field" type="email" value=${email} onInput=${e => setEmail(e.target.value)}/></label>
      <label>Role in the whole workspace<${RoleSelect} d=${d} value=${role} onChange=${setRole} label="Role in the whole workspace"/></label>
      <p class="help">${(d.roles.find(r => r.id === role) || {}).description}.</p>
      ${role === "member" && html`<div class="cols"><label>Role on one namespace<${RoleSelect} d=${d} value=${here} onChange=${setHere} label="Role on one namespace" none="None yet"/></label>
        <label>Namespace<${SpaceSelect} d=${d} value=${space} onChange=${setSpace}/></label></div>`}
      ${d.me.passwords ? html`<div class="cols"><label>Username<input class="field" required autocomplete="off" autocapitalize="none" spellcheck=${false} value=${short} onInput=${e => setUsername(e.target.value)}/></label>
          <label>First password<input class="field" type="password" required maxlength="200" autocomplete="new-password" value=${password} onInput=${e => setPassword(e.target.value)}/></label></div>
          <p class="help">They sign in with these. Tell them yourself, Argus sends nothing. They can change the password.</p>`
        : html`<label>Their access token works<${Days} value=${days} onChange=${setDays}/></label>`}</div>
    <div class="row mt3"><button class="btn primary" disabled=${!name.trim()}>Add person</button><button type="button" class="btn quiet" onClick=${onClose}>Cancel</button></div></form><//>`
}

export const Days = ({ value, onChange }) => html`<select class="field" value=${value} onChange=${e => onChange(e.target.value)}>
  <option value="0">until it is revoked</option><option value="7">for a week</option><option value="30">for 30 days</option><option value="365">for a year</option></select>`

// A new token, the one time it can be read. The dialog closes by itself only once the token was copied.
function Secret({ token, onClose }) {
  const code = useRef()
  const byHand = () => {
    getSelection().selectAllChildren(code.current)
    toast("The browser did not copy it. The token is selected, copy it yourself.", true)
  }
  const copy = () => navigator.clipboard ? navigator.clipboard.writeText(token.secret).then(onClose, byHand) : byHand()
  return html`<${Modal} title=${`Access token for ${token.name}`} onClose=${onClose}>
    <p>Copy it now. It is shown this one time, and Argus keeps only a hash of it.</p><p><code class="token" ref=${code}>${token.secret}</code></p>
    <p class="help">Send it as <code>Authorization: Bearer</code> with every call and to <code>/mcp</code>.</p>
    <div class="row"><button class="btn primary" onClick=${copy}>Copy and close</button></div><//>`
}

function Tokens({ d, who, onClose, onToken }) {
  const state = useData(() => call("ListTokens", { tenant: d.tenant, user_id: who.id }), [who.id])
  const [name, setName] = useState(""), [days, setDays] = useState("0")
  const make = async e => {
    e.preventDefault()
    const r = await act(() => call("CreateToken", { tenant: d.tenant, user_id: who.id, name: name.trim(), expires_in_days: Number(days) }))
    if (r) {
      onClose()
      onToken({ name: who.name, secret: r.secret })
    }
  }
  const revoke = async k => await askFirst(`Revoke ${k.name ? `the token “${k.name}”` : "this token"}?`, "What uses it stops working at once. It cannot be brought back, only replaced by a new one.", "Revoke the token") &&
    act(() => call("RevokeToken", { tenant: d.tenant, id: k.id }), "The token no longer works")
  return html`<${Modal} title=${`Access tokens of ${who.name}`} onClose=${onClose}>
    <${Loading} state=${state}>${({ tokens = [] }) => tokens.length ? html`<table class="list"><tbody>${tokens.map(k => html`<tr key=${k.id}><td><b>${k.name || "Unnamed"}</b>
        <div class="faint small">Made ${when(k.created_at)}${k.expires_at ? `, ends ${when(k.expires_at)}` : ""}. ${k.last_used_at ? `Last used ${when(k.last_used_at)}` : "Never used"}</div></td>
        <td class="r"><button class="btn sm quiet" onClick=${() => revoke(k)}>Revoke</button></td></tr>`)}</tbody></table>`
      : html`<p class="faint">No tokens.</p>`}<//>
    <form class="editor" onSubmit=${make}><div class="cols"><label>What it is for<input class="field" value=${name} placeholder="Laptop" onInput=${e => setName(e.target.value)}/></label>
      <label>It works<${Days} value=${days} onChange=${setDays}/></label></div><div><button class="btn">Make a token</button></div></form><//>`
}

// What somebody may do on each namespace, and which role gives it to them.
function Rights({ d, who, onClose }) {
  const state = useData(() => call("Effective", { tenant: d.tenant, user_id: who.id }), [who.id])
  const source = cell => (cell.grant_ids || []).map(id => (d.grants.find(g => g.id === id) || {})).map(g => g.id ? `${roleOf(d, g.role)} on ${g.namespace}` : "the whole workspace").join(", ")
  return html`<${Modal} title=${`What ${who.name} may do`} onClose=${onClose}>
    <${Loading} state=${state}>${({ cells = [] }) => {
      const yes = cells.filter(c => c.allowed), spaces = [...new Set(yes.map(c => c.namespace || ""))]
      return yes.length ? html`<div class="scroll">${spaces.map(ns => html`<h3 class="mt2 mb1">${ns || "The whole workspace"}</h3>
        <span class="row g1">${yes.filter(c => (c.namespace || "") === ns).map(c => html`<span class="tag" title=${source(c)}>${(d.actions.find(a => a.id === c.action) || {}).label || c.action}</span>`)}</span>`)}</div>`
        : html`<p class="faint">Nothing yet. Give them a role.</p>`
    }}<//>
    <div class="row mt3"><button class="btn" onClick=${onClose}>Close</button></div><//>`
}

function People({ d, open }) {
  const [refused, setRefused] = useState(0)   // counts refusals, so that a select goes back to the role somebody has
  const edit = d.mine.has("members.manage")
  const worksFor = m => (d.people.find(p => p.id === m.by) || {}).name
  const teamsOf = m => d.teams.filter(t => t.member_ids.includes(m.id))
  const remove = async m => await askFirst(`Take ${m.name} out of ${d.here.name || d.tenant}?`, "Their roles and tokens end now. What they did keeps their name.", `Take ${m.name} out`) &&
    act(() => call("RemoveMember", { tenant: d.tenant, user_id: m.id }), `${m.name} is out`)
  return html`<div class="panel"><table class="list" data-testid="people"><thead><tr><th>Name</th><th>Role in the workspace</th><th>On single namespaces</th><th>Teams</th><th>Looks after</th><th>Last here</th><th></th></tr></thead><tbody>
    ${d.people.map(m => html`<tr key=${m.id}><td><span class="person"><${Avatar} name=${m.name} size=${24}/><b>${m.name}</b>${m.agent && html`<span class="tag">agent</span>`}</span>
        ${m.agent && worksFor(m) && html`<div class="faint small inset">for ${worksFor(m)}</div>`}
        ${(m.username || m.email) && html`<div class="faint small inset">${[m.username, m.email].filter(Boolean).join(", ")}</div>`}</td>
      <td>${edit && (m.role !== "owner" || d.here.my_role === "owner") ? html`<${RoleSelect} key=${m.role + refused} d=${d} value=${m.role} label=${`Role of ${m.name}`} agent=${m.agent} onChange=${role =>
          act(() => call("SetMemberRole", { tenant: d.tenant, user_id: m.id, role }), `${m.name} is now ${roleOf(d, role)}`).then(r => r || setRefused(refused + 1))}/>` : roleOf(d, m.role)}</td>
      <td><${Grants} d=${d} kind="user" id=${m.id} name=${m.name} edit=${edit}/></td>
      <td>${teamsOf(m).map(t => html`<span class="tag class">${t.name}</span>`)}${!teamsOf(m).length && html`<span class="faint">none</span>`}</td>
      <td><span class="row g1">${m.work.owns.map(c => html`<a class="tag class" href=${href("ontology", c.id)}>${c.label}</a>`)}${!m.work.owns.length && !m.work.assigned && html`<span class="faint">nothing</span>`}</span>
        ${m.work.assigned > 0 && html`<div class="faint small">${plural(m.work.assigned, "item")} to do</div>`}</td>
      <td class="small"><span class="dim">${m.work.online ? "now" : m.work.last_seen ? when(m.work.last_seen) : "never"}</span>
        ${m.work.changes_7d > 0 && html`<div><a class="link" href=${href("history", null, { tab: "people", member: m.name })}>${plural(m.work.changes_7d, "change")} this week</a></div>`}</td>
      <td class="r"><${Menu} button=${(on, toggle) => html`<button class="btn sm quiet" aria-haspopup="menu" aria-expanded=${on} aria-label=${`More about ${m.name}`} onClick=${toggle}>More</button>`}>
        <button class="plain" role="menuitem" onClick=${() => open("rights", m)}>What they may do</button>
        ${edit && html`<button class="plain" role="menuitem" onClick=${() => open("give", m)}>Give a role on a namespace</button>
          ${d.me.passwords && !m.agent && html`<button class="plain" role="menuitem" onClick=${() => askPassword(m.id === d.me.user.id ? null : m)}>Set a password</button>`}
          <button class="plain" role="menuitem" onClick=${() => open("tokens", m)}>Access tokens</button>
          <button class="plain" role="menuitem" onClick=${() => remove(m)}>Remove</button>`}<//></td></tr>`)}</tbody></table></div>`
}

function TeamDialog({ d, team, onClose }) {
  const [name, setName] = useState(team.name || ""), [text, setText] = useState(team.description || ""), [group, setGroup] = useState(team.group || "")
  const [ids, setIds] = useState(team.member_ids || [])
  const flip = id => setIds(ids.includes(id) ? ids.filter(x => x !== id) : [...ids, id])
  const save = async e => {
    e.preventDefault()
    const body = { tenant: d.tenant, name: name.trim(), description: text.trim(), group: group.trim() }
    const done = await act(async () => {
      if (!team.id) return call("CreateTeam", { ...body, member_ids: ids })
      const t = await call("UpdateTeam", { ...body, id: team.id })
      const add = ids.filter(x => !team.member_ids.includes(x)), remove = team.member_ids.filter(x => !ids.includes(x))
      return add.length || remove.length ? call("SetTeamMembers", { tenant: d.tenant, id: team.id, add, remove }) : t
    }, `Saved ${name.trim()}`)
    if (done) onClose()
  }
  return html`<${Modal} title=${team.id ? team.name : "New team"} onClose=${onClose}><form onSubmit=${save}>
    <div class="editor m0"><label>Name<input class="field" ref=${af} required value=${name} onInput=${e => setName(e.target.value)}/></label>
      <label>What they do (optional)<input class="field" value=${text} onInput=${e => setText(e.target.value)}/></label>
      ${(d.me.invites || group) && html`<label>Follows this group of the sign-in provider (optional)<input class="field" value=${group} placeholder="provider:group" onInput=${e => setGroup(e.target.value)}/></label>`}
      <div class="help">Members</div><div class="stack scroll g1">${d.people.map(m => html`<label class="pick-row">
        <input type="checkbox" checked=${ids.includes(m.id)} onChange=${() => flip(m.id)}/>${m.name}${m.agent && html`<span class="tag">agent</span>`}</label>`)}</div></div>
    <div class="row mt3"><button class="btn primary" disabled=${!name.trim()}>Save</button><button type="button" class="btn quiet" onClick=${onClose}>Cancel</button></div></form><//>`
}

function Teams({ d, open }) {
  const edit = d.mine.has("members.manage")
  const names = t => t.member_ids.map(id => (d.people.find(m => m.id === id) || {}).name).filter(Boolean)
  if (!d.teams.length) return html`<${Empty} title="No teams yet">A team gives several people and agents the same roles.<//>`
  return html`<div class="panel"><table class="list" data-testid="teams"><thead><tr><th>Team</th><th>Members</th><th>Roles</th><th></th></tr></thead><tbody>
    ${d.teams.map(t => html`<tr key=${t.id}><td><b>${t.name}</b>${t.description && html`<div class="faint small">${t.description}</div>`}${t.group && html`<div class="faint small">Follows ${t.group}</div>`}</td>
      <td>${names(t).join(", ") || html`<span class="faint">nobody</span>`}</td><td><${Grants} d=${d} kind="team" id=${t.id} name=${t.name} edit=${edit}/></td>
      <td class="r nowrap">${edit && html`<button class="btn sm quiet" onClick=${() => open("giveTeam", t)}>Give a role</button> <button class="btn sm quiet" onClick=${() => open("team", t)}>Edit</button>
        <button class="btn sm quiet" onClick=${async () => await askFirst(`Delete the team ${t.name}?`, "Its members lose the roles it gives them.", "Delete the team") && act(() => call("DeleteTeam", { tenant: d.tenant, id: t.id }), `Deleted ${t.name}`)}>Delete</button>`}</td></tr>`)}</tbody></table></div>`
}

function RoleDialog({ d, role, onClose }) {
  const [name, setName] = useState(role.name || ""), [text, setText] = useState(role.description || ""), [on, setOn] = useState(role.actions || ["workspace.read", "ontology.read"])
  const flip = id => setOn(on.includes(id) ? on.filter(x => x !== id) : [...on, id])
  const save = async e => {
    e.preventDefault()
    const body = { tenant: d.tenant, name: name.trim(), description: text.trim(), actions: on }
    if (await act(() => role.id ? call("UpdateRole", { ...body, id: role.id }) : call("CreateRole", body), `Saved ${name.trim()}`)) onClose()
  }
  return html`<${Modal} title=${role.id ? role.name : "New role"} onClose=${onClose}><form onSubmit=${save}>
    <div class="editor m0"><label>Name<input class="field" ref=${af} required value=${name} onInput=${e => setName(e.target.value)}/></label>
      <label>What it is for (optional)<input class="field" value=${text} onInput=${e => setText(e.target.value)}/></label>
      <div class="stack scroll g1">${d.actions.map(a => html`<label class="pick-row">
        <input type="checkbox" checked=${on.includes(a.id)} disabled=${!d.mine.has(a.id)} onChange=${() => flip(a.id)}/><span>${a.label}<span class="help block">${a.description}</span></span></label>`)}</div></div>
    <div class="row mt3"><button class="btn primary" disabled=${!name.trim() || !on.length}>Save</button><button type="button" class="btn quiet" onClick=${onClose}>Cancel</button></div></form><//>`
}

function Roles({ d, open }) {
  const edit = d.mine.has("roles.manage")
  const has = (r, a) => (r.actions || []).includes(a) || (a === "facts.suggest" && (r.actions || []).includes("ontology.edit"))
  const remove = async r => await askFirst(`Delete the role ${r.name}?`, "It cannot be brought back. A role that somebody still has is not deleted.", "Delete the role") &&
    act(() => call("DeleteRole", { tenant: d.tenant, id: r.id }), `Deleted ${r.name}`)
  const yes = html`<span class="yes" aria-label="yes">●</span>`, no = html`<span class="faint" aria-label="no">–</span>`
  return html`<div class="panel"><table class="list" data-testid="roles"><thead><tr><th>Somebody with the role can</th>${d.roles.map(r => html`<th class="center" title=${r.description}>${r.builtin ? r.name
      : edit ? html`<${Menu} button=${(is, toggle) => html`<button aria-haspopup="menu" aria-expanded=${is} onClick=${toggle}><u>${r.name}</u></button>`}>
          <button class="plain" role="menuitem" onClick=${() => open("role", r)}>Edit</button>
          <button class="plain" role="menuitem" onClick=${() => remove(r)}>Delete</button><//>` : r.name}</th>`)}</tr></thead>
    <tbody>${d.actions.map(a => html`<tr key=${a.id}><td>${a.label}<div class="faint small">${a.description}</div></td>${d.roles.map(r => html`<td class="center">${has(r, a.id) ? yes : no}</td>`)}</tr>`)}</tbody></table></div>`
}

function InviteDialog({ d, onClose }) {
  const [email, setEmail] = useState(""), [role, setRole] = useState("viewer"), [ids, setIds] = useState([]), [message, setMessage] = useState("")
  const save = async e => {
    e.preventDefault()
    if (await act(() => call("CreateInvite", { tenant: d.tenant, email: email.trim(), role, team_ids: ids, message: message.trim() }), `Invited ${email.trim()}`)) onClose()
  }
  return html`<${Modal} title="Invite somebody" onClose=${onClose}><form onSubmit=${save}>
    <div class="editor m0"><label>The e-mail they sign in with<input class="field" type="email" required ref=${af} value=${email} onInput=${e => setEmail(e.target.value)}/></label>
      <label>Role in the whole workspace<${RoleSelect} d=${d} value=${role} onChange=${setRole} label="Role"/></label>
      ${d.teams.length > 0 && html`<div class="help">Teams</div>${d.teams.map(t => html`<label class="pick-row"><input type="checkbox" checked=${ids.includes(t.id)}
        onChange=${() => setIds(ids.includes(t.id) ? ids.filter(x => x !== t.id) : [...ids, t.id])}/>${t.name}</label>`)}`}
      <label>A word to them (optional)<input class="field" value=${message} onInput=${e => setMessage(e.target.value)}/></label>
      <p class="help">No e-mail is sent. They find the invite here once they have signed in.</p></div>
    <div class="row mt3"><button class="btn primary">Invite</button><button type="button" class="btn quiet" onClick=${onClose}>Cancel</button></div></form><//>`
}

const STATE = { INVITE_STATE_PENDING: "Waiting", INVITE_STATE_ACCEPTED: "Accepted", INVITE_STATE_REJECTED: "Declined", INVITE_STATE_REVOKED: "Withdrawn", INVITE_STATE_EXPIRED: "Expired" }
const gives = (i, d) => [i.role_name || roleOf(d, i.role), ...(i.team_names || [])].join(", ")

function Invites({ d }) {
  const edit = d.mine.has("members.manage")
  const mine = useData(() => call("ListMyInvites").catch(() => ({})), [d.tenant])
  const sent = useData(() => edit ? call("ListSentInvites", { tenant: d.tenant }) : Promise.resolve({}), [d.tenant, edit])
  const waiting = (mine.data && mine.data.invites) || [], list = (sent.data && sent.data.invites) || []
  const answer = (i, name, done) => act(() => call(name, { tenant: i.tenant, id: i.id }), done)
  return html`<div>${waiting.length > 0 && html`<h3 class="mb2">For you</h3><div class="panel mb4"><table class="list"><tbody>${waiting.map(i => html`<tr key=${i.id}><td><b>${i.workspace_name}</b>
        <div class="faint small">${gives(i, d)}${i.message ? `. “${i.message}”` : ""}</div></td><td class="r"><button class="btn sm primary" onClick=${() => answer(i, "AcceptInvite", `You are in ${i.workspace_name}`)}>Accept</button>
        <button class="btn sm quiet" onClick=${() => answer(i, "RejectInvite", "Declined")}>Decline</button></td></tr>`)}</tbody></table></div>`}
    ${list.length ? html`<div class="panel"><table class="list" data-testid="invites"><thead><tr><th>E-mail</th><th>Gives</th><th>State</th><th>Sent</th><th></th></tr></thead><tbody>
      ${list.map(i => html`<tr key=${i.id}><td><b>${i.email}</b></td><td>${gives(i, d)}</td><td>${STATE[i.state] || ""}</td><td class="dim small">${when(i.created_at)}</td>
        <td class="r">${i.state === "INVITE_STATE_PENDING" && html`<button class="btn sm quiet" onClick=${() => answer(i, "RevokeInvite", "Withdrawn")}>Withdraw</button>`}</td></tr>`)}</tbody></table></div>`
      : !waiting.length && html`<${Empty} title="No invites">${d.me.invites ? "Invite somebody by the e-mail they sign in with." : "Invites are for people who sign in with a provider, and none is set up here. Add people under People instead."}<//>`}</div>`
}

function Log({ d }) {
  const [before, setBefore] = useState([])
  const at = before[before.length - 1]
  const state = useData(() => call("ListAudit", { tenant: d.tenant, limit: 50, ...(at ? { before_id: at } : {}) }), [d.tenant, at])
  if (!d.mine.has("audit.read")) return html`<${Empty} title="The access log is for admins">It says who gave whom which role, and when.<//>`
  return html`<${Loading} state=${state}>${({ events = [], next_before_id }) => html`<div>${events.length ? html`<div class="panel"><table class="list" data-testid="log"><thead><tr><th>When</th><th>Who</th><th>What</th></tr></thead><tbody>
      ${events.map(e => html`<tr key=${e.id}><td class="dim small nowrap">${when(e.at)}</td><td>${(d.people.find(m => m.id === (e.actor || {}).id) || {}).name || (e.actor || {}).name || "Argus"}</td><td>${e.summary}</td></tr>`)}</tbody></table></div>`
      : html`<${Empty} title="Nothing yet">Changes to people, teams, roles and invites show up here.<//>`}
    <div class="row mt2">${at && html`<button class="btn sm" onClick=${() => setBefore(before.slice(0, -1))}>Newer</button>`}
      ${next_before_id && next_before_id !== "0" && html`<button class="btn sm" onClick=${() => setBefore([...before, next_before_id])}>Older</button>`}</div></div>`}<//>`
}

function NewWorkspace({ onClose }) {
  const [name, setName] = useState("")
  const save = async e => {
    e.preventDefault()
    const w = await act(() => call("CreateWorkspace", { name: name.trim() }), `Made ${name.trim()}`)
    if (w) onClose()
  }
  return html`<${Modal} title="New workspace" onClose=${onClose}><form onSubmit=${save}><div class="editor m0"><label>Name<input class="field" ref=${af} required value=${name} onInput=${e => setName(e.target.value)}/></label>
    <p class="help">A workspace is separate in everything: people, namespaces, sources and settings.</p></div>
    <div class="row mt3"><button class="btn primary" disabled=${!name.trim()}>Create</button><button type="button" class="btn quiet" onClick=${onClose}>Cancel</button></div></form><//>`
}

function Workspaces({ d, open }) {
  const rename = async w => {
    const name = await askText("Rename the workspace", { label: "Name", value: w.name })
    if (name && name !== w.name) act(() => call("RenameWorkspace", { tenant: w.id, name }), "Renamed")
  }
  const remove = async w => {
    const typed = await askText(`Erase ${w.name}?`, { text: "Everything in it goes, for good.", label: `Type ${w.id} to go on`, must: w.id, yes: "Erase the workspace" })
    if (typed) act(() => call("DeleteWorkspace", { tenant: w.id, confirm: typed }), `${w.name} is being erased`)
  }
  const can = (w, a) => (w.my_actions || []).includes(a)
  return html`<div class="panel"><table class="list" data-testid="workspaces"><thead><tr><th>Workspace</th><th>Your role</th><th class="r">Members</th><th>State</th><th></th></tr></thead><tbody>
    ${(d.me.workspaces || []).map(w => html`<tr key=${w.id}><td><b>${w.name}</b><div class="faint small">${w.id}</div></td><td>${roleOf(d, w.my_role)}</td><td class="r num">${w.member_count || 0}</td>
      <td>${w.state === "paused" ? html`<span class="tag flag">Paused</span>` : w.state === "deleting" ? "Being erased" : "Active"}</td>
      <td class="r nowrap">${w.id === d.tenant ? html`<span class="faint">You are here</span>` : html`<button class="btn sm" onClick=${() => enter(w.id)}>Open</button>`}
        ${w.id === d.tenant && can(w, "settings.manage") && html` <button class="btn sm quiet" onClick=${() => open("limits", w)}>Model limits</button>`}
        ${can(w, "settings.manage") && html` <button class="btn sm quiet" onClick=${() => rename(w)}>Rename</button>`}
        ${can(w, "workspace.delete") && html` <button class="btn sm quiet" onClick=${() => act(() => call(w.state === "paused" ? "ResumeWorkspace" : "PauseWorkspace", { tenant: w.id }), w.state === "paused" ? "Work goes on" : "Paused")}>${w.state === "paused" ? "Resume" : "Pause"}</button>
          ${w.id !== "default" && html` <button class="btn sm quiet" onClick=${() => remove(w)}>Delete</button>`}`}</td></tr>`)}</tbody></table></div>`
}

const LEDE = {
  people: "Everybody in this workspace, people and agents: what each may do, and what they look after.", teams: "A team gives several people and agents the same roles.",
  roles: "A role is a set of rights. Make your own when none fits.", invites: "People who may join once they sign in.",
  log: "Who changed people, teams, roles and invites, and when.", workspaces: "The workspaces you are in. Nobody sees anything of one they are not in.",
}

export function PeopleView() {
  const t = useTeam(), route = useRoute(), tab = route.id || "people"
  const tenant = t.me && t.me.tenant
  const state = useData(() => tenant ? load(tenant) : new Promise(() => {}), [tenant, t.me && t.me.name])
  const [dialog, setDialog] = useState(null), [token, setToken] = useState(null)
  const open = (kind, x) => setDialog({ kind, x }), close = () => setDialog(null)
  const d = state.data, x = dialog && dialog.x
  const manage = d && d.mine.has("members.manage")
  const button = !d ? null : tab === "people" && manage ? html`<a class="btn" href=${href("connect")}>Connect an agent</a> <button class="btn primary" onClick=${() => open("person")}>Add person</button>`
    : tab === "teams" && manage ? html`<button class="btn primary" onClick=${() => open("team", {})}>New team</button>`
    : tab === "roles" && d.mine.has("roles.manage") ? html`<button class="btn primary" onClick=${() => open("role", {})}>New role</button>`
    : tab === "invites" && manage && d.me.invites ? html`<button class="btn primary" onClick=${() => open("invite")}>Invite</button>`
    : tab === "workspaces" && d.me.can_create_workspace ? html`<button class="btn primary" onClick=${() => open("workspace")}>New workspace</button>` : null
  return html`<div>
    <${PageHead} title="People" lede=${LEDE[tab]}>${button}<//>
    <div class="toolbar"><div class="seg" role="group" aria-label="What to show">${TABS.map(([k, label]) => html`<button aria-pressed=${tab === k} onClick=${() => go("people", k === "people" ? null : k)}>${label}
      ${d && { people: d.people.length, teams: d.teams.length }[k] > 0 && html`<span class="n">${{ people: d.people.length, teams: d.teams.length }[k]}</span>`}</button>`)}</div>
      <span class="grow"></span>${d && html`<span class="faint small">Workspace ${d.here.name || d.tenant}</span>`}</div>
    <${Loading} state=${state}>${() => html`<div>${tab === "teams" ? html`<${Teams} d=${d} open=${open}/>` : tab === "roles" ? html`<${Roles} d=${d} open=${open}/>` : tab === "invites" ? html`<${Invites} d=${d}/>`
      : tab === "log" ? html`<${Log} d=${d}/>` : tab === "workspaces" ? html`<${Workspaces} d=${d} open=${open}/>` : html`<${People} d=${d} open=${open}/>`}
      ${tab === "people" && d.me.open && html`<p class="help mt2 lede">Nobody signs in here: people choose who they are at the bottom left, and whoever has chosen nobody may do everything. Start Argus with an <code>ARGUS_API_TOKEN</code>, and each needs the token they were given.</p>`}</div>`}<//>
    ${dialog && d && (dialog.kind === "person" ? html`<${AddPerson} d=${d} onClose=${close} onToken=${setToken}/>`
      : dialog.kind === "give" ? html`<${GiveRole} d=${d} kind="user" who=${x} onClose=${close}/>` : dialog.kind === "giveTeam" ? html`<${GiveRole} d=${d} kind="team" who=${x} onClose=${close}/>`
      : dialog.kind === "tokens" ? html`<${Tokens} d=${d} who=${x} onClose=${close} onToken=${setToken}/>` : dialog.kind === "rights" ? html`<${Rights} d=${d} who=${x} onClose=${close}/>`
      : dialog.kind === "team" ? html`<${TeamDialog} d=${d} team=${x} onClose=${close}/>` : dialog.kind === "role" ? html`<${RoleDialog} d=${d} role=${x} onClose=${close}/>`
      : dialog.kind === "limits" ? html`<${LimitsDialog} name=${x.name} onClose=${close}/>` : dialog.kind === "invite" ? html`<${InviteDialog} d=${d} onClose=${close}/>` : html`<${NewWorkspace} onClose=${close}/>`)}
    ${token && html`<${Secret} token=${token} onClose=${() => setToken(null)}/>`}
  </div>`
}
