# Plan: the live demo on SEC EDGAR filings, with Wikipedia kept as the scoring benchmark

Status: plan only, 21 December 2026. Nothing was built and nothing was deployed. Numbers marked *measured* were measured on 21 December 2026 from this project's cloud container, at well under the SEC's rate limit, with a generic User-Agent. Numbers marked *estimate* still have to be checked in phase E1.

George agreed on 21 December 2026 to change the live demo. Wikipedia is a good test bed but a weak showcase. Wikidata already has the ontology, so schema discovery has nothing to prove, and encyclopedia prose is cleaner than the customer calls and Confluence pages this product is built for. Company filings on SEC EDGAR are public, arrive live, and their facts change and contradict each other over time. That is what the time view, the change alerts and the review queue exist for. Wikipedia and Wikidata stay as the **offline scoring benchmark** ([23](23-wikipedia-live-demo-on-cloudflare.md) keeps the slice, the time mapping and gates W1 to W4 for that).

## In short

[![Diagram: In short](diagrams/26-edgar-live-demo/01-overview.svg)](diagrams/26-edgar-live-demo/01-overview.d2)

1. **Slice: the 30 companies of the Dow Jones Industrial Average.** That's a varied set (banks, retail, pharma, tech, industrials), and reviewers know the names.
2. **Sources:**
   - the EDGAR latest-filings feed and each company's submissions list, to find new filings;
   - the filing archives, for the documents themselves;
   - XBRL company facts, for the reported numbers.
   All are free and need no account.
3. **Numbers come from XBRL with no LLM. Narrative comes from the LLM.** Revenue, earnings, share counts and segment figures are already structured, with their periods, in XBRL. The LLM reads only 8-K items, press releases, and the narrative sections of 10-K and 10-Q filings that changed since the previous filing.
4. **Transaction time is the SEC's acceptance timestamp. Valid time is the period or event date.** A later filing that reports a different value for the same period is a correction on the transaction axis. Apple alone has 431 such cases in its XBRL history (*measured*), so restatements show up in the demo on their own, and they double as ground truth.
5. **Ingestion runs on the Cloudflare edge** with the same Durable Object, Queue and R2 design as before. Only the source changes: polling the SEC replaces holding a stream open.
6. **LLM cost fits the budget.** About $0.20 backfills one quarter for the 30 companies, and live use costs about $1 a year (*estimate*, Haiku 5.5). That is well inside the roughly $3.30 left.

## 1. Sources (measured)

All requests below returned HTTP 200 from the cloud container with a generic User-Agent, on 21 December 2026.

| Source | URL pattern | What it gives | Used for |
| --- | --- | --- | --- |
| Latest filings feed | `https://www.sec.gov/cgi-bin/browse-edgar?action=getcurrent&output=atom` (up to 100 entries a page) | every new filing, all companies, within minutes of acceptance | live discovery |
| Submissions | `https://data.sec.gov/submissions/CIK##########.json` (Apple: 164 KB) | a company's recent filings: accession, form, filing date, acceptance time, 8-K item numbers, primary document | catch-up after a gap, backfill lists, the source of `accepted_at` |
| Archives | `https://www.sec.gov/Archives/edgar/data/<cik>/<accession>/` plus `index.json` | the primary document and exhibits (EX-99.1 press releases) | the text the LLM reads |
| XBRL company facts | `https://data.sec.gov/api/xbrl/companyfacts/CIK##########.json` (Apple: 3.9 MB, 520 concepts, 25,604 fact values) | every tagged number with its period, form, accession and filing date | numeric facts, restatements, ground truth |
| Daily index | `https://www.sec.gov/Archives/edgar/daily-index/<year>/QTR<n>/form.<date>.idx` | the full list of one day's filings | completeness check (gate E5) |
| Full-text search | `https://efts.sec.gov/LATEST/search-index?q=...` | search over filing text since 2001 | backfill discovery and spot checks only (it is the search behind the EDGAR web page, not a documented API) |
| Company tickers | `https://www.sec.gov/files/company_tickers.json` | ticker to CIK | building the slice |

The SEC offers a push feed (the Public Dissemination Service), but it is a paid subscription. Polling is free and fast enough: the latest-filings feed shows a filing minutes after it is accepted.

Volume, *measured*:

- One weekday (18 December 2026) had 4,620 filings in total, 239 of them 8-Ks.
- The Dow 30 filed 47,383 times in the 12 months to 21 December 2026, but 38,382 of those were bank prospectus supplements (`424B2`, mostly JPMorgan and Goldman Sachs) and 2,539 were free-writing prospectuses. They are filtered out.
- What is left for the demo per year: 412 8-Ks, 90 10-Qs, about 30 10-Ks and about 30 proxy statements. That is about **1.5 documents a day for the LLM**. On top of that come 2,781 insider-trade forms (Form 4) and about 475 ownership forms (13G), which are structured XML and parsed without an LLM.

Document sizes, *measured* (text after stripping HTML, about 4 characters a token):

| Filing | Apple | Boeing | JPMorgan |
| --- | --- | --- | --- |
| 8-K | 2k tokens | 0.8k + EX-99.1 press release | 1.5k |
| 10-Q | 24k tokens | 49k | 213k |
| 10-K | 62k tokens | 124k | 353k |

Whole 10-Ks are too big to send. Section 4 says what the LLM reads instead.

## 2. The slice and what is extracted

The Dow 30: AAPL, AMGN, AMZN, AXP, BA, CAT, CRM, CSCO, CVX, DIS, GS, HD, HON, IBM, JNJ, JPM, KO, MCD, MMM, MRK, MSFT, NKE, NVDA, PG, SHW, TRV, UNH, V, VZ, WMT. Their CIKs come from `company_tickers.json` and are kept in a committed fixture, so the slice is reproducible.

| Form | What it carries | How it is read | Example facts |
| --- | --- | --- | --- |
| 8-K items 1.01, 1.02, 2.01 | material agreements, their termination, completed acquisitions | LLM on the item text | `acquires(company, target)`, its announced and completed dates |
| 8-K item 2.02 + EX-99.1 | earnings press release, guidance | LLM for guidance and narrative; numbers cross-checked against XBRL later | `guidance(revenue, FY2027) = range` |
| 8-K item 5.02 | officers and directors joining or leaving | LLM | `holds_role(person, CFO, company)` with valid from and to |
| 8-K item 4.02 | prior financial statements can no longer be relied on | LLM, and a high-priority alert | `non_reliance(period)` |
| 8-K items 7.01, 8.01 | other announcements | LLM, gated by a short classifier pass | buybacks, dividends, product events |
| 10-Q, 10-K | numbers | XBRL loader, no LLM | `revenue[segment, period]`, `shares_outstanding[date]` |
| 10-Q, 10-K | narrative: business, risk factors, legal proceedings, MD&A | LLM on the paragraphs that changed since the company's previous filing of the same form | `risk_factor(company, topic)` added or removed; `litigation(company, case, status)` |
| DEF 14A | executives, board, pay | LLM on the tables of named executives and directors | `holds_role`, `compensation(person, year)` |
| Form 4, 13G | insider trades, large holders | XML parser, no LLM | `transaction(person, company, date, shares)`, `holds_stake(holder, company, percent)` |
| 10-K/A, 10-Q/A, 8-K/A | amendments | same readers; facts are tied to the amended accession | corrections |

Schema discovery has real work to do here. The 8-K item list gives a seed taxonomy, but people, roles, deals, litigation, guidance and risk topics have to be discovered from the text and aligned to FIBO, which the standards module already supports ([19](19-standards-alignment.md)).

## 3. Filing dates on the two time axes

[![Diagram: Filing dates on the two time axes](diagrams/26-edgar-live-demo/02-time-axes.svg)](diagrams/26-edgar-live-demo/02-time-axes.d2)

(The figures in the picture are an illustration, not Apple's numbers.)

| Axis | Source | Rule |
| --- | --- | --- |
| **Transaction time** (`tx_from`) | `acceptanceDateTime` of the filing (submissions JSON), in UTC | when the claim became public; the replay clock orders by it, so a replayed quarter rebuilds the same history |
| `ingested_at` | our clock | kept for audit and for the freshness gate, never used for "as known at" |
| **Valid time**, numbers | the XBRL period: `start` to `end` for durations, `end` alone for instants | a fiscal quarter is exactly its interval |
| **Valid time**, events | the 8-K "date of earliest event reported", or a date in the text ("effective 1 March") | the Claude time reader with the rule-based fallback ([15](15-valid-time-from-claude.md)) |
| **Valid time**, roles and states | from the event that starts them to the event that ends them | a CFO's tenure is open until a later 8-K item 5.02 closes it |

Corrections and amendments:

- A later filing that reports the **same value** for the same concept and period adds evidence to the existing version. It does not create a new one. Of Apple's 25,604 XBRL values, 7,259 periods were reported in more than one filing (*measured*). Most are the comparative columns of later reports.
- A later filing that reports a **different value** for the same concept and period is a **correction on the transaction axis**. The old version closes at the new filing's acceptance time, and the valid interval stays the same. Apple has 431 such periods (*measured*), mostly reclassifications and recasts. Those 431 cases also test gate E2.
- An **amendment** (`/A` forms) supersedes the facts it changes. Each new version cites both accessions.
- Item 4.02 (non-reliance) marks every fact from the named periods as disputed until the restated numbers arrive. The time view then shows the gap between the two filings.

## 4. Contradiction and change cases the demo shows

| Case | Where it comes from | What the product shows |
| --- | --- | --- |
| Restated or recast numbers | XBRL value changes across filings; 10-K/A | the timeline with both versions; "as known on" answers that differ; a `changed` alert |
| Guidance raised, cut or withdrawn | successive 8-K item 2.02 and 7.01 press releases | a `contradicted` alert between two guidance facts with overlapping valid time |
| Executive changes | 8-K item 5.02, proxy statements | role intervals that end and start; a watch on a company's officers |
| Deals announced, completed or terminated | 8-K items 1.01, 2.01, 1.02 | a fact whose status moves over time; an `ended` alert on termination |
| Non-reliance and restatement | 8-K item 4.02, followed by amended filings | disputed facts in the review queue, at the top through active learning ([21](21-active-learning.md)) |
| Risk factors added or dropped | diffs of 10-K item 1A year over year | new and ended `risk_factor` facts, with quotes |
| Litigation status | 10-K and 10-Q legal proceedings | `litigation` facts moving from filed to settled or dismissed |
| Insider trades around events | Form 4 next to 8-Ks | Ask: "did anyone sell before the guidance cut?", answered with cited facts on both axes |

## 5. Edge ingestion on Cloudflare

[![Diagram: Edge ingestion on Cloudflare](diagrams/26-edgar-live-demo/03-edge-ingestion.svg)](diagrams/26-edgar-live-demo/03-edge-ingestion.d2)

The hybrid from [24](24-core-and-platform.md) section 6 stays. Only the edge objects change:

| Piece | Runs on | Job |
| --- | --- | --- |
| Poller Durable Object | Cloudflare | an alarm every 60 s reads the latest-filings feed. Every 10 minutes it also reads each slice company's submissions, to catch anything the feed paged past. It keeps the last seen accession numbers in its storage |
| Pacing Durable Object | Cloudflare | one token bucket for every request to sec.gov and data.sec.gov, at 5 requests a second (half the SEC's limit). On a 403 or 429 it stops for 10 minutes, then halves the rate |
| Filing Durable Object, one per accession | Cloudflare | fetches the index, the primary document, EX-99 exhibits and the XBRL instance once; writes them to R2; sends one `SourceEvent` to the Queue. Its storage makes the fetch and the send idempotent |
| R2 | Cloudflare | raw filings by accession, so reprocessing never asks the SEC again |
| Queue | Cloudflare | pulled by the worker on AWS (HTTP pull consumer), acknowledged after commit |
| Worker | AWS k3s | the gate, the XBRL loader, the LLM passes, the EDGAR mapper in `core/` |

The per-page debounce of the Wikipedia design is not needed. A filing is final once accepted, and it gets corrected only by a new filing with its own accession.

Locally, the same Durable Objects run under `workerd` in kind. The SEC is replaced by a **mock EDGAR**, a small HTTP server that serves a recorded week of filings for the slice, committed as a fixture. That keeps local runs and CI offline and polite. A live local run is possible with `ARGUS_SEC_LIVE=1`.

## 6. SEC fair access and the User-Agent

The SEC's fair-access rules for automated access (sec.gov, "Accessing EDGAR Data"):

- **At most 10 requests a second** per client, across all SEC hosts. We use 5, through the pacing object, and spread the 30 submissions reads over the 10-minute window.
- **A User-Agent that names the requester and gives a contact address**, in the form `Company-or-project-name contact@example.org`. Requests without one are blocked.
- `Accept-Encoding: gzip, deflate`, and download only what is needed.
- No scraping of pages that have an API (we use `data.sec.gov` JSON, not the HTML browse pages, except the documented Atom feed).

How this project handles the User-Agent, given that the repository will be open source:

- The value comes from configuration: `ARGUS_SEC_USER_AGENT` (Worker variable and app setting). It is not a secret, but it is not committed with a real address either.
- The committed default is a placeholder, `argus-demo-dev contact@example.org`. The tap refuses to start in a deployed environment while the placeholder is still set, so an open-source user cannot run with someone else's contact by accident.
- For the demo, the value is a project role address, never George's personal email. Which address to use is an open question (section 9).
- Every request goes through the pacing object, never from a search fan-out or a UI action.

## 7. LLM cost against the budget

About $3.30 of the $100 LLM budget is left. Prices: Haiku 5.5 at $0.10 per million input tokens and $0.50 per million output tokens, cache reads at a tenth, and the Batch API at half price for backfill. The measured average in this repository is about 4.4k input and 1.2k output tokens per call.

| Work | Documents | Tokens in, out per document (*estimate*) | Cost |
| --- | --- | --- | --- |
| Backfill one quarter (Oct to Dec 2026): 8-Ks | about 105 | 6k, 1.2k | $0.13 |
| Backfill: 10-Q narrative diffs | about 30 | 8k, 1.5k | $0.05 |
| Backfill: 10-K narrative diffs (fiscal years ending in September, such as Apple, Disney and Visa) | about 6 | 20k, 2k | $0.02 |
| **Backfill total**, Batch API at half price | | | **about $0.10 to $0.20** |
| Live: a year of the slice | about 560 | as above | **about $1 a year** |
| XBRL, Form 4, 13G | thousands | no LLM | $0 |
| Schema discovery on the backfill (three readings, consensus, [09](09-consensus-discovery.md)) | one pass | about 300k, 40k | $0.05 |
| Gates E1 to E3 (Claude checks a sample of 100 facts) | 100 | 3k, 0.3k | $0.05 |

The first month of the demo, with backfill, discovery and gates, costs **about $0.40**. The live spend gate (E7) stops LLM calls at $0.10 a day and raises an alert. Any run that spends more than $0.50 waits for George's go-ahead, as the budget rule says.

## 8. Phases and gates

| Phase | What | Done when |
| --- | --- | --- |
| E0 | fixtures: the slice's CIKs, a recorded week of filings for the mock EDGAR, the XBRL facts of three companies | committed; tests read only fixtures |
| E1 | the EDGAR mapper in `core/`: XBRL loader, Form 4 parser, 8-K item reader, narrative diff, time rules | gates E1 to E4 pass offline on the fixtures |
| E2 | the edge objects (poller, pacing, filing) under `workerd` with the mock EDGAR, in kind | a recorded week replays end to end locally with nothing lost or doubled |
| E3 | backfill of one quarter, live from the SEC, in kind | gate E5 matches the daily indexes; spend under $0.20 |
| E4 | the same on Cloudflare and AWS ([24](24-core-and-platform.md) M6) | gates E5 to E7 hold for a week |

| Gate | Checks | Pass |
| --- | --- | --- |
| E1 Numbers | every XBRL value of the three fixture companies lands as a fact with the right period | 100% |
| E2 Restatements | XBRL periods whose value changed across filings become tx-axis corrections with the right acceptance times | 100% of the 431 Apple cases, and the same for the other two fixture companies |
| E3 Narrative precision | a sample of 100 LLM facts from 8-Ks, checked by Claude and spot-checked by a person | at least 0.85 |
| E4 Press release against XBRL | revenue and EPS read from item 2.02 press releases match the later 10-Q XBRL | at least 0.95 |
| E5 Completeness | every slice filing of an allowed form in the daily index is in the store | 100% after one day |
| E6 Freshness | from acceptance to searchable | p95 under 15 minutes |
| E7 Spend | LLM spend per day | under $0.10, with an alert |
| W1 to W4 | the Wikipedia and Wikidata benchmark of [23](23-wikipedia-live-demo-on-cloudflare.md), offline | as in doc 23 |

## 9. Open questions

1. **Contact address for the User-Agent**: a project role address on a domain George controls (recommended once a domain exists), or a dedicated mailbox for now?
2. **Slice**: the Dow 30 (recommended), or a sector (for example the 20 largest banks, which have the most filings and the most restatements)?
3. **Backfill depth**: one quarter (recommended for the budget), or a year, which costs about $1 more?
4. **Form 4 and 13G**: include them from the start (no LLM cost; recommended), or later?

## Sources

- Measured on 21 December 2026: the feed, submissions, company facts, daily index, full-text search and company tickers endpoints listed in section 1; Apple's company facts; the Dow 30 submissions; one 8-K, 10-Q and 10-K each of Apple, Boeing and JPMorgan.
- SEC: [Accessing EDGAR Data](https://www.sec.gov/search-filings/edgar-search-assistance/accessing-edgar-data) (fair access: "Current max request rate: 10 requests/second"; the sample User-Agent `Sample Company Name AdminContact@<sample company domain>.com`; read 21 December 2026), [EDGAR application programming interfaces](https://www.sec.gov/search-filings/edgar-application-programming-interfaces), [Form 8-K items](https://www.sec.gov/files/form8-k.pdf).
- This repository: [23](23-wikipedia-live-demo-on-cloudflare.md) (Wikipedia benchmark), [24](24-core-and-platform.md) (core and platform, hosting), [25](25-integrations-setup.md) (integrations), [13](13-bitemporal.md), [15](15-valid-time-from-claude.md), [17](17-change-alerts.md), [19](19-standards-alignment.md), [21](21-active-learning.md).
