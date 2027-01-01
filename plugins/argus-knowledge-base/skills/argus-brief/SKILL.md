---
name: argus-brief
description: Get a brief on a customer, a product or anything else Argus knows
argument-hint: "[name] [as of a day]"
disable-model-invocation: true
---

# Brief me

Write a brief on this, from what Argus has on record: $ARGUMENTS

Without a name above, ask for one. Change nothing in Argus.

1. **Find it.** `search_entities` with the name. When several things fit, ask which one is meant.
2. **Look for a page that people keep.** `read_operation` with `list_live_documents`. When one is about this, start from it, and say when it is stale.
3. **Read what is known.** `get_entity` for the facts and their quotes, `neighbours` for what it is linked to, and `entity_timeline` for what changed. With a day above, pass it as `valid_at`.
4. **Look for open points.** `search_facts` with its `entity_id` for complaints, risks, requests and plans. Look at `assertion_status`: a plan or a wish is not yet so.

Write at most one page:

- **In short:** who or what it is and where things stand, in two or three sentences.
- **What matters now:** the facts that count today, each with its source and day.
- **What changed lately:** the newest first.
- **Open points:** requests, risks, and where sources disagree, with both values.
- **Not on record:** what somebody would expect to find and Argus does not have.

Take nothing from memory. Mark what no person has reviewed when much depends on it.
