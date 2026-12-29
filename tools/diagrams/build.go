// The diagrams of docs/pages/architecture.html: how the code is divided and how the parts work together.
package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// domainRows groups the parts of core by what they do.
var domainRows = []struct {
	label string
	tone  draw.Tone
	parts [][2]string
}{
	{"Build the graph", draw.Agent, [][2]string{
		{"extraction", "learn, then extract"}, {"knowledge", "entities and facts"},
		{"clusters", "alike documents"}, {"records", "many fields"}}},
	{"Look after it", draw.People, [][2]string{
		{"registry", "the ontology"}, {"taxonomies", "trees of subjects"}, {"review", "verdicts, teams"},
		{"answertests", "right answers"}}},
	{"React to it", draw.People, [][2]string{
		{"alerts", "who should know"}, {"rules", "what should happen next"},
		{"livedocs", "texts that stay current"}}},
	{"Use it", draw.Plain, [][2]string{
		{"search", "words and vectors"}, {"ask", "cited answers"}, {"reasoner", "what follows"},
		{"align", "standards"}}},
	{"Keep the text", draw.Store, [][2]string{
		{"ingest", "the document layer: files, passages and search over them, without any model"}}},
}

// domains is the map of the code: what is in front, what does the work, and what everything stands on.
func domains() *canvas {
	c := draw.New(960, 790, "The parts of core")
	c.Box(30, 30, 285, 60, draw.Plain, "Workbench", "the web UI")
	c.Box(338, 30, 285, 60, draw.Plain, "REST and gRPC", "for programs")
	c.Box(645, 30, 285, 60, draw.Plain, "MCP", "for agents")
	c.Box(30, 126, 900, 50, draw.Plain, "One address: checks who calls and for which tenant")
	for _, x := range []float64{172, 480, 787} {
		c.Down("", pt{X: x, Y: 90}, 126)
	}
	y := 212.0
	for _, r := range domainRows {
		c.Text(30, y+38, draw.Strong, r.label)
		w := (740 - float64(len(r.parts)-1)*14) / float64(len(r.parts))
		for i, p := range r.parts {
			c.Box(190+float64(i)*(w+14), y, w, 64, r.tone, p[0], p[1])
		}
		y += 78
	}
	c.Down("", pt{X: 371, Y: 176}, 212)
	c.Text(30, y+48, draw.Strong, "Stand on")
	c.Box(190, y+12, 363, 64, draw.Plain, "LLM Gateway", "every call to a model")
	c.Box(567, y+12, 363, 64, draw.Plain, "Shared kit", "storage, namespaces, settings, jobs")
	pg := c.Box(190, y+108, 740, 46, draw.Store, "Postgres: one schema per part, every version kept")
	c.Down("", pt{X: 748, Y: y + 76}, pg.Y)
	return c
}

// settingRows are the layers of settings, the highest first, with two example values.
var settingRows = []struct{ name, text, effort, budget string }{
	{"This request", "for one call only", "high", ""},
	{"Namespace", "saved, with its history", "low", "5"},
	{"Tenant", "set by the platform", "", "50"},
	{"Deployment", "argus.yaml", "", ""},
	{"Built in", "sensible defaults", "medium", "10"},
}

// wins holds the values that take effect.
var wins = map[string]bool{"high": true, "5": true}

// settings shows the five layers and how one value wins.
func settings() *canvas {
	c := draw.New(960, 400, "Five layers of settings, and the highest one that is set wins")
	c.Text(560, 48, draw.Strong, "Effort")
	c.Text(750, 48, draw.Strong, "Budget in dollars")
	for i, r := range settingRows {
		y := 64 + float64(i)*52
		c.Shape(30, y, 900, 46, draw.Plain, r.name)
		c.Text(46, y+29, draw.Strong, r.name)
		c.Text(190, y+29, draw.Body, r.text)
		for j, v := range []string{r.effort, r.budget} {
			x := 552 + float64(j)*190
			switch {
			case wins[v]:
				c.Box(x, y+5, 120, 36, draw.Store, v)
			case v != "":
				c.Text(x+14, y+29, draw.Body, v)
			default:
				c.Text(x+14, y+29, draw.Small, "not set")
			}
		}
	}
	c.Text(30, 352, draw.Body, "The call runs with effort high and a budget of 5 dollars.")
	c.Text(30, 374, draw.Small, "“Effective settings” in the API says which layer each value came from.")
	return c
}

// jobs is the life of a job in the queue table.
func jobs() *canvas {
	c := draw.New(960, 330, "The life of a job")
	wait := c.Box(30, 60, 190, 74, draw.Plain, "Waiting", "the file is on its way")
	ready := c.Box(290, 60, 190, 74, draw.Plain, "Ready", "any worker may take it")
	run := c.Box(550, 60, 170, 74, draw.Agent, "Running", "one worker holds it")
	done := c.Box(790, 60, 140, 74, draw.Store, "Done", "result kept")
	c.Across("", wait.Right(0), ready.X)
	c.Across("", ready.Right(0), run.X)
	c.Across("", run.Right(0), done.X)
	c.Arrow("failed or went silent", run.Bottom(-40), pt{X: 595, Y: 194}, pt{X: 385, Y: 194}, ready.Bottom(0))
	dead := c.Box(550, 236, 380, 64, draw.Quiet, "Parked", "Out of tries. A person can put it back.")
	c.Down("", pt{X: 680, Y: 134}, dead.Y)
	c.Note(30, 254, 460, draw.Body, "Each tenant gets its turn, so one with a thousand files cannot hold up the rest.")
	return c
}

// seams lists the parts behind an interface: on the platform, without a server, and the interface.
var seams = [][4]string{
	{"Database", "Postgres", "in memory", "db.DB"},
	{"Work queue", "Postgres", "in memory", "jobs.Store"},
	{"Search", "OpenSearch", "in memory", "search.Index"},
	{"Reranker", "words, no model", "words, no model", "rerank.Reranker"},
	{"Documents", "Postgres", "in memory", "documents.Store"},
	{"Incoming queue", "Kafka", "in memory", "stream.Source"},
	{"Files", "S3", "a folder", "blob.Store"},
	{"LLM Gateway", "Claude, Bedrock, OpenAI", "rules, no model", "llmgateway.Provider"},
	{"Who may call", "the access service", "everyone", "access.Engine"},
	{"Telemetry", "Datadog", "none, or OpenTelemetry", "telemetry.Sink"},
}

// swapping lists what sits behind an interface and what can be plugged into it.
func swapping() *canvas {
	c := draw.New(960, 818, "Every part that touches the outside is behind an interface")
	c.Text(196, 54, draw.Heading, "On argus-platform")
	c.Text(446, 54, draw.Heading, "Without a server")
	c.Text(696, 54, draw.Heading, "Your own")
	for i, r := range seams {
		y := 76 + float64(i)*66
		c.Text(30, y+33, draw.Strong, r[0])
		c.Box(180, y, 236, 54, draw.Store, r[1])
		c.Box(430, y, 236, 54, draw.Agent, r[2])
		c.Box(680, y, 250, 54, draw.Quiet, r[3])
	}
	c.Text(30, 768, draw.Body,
		"Argus never knows which one it got. The database and the queue are chosen by one address:")
	c.Text(30, 792, draw.Strong, "postgres://...  or  memory://")
	return c
}

// gatewayPath follows one model call through the LLM Gateway.
func gatewayPath() *canvas {
	c := draw.New(960, 430, "One call to a model, through the LLM Gateway")
	c.Box(30, 118, 170, 90, draw.Agent, "A step", "extract, verify, judge, answer")
	area := c.Area(240, 30, 450, 250, "LLM Gateway")
	before := c.Box(260, 72, 200, 80, draw.Plain, "Before", "Is the step on? Is there budget left?")
	route := c.Box(480, 72, 190, 80, draw.Plain, "Route", "Which model, from which provider?")
	after := c.Box(260, 180, 200, 80, draw.Plain, "After", "Note the cost, send telemetry")
	retry := c.Box(480, 180, 190, 80, draw.Plain, "On an error", "Try again, then the next provider")
	c.Arrow("", pt{X: 200, Y: 140}, pt{X: 225, Y: 140}, pt{X: 225, Y: 112}, before.Left(0))
	c.Arrow("", after.Left(0), pt{X: 225, Y: 220}, pt{X: 225, Y: 186}, pt{X: 200, Y: 186})
	c.Across("", before.Right(0), route.X)
	c.Down("", retry.Top(0), route.Y+route.H)
	for i, p := range []string{"Anthropic", "OpenAI and alikes", "A plug-in", "Your own, in Go"} {
		c.Box(750, 30+float64(i)*66, 180, 52, draw.Plain, p)
	}
	c.Across("", pt{X: area.X + area.W, Y: 112}, 750)
	c.Across("", pt{X: 750, Y: 254}, area.X+area.W)
	c.Box(30, 320, 435, 80, draw.Plain, "The caller names a step, not a provider",
		"So a model can be changed in one place, for everyone or for one request.")
	c.Box(495, 320, 435, 80, draw.Plain, "In tests a stand-in answers",
		"It implements the same interface, so no test ever calls a model.")
	return c
}

// golden shows how the recorded HTTP cases guard the API.
func golden() *canvas {
	c := draw.New(960, 180, "Recorded requests and answers are replayed on every pull request")
	a := c.Box(30, 40, 260, 100, draw.Store, "Recorded cases", "Each has a request and the answer it should get.")
	b := c.Box(350, 40, 260, 100, draw.Agent, "The test", "Replaces ids and times, then compares the rest exactly.")
	d := c.Box(670, 40, 260, 100, draw.Plain, "The real service", "Runs in the test, on an empty database.")
	c.Across("", a.Right(0), b.X)
	c.Across("", b.Right(-20), d.X)
	c.Across("", d.Left(20), b.X+b.W)
	return c
}

// pullRequest shows what Datadog adds to a pull request.
func pullRequest() *canvas {
	c := draw.New(960, 330, "What Datadog adds to a pull request")
	pr := c.Box(30, 125, 180, 80, draw.People, "A pull request", "opened or pushed")
	c.Area(270, 20, 300, 180, "Datadog's own scans")
	c.Box(286, 58, 268, 58, draw.Agent, "Code and secrets", "security holes, leaked keys")
	c.Box(286, 128, 268, 58, draw.Agent, "Dependencies", "known holes, bad licences")
	c.Area(270, 212, 300, 106, "GitHub Actions")
	c.Box(286, 246, 268, 60, draw.Agent, "Tests and coverage", "what failed, what is flaky")
	c.Across("", pr.Right(-15), 270)
	c.Arrow("", pr.Bottom(0), pt{X: 120, Y: 265}, pt{X: 270, Y: 265})
	dd := c.Box(630, 40, 300, 80, draw.Plain, "Datadog", "The results, over time")
	notes := c.Box(630, 200, 300, 90, draw.Source, "Comments on the pull request",
		"On the lines themselves, and one summary")
	c.Across("", pt{X: 570, Y: 80}, dd.X)
	c.Arrow("", pt{X: 570, Y: 265}, pt{X: 600, Y: 265}, pt{X: 600, Y: 102}, pt{X: 630, Y: 102})
	c.Down("", dd.Bottom(0), notes.Y)
	return c
}

// adapters are what a host may put under core.
var adapters = [][2]string{
	{"Search", "memory, or OpenSearch"},
	{"Files", "a folder, or S3"},
	{"Models", "rules, or any provider"},
	{"Telemetry", "none, or OpenTelemetry"},
}

// embedding shows core as a library inside a service.
func embedding() *canvas {
	c := draw.New(960, 360, "Core as a library: your service around it, your adapters under it")
	c.Area(30, 30, 900, 300, "Your service")
	c.Box(50, 72, 860, 54, draw.Plain, "Your sign-in, in front of every route")
	core := c.Box(50, 158, 860, 60, draw.Agent, "Argus", "every part, behind one http.Handler")
	c.Down("", pt{X: 480, Y: 126}, core.Y)
	for i, t := range adapters {
		x := 50 + float64(i)*218
		c.Box(x, 250, 206, 60, draw.Plain, t[0], t[1])
		c.Down("", pt{X: x + 103, Y: 218}, 250)
	}
	return c
}

// oneMachine shows what docker compose starts, and what each part keeps.
func oneMachine() *canvas {
	c := draw.New(960, 330, "Argus on one machine")
	you := c.Box(30, 134, 180, 76, draw.People, "You", "a browser, or an agent")
	c.Area(270, 30, 660, 270, "Docker on your machine")
	argus := c.Box(294, 134, 200, 76, draw.Agent, "Argus", "one program, port 8080")
	pg := c.Box(630, 76, 276, 86, draw.Store, "Postgres", "keeps everything, and every earlier version of it")
	ix := c.Box(630, 190, 276, 86, draw.Store, "OpenSearch", "a copy of what is searched, built again when it is gone")
	c.Across("", you.Right(0), argus.X)
	c.Arrow("", argus.Right(-15), pt{X: 562, Y: 157}, pt{X: 562, Y: 119}, pt{X: pg.X, Y: 119})
	c.Arrow("", argus.Right(15), pt{X: 562, Y: 187}, pt{X: 562, Y: 233}, pt{X: ix.X, Y: 233})
	return c
}

// oneMachinePhone is oneMachine for a phone.
func oneMachinePhone(p *phone) {
	p.Box(draw.People, "You", "a browser, or an agent")
	p.Down("")
	p.Area("Docker on your machine", func() {
		p.Box(draw.Agent, "Argus", "one program, port 8080")
		p.Down("")
		p.Box(draw.Store, "Postgres", "keeps everything, and every earlier version of it")
		p.Box(draw.Store, "OpenSearch", "a copy of what is searched, built again when it is gone")
	})
}

// domainsPhone is domains for a phone.
func domainsPhone(p *phone) {
	p.Card(draw.Plain, "", [2]string{"Workbench", "the web UI"}, [2]string{"REST and gRPC", "for programs"},
		[2]string{"MCP", "for agents"})
	p.Down("")
	p.Box(draw.Plain, "One address: checks who calls and for which tenant")
	p.Down("")
	for _, r := range domainRows {
		p.Area(r.label, func() {
			p.Card(r.tone, "", r.parts...)
		})
	}
	p.Area("Stand on", func() {
		p.Card(draw.Plain, "", [2]string{"LLM Gateway", "every call to a model"},
			[2]string{"Shared kit", "storage, namespaces, settings, jobs"})
	})
	p.Down("")
	p.Box(draw.Store, "Postgres: one schema per part, every version kept")
}

// settingsPhone is settings for a phone.
func settingsPhone(p *phone) {
	p.Say(draw.Body, "The call runs with effort high and a budget of 5 dollars.")
	value := func(v string) string {
		switch {
		case wins[v]:
			return v + ", this one wins"
		case v == "":
			return "not set"
		}
		return v
	}
	for _, r := range settingRows {
		tone := draw.Plain
		if wins[r.effort] || wins[r.budget] {
			tone = draw.Store
		}
		p.Card(tone, r.name+", "+r.text, [2]string{"Effort", value(r.effort)},
			[2]string{"Budget in dollars", value(r.budget)})
	}
	p.Say(draw.Small, "“Effective settings” in the API says which layer each value came from.")
}

// jobsPhone is jobs for a phone.
func jobsPhone(p *phone) {
	p.Box(draw.Plain, "Waiting", "the file is on its way")
	p.Down("")
	p.Narrow()
	ready := p.Box(draw.Plain, "Ready", "any worker may take it")
	p.Down("")
	p.Box(draw.Agent, "Running", "one worker holds it")
	p.Back(ready)
	p.Branch(func() {
		p.Box(draw.Store, "Done", "result kept")
		p.Box(draw.Quiet, "Parked", "Out of tries. A person can put it back.")
	})
	p.Say(draw.Small, "The arrow on the right: a job that failed or went silent is ready again.")
	p.Say(draw.Body, "Each tenant gets its turn, so one with a thousand files cannot hold up the rest.")
}

// swappingPhone is swapping for a phone.
func swappingPhone(p *phone) {
	for _, r := range seams {
		p.Card(draw.Plain, r[0], [2]string{"On argus-platform", r[1]}, [2]string{"Without a server", r[2]},
			[2]string{"Your own", r[3]})
	}
	p.Say(draw.Body, "Argus never knows which one it got. The database and the queue are chosen by one address:")
	p.Say(draw.Strong, "postgres://...  or  memory://")
}

// gatewayPathPhone is gatewayPath for a phone.
func gatewayPathPhone(p *phone) {
	p.Narrow()
	step := p.Box(draw.Agent, "A step", "extract, verify, judge, answer")
	p.Down("")
	p.Area("LLM Gateway", func() {
		p.Box(draw.Plain, "Before", "Is the step on? Is there budget left?")
		p.Down("")
		p.Box(draw.Plain, "Route", "Which model, from which provider?")
		p.Down("")
		p.Pair(draw.Plain, []string{"Anthropic"}, []string{"OpenAI and alikes"})
		p.Pair(draw.Plain, []string{"A plug-in"}, []string{"Your own, in Go"})
		p.Maybe("")
		p.Box(draw.Plain, "On an error", "Try again, then the next provider")
		p.Down("")
		p.Box(draw.Plain, "After", "Note the cost, send telemetry")
	})
	p.Back(step)
	p.Skip()
	p.Box(draw.Plain, "The caller names a step, not a provider",
		"So a model can be changed in one place, for everyone or for one request.")
	p.Box(draw.Plain, "In tests a stand-in answers",
		"It implements the same interface, so no test ever calls a model.")
}

// goldenPhone is golden for a phone.
func goldenPhone(p *phone) {
	p.Box(draw.Store, "Recorded cases", "Each has a request and the answer it should get.")
	p.Down("")
	p.Narrow()
	test := p.Box(draw.Agent, "The test", "Replaces ids and times, then compares the rest exactly.")
	p.Down("the request")
	p.Box(draw.Plain, "The real service", "Runs in the test, on an empty database.")
	p.Back(test)
}

// pullRequestPhone is pullRequest for a phone.
func pullRequestPhone(p *phone) {
	p.Box(draw.People, "A pull request", "opened or pushed")
	p.Down("")
	p.Area("Datadog's own scans", func() {
		p.Box(draw.Agent, "Code and secrets", "security holes, leaked keys")
		p.Box(draw.Agent, "Dependencies", "known holes, bad licences")
	})
	p.Area("GitHub Actions", func() {
		p.Box(draw.Agent, "Tests and coverage", "what failed, what is flaky")
	})
	p.Down("")
	p.Box(draw.Plain, "Datadog", "The results, over time")
	p.Down("")
	p.Box(draw.Source, "Comments on the pull request", "On the lines themselves, and one summary")
}

// embeddingPhone is embedding for a phone.
func embeddingPhone(p *phone) {
	p.Area("Your service", func() {
		p.Box(draw.Plain, "Your sign-in, in front of every route")
		p.Down("")
		p.Box(draw.Agent, "Argus", "every part, behind one http.Handler")
		p.Branch(func() {
			for _, a := range adapters {
				p.Box(draw.Plain, a[0], a[1])
			}
		})
	})
}
