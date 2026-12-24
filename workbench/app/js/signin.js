// Getting in: the ways to sign in, an access token, and what somebody sees who is in no workspace yet.
import { html, useState, api, act, useData, setToken, setTenant, Loading } from "./ui.js"

// Ends a session and forgets the token of this tab.
export const signOut = () => fetch("/sign-out", { method: "POST" }).catch(() => {}).then(() => {
  setToken("")
  location.reload()
})

const call = (name, body = {}) => api(`/argus.access.v1.AccessService/${name}`, { method: "POST", body })
// Opens a workspace. Its namespaces are its own, so the one that was chosen before is forgotten.
export const enter = id => {
  setTenant(id)
  document.cookie = "argus_ns=; path=/; max-age=0"
  location.reload()
}

// Asks who somebody is.
export function SignIn({ onToken }) {
  const ways = useData(() => fetch("/sign-in").then(r => r.json()).catch(() => ({ providers: [] })), [])
  const list = (ways.data && ways.data.providers) || []
  const back = encodeURIComponent("/" + location.hash)
  return html`<div class="panel empty" data-testid="sign-in"><b>${list.length ? "Sign in" : "This service needs an access token"}</b>
    ${list.length > 0 && html`<div class="row" style="margin:.75rem 0">${list.map(p => html`<a class="btn primary" href=${`/sign-in/${p.name}?to=${back}`}>Sign in with ${p.title}</a>`)}</div>`}
    ${list.length ? "Or paste an access token." : "Paste the one you were given, or the API token of this deployment."} It is kept for this browser tab only.
    <form class="row" style="margin-top:.625rem" onSubmit=${e => {
      e.preventDefault()
      setToken(e.target.elements.t.value)
      onToken()
    }}>
      <input class="field" name="t" type="password" aria-label="API token"/><button class=${list.length ? "btn" : "btn primary"}>Use this token</button></form></div>`
}

// What somebody sees who has signed in and cannot open the workspace: those they can, their invites, and how to become
// the person that a colleague added by hand.
export function Welcome() {
  const state = useData(async () => {
    const me = await call("Me"), mine = await call("ListMyInvites").catch(() => ({}))
    return { me, invites: mine.invites || [] }
  }, [])
  const [token, setOld] = useState("")
  return html`<${Loading} state=${state}>${({ me, invites }) => {
    const spaces = me.workspaces || [], who = me.user || {}
    return html`<div data-testid="welcome"><div class="page-head"><div><h1>Welcome${who.name ? `, ${who.name}` : ""}</h1>
        <p class="lede">${spaces.length ? "Choose a workspace." : invites.length ? "Somebody invited you." : `You are signed in${who.email ? ` as ${who.email}` : ""}, and in no workspace yet. Ask a colleague who manages people to invite you.`}</p></div>
        <span class="grow"></span><button class="btn" onClick=${signOut}>Sign out</button></div>
      ${spaces.length + invites.length > 0 && html`<div class="panel"><table class="list"><tbody>
        ${spaces.map(w => html`<tr key=${w.id}><td><b>${w.name}</b></td><td class="r"><button class="btn sm primary" onClick=${() => enter(w.id)}>Open</button></td></tr>`)}
        ${invites.map(i => html`<tr key=${i.id}><td><b>${i.workspaceName}</b><div class="faint small">You would be ${i.roleName || i.role}${i.message ? `. “${i.message}”` : ""}</div></td>
          <td class="r"><button class="btn sm primary" onClick=${() => act(() => call("AcceptInvite", { tenant: i.tenant, id: i.id })).then(r => r && enter(i.tenant))}>Accept</button>
            <button class="btn sm quiet" onClick=${() => act(() => call("RejectInvite", { tenant: i.tenant, id: i.id }), "Declined").then(state.reload)}>Decline</button></td></tr>`)}</tbody></table></div>`}
      ${!spaces.length && html`<form class="editor" onSubmit=${e => {
        e.preventDefault()
        act(() => call("LinkLogin", { token: token.trim() })).then(r => r && location.reload())
      }}><label>Did you work here with an access token before? Give it once, and you sign in as the same person from now on.
        <input class="field" type="password" value=${token} onInput=${e => setOld(e.target.value)}/></label><div><button class="btn" disabled=${!token.trim()}>That is me</button></div></form>`}</div>`
  }}<//>`
}
