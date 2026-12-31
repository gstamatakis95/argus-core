// Command dashboards writes the Grafana dashboards in dashboards/grafana from the tables in main.go. Run it after a
// change there, and with -check in CI. A panel names a metric the way the catalogue does, so one that nobody sends
// stops the program, and so does a metric of the catalogue that no panel shows.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// folder is where the dashboards are.
const folder = "dashboards/grafana"

// main writes the files, or with -check says which are out of date.
func main() {
	check := flag.Bool("check", false, "change nothing, and fail when a file is out of date")
	flag.Parse()
	if err := run(folder, *check); err != nil {
		fmt.Fprintln(os.Stderr, "dashboards:", err)
		os.Exit(1)
	}
}

// run writes or checks every dashboard in a folder.
func run(dir string, check bool) error {
	files, err := render()
	if err != nil {
		return err
	}
	for name, want := range files {
		path := filepath.Join(dir, name)
		if check {
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
				return fmt.Errorf("%s is out of date, run go run ./tools/dashboards", path)
			}
			continue
		}
		if err := os.WriteFile(path, want, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// render is every dashboard as JSON by file name.
func render() (map[string][]byte, error) {
	d := &drawer{shown: map[string]bool{}}
	out := map[string][]byte{}
	for _, b := range boards(d) {
		raw, err := b.json()
		if err != nil {
			return nil, err
		}
		out[b.file+".json"] = raw
	}
	for name := range telemetry.Metrics {
		if !d.shown[name] {
			d.problems = append(d.problems, name+" is on no dashboard, add a panel to tools/dashboards/main.go")
		}
	}
	if slices.Sort(d.problems); len(d.problems) > 0 {
		return nil, fmt.Errorf("%d problems, the first: %s", len(d.problems), d.problems[0])
	}
	return out, nil
}

// The dashboards: one to start from, and one for each part of the work. A new metric gets its panel here.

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
		{"What people and programs did", []panel{
			traces("Changes and questions", "A click shows all that one of them set off: its jobs in the background, "+
				"SQL, searches and model calls",
				`{resource.service.name="argus" && kind=server && nestedSetParent<0 && `+
					`name!~"GET .*|.*unmatched|.*/(Get|List|Watch|Stream|View|Preview|Describe|`+
					`Effective|History|Status|Who).*"}`),
			logLines("The log", "Every line, that of each request too. Open one to go to its trace",
				`{service_name="argus"} | drop scope_name, request_id`).sized(12, 9),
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
			lines("Items of lists in records per minute", "short", "Each a thing of its own",
				d.perMinute("argus.records.items", "")).sized(6, 8),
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
				lines("Time of a statement", "s", "Half, and 95 of 100, are faster. "+noDatabase,
					d.quantile(0.5, "argus.db.latency"), d.quantile(0.95, "argus.db.latency")),
				lines("Open connections", "short", noDatabase,
					d.each("argus.db.connections", "state")),
			}},
			{"Other services", []panel{
				lines("Requests per minute", "short",
					"Such as the search engine, a webhook or Confluence. Empty when there is none",
					d.perMinute("argus.outbound.requests", "", "peer")),
				table("Services", "In the time on screen", peer,
					column{"Requests", "short", d.total("argus.outbound.requests", "", peer...)},
					column{"No answer", "short", d.total("argus.outbound.requests", `{status_class="error"}`, peer...)},
					column{"Broken", "short", d.total("argus.outbound.requests", broken, peer...)},
					column{"95%", "s", d.quantileNow(0.95, "argus.outbound.latency", peer...)}).sized(12, 8),
			}},
			{"Postgres, as it sees itself", []panel{
				lines("Connections", "short", "Of everybody", plain(`sum(postgresql_backends)`, "all")).sized(6, 8),
				lines("Transactions per minute", "short", "",
					plain(`60 * sum(rate(postgresql_commits_total[$__rate_interval]))`, "done"),
					plain(`60 * sum(rate(postgresql_rollbacks_total[$__rate_interval]))`, "taken back")).sized(6, 8),
				lines("Blocks read per minute", "short", "From memory, or from the disk when they were not there",
					plain(`60 * sum(rate(postgresql_blocks_read_total{source=~".*_hit"}[$__rate_interval]))`,
						"memory"),
					plain(`60 * sum(rate(postgresql_blocks_read_total{source=~".*_read"}[$__rate_interval]))`,
						"disk")).sized(6, 8),
				lines("Largest tables", "bytes", "", plain(
					`topk(8, sum by (postgresql_table_name) (postgresql_table_size_bytes))`,
					"{{postgresql_table_name}}")).sized(6, 8),
			}},
			{"OpenSearch, as it sees itself", []panel{
				lines("Work per minute", "short", "", plain(`60 * sum by (operation) (rate(`+
					`elasticsearch_node_operations_completed_total{operation=~"index|delete|query|fetch|get"}`+
					`[$__rate_interval]))`, "{{operation}}")).sized(6, 8),
				lines("Memory of Java", "bytes", "", plain(`sum(jvm_memory_heap_used_bytes)`, "used"),
					plain(`sum(jvm_memory_heap_max_bytes)`, "the most it may use")).sized(6, 8),
				lines("Size of the indexes", "bytes", "",
					plain(`sum(elasticsearch_node_shards_size_bytes)`, "all")).sized(6, 8),
				lines("Tasks that wait", "short", "", plain(
					`sum(elasticsearch_node_thread_pool_tasks_queued)`, "all")).sized(6, 8),
			}},
			{"What they write to their logs", []panel{
				logLines("Postgres and OpenSearch", "", `{service_name=~"postgres|opensearch"}`),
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

// What Grafana calls a dashboard. Only what the boards need is here: numbers, lines, tables, the log and traces.

// obj is a JSON object.
type obj = map[string]any

// board is one dashboard. Its panels stand in rows, from left to right, and go on in a new line when one is full.
type board struct {
	file, title, about string
	rows               []row
}

// row is a part of a dashboard with a heading.
type row struct {
	title  string
	panels []panel
}

// panel is one picture. Its width is of 24, and unit is Grafana's word for what it counts.
type panel struct {
	title, about, unit string
	width, height      int
	body               obj
}

// The colours. A series has the colour of what it is, never of its place, and red stands only for what went wrong.
const (
	blue   = "#338ced"
	violet = "#9887ef"
	amber  = "#d28e05"
	red    = "#eb6263"
	green  = "#0aac23"
	grey   = "#8e8e8e"
)

// meaning are the colours of series whose names say what they are. Others get theirs from Grafana, by name.
var meaning = colours(map[string]string{
	blue:   "ok done 2xx stored accepted allow finished answered committed used 50% in memory",
	violet: "95% running pending out",
	green:  "3xx ready",
	grey:   "waiting stopped empty idle superseded none",
	amber:  "4xx retry refused deny lost invalid flagged rejected disk",
	red:    "failed dead error 5xx",
})

// colours turns the names of each colour into the colour of each name.
func colours(of map[string]string) map[string]string {
	out := map[string]string{}
	for colour, names := range of {
		for _, name := range strings.Fields(names) {
			out[name] = colour
		}
	}
	return out
}

// source names where a panel gets its data from.
func source(kind string) obj { return obj{"type": kind, "uid": kind} }

// targets are the queries of a panel as Grafana wants them. A line of a histogram has dots, single values that lead to
// their traces.
func targets(qs []query, table bool) []obj {
	out := make([]obj, len(qs))
	for i, q := range qs {
		out[i] = obj{"refId": string(rune('A' + i)), "datasource": source("prometheus"), "expr": q.expr,
			"legendFormat": q.legend, "interval": "15s", "instant": q.now, "range": !q.now,
			"exemplar": !q.now && strings.HasPrefix(q.expr, "histogram_quantile")}
		if table {
			out[i]["format"] = "table"
		}
	}
	return out
}

// number is a panel with one value. It turns amber and red at the given limits, when there are any.
func number(title, unit, about string, q query, limits ...float64) panel {
	steps := []obj{{"color": blue, "value": nil}}
	for i, at := range limits {
		steps = append(steps, obj{"color": []string{amber, red}[i], "value": at})
	}
	return panel{title: title, about: about, unit: unit, width: 4, height: 4, body: obj{"type": "stat",
		"datasource": source("prometheus"), "targets": targets([]query{q}, false),
		"options": obj{"graphMode": "none", "colorMode": "value", "justifyMode": "auto",
			"reduceOptions": obj{"calcs": []string{"lastNotNull"}}},
		"fieldConfig": obj{"overrides": []obj{}, "defaults": obj{"unit": unit, "noValue": "0", "color": obj{
			"mode": "thresholds"}, "thresholds": obj{"mode": "absolute", "steps": steps}}}}}
}

// noDatabase says why the panels about Postgres can be empty.
const noDatabase = "Empty with memory://, which has no database"

// lines is a panel with a line for each series over time.
func lines(title, unit, about string, qs ...query) panel {
	overrides := []obj{}
	for _, name := range sorted(meaning) {
		overrides = append(overrides, obj{"matcher": obj{"id": "byName", "options": name},
			"properties": []obj{{"id": "color", "value": obj{"mode": "fixed", "fixedColor": meaning[name]}}}})
	}
	colour := obj{"mode": "palette-classic-by-name"}
	if len(qs) == 1 && qs[0].legend == "all" {
		colour = obj{"mode": "fixed", "fixedColor": blue}
	}
	return panel{title: title, about: about, unit: unit, width: 12, height: 8, body: obj{"type": "timeseries",
		"datasource": source("prometheus"), "targets": targets(qs, false),
		"options": obj{"tooltip": obj{"mode": "multi", "sort": "desc"}, "legend": obj{"displayMode": "list",
			"placement": "bottom", "showLegend": len(qs) > 1 || qs[0].legend != "all"}},
		"fieldConfig": obj{"overrides": overrides, "defaults": obj{"unit": unit, "min": 0, "color": colour,
			"custom": obj{"lineWidth": 2, "fillOpacity": 0, "showPoints": "auto", "pointSize": 6,
				"spanNulls": 120000}}}}}
}

// column is one number of a table.
type column struct {
	title, unit string
	q           query
}

// table is a panel with a line for each combination of tags and a column for each query. The first column of numbers
// sorts it.
func table(title, about string, tags []string, cols ...column) panel {
	qs, names, order, overrides := make([]query, len(cols)), obj{}, obj{}, []obj{}
	for i, t := range tags {
		order[t] = i
	}
	for i, c := range cols {
		qs[i] = c.q
		value := "Value"
		if len(cols) > 1 {
			value += " #" + string(rune('A'+i))
		}
		names[value], order[value] = c.title, len(tags)+i
		overrides = append(overrides, obj{"matcher": obj{"id": "byName", "options": c.title}, "properties": []obj{
			{"id": "unit", "value": c.unit}, {"id": "custom.width", "value": 110}, {"id": "noValue", "value": "0"}}})
	}
	return panel{title: title, about: about, width: 24, height: 9, body: obj{"type": "table",
		"datasource": source("prometheus"), "targets": targets(qs, true),
		"transformations": []obj{{"id": "merge", "options": obj{}}, {"id": "organize", "options": obj{
			"excludeByName": obj{"Time": true}, "renameByName": names, "indexByName": order}}},
		"options":     obj{"cellHeight": "sm", "sortBy": []obj{{"displayName": cols[0].title, "desc": true}}},
		"fieldConfig": obj{"overrides": overrides, "defaults": obj{"decimals": nil}}}}
}

// logLines is a panel with lines of the log.
func logLines(title, about, expr string) panel {
	return panel{title: title, about: about, width: 24, height: 9, body: obj{"type": "logs",
		"datasource": source("loki"), "targets": []obj{{"refId": "A", "datasource": source("loki"), "expr": expr,
			"queryType": "range"}},
		"options": obj{"showTime": true, "wrapLogMessage": true, "enableLogDetails": true, "sortOrder": "Descending"}}}
}

// traces is a panel with the traces that a question in TraceQL finds. A click opens one.
func traces(title, about, expr string) panel {
	return panel{title: title, about: about, width: 12, height: 9, body: obj{"type": "table",
		"datasource": source("tempo"), "targets": []obj{{"refId": "A", "datasource": source("tempo"), "query": expr,
			"queryType": "traceql", "tableType": "traces", "limit": 20}},
		"options": obj{"cellHeight": "sm"}, "fieldConfig": obj{"defaults": obj{}, "overrides": []obj{
			wide("Trace ID", 100), wide("Start time", 160), wide("Service", 60), wide("Duration", 80)}}}}
}

// wide sets the width of a column.
func wide(column string, width int) obj {
	return obj{"matcher": obj{"id": "byName", "options": column},
		"properties": []obj{{"id": "custom.width", "value": width}}}
}

// sized is a panel of another width and height.
func (p panel) sized(width, height int) panel {
	p.width, p.height = width, height
	return p
}

// json is the dashboard as Grafana reads it.
func (b board) json() ([]byte, error) {
	var panels []obj
	x, y, tall := 0, 0, 0
	next := func() { x, y, tall = 0, y+tall, 0 }
	for _, r := range b.rows {
		next()
		panels = append(panels, obj{"id": len(panels) + 1, "type": "row", "title": r.title, "collapsed": false,
			"panels": []obj{}, "gridPos": obj{"x": 0, "y": y, "w": 24, "h": 1}})
		tall = 1
		next()
		for _, p := range r.panels {
			if x+p.width > 24 {
				next()
			}
			p.body["id"], p.body["title"], p.body["description"] = len(panels)+1, p.title, p.about
			p.body["gridPos"] = obj{"x": x, "y": y, "w": p.width, "h": p.height}
			panels = append(panels, p.body)
			x, tall = x+p.width, max(tall, p.height)
		}
	}
	return b.write(panels)
}

// write puts every panel on a line of its own, so that a change of one is a change of one line.
func (b board) write(panels []obj) ([]byte, error) {
	head, err := json.Marshal(obj{"uid": "argus-" + b.file, "title": b.title, "description": b.about,
		"tags": []string{"argus"}, "schemaVersion": 41, "editable": true, "refresh": "15s", "graphTooltip": 1,
		"time": obj{"from": "now-30m", "to": "now"}, "timezone": "browser", "links": []obj{{
			"type": "dashboards", "tags": []string{"argus"}, "title": "Argus", "asDropdown": false,
			"includeVars": false, "keepTime": true}}})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.file, err)
	}
	parts := make([][]byte, len(panels))
	for i, p := range panels {
		if parts[i], err = json.Marshal(p); err != nil {
			return nil, fmt.Errorf("%s: %w", b.file, err)
		}
	}
	out := append(head[:len(head)-1], ",\"panels\":[\n"...)
	return append(append(out, bytes.Join(parts, []byte(",\n"))...), "\n]}\n"...), nil
}

// The questions that panels ask Prometheus. Each names a metric as the catalogue does and knows from there what
// Prometheus calls it.

// query is one question and what to call its answer.
type query struct {
	expr, legend string
	now          bool // one value for the whole range instead of a line
}

// drawer makes queries, and notes which metrics were shown and what is wrong.
type drawer struct {
	shown    map[string]bool
	problems []string
}

// suffixes are the ends that Prometheus gives a metric for its unit.
var suffixes = map[string]string{"second": "seconds", "byte": "bytes"}

// name is what Prometheus calls a metric of the catalogue: the unit and, for a count, total are part of it. The tags
// the caller uses have to be tags of the metric.
func (d *drawer) name(metric, kind string, by []string) string {
	m, ok := telemetry.Metrics[metric]
	if !ok {
		d.problems = append(d.problems, metric+" is not in the catalogue")
		return metric
	}
	d.shown[metric] = true
	if m.Kind != kind {
		d.problems = append(d.problems, metric+" is a "+m.Kind+", and is shown as a "+kind)
	}
	for _, tag := range by {
		if !slices.Contains(m.Tags, tag) {
			d.problems = append(d.problems, metric+" has no tag "+tag)
		}
	}
	words := strings.Split(strings.ReplaceAll(metric, ".", "_"), "_")
	if s := suffixes[m.Unit]; s != "" && !slices.Contains(words, s) {
		words = append(words, s)
	}
	if kind == "count" {
		words = append(words, "total")
	}
	return strings.Join(words, "_")
}

// legend shows the values of tags, or else a text.
func legend(by []string, or string) string {
	if len(by) == 0 {
		return or
	}
	return "{{" + strings.Join(by, "}} {{") + "}}"
}

// grouped is an aggregation with the tags it keeps.
func grouped(by []string, le bool) string {
	if le {
		by = append([]string{"le"}, by...)
	}
	if len(by) == 0 {
		return "sum"
	}
	return "sum by (" + strings.Join(by, ", ") + ") "
}

// perMinute is how often something was counted in a minute.
func (d *drawer) perMinute(metric, where string, by ...string) query {
	return query{legend: legend(by, "all"), expr: fmt.Sprintf("60 * %s(rate(%s%s[$__rate_interval]))",
		grouped(by, false), d.name(metric, "count", by), where)}
}

// total is what a count grew by in the range on screen. Every process counts from zero in a series of its own, so the
// difference is exact, also for the few events of a laptop, where increase() would guess.
func (d *drawer) total(metric, where string, by ...string) query {
	n := d.name(metric, "count", by) + where
	return query{now: true, legend: legend(by, "all"), expr: fmt.Sprintf(
		"%s(max_over_time(%s[$__range]) - min_over_time(%s[$__range]))", grouped(by, false), n, n)}
}

// timesOf is how many values a histogram took in the range on screen.
func (d *drawer) timesOf(metric, where string, by ...string) query {
	n := d.name(metric, "histogram", by) + "_count" + where
	return query{now: true, legend: legend(by, "all"), expr: fmt.Sprintf(
		"%s(max_over_time(%s[$__range]) - min_over_time(%s[$__range])) > 0", grouped(by, false), n, n)}
}

// quantile is the value that a share of a histogram stays below, over time.
func (d *drawer) quantile(q float64, metric string, by ...string) query {
	return query{legend: legend(by, fmt.Sprintf("%v%%", 100*q)), expr: fmt.Sprintf(
		"histogram_quantile(%v, %s(rate(%s_bucket[$__rate_interval])))", q, grouped(by, true),
		d.name(metric, "histogram", by))}
}

// quantileNow is a quantile over the range on screen.
func (d *drawer) quantileNow(q float64, metric string, by ...string) query {
	x := d.quantile(q, metric, by...)
	x.expr, x.now = strings.ReplaceAll(x.expr, "$__rate_interval", "$__range"), true
	return x
}

// level is a gauge over time. Processes that share a database all count the same things, so the highest one is taken.
func (d *drawer) level(metric, where string, by ...string) query {
	return query{legend: legend(by, "all"), expr: strings.Replace(grouped(by, false), "sum", "max", 1) + "(" +
		d.name(metric, "gauge", by) + where + ")"}
}

// each is a gauge that every process has a part of, so the parts are added.
func (d *drawer) each(metric string, by ...string) query {
	return query{legend: legend(by, "all"), expr: grouped(by, false) + "(" + d.name(metric, "gauge", by) + ")"}
}

// plain is a question about a metric that is not in the catalogue.
func plain(expr, legend string) query { return query{expr: expr, legend: legend} }

// called gives the answer another name.
func (q query) called(name string) query {
	q.legend = name
	return q
}
