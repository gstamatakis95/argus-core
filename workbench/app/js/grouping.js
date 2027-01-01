// What the settings do to groups of documents and to names: the groups on a map, how they divide when there are more of
// them, when two texts are one wording, the tree of subjects with what was filed each year, and which names become one.
// The number of groups and the limit of a wording stand in the address, because each view of the groups has its own.
// What is a setting of the namespace is a knob, and counts once it is saved.
import { html, useState, useEffect, useData, useBusy, act, can, href, go, goQuietly, plural, knowledgeCall, service, Loading, Empty } from "./ui.js"
import { Frame, Says, Knob, DoneBy, Ladder, ToStandard, KNOBS, stage, useSettings } from "./pipeline.js"
import { many, shade, Shades, Share, Curve, Flow, useTip, useWidth, pressed, fit } from "./pictures.js"
import { Example } from "./clusterpictures.js"
import { call, viewOf, number, titleOf } from "./clusterparts.js"

const taxCall = service("argus.taxonomies.v1.TaxonomiesService")
const KNOB = (stage, key) => `algorithms.${stage}.params.${key}`
// Groups by words unless the address says something else, because that needs no model.
const ownView = q => viewOf({ by: "words", ...q })
const WAYS = { words: "The words they share", meaning: "What they mean" }
const Saved = () => html`<p class="small dim">These count for everybody, once they are saved. The picture shows them from then on.</p>`

// ---- groups on a map ------------------------------------------------------------------------------------------------
const loadGroups = async view => {
  const [d, map, levels, check] = await Promise.all([call("GetClusters", { view }), call("GetClusterMap", { view }), call("GetClusterLevels", { view }), call("CheckClusters", { view }).catch(() => ({ suggestions: [] }))])
  return { d, map, levels, check }
}

// A slider for what stands in the address. It asks for the picture once it is let go.
function Dial({ name, label, value, min, max, step, show, onSet }) {
  const [now, setNow] = useState(value)
  useEffect(() => setNow(value), [value])
  return html`<label class="pl-knob"><span>${label}</span><b class="num">${show(now)}</b><span class="pl-rail"><input type="range" name=${name} min=${min} max=${max} step=${step} value=${now} aria-valuetext=${show(now)} onInput=${e => setNow(+e.target.value)} onChange=${e => onSet(+e.target.value)}/></span></label>`
}
const LimitDial = ({ view, set }) => html`<${Dial} name="distance" label="One wording may differ by" value=${view.distance} min=".1" max=".9" step=".05" show=${v => v.toFixed(2)} onSet=${v => set({ distance: v })}/>`

// The groups as circles, each as large as what it has, near to those that it is like, and darker the clearer it stands
// apart. They start where the map of the service has them, and push each other away until none covers another.
function Bubbles({ spots, on, onPick }) {
  const [ref, width] = useWidth(), [tip, box] = useTip(), H = Math.max(360, Math.min(520, width * .72)), all = spots.reduce((n, t) => n + t.documents, 0)
  const r = t => Math.max(width < 420 ? 20 : 30, Math.sqrt(t.documents / all * width * H * .36 / Math.PI)), span = k => Math.max(...spots.map(t => Math.abs(t[k])), .01)
  const put = spots.map(t => ({ t, r: r(t), x: width / 2 + t.x / span("x") * (width / 2 - r(t)), y: H / 2 + t.y / span("y") * (H / 2 - r(t)) }))
  for (let turn = 0; turn < 300; turn++) put.forEach((a, i) => {
    for (const b of put.slice(i + 1)) {
      const far = Math.hypot(b.x - a.x, b.y - a.y) || 1, push = (a.r + b.r + 8 - far) / 2
      if (push <= 0) continue
      const dx = (b.x - a.x) / far * push, dy = (b.y - a.y) / far * push
      a.x -= dx, a.y -= dy, b.x += dx, b.y += dy
    }
    a.x = Math.max(a.r + 2, Math.min(width - a.r - 2, a.x))
    a.y = Math.max(a.r + 2, Math.min(H - a.r - 2, a.y))
  })
  const apart = t => Math.max(0, t.measures.separation), most = Math.max(...spots.map(apart), .01)
  return html`<div class="pic pl-bubbles" ref=${ref}>${width > 0 && html`<svg width=${width} height=${H} aria-label="Groups of documents">${put.map(({ t, r, x, y }) => {
      const words = t.name.split(", "), strong = apart(t) / most > .62
      return html`<g class=${`${on === t.id ? "on" : ""} ${strong ? "strong" : ""}`} aria-pressed=${on === t.id} ...${pressed(t.name, () => onPick(t.id))} ...${tip(t.name, plural(t.documents, "document"), `${number(t.measures.separation)} apart`)}><circle cx=${x} cy=${y} r=${r} style=${{ fill: shade(apart(t) / most) }}/>
        <text class="n" x=${x} y=${y - 7} text-anchor="middle">${t.documents}</text>${words.slice(0, 2).map((w, i) => html`<text x=${x} y=${y + 8 + i * 14} text-anchor="middle">${fit(w, r * 1.75, 6.6)}</text>`)}</g>`
    })}</svg>`}${box}<${Shades} label="How clearly it stands apart" from="Runs into others" to="Clearly apart"/></div>`
}

const ADVICE = { ADVICE_SPLIT: "Split", ADVICE_JOIN: "Join", ADVICE_MISFIT: "Look at", ADVICE_RENAME: "Rename" }
// How many documents, wordings and groups there are, each as long as its number.
function Came({ d }) {
  const wordings = d.patterns + d.loose, rows = [[d.documents, "documents", ""], [wordings, "different wordings", `${d.patterns} repeated, ${d.loose} that stand alone`], [d.topics.length, "groups", "of wordings that use the same words"]]
  return html`<h3>How they came about</h3><ol class="pl-came">${rows.map(([n, what, more], i) => html`<li><i class=${`step${i}`} style=${{ width: `${Math.max(3, n / d.documents * 100)}%` }}></i><span><b>${many(n)}</b> ${what}</span>${more && html`<span class="small dim">${more}</span>`}</li>`)}</ol>`
}
const Change = ({ check, query }) => check.suggestions?.length > 0 && html`<h3>What Argus would change</h3><ul class="pl-advice">${check.suggestions.slice(0, 4).map(x => html`<li><a class="link" href=${href("clusters", x.id, { by: "words", ...query, on: "" })}>${ADVICE[x.advice] || "Look at"} “${x.name.split(", ").slice(0, 2).join(", ")}”</a><span class="small dim">${x.why}</span></li>`)}</ul>${check.suggestions.length > 4 && html`<p class="small dim">${check.suggestions.length - 4} more</p>`}`

// What is said about the groups: the one that stands clearest apart, and the one that runs into the others.
function saidOf(d) {
  const by = [...d.topics].sort((a, b) => b.measures.separation - a.measures.separation), first = by[0], last = by.at(-1)
  if (by.length < 2) return `${plural(d.documents, "document")} are one group.`
  return `${plural(d.documents, "document")} fall into ${by.length} groups. “${titleOf(first).split(", ").slice(0, 2).join(", ")}” stands clearest apart. The ${last.documents} of “${titleOf(last).split(", ").slice(0, 2).join(", ")}” have the least in common.`
}

export function GroupsView({ query }) {
  const { state, s } = useSettings(), view = ownView(query), found = useData(() => loadGroups(view), [JSON.stringify(view)]), set = more => goQuietly("grouping", null, { ...query, ...more }), x = stage("groups")
  return html`<${Loading} state=${state}>${() => html`<${Loading} state=${found}>${({ d, map, levels, check }) => html`<${Frame} title="Groups of documents" lede="Which documents are alike, how clearly the groups stand apart, and what decides both." s=${s} label="Groups" actions=${html`<a class="btn" href=${href("levels", null, query)}>From few to many</a><a class="btn primary" href=${href("clusters", null, { by: "words", ...query, on: "" })}>Open the clusters</a>`}
      side=${html`<h2>Groups</h2><p class="dim">What counts as alike, and how finely</p><div class="pl-set"><label class="pl-pick"><span>Group by</span><select class="field" name="by" value=${query.by || "words"} onChange=${e => set({ by: e.target.value, topics: "", on: "" })}>${Object.entries(WAYS).map(([id, text]) => html`<option value=${id} disabled=${id === "meaning" && !d.can_read_meaning}>${text}${id === "meaning" && !d.can_read_meaning ? ", needs a model" : ""}</option>`)}</select></label></div>
        ${levels.trials?.length > 1 && html`<h3>Number of groups</h3><${Curve} points=${levels.trials.map(t => [t.topics, t.separation])} mark=${{ [levels.suggested]: "Suggested" }} on=${d.view.topics} height=${150} label="How clearly they stand apart" tell=${n => `${n} groups`} onPick=${n => set({ topics: n === levels.suggested ? "" : n, on: "" })}/><p class="small dim">How clearly they stand apart. Press a number to see it.</p>`}
        <h3>Same wording</h3><div class="pl-set"><${LimitDial} view=${d.view} set=${set}/><${Dial} name="min" label="Smallest group of one wording" value=${d.view.min_size} min="2" max="10" step="1" show=${v => plural(v, "document")} onSet=${v => set({ min: v })}/></div>
        <h3>How they are found</h3><div class="pl-set">${x.knobs.map(p => html`<${Knob} s=${s} path=${p} key=${p}/>`)}</div><${Saved}/>
        <h3>Help from a model</h3><div class="pl-set">${x.also.map(part => html`<${DoneBy} s=${s} part=${part} label=${part.label} key=${part.path}/>`)}</div><div class="row pl-do"><${ToStandard} s=${s} paths=${x.knobs}/></div>`}>
      <${Says} n=${number(d.topic_measures?.separation)} of="apart, where 1 is the most">${saidOf(d)}<//>
      <div class="pl-two"><div><b>Near means alike, large means many documents</b><${Bubbles} spots=${map.spots} on=${query.on} onPick=${id => set({ on: id === query.on ? "" : id })}/><${OfGroup} t=${d.topics.find(t => t.id === query.on)} d=${d} query=${query}/></div>
        <div><${Came} d=${d}/><${Change} check=${check} query=${query}/></div></div><//>`}<//>`}<//>`
}
// The group that is picked on the map, in a few lines.
const OfGroup = ({ t, d, query }) => t ? html`<div class="pl-of"><h3>${titleOf(t)}</h3><p>${plural(t.documents, "document")} in ${plural(t.patterns.length, "repeated wording")} and ${t.loose} alone. It is ${number(t.measures.gap)} from the nearest group, and its documents are ${number(t.measures.spread)} from its middle.</p>
    <div class="row"><a class="btn sm" href=${href("clusters", t.id, { by: "words", ...query, on: "" })}>Open it</a>${t.patterns[0] && html`<a class="btn sm" href=${href("wording", t.patterns[0].id, query.distance ? { distance: query.distance } : {})}>Look inside its largest wording</a>`}</div></div>` : html`<p class="small dim pl-key">${d.topics.length > 1 ? "Press a group to see what is in it." : ""}</p>`

// ---- from few to many -----------------------------------------------------------------------------------------------
export function LevelsView({ query }) {
  const { state, s } = useSettings(), view = { ...ownView(query), topics: 0 }, found = useData(() => call("GetClusterLevels", { view }), [JSON.stringify(view)]), set = more => goQuietly("levels", null, { ...query, ...more })
  return html`<${Loading} state=${state}>${() => html`<${Loading} state=${found}>${d => {
    const now = +query.topics || d.suggested, near = d.levels.reduce((best, l, i) => Math.abs(l.topics - now) < Math.abs(d.levels[best].topics - now) ? i : best, 0), level = d.levels[near], apart = Object.fromEntries(d.trials.map(t => [t.topics, t.separation]))
    const [l, i] = (query.on || "").split(".").map(Number), group = query.on && d.levels[l]?.groups[i], ways = side => d.flows.filter(f => side < 0 ? f.level === l - 1 && f.to === i : f.level === l && f.from === i).sort((a, b) => b.documents - a.documents)
    const biggest = Math.max(...level.groups.map(g => g.documents)), all = level.groups.reduce((n, g) => n + g.documents, 0)
    return html`<${Frame} title="From few to many" lede="The same documents in few groups and in many. Follow a group to see where it divides, and pick the number that makes sense to you." s=${s} label="Number of groups" open=${!!group} onClose=${() => set({ on: "" })} actions=${html`<a class="btn primary" href=${href("grouping", null, { ...query, topics: level.topics, on: "" })}>See ${level.topics} groups on the map</a>`}
      side=${html`<h2>Number of groups</h2><p class="dim">Choose where the groups make sense to you</p><div role="radiogroup" aria-label="Number of groups" class="pl-numbers">${d.levels.map((v, k) => html`<label class=${k === near ? "on" : ""}><input type="radio" name="topics" checked=${k === near} onChange=${() => set({ topics: v.topics })}/><b class="num">${v.topics}</b><span class="dim">${v.topics === d.suggested ? "suggested, " : ""}${apart[v.topics] != null ? `${number(apart[v.topics])} apart` : k ? "fine" : "broad"}</span></label>`)}</div>
        ${group ? html`<h3>${group.name}</h3><p>${plural(group.documents, "document")} when there are ${d.levels[l].topics} groups.</p>${[[-1, "They come from", l > 0], [1, "They go to", l < d.levels.length - 1]].map(([side, head, there]) => there && html`<table class="pl-table"><thead><tr><th>${head}</th><th>Documents</th></tr></thead><tbody>${ways(side).map(f => html`<tr><th scope="row"><button type="button" class="link" onClick=${() => set({ on: side < 0 ? `${l - 1}.${f.from}` : `${l + 1}.${f.to}` })}>${side < 0 ? d.levels[l - 1].groups[f.from].name : d.levels[l + 1].groups[f.to].name}</button></th><td class="num">${f.documents}</td></tr>`)}</tbody></table>`)}` : html`<p class="dim">Press a bar to follow a group from one number to the next.</p>`}
        <h3>How they are found</h3><div class="pl-set">${["restarts", "small"].map(k => html`<${Knob} s=${s} path=${KNOB("topics", k)} key=${k}/>`)}</div><${Saved}/>`}>
      <${Says} n=${plural(level.topics, "group")} of=${level.topics === d.suggested ? "what Argus suggests" : `Argus suggests ${d.suggested}`}>With ${level.topics} groups the largest has ${biggest} of the ${all} documents. ${level.topics === d.suggested ? "They stand clearest apart at this number." : level.topics < d.suggested ? "More groups would stand clearer apart." : "Finer than this, groups start to run into each other."}<//>
      <div class="pl-scroll"><div class="pl-flow"><${Flow} columns=${d.levels.map(v => v.groups.map(g => ({ name: g.name, total: g.documents })))} flows=${d.flows.map(f => ({ level: f.level, from: f.from, to: f.to, n: f.documents }))} heads=${d.levels.map(v => `${v.topics} groups`)} on=${near} onPick=${k => set({ topics: d.levels[k].topics })} group=${group ? [l, i] : null} onGroup=${g => set({ on: g.join(".") === query.on ? "" : g.join(".") })}/></div></div>
      <p class="small dim pl-key">A band is as thick as the documents that move along it.</p><//>`
  }}<//>`}<//>`
}

// ---- inside a group -------------------------------------------------------------------------------------------------
const LIMITS = [.2, .4, .6, .8]
const allWordings = d => d.topics.flatMap(t => t.patterns)
const loadWordings = async view => {
  const d = await call("GetClusters", { view })
  return { view: d.view, list: allWordings(d).sort((a, b) => b.documents - a.documents) }
}
// The wordings as leaves of a tree, in an order in which no two lines cross, and where each line starts and ends.
function treeOf(wordings, joins) {
  const sets = wordings.map((_, i) => [i]), at = i => sets.findIndex(x => x.includes(i)), made = []
  for (const j of joins) {
    const a = sets[at(j.a)], b = sets[at(j.b)]
    made.push({ a, b, distance: j.distance })
    sets.splice(sets.indexOf(a), 1)
    sets[sets.indexOf(b)] = [...b, ...a]
  }
  const order = sets.flat(), y = i => order.indexOf(i), mid = new Map(wordings.map((_, i) => [String(i), { x: 0, y: y(i) }]))
  return { order, lines: made.map(m => {
    const p = mid.get(String(m.a)), q = mid.get(String(m.b)), own = { x: m.distance, y: (p.y + q.y) / 2 }
    mid.set(String([...m.b, ...m.a]), own)
    return { p, q, x: m.distance }
  }) }
}

// Two lines meet as far to the right as their texts differ. What meets before the limit is one wording.
function Tree({ c, limit }) {
  const { order, lines } = treeOf(c.wordings, c.joins), TALL = 34, high = order.length * TALL, x = d => 372 + d * 560, y = i => i * TALL + TALL / 2 + 26
  return html`<div class="pl-scroll"><div class="pl-tree" style=${{ height: `${high + 60}px` }}><svg width="984" height=${high + 60} viewBox=${`0 0 984 ${high + 60}`} role="img" aria-label=${`${order.length} wordings and how far apart they are`}><rect class="same" x=${x(0)} y="26" width=${x(limit) - x(0)} height=${high}/>
      ${[0, .2, .4, .6, .8, 1].map(v => html`<path class="grid" d=${`M${x(v)} 26V${26 + high}`}/><text x=${x(v)} y=${high + 46} text-anchor="middle">${v === 0 ? "Same" : v === 1 ? "Nothing alike" : v}</text>`)}
      ${lines.map(l => html`<path class=${`join ${l.x <= limit ? "in" : ""}`} d=${`M${x(l.p.x)} ${y(l.p.y)}H${x(l.x)}V${y(l.q.y)}H${x(l.q.x)}`}/>`)}<path class="limit" d=${`M${x(limit)} 20V${26 + high}`}/><text class="strong" x=${x(limit)} y="14" text-anchor="middle">The limit, ${limit.toFixed(2)}</text></svg>
    ${order.map((i, k) => html`<a class=${`pl-leaf ${c.wordings[i].inside ? "on" : ""}`} href=${href("sources", c.wordings[i].document_id)} style=${{ top: `${y(k) - 15}px` }}><span>${c.wordings[i].title || "Untitled"}</span><span class="dim small">${c.wordings[i].date || ""}</span><b class="num">${c.wordings[i].documents}</b></a>`)}</div></div>`
}

export function WordingView({ id, query }) {
  const { state, s } = useSettings(), view = ownView(query), list = useData(() => loadWordings(view), [JSON.stringify(view)]), set = more => goQuietly("wording", id, { ...query, ...more }), open = list.data?.list.some(p => p.id === id) ? id : list.data?.list[0]?.id
  const found = useData(() => open ? call("GetCluster", { view, id: open }) : Promise.resolve(null), [open, JSON.stringify(view)]), others = useData(() => Promise.all(LIMITS.map(distance => call("GetClusters", { view: { ...view, distance } }).then(d => [distance, d.patterns, d.loose]))), [JSON.stringify({ ...view, distance: 0 })])
  const c = found.data, limit = list.data?.view.distance || .4, paths = ["alike", "varied", "words"].map(k => KNOB("patterns", k))
  return html`<${Loading} state=${state}>${() => html`<${Frame} title="Inside a group" lede="When two texts count as one wording: how far apart they are, where the limit is, and what differs between them." s=${s} label="Same wording" actions=${open && html`<a class="btn primary" href=${href("clusters", open, { by: "words", ...query })}>Show its documents</a>`}
      side=${c && html`<h2>${c.pin?.name || "Same wording"}</h2><p class="dim">${c.pin ? "A kept group. New documents that say the same join it by themselves." : "Texts that say the same, but for some places"}</p>
        <div class="pl-set"><${LimitDial} view=${list.data.view} set=${set}/></div>
        ${others.data && html`<table class="pl-table"><thead><tr><th>Limit</th><th>Repeated</th><th>Alone</th></tr></thead><tbody>${others.data.map(([v, n, loose]) => html`<tr class=${Math.abs(v - limit) < .01 ? "on" : ""}><th scope="row"><button type="button" class="link" onClick=${() => set({ distance: v })}>${v.toFixed(1)}</button></th><td>${plural(n, "wording")}</td><td>${loose}</td></tr>`)}</tbody></table>`}
        <h3>What counts as a gap</h3><div class="pl-set">${paths.map(p => html`<${Knob} s=${s} path=${p} key=${p}/>`)}</div><${Saved}/>
        <h3>Where “${KNOBS[paths[0]].label}” comes from</h3><${Ladder} s=${s} path=${paths[0]}/><div class="row pl-do"><${ToStandard} s=${s} paths=${paths}/></div>`}>
    ${list.data && !list.data.list.length ? html`<${Empty} title="No wording comes twice">No two documents are close enough to count as one wording. Let them differ by more.<//>` : html`<label class="find pl-ask"><span class="sr">Wording</span><select class="field" name="wording" value=${open || ""} onChange=${e => go("wording", e.target.value, query)}>${(list.data?.list || []).map(p => html`<option value=${p.id}>${p.name}, ${plural(p.documents, "document")}</option>`)}</select></label>
      <${Loading} state=${found}>${() => c && html`<${Says} n=${plural(c.documents, "document")} of=${c.listed[0]?.date || ""}>${insideSaid(c, limit)}<//>
        ${c.joins.length > 0 && html`<h3>When texts become one</h3><p class="small dim">The further right two lines meet, the more their words differ. Strong lines are in this wording, and the number is how many documents say it that way.</p><${Tree} c=${c} limit=${limit}/>`}
        <div class="pl-example"><${Example} c=${c}/></div>`}<//>`}<//>`}<//>`
}
function insideSaid(c, limit) {
  const own = c.wordings.filter(w => w.inside).length, next = c.joins.map(j => j.distance).filter(d => d > limit).sort((a, b) => a - b)[0], last = Math.max(0, ...c.joins.map(j => j.distance).filter(d => d <= limit))
  const how = own > 1 ? `${own} versions of one text count as one wording, because they differ by ${number(last)} at most and the limit is ${number(limit)}.` : "These documents say the same, but for the places marked below."
  return `${how}${next ? ` The next text like it is ${number(next)} away.` : ""}`
}

// ---- subjects -------------------------------------------------------------------------------------------------------
const loadSubjects = async id => {
  const { taxonomies = [] } = await taxCall("ListTaxonomies"), open = taxonomies.find(t => t.id === id) || taxonomies[0]
  return { list: taxonomies, t: open && await taxCall("GetTaxonomy", { id: open.id }) }
}
const UPKEEP = { UPKEEP_AUTO: "Argus changes what is sure, and suggests the rest", UPKEEP_SUGGEST: "Argus only suggests", UPKEEP_OFF: "It stays as it is" }
const under = (t, id) => t.subjects.filter(x => (x.parent_id || "") === id).sort((a, b) => b.documents_below - a.documents_below)
const leaves = (t, x) => under(t, x.id).length ? under(t, x.id).flatMap(k => leaves(t, k)) : [x]
const YEARLY = { EVERY_YEAR: d => d.slice(0, 4) }

// The tree from left to right, and beside each subject how many of its documents came in each year.
function Filed({ t }) {
  const [tip, box] = useTip(), rows = under(t, "").flatMap(top => leaves(t, top).map((x, i, all) => ({ top, x, first: !i, n: all.length, own: x.id === top.id }))), most = Math.max(1, ...rows.flatMap(r => r.x.per_period || [])), say = YEARLY[t.every] || (d => d.slice(0, 7)), ps = t.periods || []
  const tall = n => `${Math.max(3, 2.5 + n / Math.max(1, t.documents) * 18)}rem`
  return html`<div class="pl-scroll pic"><table class="pl-subjects"><thead><tr><th>Broad</th><th>Narrow</th><th>Found by</th>${ps.map(p => html`<th class="num">${say(p)}</th>`)}</tr></thead><tbody>${rows.map(({ top, x, first, n, own }) => html`<tr class=${first ? "first" : ""} style=${{ height: tall(x.documents_below) }}>
      ${first && html`<th scope="rowgroup" rowspan=${n} class="top"><a href=${href("taxonomies", t.id, { on: top.id })}><b>${top.label}</b><span>${plural(top.documents_below, "document")}</span></a></th>`}
      <th scope="row" class=${x.documents_below ? "" : "none"}>${own ? html`<span class="dim">Not divided</span>` : html`<a href=${href("taxonomies", t.id, { on: x.id })}><b>${x.label}</b><span>${x.documents_below ? plural(x.documents_below, "document") : "Nothing filed yet"}</span></a>`}</th>
      <td class="small dim words">${(x.words || []).slice(0, 4).map(w => w.text).join(", ")}</td>${ps.map((p, i) => {
        const c = x.per_period?.[i] || 0
        return html`<td class=${`cell ${c / most > .62 ? "strong" : ""}`} style=${c ? { background: shade(c / most) } : {}} ...${tip(x.label, plural(c, "document"), say(p))}>${c > 0 && html`<span class="num">${c}</span>`}</td>`
      })}</tr>`)}</tbody></table>${box}</div>`
}

export function SubjectsView({ id }) {
  const { state, s } = useSettings(), found = useData(() => loadSubjects(id), [id]), x = stage("subjects"), parts = [["1. Draft the tree", "taxonomy_build"], ["2. File the documents", "taxonomy_filing"], ["3. Keep it in shape", "taxonomy_upkeep"]]
  const sets = part => Object.keys(KNOBS).filter(p => p.startsWith(`algorithms.${part}.`)), does = { taxonomy_build: [x.by, "From"], taxonomy_filing: [x.also[0], x.also[0].label] }
  return html`<${Loading} state=${state}>${() => html`<${Loading} state=${found}>${({ list, t }) => {
    const empty = t ? t.subjects.filter(k => !k.documents_below).map(k => `“${k.label}”`) : []
    return html`<${Frame} title="Subjects" lede="A tree of subjects, what is filed under each, and how the tree is made, filled and kept." s=${s} label="How it is kept" actions=${t && html`<a class="btn primary" href=${href("taxonomies", t.id)}>Open the taxonomy</a>`}
      side=${html`<h2>Subjects</h2><p class="dim">How the tree is made, filled and kept</p>${parts.map(([head, part]) => html`<h3>${head}</h3><div class="pl-set">${does[part] && html`<${DoneBy} s=${s} part=${does[part][0]} label=${does[part][1]}/>`}${sets(part).map(p => html`<${Knob} s=${s} path=${p} key=${p}/>`)}</div>`)}
        ${t && html`<p class="small dim">${UPKEEP[t.upkeep] || ""}. What a person placed is never moved.</p><h3>How good it is</h3><table class="pl-table"><tbody><tr><th scope="row">Filed</th><td>${many(t.filed)} of ${many(t.documents)}</td></tr><tr><th scope="row">In more than one broad subject</th><td>${Math.round((t.measures?.in_many || 0) * t.documents)}</td></tr><tr><th scope="row">In the largest subject</th><td>${Math.round((t.measures?.largest || 0) * 100)}%</td></tr><tr><th scope="row">Changes that wait for you</th><td>${t.suggestions || 0}</td></tr></tbody></table>`}
        <div class="row pl-do"><${ToStandard} s=${s} paths=${parts.flatMap(([, part]) => sets(part))}/></div>`}>
      ${t ? html`${list.length > 1 && html`<label class="find pl-ask"><span class="sr">Taxonomy</span><select class="field" name="taxonomy" value=${t.id} onChange=${e => go("subjects", e.target.value)}>${list.map(k => html`<option value=${k.id}>${k.name}</option>`)}</select></label>`}
        <${Says} n=${t.name} of=${`${plural(t.subjects.length, "subject")}, ${plural(t.measures?.levels || 1, "level")}`}>${t.filed === t.documents ? `All ${many(t.documents)} documents have a place.` : `${many(t.documents - t.filed)} of ${many(t.documents)} documents fit nowhere yet.`} ${empty.length ? `${empty.join(" and ")} ${empty.length === 1 ? "is" : "are"} still empty.` : ""}<//>
        <${Filed} t=${t}/><${Shades} label="Documents in a year" from="few" to="many"/>` : html`<${Empty} title="There is no tree yet"><p>A tree of subjects is drafted from the groups of your documents. <a class="link" href=${href("taxonomies")}>Make one</a></p><//>`}<//>`
  }}<//>`}<//>`
}

// ---- same or different ----------------------------------------------------------------------------------------------
const NAME = KNOB("resolution", "merge_name"), SHARED = KNOB("resolution", "merge_context"), ASK = KNOB("resolution", "suggest")
// What happens to a pair, as Resolver.Decision of the service says it. `auto` is whether Argus joins by itself.
function decided(x, { name, shared, ask, auto }) {
  if (x.score < ask && !x.key_equal) return "apart"
  if (x.vetoes.length) return x.key_equal || x.name >= .9 && x.context >= shared ? "ask" : "apart"
  return auto && (x.key_equal || x.name >= name && x.context >= shared) ? "join" : "ask"
}
const DOES = { join: "Joined by itself", ask: "A person decides", apart: "Left apart" }
const cap = t => t.charAt(0).toUpperCase() + t.slice(1)

// Each pair of names as a dot: how alike the names are, and how much the two share. Pairs on one place are one dot. The fields say what happens there.
function Plane({ rows, limits, on, onPick }) {
  const [tip, box] = useTip(), W = 620, H = 430, x = v => 52 + (Math.max(.3, v) - .3) / .7 * (W - 72), y = v => 20 + (1 - v) * (H - 70), places = Object.values(Object.groupBy(rows, r => `${r.name.toFixed(2)} ${r.context.toFixed(2)}`))
  const line = v => Math.max(0, Math.min(1, (limits.ask - .6 * v) / .4)), all = Array.from({ length: 36 }, (_, i) => .3 + i * .02)
  return html`<div class="pl-scroll pic"><svg class="pl-plane" width=${W} height=${H} viewBox=${`0 0 ${W} ${H}`} aria-label="Pairs of names"><rect class="apart" x=${x(.3)} y=${y(1)} width=${x(1) - x(.3)} height=${y(0) - y(1)}/>
      <path class="ask" d=${`M${x(1)} ${y(1)}H${x(.3)}V${y(line(.3))}${all.map(v => `L${x(v)} ${y(line(v))}`).join("")}Z`}/>${limits.auto && html`<rect class="join" x=${x(limits.name)} y=${y(1)} width=${x(1) - x(limits.name)} height=${y(limits.shared) - y(1)}/>`}
      ${[0, .5, 1].map(v => html`<text x="44" y=${y(v) + 4} text-anchor="end">${v * 100}%</text>`)}${[.4, .6, .8, 1].map(v => html`<text x=${x(v)} y=${H - 32} text-anchor=${v === 1 ? "end" : "middle"}>${v * 100}%</text>`)}<text class="strong" x=${(x(.3) + x(1)) / 2} y=${H - 10} text-anchor="middle">How alike the names are</text>
      <text class="strong" transform=${`translate(12 ${(y(0) + y(1)) / 2}) rotate(-90)`} text-anchor="middle">How much they share</text>
      <text class="asks" x=${x(.3) + 10} y=${y(1) + 22}>A person decides</text>${limits.auto && html`<text class="joins" x=${x(1) - 8} y=${y(1) + 22} text-anchor="end">Joined</text>`}<text x=${x(.3) + 10} y=${y(0) - 12}>Left apart</text>
      ${places.map(list => {
        const at = list.findIndex(r => r.id === on), r = list[Math.max(0, at)], what = decided(r, limits), next = list[(at + 1) % list.length], more = list.length > 1
        return html`<g class=${`pair ${what} ${at >= 0 ? "on" : ""}`} role="button" tabindex="0" aria-label=${more ? `${list.length} pairs, such as ${r.names.join(" and ")}` : r.names.join(" and ")} aria-pressed=${at >= 0} onClick=${() => onPick(next.id)} onKeyDown=${e => e.key === "Enter" && onPick(next.id)} ...${tip(r.names[0], r.names[1], more ? `One of ${list.length} pairs here. Press for the next.` : DOES[what])}><circle class="hit" cx=${x(r.name)} cy=${y(r.context)} r="14"/><circle cx=${x(r.name)} cy=${y(r.context)} r=${more ? 11 : at >= 0 ? 9 : 7}/>${more && html`<text x=${x(r.name)} y=${y(r.context) + 4} text-anchor="middle">${list.length}</text>`}</g>`
      })}</svg>${box}</div>`
}

function WhyPair({ r, limits, reload }) {
  const [busy, run] = useBusy(), what = decided(r, limits), to = (method, body, done) => () => run(() => act(() => knowledgeCall(method, body), done)).then(x => x && reload())
  return html`<div class="pl-why"><h3>${r.names[0]}<br/>${r.names[1]}</h3><p><b class="num">${r.score.toFixed(2)}</b> ${DOES[what].toLowerCase()}</p><p class="small">Names, ${Math.round(r.name * 100)}% alike</p><${Share} share=${r.name} beside=${limits.name} label="How alike the names are, and the limit"/><p class="small dim">${cap(r.name_reason || "By their spelling")}</p>
    <p class="small">Shared, ${Math.round(r.context * 100)}%</p><${Share} share=${r.context} beside=${limits.shared} label="How much they share, and the limit"/><p class="small dim">${[...r.shared_facts || [], ...(r.shared_company || []).slice(0, 3)].join(", ") || "They share nothing"}</p>
    ${r.vetoes.length ? html`<p class="small"><b>What speaks against it</b></p><ul class="pl-bad small">${r.vetoes.map(v => html`<li>${cap(v)}</li>`)}</ul>` : html`<p class="small"><b>Nothing speaks against it</b></p>`}
    ${can("curate") && html`<div class="row"><button type="button" class="btn sm primary" disabled=${busy} onClick=${to("MergeEntities", { target: r.b, sources: [r.a] }, `Merged “${r.names[0]}” into “${r.names[1]}”`)}>They are one</button><button type="button" class="btn sm" disabled=${busy} onClick=${to("KeepEntitiesApart", { a: r.a, b: r.b }, "Noted. The agents will keep these two apart.")}>Keep apart</button></div>`}</div>`
}

// What moving the limit of the names would do to the pairs of today.
const IfNames = ({ s, rows, limits }) => {
  const now = limits.name, list = [...new Set([.7, .75, .8, .85, .9, .95, now])].filter(v => Math.abs(v - now) < .11).sort(), count = (v, what) => rows.filter(r => decided(r, { ...limits, name: v }) === what).length
  return html`<table class="pl-table"><tbody>${list.map(v => html`<tr class=${v === now ? "on" : ""}><th scope="row"><button type="button" class="link" onClick=${() => s.put(NAME, v)}>${Math.round(v * 100)}%</button>${v === now ? ", as it is" : ""}</th><td>${count(v, "join")} joined</td><td>${count(v, "ask")} to decide</td></tr>`)}</tbody></table>`
}

export function SameView({ query }) {
  const { state, s } = useSettings(), found = useData(() => knowledgeCall("ListCandidates", { from: .3 }).then(d => (d.items || []).map(r => ({ ...r, vetoes: r.vetoes || [], id: `${r.a}.${r.b}` }))), []), rows = found.data || [], x = stage("tidy")
  const limits = s && { name: s.get(NAME), shared: s.get(SHARED), ask: s.get(ASK), auto: s.get("knowledge.resolution") === "auto" }, r = rows.find(k => k.id === query.on) || rows[0], waits = s ? rows.filter(k => decided(k, limits) === "ask") : []
  return html`<${Loading} state=${state}>${() => html`<${Frame} title="Same or different" lede="Which two names are one thing. It takes names that are alike and things that they share, and one reason against it is enough to stop." s=${s} label="When two become one" actions=${html`<a class="btn" href=${href("review", null, { kind: "merges" })}>Review</a>`}
      side=${html`<h2>Same or different</h2><p class="dim">When two names become one thing</p><div class="pl-set"><${Knob} s=${s} path="knowledge.resolution"/></div><h3>Joins by itself</h3><div class="pl-set">${[NAME, SHARED].map(p => html`<${Knob} s=${s} path=${p} key=${p}/>`)}</div><h3>Asks a person</h3><div class="pl-set"><${Knob} s=${s} path=${ASK}/></div>
        <h3>If you move “${KNOBS[NAME].label}”</h3><${IfNames} s=${s} rows=${rows} limits=${limits}/><h3>Names that vary too much</h3><div class="pl-set"><${Knob} s=${s} path=${KNOB("resolution", "max_block")}/></div>
        <h3>Ends old facts</h3><div class="pl-set"><${DoneBy} s=${s} part=${x.also[0]} label="Done by"/></div><h3>Where “${KNOBS[NAME].label}” comes from</h3><${Ladder} s=${s} path=${NAME}/><div class="row pl-do"><${ToStandard} s=${s} paths=${x.knobs}/></div>`}>
    <${Loading} state=${found}>${() => rows.length ? html`<${Says} n=${`${waits.length} to decide`} of=${`${plural(rows.length, "pair")} compared closely`}>${waits.length ? `“${waits[0].names[1]}” and “${waits[0].names[0]}” have names that are ${Math.round(waits[0].name * 100)}% alike, and share ${Math.round(waits[0].context * 100)}% of what is known. ${!limits.auto ? "Argus does not join by itself, so" : waits[0].name < limits.name ? `The limit for names is ${Math.round(limits.name * 100)}%, so` : "So"} a person is asked.` : "No pair waits for a person."}<//>
        <div class="pl-two wide"><${Plane} rows=${rows} limits=${limits} on=${r?.id} onPick=${id => goQuietly("same", null, { on: id })}/><${WhyPair} r=${r} limits=${limits} reload=${found.reload}/></div>
        <ol class="pl-rules small"><li>Only names with a word or a key in common are compared</li><li>The name counts 60%, and what they share 40%</li><li>A different number or value stops a join</li><li>Every join can be taken back</li></ol>` : html`<${Empty} title="No two names are close">Every name in the graph stands for itself.<//>`}<//><//>`}<//>`
}
