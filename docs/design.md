# Designing the workbench

What every screen of [the workbench](workbench.md) has in common, and why. Read it before you change a screen or add one. A running workbench shows all the parts on one page, at `#/parts`.

## Five jobs

People come to the workbench with a job. Each screen serves one of five. If a new screen serves none of them, it is probably a part of a screen that exists.

<picture><source media="(max-width: 1199px)" srcset="diagrams/screens-phone.svg">
<img src="diagrams/screens.svg" alt="The screens in five groups: get data in, check it, find an answer, shape the ontology, set up the team"></picture>

| Job | How it goes | Screens |
| --- | --- | --- |
| Get data in | Drop files on any screen or connect an agent, watch them being read, look at what was found | `#/overview`, `#/sources`, `#/connect`, `#/automations` |
| Check it | See what waits for you, take the most useful fact first, decide, go on to the next one | `#/review`, `#/inbox`, `#/alerts`, `#/quality`, `#/tests`, `#/trust`, `#/history` |
| Find an answer | Ask, or search with `/`. Open the quote behind the answer. Go back to another day | `#/ask`, `#/entities`, `#/facts`, `#/graph`, `#/timeline`, `#/live`, `#/reasoner` |
| Shape the ontology | Look at the map, rename or join what is the same, match it with a standard, talk big changes over | `#/ontology`, `#/glossary`, `#/merge`, `#/standards`, `#/proposals` |
| Set up the team | Add people and agents, say who looks after what, tell the models how you speak | `#/people`, `#/guidance`, `#/discussions` |

The menu follows the order of the work and has 17 places. Screens that people go back and forth between share one place and are tabs there. Both are lists in `workbench/app/js/screens.js`, and so is the name of each screen. The search box reads the same list. One screen does one thing, and no other screen does it too. An address that no screen answers to says so.

## What a screen is made of

<picture><source media="(max-width: 1199px)" srcset="diagrams/screen-parts-phone.svg">
<img src="diagrams/screen-parts.svg" alt="The menu at the left. Tabs, header, filters and content below each other. A drawer for one thing, and a message about what just happened."></picture>

| Part | Rule | In the code |
| --- | --- | --- |
| Header | One title, at most one sentence, the main action last | `PageHead` |
| Main button | One in a view. In a list only the current row has it | `btn primary` |
| Filters | One row above the list, kept in the address | `StatusFilter`, `seg` |
| Status | The same four marks everywhere, with a word beside them | `Status`, `StatusPicker` |
| Nothing here | Says what is missing, how it gets here, and has the button that does it | `Empty` |
| Loading | Grey lines where the text will be. Nothing jumps when it arrives | `Loading`, `Skeleton` |
| Notice | A line above the content about something special right now | `panel notice` |
| Dialog | For one question or one short form. Escape closes it, and the focus goes back to where it was | `Modal`, `askFirst`, `askText` |
| Menu | For what is needed now and then | `Menu` |
| How it works | Folded, below the work. Nobody has to read it to begin | `details class="more"` |

## Act at once, or ask first

<picture><source media="(max-width: 1199px)" srcset="diagrams/act-or-ask-phone.svg">
<img src="diagrams/act-or-ask.svg" alt="If it can be undone it happens at once and the message offers Undo. If not, a dialog asks first."></picture>

A question before every step teaches people to press yes. So the workbench asks only before what cannot be undone. Everything else happens at once, and its message offers **Undo**.

- A route offers Undo when it is wrapped in `undoable` (`internal/rest`). The answer carries the header `x-argus-undo`, and the message shows the button by itself.
- The button of a dialog names what happens: "Delete the rule", never "OK".
- What deletes a whole namespace asks for its name.

## Working through a list

<picture><source media="(max-width: 1199px)" srcset="diagrams/review-flow-phone.svg">
<img src="diagrams/review-flow.svg" alt="Read the fact, decide with one key, it is saved, and the next one is the current one already."></picture>

A list that people work through has a current row and keys, from `useCursor` and `useKeys`. A key means the same on every screen, and `?` shows the keys of the one you are on.

| Key | What it does |
| --- | --- |
| `j` `k` or the arrows | Next one, one before |
| `a` `x` | Accept, reject |
| `u` | Take the decision back |
| `e` | Edit a fact, or mark an alert as done |
| `o` or enter | Open it, or its source |
| `s` | Not now |
| `/` or Ctrl K | Search, or go to a screen |
| `?` | Show the keys |

## Words

- Short, plain sentences. The label of a button is a verb with what it acts on: "Add a person".
- One name for one thing. It is a fact, never also a claim or a triple.
- A message says what happened: "Accepted". An error says what to do next.
- Headings and labels start with one capital and go on without.

## Look

- Colours, type sizes, corners and shadows are tokens at the top of `workbench/app/app.css`, each with its dark value. Colour means something: green is accepted, rose is rejected or wrong, amber needs a look, blue can be pressed.
- One typeface, Inter.
- Text is in rem, so it grows with the settings of the browser. Text inside a picture is 12 px or more.
- Every screen fits a phone of 390 px without scrolling sideways, and works with the keyboard alone.
- An inline `style` holds a width or a value that the code computes. All else is a class.

## Add a screen

1. Say which of the five jobs it serves, and add it to the table above.
2. Put it in `screens.js`: a tab of a place that exists, or, rarely, a new place.
3. Write the view with `PageHead` and the parts of `#/parts`, and name it in `VIEWS` of `main.js`.
4. Wrap its changes in `undoable`, or ask first.
5. Run `make check` and `make ui S=screens`.

## What checks this

- `go run ./tools/uistyle`, a part of `make check`, refuses questions of the browser itself, headers and dialogs made by hand, static inline styles, colours and type sizes that are no tokens, and a screen that this page does not name.
- The browser suite `screens` opens every screen on a laptop and on a phone. It looks for one title, one main button, nothing that scrolls sideways, tabs and menu that point to the right place, and dialogs that keep the focus.
