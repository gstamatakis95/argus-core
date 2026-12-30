// The dashboards: one to start from, and one for each part of the work. A new metric gets its panel here.

package main

import (
	"maps"
	"slices"
)

// sorted are the keys of a map in order.
func sorted[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }

// Conditions on tags that several panels share.
const (
	broken  = `{status_class="5xx"}`
	failed  = `{outcome="failed"}`
	erred   = `{outcome="error"}`
	givenUp = `{outcome="dead"}`
)

// boards are all dashboards.
func boards(d *drawer) []board {
	return []board{overview(d), requests(d), background(d), reading(d), models(d), answers(d), system(d)}
}

// overview says at a glance whether argus is well, and leads to what is not.
func overview(d *drawer) board {
	return board{file: "overview", title: "Overview", about: "Is argus well? Start here.", rows: []row{
		{"Now", []panel{
			number("Requests", "short", "Answered in the time on screen", d.total("argus.http.requests", "")),
			number("Broken requests", "short", "Requests that argus failed to answer (5xx)",
				d.total("argus.http.requests", broken), 1, 10),
			number("Slowest twentieth", "s", "95 of 100 requests are faster than this",
				d.quantileNow(0.95, "argus.http.latency"), 1, 5),
			number("Failed steps", "short", "Steps of features that ended with an error",
				d.total("argus.work.runs", failed), 1, 10),
			number("Jobs given up", "short", "Jobs that failed too often and wait for a person",
				d.level("argus.jobs.depth", `{state="dead"}`), 1, 10),
			number("Model spend", "currencyUSD", "What models cost in the time on screen",
				d.total("argus.llm.cost_usd", "")),
		}},
		{"What it does", []panel{
			lines("Requests per minute", "short", "By how they ended", d.perMinute("argus.http.requests", "",
				"status_class")),
			lines("Work per minute", "short", "Steps that features did, by how they ended",
				d.perMinute("argus.work.runs", "", "outcome")),
			lines("Jobs per minute", "short", "By how they ended", d.perMinute("argus.jobs.finished", "", "outcome")),
			lines("Facts per minute", "short", "Facts that reading documents proposed",
				d.perMinute("argus.extraction.facts", "", "outcome")),
		}},
		{"What went wrong", []panel{
			logLines("Warnings and errors", "Open a line to go to the trace it was written in",
				`{service_name="argus"} | severity_number >= 13`),
			traces("Failed traces", "A click shows every step", `{resource.service.name="argus" && status=error}`),
			traces("Slow traces", "Longer than half a second",
				`{resource.service.name="argus" && trace:duration>500ms && nestedSetParent<0}`),
		}},
	}}
}

// requests shows whoever calls argus: people, programs and agents.
func requests(d *drawer) board {
	route, call, tool := []string{"method", "route"}, []string{"rpc_service", "method"}, []string{"tool", "operation"}
	return board{file: "requests", title: "Requests", about: "HTTP, gRPC, agents and access.", rows: []row{
		{"HTTP", []panel{
			lines("Requests per minute", "short", "", d.perMinute("argus.http.requests", "", "status_class")),
			lines("Time to answer", "s", "Half, and 95 of 100, are faster than this",
				d.quantile(0.5, "argus.http.latency"), d.quantile(0.95, "argus.http.latency")),
			table("Routes", "In the time on screen", route,
				column{"Requests", "short", d.total("argus.http.requests", "", route...)},
				column{"Broken", "short", d.total("argus.http.requests", broken, route...)},
				column{"Median", "s", d.quantileNow(0.5, "argus.http.latency", route...)},
				column{"95%", "s", d.quantileNow(0.95, "argus.http.latency", route...)}).sized(18, 10),
			lines("At the same time", "short", "Requests being answered",
				d.each("argus.http.in_flight")).sized(6, 10),
		}},
		{"gRPC", []panel{
			table("Calls", "", call, column{"Calls", "short", d.total("argus.rpc.requests", "", call...)},
				column{"95%", "s", d.quantileNow(0.95, "argus.rpc.latency", call...)}),
		}},
		{"Agents over MCP", []panel{
			lines("Calls per minute", "short", "", d.perMinute("argus.mcp.calls", "", "outcome")).sized(8, 9),
			table("Tools", "", tool, column{"Calls", "short", d.total("argus.mcp.calls", "", tool...)},
				column{"95%", "s", d.quantileNow(0.95, "argus.mcp.latency", tool...)}).sized(16, 9),
		}},
		{"People and access", []panel{
			lines("Decisions per minute", "short", "Whether somebody may do something",
				d.perMinute("argus.access.decisions", "", "outcome")).sized(8, 8),
			lines("Time for a decision", "s", "95 of 100 are faster",
				d.quantile(0.95, "argus.access.decision.latency", "engine")).sized(8, 8),
			table("Calls", "About people, teams, roles and invites", []string{"method"},
				column{"Calls", "short", d.total("argus.access.requests", "", "method")},
				column{"95%", "s", d.quantileNow(0.95, "argus.access.latency", "method")}).sized(8, 8),
			lines("Grants sent to the host per minute", "short", "Only when a host keeps a copy of them",
				d.perMinute("argus.access.policy_changes", "", "op", "outcome")).sized(8, 6),
			lines("Grants that wait", "short", "", d.level("argus.access.outbox.pending", "")).sized(8, 6),
			lines("Oldest grant that waits", "s", "",
				d.level("argus.access.outbox.oldest_age_seconds", "")).sized(8, 6),
		}},
	}}
}

// background shows the work nobody waits for: jobs, steps of features, automations, streams.
func background(d *drawer) board {
	step := []string{"feature", "step"}
	return board{file: "background", title: "Background work", about: "Jobs, features, automations and streams.",
		rows: []row{
			{"Jobs", []panel{
				lines("Jobs in the queue", "short", "By state, without those that are done",
					d.level("argus.jobs.depth", `{state!="done"}`, "state")),
				lines("Oldest job", "s", "When ready grows, the workers do not keep up",
					d.level("argus.jobs.oldest_age_seconds", `{state=~"ready|running"}`, "state")),
				table("Kinds of jobs", "In the time on screen", []string{"kind"},
					column{"Runs", "short", d.total("argus.jobs.finished", "", "kind")},
					column{"Tried again", "short", d.total("argus.jobs.finished", `{outcome="retry"}`, "kind")},
					column{"Given up", "short", d.total("argus.jobs.finished", givenUp, "kind")},
					column{"Median", "s", d.quantileNow(0.5, "argus.jobs.duration", "kind")},
					column{"95%", "s", d.quantileNow(0.95, "argus.jobs.duration", "kind")},
					column{"Waited 95%", "s", d.quantileNow(0.95, "argus.jobs.wait", "kind")}).sized(18, 9),
				lines("Jobs taken at once", "short", "", d.each("argus.worker.batch_size")).sized(6, 9),
			}},
			{"Features", []panel{
				table("Steps", "Every feature is here, a new one from its first day", step,
					column{"Runs", "short", d.total("argus.work.runs", "", step...)},
					column{"Failed", "short", d.total("argus.work.runs", failed, step...)},
					column{"Median", "s", d.quantileNow(0.5, "argus.work.duration", step...)},
					column{"95%", "s", d.quantileNow(0.95, "argus.work.duration", step...)}).sized(24, 12),
			}},
			{"Automations", []panel{
				lines("Runs per minute", "short", "", d.perMinute("argus.rules.runs", "", "outcome")).sized(8, 8),
				lines("Actions per minute", "short", "", d.perMinute("argus.rules.actions", "", "action",
					"outcome")).sized(8, 8),
				lines("Time of an action", "s", "95 of 100 are faster",
					d.quantile(0.95, "argus.rules.action.latency", "action")).sized(8, 8),
			}},
			{"Streams", []panel{
				lines("Entries per minute", "short", "", d.perMinute("argus.stream.entries", "", "outcome")).sized(8,
					8),
				lines("Age of an entry when stored", "s", "95 of 100 are younger",
					d.quantile(0.95, "argus.stream.delay", "stream")).sized(8, 8),
				lines("Interruptions per minute, and pauses", "short", "A stream pauses until more documents are read",
					d.perMinute("argus.stream.interruptions", "", "stream").called("interrupted {{stream}}"),
					d.level("argus.stream.paused", "", "stream").called("paused {{stream}}")).sized(8, 8),
			}},
		}}
}

// reading shows how documents become knowledge, and how much of it there is.
func reading(d *drawer) board {
	return board{file: "reading", title: "Documents and knowledge", about: "From files to facts.", rows: []row{
		{"What is there", []panel{
			number("Documents", "short", "", d.level("argus.kb.documents", "")),
			number("Entities", "short", "", d.level("argus.kb.entities", "")),
			number("Facts", "short", "Committed ones", d.level("argus.kb.assertions", `{status="committed"}`)),
			number("To review", "short", "Items that wait for a person", d.level("argus.kb.review_open", "")),
			number("Changes proposed", "short", "Changes of the ontology that wait",
				d.level("argus.kb.changesets_proposed", "")),
			number("Changes unseen", "short", "Applied changes of the ontology nobody looked at",
				d.level("argus.kb.changesets_unreviewed", "")),
			lines("Facts by status", "short", "", d.level("argus.kb.assertions", "", "status")),
			lines("Rules of reviewers", "short", "", d.level("argus.kb.rules", "")),
		}},
		{"Documents come in", []panel{
			lines("Documents per minute", "short", "", d.perMinute("argus.ingest.documents", "", "format")).sized(8, 8),
			lines("Uploads per minute", "short", "", d.perMinute("argus.uploads.files", "", "outcome")).sized(8, 8),
			lines("Uploaded per minute", "bytes", "", d.perMinute("argus.uploads.bytes", "", "format")).sized(8, 8),
		}},
		{"They are read", []panel{
			lines("Runs per minute", "short", "", d.perMinute("argus.runs", "", "kind", "outcome")).sized(8, 8),
			lines("Time of a run", "s", "95 of 100 are faster",
				d.quantile(0.95, "argus.run.duration", "kind")).sized(8, 8),
			lines("Documents read per minute", "short", "",
				d.perMinute("argus.run.documents", "", "kind")).sized(8, 8),
			lines("Facts per minute", "short", "", d.perMinute("argus.extraction.facts", "", "outcome")).sized(6, 8),
			lines("Changes of the ontology per minute", "short", "Proposed by discovery",
				d.perMinute("argus.discovery.ops", "")).sized(6, 8),
			lines("Records per minute", "short", "", d.perMinute("argus.records.written", "", "outcome")).sized(6, 8),
			lines("Links between records per minute", "short", "",
				d.perMinute("argus.records.links", "", "outcome")).sized(6, 8),
		}},
		{"They are sorted", []panel{
			lines("Documents for clusters per minute", "short", "",
				d.perMinute("argus.clusters.documents", "", "step")).sized(6, 8),
			lines("Documents held in memory", "short", "For clusters", d.each("argus.clusters.held")).sized(6, 8),
			lines("Documents filed per minute", "short", "By who found the place",
				d.perMinute("argus.taxonomies.documents", "", "found_by")).sized(6, 8),
			lines("Changes of taxonomies per minute", "short", "",
				d.perMinute("argus.taxonomies.changes", "", "outcome")).sized(6, 8),
		}},
		{"People take part", []panel{
			lines("Review decisions per minute", "short", "",
				d.perMinute("argus.review.decisions", "", "kind", "action")).sized(8, 8),
			lines("Alerts per minute", "short", "", d.perMinute("argus.alerts.raised", "", "kind")).sized(8, 8),
			lines("Sections of live documents per minute", "short", "",
				d.perMinute("argus.livedocs.sections", "", "writer", "outcome")).sized(8, 8),
		}},
	}}
}

// models shows what language models do and cost.
func models(d *drawer) board {
	step := []string{"step", "model"}
	return board{file: "models", title: "Models", about: "Calls, tokens and money.", rows: []row{
		{"In the time on screen", []panel{
			number("Spend", "currencyUSD", "", d.total("argus.llm.cost_usd", "")),
			number("Calls", "short", "", d.total("argus.llm.calls", "")),
			number("Failed calls", "short", "", d.total("argus.llm.calls", erred), 1, 10),
			number("Unusable answers", "short", "Answers that could not be read", d.total("argus.llm.unusable", ""), 1,
				10),
			number("Refused by the budget", "short", "", d.total("argus.llm.budget_exceeded", ""), 1, 10),
			number("Answered from the cache", "short", "Kept answers, which cost nothing",
				d.total("argus.llm.cache_hits", "")),
		}},
		{"Calls", []panel{
			table("Steps", "What asks which model", step,
				column{"Calls", "short", d.total("argus.llm.calls", "", step...)},
				column{"Failed", "short", d.total("argus.llm.calls", erred, step...)},
				column{"Spend", "currencyUSD", d.total("argus.llm.cost_usd", "", step...)},
				column{"Tokens in", "short", d.total("argus.llm.tokens.input", "", step...)},
				column{"Tokens out", "short", d.total("argus.llm.tokens.output", "", step...)},
				column{"Median", "s", d.quantileNow(0.5, "argus.llm.latency", step...)},
				column{"95%", "s", d.quantileNow(0.95, "argus.llm.latency", step...)}).sized(24, 10),
			lines("Tokens per minute", "short", "", d.perMinute("argus.llm.tokens.input", "").called("in"),
				d.perMinute("argus.llm.tokens.cache_read", "").called("in, from the prompt cache"),
				d.perMinute("argus.llm.tokens.cache_write", "").called("in, kept in the prompt cache"),
				d.perMinute("argus.llm.tokens.output", "").called("out")),
			lines("Spend per minute by tenant", "currencyUSD", "",
				d.perMinute("argus.tenant.llm_cost_usd", "", "tenant", "payer")),
		}},
		{"Limits", []panel{
			lines("Held up by a rate limit per minute", "short", "",
				d.perMinute("argus.llm.rate_limited", "", "provider", "outcome")).sized(8, 8),
			lines("Waiting for a turn, seconds per minute", "s", "",
				d.perMinute("argus.llm.rate_limit_wait_s", "", "provider")).sized(8, 8),
			lines("Spend that could not be noted, per minute", "short", "",
				d.perMinute("argus.llm.ledger_errors", "", "op")).sized(8, 8),
		}},
		{"Agents inside argus", []panel{
			lines("Rounds until done", "short", "95 of 100 need fewer",
				d.quantile(0.95, "argus.agent.rounds", "step")),
			lines("Tool calls per minute", "short", "", d.perMinute("argus.agent.calls", "", "tool")),
		}},
	}}
}

// answers shows search and what builds on it.
func answers(d *drawer) board {
	return board{file: "answers", title: "Search and answers", about: "Search, Ask and how fresh both are.",
		rows: []row{
			{"Search", []panel{
				lines("Searches per minute", "short", "", d.perMinute("argus.search.queries", "", "mode")).sized(8, 8),
				lines("Time of a search", "s", "95 of 100 are faster",
					d.quantile(0.95, "argus.search.latency", "mode")).sized(8, 8),
				lines("Results of a search", "short", "The median",
					d.quantile(0.5, "argus.search.results", "mode")).sized(8, 8),
				lines("Searches put in order by a reranker, per minute", "short", "",
					d.perMinute("argus.search.reranks", "", "reranker", "outcome")),
				lines("Time of the reranker", "s", "95 of 100 are faster",
					d.quantile(0.95, "argus.search.rerank.latency", "reranker")),
			}},
			{"Ask", []panel{
				lines("Questions per minute", "short", "",
					d.perMinute("argus.ask.questions", "", "outcome")).sized(8, 8),
				lines("Time to an answer", "s", "Half, and 95 of 100, are faster",
					d.quantile(0.5, "argus.ask.latency"), d.quantile(0.95, "argus.ask.latency")).sized(8, 8),
				lines("Questions of answer tests per minute", "short", "",
					d.perMinute("argus.answertests.questions", "", "verdict")).sized(8, 8),
			}},
			{"How far search is behind", []panel{
				lines("Oldest change not in search yet", "s", "Only where a host runs the relay on its own",
					d.level("argus.relay.lag_seconds", "")).sized(6, 8),
				lines("Taken over per minute", "short", "", d.perMinute("argus.relay.versions", "").called("changes"),
					d.perMinute("argus.relay.ops", "").called("search documents"),
					d.perMinute("argus.relay.batches", "").called("batches")).sized(6, 8),
				lines("Time of a batch", "s", "95 of 100 are faster",
					d.quantile(0.95, "argus.relay.batch.duration").called("all")).sized(6, 8),
				lines("Failed batches per minute", "short", "", d.perMinute("argus.relay.errors", "")).sized(6, 8),
			}},
		}}
}

// system shows what argus stands on: Postgres, other services, and the process.
func system(d *drawer) board {
	schema, peer := []string{"schema", "operation"}, []string{"peer"}
	return board{file: "system", title: "Database and process", about: "Postgres, other services, memory and CPU.",
		rows: []row{
			{"Postgres", []panel{
				table("Statements", "By the schema they work in", schema,
					column{"Statements", "short", d.timesOf("argus.db.latency", "", schema...)},
					column{"Failed", "short", d.timesOf("argus.db.latency", failed, schema...)},
					column{"Median", "s", d.quantileNow(0.5, "argus.db.latency", schema...)},
					column{"95%", "s", d.quantileNow(0.95, "argus.db.latency", schema...)}).sized(24, 10),
				lines("Time of a statement", "s", "Half, and 95 of 100, are faster",
					d.quantile(0.5, "argus.db.latency"), d.quantile(0.95, "argus.db.latency")),
				lines("Open connections", "short", "", d.each("argus.db.connections", "state")),
			}},
			{"Other services", []panel{
				lines("Requests per minute", "short", "Such as the search engine, a webhook or Confluence",
					d.perMinute("argus.outbound.requests", "", "peer")),
				table("Services", "In the time on screen", peer,
					column{"Requests", "short", d.total("argus.outbound.requests", "", peer...)},
					column{"No answer", "short", d.total("argus.outbound.requests", `{status_class="error"}`, peer...)},
					column{"Broken", "short", d.total("argus.outbound.requests", broken, peer...)},
					column{"95%", "s", d.quantileNow(0.95, "argus.outbound.latency", peer...)}).sized(12, 8),
			}},
			{"The process", []panel{
				lines("CPU", "short", "Cores in use", plain(
					`sum(rate(process_cpu_time_seconds_total{service_name="argus"}[$__rate_interval]))`,
					"all")).sized(6, 8),
				lines("Memory", "bytes", "Used by the Go runtime",
					plain(`sum(go_memory_used_bytes{service_name="argus"})`, "all")).sized(6, 8),
				lines("Goroutines", "short", "",
					plain(`sum(go_goroutine_count{service_name="argus"})`, "all")).sized(6, 8),
				lines("Garbage collections per minute", "short", "", plain(
					`60 * sum(rate(go_memory_gc_cycles_total{service_name="argus"}[$__rate_interval]))`,
					"all")).sized(6, 8),
			}},
		}}
}
