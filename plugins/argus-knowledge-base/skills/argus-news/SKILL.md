---
name: argus-news
description: See what is new in Argus since you last asked, or since a day
argument-hint: "[since a day] [about something]"
disable-model-invocation: true
---

# What is new

Say what is new in Argus: $ARGUMENTS

Change nothing in Argus.

1. Call `what_changed` with your name as `agent`, the same one each time. It starts where you last looked. When a day is given above, pass it as `since`.
2. When something is named above, keep only what is about it.
3. When a change is surprising or a person made it, `fact_history` says who, when and why.

Write the most important changes first, in plain sentences with their source. Put corrections of what we knew apart from changes in the world. End with what waits for a person. When nothing is new, say that in one line.
