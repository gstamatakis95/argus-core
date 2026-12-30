# Automation

What happens by itself when the graph changes: people are told, and rules act.

<picture><source media="(max-width: 1199px)" srcset="../../docs/diagrams/rules-path-phone.svg">
<img src="../../docs/diagrams/rules-path.svg" alt="From a change to what a rule does"></picture>

## Words

| Word | What it means here |
| --- | --- |
| Watch | What a person wants to be told about |
| Alert | What one person is told, and why |
| Automation | What starts it, its conditions and its steps. The code calls it a rule |
| Match | A change that a published rule fits |
| Connection | A place outside that rules may reach, such as a web hook |

## Packages

| Package | What it does | Service | Tables in |
| --- | --- | --- | --- |
| `automation/alerts` | Compares each change with what people watch, and tells them | `AlertsService` | `alerts` |
| `automation/rules` | Matches changes against rules and carries out their steps | `RulesService` | `rules` |
| `automation/rules/rulestest` | What every graph behind the rules must do |  |  |

## Rules

- Writing a fact does not know about alerts. They are found in the log of versions, and the same scan twice tells nobody twice.
- A rule reaches the graph through `rules.Graph` and acts through `rules.Action`. `internal/core` joins them.
- A match is saved in the same transaction as the change it is about, so none is lost.

## Read more

- [Automations](../../docs/pages/automations.html)
