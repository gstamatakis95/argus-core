// Getting in: a username and password, the other ways to sign in, changing a password, and what somebody sees who is in no
// workspace yet.
import { html, useState, useEffect, act, bus, useData, setToken, setTenant, forget, Loading, Modal, af, Skeleton, accessCall } from "./ui.js"
import { PageHead } from "./parts.js"

// Ends a session and forgets the token of this tab and what it showed.
export const signOut = () => fetch("/sign-out", { method: "POST" }).catch(() => {}).then(() => {
  setToken("")
  setTenant("")
  forget()
  location.reload()
})

const call = accessCall
// Opens a workspace. Its namespaces are its own, so the one that was chosen before is forgotten.
export const enter = id => {
  setTenant(id)
  forget()
  document.cookie = "argus_ns=; path=/; max-age=0"
  location.reload()
}

// Signs in with a username and password, and says what was wrong when it does not work.
function ByPassword({ standard, onIn }) {
  const [wrong, setWrong] = useState(""), [busy, setBusy] = useState(false)
  const send = async e => {
    e.preventDefault()
    const { username, password } = Object.fromEntries(new FormData(e.target))
    setBusy(true)
    const r = await fetch("/sign-in", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ username, password }) }).catch(() => null)
    setBusy(false)
    if (r && r.ok) {
      setToken("")
      return onIn()
    }
    const says = r ? (await r.json().catch(() => ({}))).message : ""
    setWrong(says ? `${says[0].toUpperCase()}${says.slice(1)}.` : "The service did not answer. Check that it is still running.")
  }
  return html`<form class="enter" onSubmit=${send}>
    <label>Username<input class="field" name="username" required autofocus ref=${af} autocomplete="username" autocapitalize="none" spellcheck=${false}/></label>
    <label>Password<input class="field" name="password" type="password" required autocomplete="current-password"/></label>
    ${wrong && html`<p class="err" role="alert">${wrong}</p>`}
    <button class="btn primary" disabled=${busy}>Sign in</button>
    ${standard && html`<p class="help">A new Argus starts with the username <b>admin</b> and the password <b>admin</b>.</p>`}</form>`
}

// Takes an access token, for this browser tab only.
function ByToken({ onIn }) {
  return html`<form class="enter" onSubmit=${e => {
    e.preventDefault()
    setToken(e.target.elements.t.value)
    onIn()
  }}><label>Access token<input class="field" name="t" type="password" required autocomplete="off"/></label>
    <button class="btn">Use this token</button><p class="help">It is kept for this browser tab only.</p></form>`
}

// Asks who somebody is: by username and password, or with the providers of this deployment. The field for an access
// token is out of the way, unless it is the only way in.
export function SignIn({ onIn }) {
  const ways = useData(() => fetch("/sign-in").then(r => r.json()).catch(() => ({})), [])
  const { passwords, standard, providers = [] } = ways.data || {}, back = encodeURIComponent("/" + location.hash)
  if (!ways.data) return html`<${Skeleton}/>`
  return html`<div class="panel door" data-testid="sign-in"><h1>Sign in</h1>
    ${passwords ? html`<${ByPassword} standard=${standard} onIn=${onIn}/>`
      : providers.length ? html`<div class="enter">${providers.map(p => html`<a class="btn primary" href=${`/sign-in/${p.name}?to=${back}`}>Sign in with ${p.title}</a>`)}
          <details><summary>Use an access token</summary><${ByToken} onIn=${onIn}/></details></div>`
        : html`<${ByToken} onIn=${onIn}/>`}</div>`
}

// Whether somebody opened Argus on their own machine, where nobody else can reach it.
const atHome = () => ["localhost", "127.0.0.1", "[::1]"].includes(location.hostname)

// Opens the dialog that sets a password: one's own, or that of the member who.
export const askPassword = who => bus.emit("password", who || {})

// Says so when others may reach an Argus that still opens with the password every new one starts with.
export function PasswordBanner({ account }) {
  if (!account || !account.standard_password || atHome()) return null
  return html`<div class="timebanner" role="status" data-testid="standard-password"><span>Your password is still <b>admin</b>, and everybody who can open this address can guess it.</span>
    <button class="btn sm" onClick=${() => askPassword()}>Change it</button></div>`
}

// Sets a password. For one's own it asks for the old one, and for somebody without one also for a username.
export function PasswordDialog({ tenant, account }) {
  const [who, setWho] = useState(null)
  useEffect(() => bus.on("password", setWho), [])
  if (!who) return null
  const mine = !who.id, named = mine ? account && account.username : who.username
  const save = async e => {
    e.preventDefault()
    const { username, old, password } = Object.fromEntries(new FormData(e.target))
    const body = { tenant, password, ...(mine ? { current_password: old } : { user_id: who.id }), ...(username && { username }) }
    if (!await act(() => call("SetPassword", body), mine ? "Your password is changed" : `${who.name} signs in with the new password from now on`)) return
    setWho(null)
    bus.emit("account")
  }
  return html`<${Modal} title=${mine ? "Change your password" : `A password for ${who.name}`} onClose=${() => setWho(null)}><form onSubmit=${save}>
    <div class="editor m0">
      ${mine ? html`<input type="hidden" name="user" autocomplete="username" value=${named}/><label>The password you have now<input class="field" name="old" type="password" required ref=${af} autocomplete="current-password"/></label>`
        : named ? html`<p>Username <b>${named}</b></p>` : html`<label>Username<input class="field" name="username" required ref=${af} autocomplete="off" autocapitalize="none" spellcheck=${false}/></label>`}
      <label>New password<input class="field" name="password" type="password" required maxlength="200" autocomplete="new-password"/></label>
      <p class="help">${mine ? "Your other browsers are signed out." : "Tell it to them yourself, Argus sends nothing. They can change it, and they are signed out where they are signed in now."}</p></div>
    <div class="row mt3"><button class="btn primary">Save</button><button type="button" class="btn quiet" onClick=${() => setWho(null)}>Cancel</button></div></form><//>`
}

// Makes a workspace, and hands it to `onMade`.
export function NewWorkspace({ onClose, onMade }) {
  const [name, setName] = useState("")
  const save = async e => {
    e.preventDefault()
    const w = await act(() => call("CreateWorkspace", { name: name.trim() }), `Made ${name.trim()}`)
    if (!w) return
    onClose()
    if (onMade) onMade(w)
  }
  return html`<${Modal} title="New workspace" onClose=${onClose}><form onSubmit=${save}><div class="editor m0"><label>Name<input class="field" ref=${af} required value=${name} onInput=${e => setName(e.target.value)}/></label>
    <p class="help">A workspace is separate in everything: people, namespaces, sources and settings.</p></div>
    <div class="row mt3"><button class="btn primary" disabled=${!name.trim()}>Create</button><button type="button" class="btn quiet" onClick=${onClose}>Cancel</button></div></form><//>`
}

// What somebody sees who has signed in and cannot open the workspace: those they can, their invites, and how to become
// the person that a colleague added by hand.
export function Welcome() {
  const state = useData(async () => {
    const me = await call("Me"), mine = await call("ListMyInvites").catch(() => ({}))
    return { me, invites: mine.invites || [] }
  }, [])
  const [token, setOld] = useState(""), [making, setMaking] = useState(false)
  return html`<${Loading} state=${state}>${({ me, invites }) => {
    const spaces = me.workspaces || [], who = me.user || {}
    return html`<div data-testid="welcome"><${PageHead} title=${`Welcome${who.name ? `, ${who.name}` : ""}`} lede=${spaces.length ? "Choose a workspace." : invites.length ? "Somebody invited you." : `You are signed in${who.email ? ` as ${who.email}` : ""}, and in no workspace yet. ${me.can_create_workspace ? "Make one, or ask" : "Ask"} a colleague who manages people to invite you.`}>
      <button class="btn" onClick=${signOut}>Sign out</button>
      ${me.can_create_workspace && html`<button class="btn ${spaces.length + invites.length ? "" : "primary"}" onClick=${() => setMaking(true)}>New workspace</button>`}<//>
      ${making && html`<${NewWorkspace} onClose=${() => setMaking(false)} onMade=${w => enter(w.id)}/>`}
      ${spaces.length + invites.length > 0 && html`<div class="panel"><table class="list"><tbody>
        ${spaces.map(w => html`<tr key=${w.id}><td><b>${w.name}</b></td><td class="r"><button class="btn sm primary" onClick=${() => enter(w.id)}>Open</button></td></tr>`)}
        ${invites.map(i => html`<tr key=${i.id}><td><b>${i.workspace_name}</b><div class="faint small">You would be ${i.role_name || i.role}${i.message ? `. “${i.message}”` : ""}</div></td>
          <td class="r"><button class="btn sm primary" onClick=${() => act(() => call("AcceptInvite", { tenant: i.tenant, id: i.id })).then(r => r && enter(i.tenant))}>Accept</button>
            <button class="btn sm quiet" onClick=${() => act(() => call("RejectInvite", { tenant: i.tenant, id: i.id }), "Declined").then(state.reload)}>Decline</button></td></tr>`)}</tbody></table></div>`}
      ${!spaces.length && html`<form class="editor" onSubmit=${e => {
        e.preventDefault()
        act(() => call("LinkLogin", { token: token.trim() })).then(r => r && location.reload())
      }}><label>Did you work here with an access token before? Give it once, and you sign in as the same person from now on.
        <input class="field" type="password" value=${token} onInput=${e => setOld(e.target.value)}/></label><div><button class="btn" disabled=${!token.trim()}>That is me</button></div></form>`}</div>`
  }}<//>`
}
