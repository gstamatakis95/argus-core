# The site

The public site of Argus: a landing page, every guide in `docs/` with search, and a live demo that runs the whole of core in the visitor's browser. It is static, so any host for files can serve it.

```bash
make site                                 # builds it into site/dist
make site PLATFORM=../argus-platform      # with the guides of argus-platform as well
make site-serve                           # shows what was built, at http://localhost:4321
make site-test                            # uses it in a browser, as a visitor would
```

It needs Go, Node 22.12 or newer and pnpm. The tests need Playwright (`NODE_PATH`).

## Change a guide

Guides stay Markdown in `docs/`, where GitHub shows them too. Nothing is written twice.

- **A new guide** gets a line in [docs/site.json](../docs/site.json), which holds the menu. `make check` fails without it. `live` names the screen of the live demo that shows the same thing.
- **An interactive part** goes where a guide says `<!-- site:clocks -->`. GitHub shows nothing there. The parts are `year`, `ask`, `dispute` and `clocks`, in `src/parts/`.
- **Links** point at files, as always. The build turns them into links between pages, or to GitHub for a file that is not a guide.
- **Diagrams** are the ones of `make diagrams`. The page picks the one that fits its width and its light or dark mode.

## How it is made

| Step | What it does |
| --- | --- |
| `scripts/sync.mjs` | Turns the guides of both repositories into pages, and into Markdown and `llms.txt` for agents (`tools/llmstxt`) |
| `scripts/live.mjs` | Compiles core to WebAssembly, puts the workbench beside it, loads the sample and records the answers that the interactive parts show |
| `astro build` | Makes the pages with [Starlight](https://starlight.astro.build), and the search index |
| `scripts/check.mjs` | Follows every link and reads the words |

The interactive parts show only what core answered during the build. When core changes its answers, the next build shows the new ones.

## The live demo

`playground/main.go` is core with a store in memory and no network. It runs in a worker of the page. The workbench is the same one that `argus serve` has, in a frame, and `playground/bridge.js` hands its requests to the worker. A visitor's files never leave the browser.

## Settings of the build

| Variable | What it does |
| --- | --- |
| `SITE_URL` | The public address, such as `https://example.org`, for link previews and the sitemap |
| `SITE_BASE` | The folder it is served from, when that is not the root |
| `ARGUS_PLATFORM` | The checkout of argus-platform, which `PLATFORM=` sets |

`node scripts/browser.mjs preview` takes the picture for link previews again, after the landing page changed.
