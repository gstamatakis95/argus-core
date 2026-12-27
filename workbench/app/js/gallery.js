// Every shared part on one page, with the rule for it. Open #/parts. docs/pages/design.html explains the rules at length.
import { html, act, toast, Empty, Skeleton, Status, StatusFilter, Menu, STATUSES, Conf, Pager } from "./ui.js"
import { PageHead, KeysButton, askFirst, askText, useKeys } from "./parts.js"

const Part = ({ name, rule, children }) => html`<section class="panel"><header><h2>${name}</h2></header><div class="body stack"><p class="dim">${rule}</p><div class="row">${children}</div></div></section>`
const say = async question => {
  const answer = await question
  toast(answer ? `Answered: ${answer === true ? "yes" : answer}` : "Cancelled")
}

export function PartsView() {
  useKeys([[["j"], "Only an example", () => toast("You pressed j")]])
  return html`<div>
    <${PageHead} title="Parts" lede="What every screen is built from. Use one of these before you make a new one."><button class="btn" onClick=${() => toast("The second action")}>Second action</button><button class="btn primary" onClick=${() => toast("The main action")}>Main action</button><//>
    <div class="grid2">
      <${Part} name="Buttons" rule="One main button in a view. The rest are plain, and what throws something away is red."><button class="btn primary">Accept</button><button class="btn">Edit</button><button class="btn danger">Reject</button><button class="btn quiet">Cancel</button><button class="btn sm">Small, in a list</button><button class="btn" disabled>Not now</button><//>
      <${Part} name="Status" rule="The same four marks everywhere, with a word beside them.">${STATUSES.map(s => html`<${Status} status=${s}/>`)}<${Conf} value=${0.62}/><${Conf} value=${0.93}/><//>
      <${Part} name="Filters" rule="Filters stand above the list, in one row, and stay in the address."><${StatusFilter} value="UNREVIEWED" counts=${{ UNREVIEWED: 12, ACCEPTED: 30 }} onChange=${() => {}}/><//>
      <${Part} name="Menu" rule="For actions that are needed now and then."><${Menu} left button=${(open, toggle) => html`<button class="btn" aria-haspopup="menu" aria-expanded=${open} onClick=${toggle}>More</button>`}><button class="plain" role="menuitem">Export</button><button class="plain" role="menuitem">Rename</button><//><//>
      <${Part} name="Messages" rule="Say what happened in a few words. A change that can be undone offers Undo.">
        <button class="btn" onClick=${() => toast("Accepted", false, () => act(async () => ({}), "Undone"))}>With Undo</button><button class="btn" onClick=${() => toast("The service did not answer", true)}>Something failed</button><//>
      <${Part} name="Questions" rule="Ask first only when it cannot be undone. The button names what happens.">
        <button class="btn" onClick=${() => say(askFirst("Delete the rule?", "Its runs go with it. This cannot be undone.", "Delete the rule"))}>Yes or no</button>
        <button class="btn" onClick=${() => say(askText("Rename the view", { label: "Name", value: "My view" }))}>A line of text</button>
        <button class="btn" onClick=${() => say(askText("Delete the namespace?", { text: "Type demo to confirm.", label: "Name", must: "demo", yes: "Delete" }))}>Type to confirm</button><//>
      <${Part} name="Keys" rule="A list that people work through has keys. The same key means the same thing on every screen."><${KeysButton}/><//>
      <${Part} name="Pages" rule="Under a list that is longer than one page."><${Pager} total=${90} offset=${40} limit=${20} noun="fact" onChange=${() => {}}/><//>
    </div>
    <div class="stack mt6"><p class="panel notice">A notice is a line above the content that says what is special about it right now.</p>
      <${Empty} title="Nothing here yet">Say what is missing and how it gets here, and offer the button that does it.<button class="btn">Add the first one</button><//>
      <${Skeleton}/></div></div>`
}
