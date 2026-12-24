// Makes each interactive part an element, <argus-year> and so on, that a page can hold.
import { hydrate, render } from "preact"
import { Ask } from "./ask.js"
import { Clocks } from "./clocks.js"
import { Dispute } from "./dispute.js"
import { html } from "./story.js"
import { Year } from "./year.js"

for (const [name, Part] of Object.entries({ year: Year, ask: Ask, dispute: Dispute, clocks: Clocks }))
  customElements.define(`argus-${name}`, class extends HTMLElement {
    connectedCallback() {
      if (this.dataset.ready) return
      this.dataset.ready = "1"
      const make = this.firstElementChild ? hydrate : render
      make(html`<${Part}/>`, this)
    }
  })
