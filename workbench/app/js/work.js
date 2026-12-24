// Inbox (what is waiting for me), Discussions (what the team is talking about) and Team (who does what).
import { named, html, useState, api, act, bus, useData, Loading, Status, href, go, plural, when } from "./ui.js"
const plain = s => s.replace(/@\[([^\]]+)\]/g, "@$1")
import { useTeam, Avatar, Person, MemberSelect } from "./team.js"

const NOTE = { mention: "mentioned you", assign: "assigned", reply: "reply", comment: "comment", proposal: "proposal", vote: "vote", owner: "owner", change: "change", resolve: "resolved", role: "role" }

export function InboxView() {
  const t = useTeam()
  const state = useData(() => api("/ui/team/inbox"), [t.me && t.me.name])
  const read = ids => act(() => api("/ui/team/notifications/read", { method: "POST", body: { ids } }))
  return html`<div>
    <div class="page-head"><div><h1>Inbox</h1><p class="lede">What is waiting for you: things handed to you, the classes you look after, and conversations you are part of. Nothing here holds anything back. The data is live whether or not you get to it today.</p></div></div>
    ${t.me && !t.me.member && html`<p class="panel" style="padding:.625rem .875rem;margin-bottom:.875rem">${t.me.setup ? html`There is no team yet. <a class="link" href=${href("people")}>Add the people who curate this ontology</a> to assign work, mention each other and get notifications.`
      : "Choose who you are at the bottom left to see your own inbox."}</p>`}
    <${Loading} state=${state}>${d => html`<div class="ov">
      <div>
        <div class="row" style="margin-bottom:.375rem"><h2 class="grow">Assigned to you <span class="dim num">${d.assigned.length}</span></h2></div>
        ${d.assigned.length ? html`<div class="todo">${d.assigned.map(a => html`<a href=${a.link}><span class="tag class">${a.target_kind}</span><span class="grow"><b style="font-size:var(--t-base);font-weight:600">${a.label}</b>
            <span class="dim small" style="display:block">from ${named(a.by)}, ${when(a.at)}${a.note ? `: ${a.note}` : ""}</span></span></a>`)}</div>`
          : html`<p class="help" style="padding:.5rem 0 0">Nothing is assigned to you. Pick something from the <a class="link" href=${href("review")}>review queue</a>.</p>`}
        <h2 style="margin:1.75rem 0 .375rem">Classes you own</h2>
        ${d.owned.length ? html`<div class="panel"><table class="list"><thead><tr><th>Class</th><th class="r">Entities to review</th><th class="r">Facts to review</th><th></th></tr></thead><tbody>
          ${d.owned.map(c => html`<tr><td><a class="name" href=${href("ontology", c.id)}>${c.label}</a> <${Status} status=${c.review} label=${false}/></td>
            <td class="r num"><a href=${href("entities", null, { class_id: c.id, review: "UNREVIEWED", sort: "facts" })}>${c.entities}</a></td>
            <td class="r num"><a href=${href("facts", null, { class_id: c.id, review: "UNREVIEWED", sort: "confidence" })}>${c.facts}</a></td>
            <td><a class="link small" href=${href("review", null, { scope: "mine" })}>Work through them</a></td></tr>`)}</tbody></table></div>`
          : html`<p class="help" style="padding:.5rem 0 0">You do not own a class. A steward can make you the owner of one from the ontology or the team screen.</p>`}
        ${d.proposals.length > 0 && html`<h2 style="margin:1.75rem 0 .375rem">Proposals waiting for a decision</h2>
          <div class="todo">${d.proposals.map(p => html`<a href=${href("proposals", p.id)}><span class="grow"><b style="font-size:var(--t-base);font-weight:600">${p.title}</b>
            <span class="dim small" style="display:block">by ${named(p.author)}, ${plural(p.changes, "change")}, ${p.approvals} in favour${p.objections ? `, ${p.objections} asking for changes` : ""}</span></span></a>`)}</div>`}
        <h2 style="margin:1.75rem 0 .375rem">Open discussions you are in</h2>
        ${d.discussions.length ? html`<div class="todo">${d.discussions.map(x => html`<a href=${x.link} onClick=${() => setTimeout(() => bus.emit("talk", { kind: x.target_kind, id: x.target_id, label: x.label }), 60)}>
            <${Avatar} name=${x.last_by} size=${22}/><span class="grow"><b style="font-size:var(--t-base);font-weight:600">${x.label}</b>
            <span class="dim small" style="display:block">${x.last_by}, ${when(x.last_at)}: ${plain(x.body).length > 110 ? plain(x.body).slice(0, 108) + "…" : plain(x.body)}</span></span></a>`)}</div>`
          : html`<p class="help" style="padding:.5rem 0 0">No open conversation involves you.</p>`}
      </div>
      <div>
        <div class="row" style="margin-bottom:.25rem"><h2 class="grow">Notifications</h2>${d.unread > 0 && html`<button class="btn sm" onClick=${() => read(null)}>Mark all read</button>`}</div>
        ${d.notifications.length ? html`<div class="notes">${d.notifications.map(n => html`<a href=${n.link} class=${n.read ? "" : "unread"} onClick=${() => !n.read && read([n.id])}>
            <${Avatar} name=${n.actor} size=${22}/><span><span>${n.text}</span><time>${when(n.created_at)}</time></span></a>`)}</div>`
          : html`<p class="help" style="padding:.5rem 0">Nothing yet. You are told when someone mentions you, hands you something, answers you, or changes what you own.</p>`}
      </div></div>`}<//>
  </div>`
}

export function DiscussionsView({ query }) {
  const stateQ = query.state || "open", who = query.who || ""
  const state = useData(() => api("/ui/team/discussions", { params: { state: stateQ, who_: who } }), [stateQ, who])
  const set = patch => go("discussions", null, { state: stateQ, who, ...patch })
  return html`<div>
    <div class="page-head"><div><h1>Discussions</h1><p class="lede">Every conversation about a class, an entity, a fact or a proposal, in one place. Open ones are questions nobody has settled yet.</p></div></div>
    <${Loading} state=${state}>${d => html`<div>
      <div class="toolbar"><div class="seg">${[["open", "Open"], ["resolved", "Resolved"], ["all", "All"]].map(([k, l]) => html`<button aria-pressed=${stateQ === k} onClick=${() => set({ state: k })}>${l}${k !== "all" ? html`<span class="n">${d.counts[k] || 0}</span>` : null}</button>`)}</div>
        <label class="row" style="gap:.375rem"><input type="checkbox" checked=${who === "me"} onChange=${e => set({ who: e.target.checked ? "me" : "" })}/>Only ones I am in</label></div>
      ${d.items.length ? html`<div class="panel"><table class="list"><thead><tr><th>About</th><th style="width:52%">Started with</th><th>People</th><th>Last word</th></tr></thead><tbody>
        ${d.items.map(x => html`<tr class=${x.resolved ? "gone" : ""}><td><span class="tag class">${x.target_kind}</span> <a class="name" href=${x.link} onClick=${() => setTimeout(() => bus.emit("talk", { kind: x.target_kind, id: x.target_id, label: x.label }), 60)}>${x.label}</a></td>
          <td><span class="read">${plain(x.body).length > 200 ? plain(x.body).slice(0, 198) + "…" : plain(x.body)}</span><div class="faint small">${named(x.author)}${x.replies ? `, ${plural(x.replies, "reply", "replies")}` : ", no reply yet"}</div></td>
          <td><span class="row" style="gap:2px;flex-wrap:nowrap">${x.people.slice(0, 4).map(p => html`<${Avatar} name=${p} size=${20}/>`)}</span></td>
          <td class="dim small" style="white-space:nowrap">${x.last_by}<br/>${when(x.last_at)}</td></tr>`)}</tbody></table></div>`
        : html`<div class="panel empty"><b>${stateQ === "open" ? "No open discussions" : "Nothing here"}</b>Start one from any class, entity or fact with the speech-bubble mark next to it.</div>`}</div>`}<//>
  </div>`
}

const EVENT = { edit: "Corrections", comment: "Comments", assign: "Assignments", proposal: "Proposals", vote: "Votes", owner: "Ownership", resolve: "Resolved", member: "Team" }

function Activity({ query }) {
  const who = query.member || "", kind = query.kind || ""
  const state = useData(() => api("/ui/team/activity", { params: { member: who, kind } }), [who, kind])
  const set = patch => go("team", null, { tab: "activity", member: who, kind, ...patch })
  return html`<div>
    <div class="toolbar"><${MemberSelect} value=${who} none="Everyone" onChange=${v => set({ member: v || "" })}/>
      <select class="field" value=${kind} onChange=${e => set({ kind: e.target.value })} aria-label="Kind of activity"><option value="">Everything</option><option value="edits">Corrections</option><option value="comment">Comments</option>
        <option value="assign">Assignments</option><option value="proposal">Proposals</option><option value="owner">Ownership</option></select>
      <span class="grow"></span><a class="link small" href=${href("history", null, { tab: "log" })}>Full change log, with agents</a></div>
    <${Loading} state=${state}>${d => d.items.length ? html`<div class="notes wide">${d.items.map(e => html`<a href=${e.link || "#/team"}><${Avatar} name=${e.actor} size=${22}/>
        <span><span><b>${e.actor}</b> ${e.text}</span><time>${when(e.at)} · ${EVENT[e.kind] || e.kind}</time></span></a>`)}</div>`
      : html`<div class="panel empty"><b>Nothing yet</b>Corrections, comments, assignments and proposals made by people show up here as they happen.</div>`}<//></div>`
}

export function TeamView({ query }) {
  const tab = query.tab || "people"
  const state = useData(() => api("/ui/team/members"), [])
  return html`<div>
    <div class="page-head"><div><h1>Team</h1><p class="lede">Who works on this namespace, what they look after, and what they have been doing.</p></div>
      <span class="grow"></span><a class="btn" href=${href("people")}>People and access</a></div>
    <div class="toolbar"><div class="seg"><button aria-pressed=${tab === "people"} onClick=${() => go("team")}>Team</button>
      <button aria-pressed=${tab === "activity"} onClick=${() => go("team", null, { tab: "activity" })}>Activity</button></div></div>
    ${tab === "activity" ? html`<${Activity} query=${query}/>` : html`<${Loading} state=${state}>${list => list.length ? html`<div class="panel"><table class="list"><thead><tr><th>Name</th><th>Role here</th><th>Owns</th><th class="r">Assigned</th><th class="r">Changes, 7 days</th><th class="r">Comments, 7 days</th><th>Last here</th></tr></thead><tbody>
        ${list.map(m => html`<tr key=${m.id}><td><span class="person"><${Avatar} name=${m.name} size=${24}/><b>${m.name}</b>${m.kind === "agent" && html`<span class="tag">agent</span>`}${m.online && html`<i class="online" title="Here now"></i>`}</span></td>
          <td>${m.role}</td>
          <td><span class="row" style="gap:.25rem">${m.owns.map(c => html`<a class="tag class" href=${href("ontology", c.id)}>${c.label}</a>`)}${!m.owns.length && html`<span class="faint">nothing</span>`}</span></td>
          <td class="r num">${m.assigned}</td><td class="r num"><a href=${href("team", null, { tab: "activity", member: m.name })}>${m.changes_7d}</a></td><td class="r num">${m.comments_7d}</td>
          <td class="dim small">${m.online ? "now" : m.last_seen ? when(m.last_seen) : "never"}</td></tr>`)}</tbody></table></div>`
      : html`<div class="panel empty"><b>No team yet</b>Until you add people, anyone who can reach this workbench can change anything, under whatever name they type. Add them under <a class="link" href=${href("people")}>People and access</a>.</div>`}<//>`}
  </div>`
}
