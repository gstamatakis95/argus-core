// The diagrams of docs/pages/telemetry.html: where telemetry goes, what one trace holds, and the dashboards.

package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// reports are what core tells about itself.
var reports = [][2]string{
	{"Requests", "route, time and outcome"},
	{"Features and jobs", "each step, how it ended"},
	{"Postgres, other services", "each statement and call"},
	{"Model calls", "tokens, cost, never the text"},
}

// sinkRows are the places telemetry can go to: what argus.yaml says, and what happens.
var sinkRows = [][2]string{
	{"none", "Nothing is sent. This is the default."},
	{"log", "One line in the log for each number."},
	{"otlp", "Goes out in the format of OpenTelemetry."},
	{"your own", "A Go type of the host. argus-platform has one for Datadog."},
}

// Texts that both shapes of the first diagram share.
const (
	portText  = "One interface that names no vendor"
	takesText = "To a Collector, or a service that takes it."
)

// telemetryPath shows the way from core over the port to a sink.
func telemetryPath() *canvas {
	c := draw.New(960, 384, "Core reports to one interface, and argus.yaml says where that goes")
	c.Area(30, 20, 260, 340, "Argus")
	for i, r := range reports {
		c.Box(46, 58+float64(i)*75, 228, 66, draw.Agent, r[0], r[1])
	}
	port := c.Box(340, 140, 170, 100, draw.Plain, "ports/telemetry", portText)
	c.Across("", pt{X: 290, Y: 190}, port.X)
	c.Area(560, 20, 370, 340, "One of these")
	for i, r := range sinkRows {
		lines := []string{r[1]}
		h := 58.0
		y := 58 + float64(i)*66
		if r[0] == "otlp" || r[0] == "your own" {
			h = 76
		}
		if r[0] == "your own" {
			y += 18
		}
		if r[0] == "otlp" {
			lines = append(lines, takesText)
		}
		c.Box(576, y, 338, h, draw.Plain, r[0], lines...)
	}
	c.Across("", port.Right(0), 560)
	return c
}

// telemetryPathPhone is telemetryPath for a phone.
func telemetryPathPhone(p *phone) {
	p.Area("Argus", func() {
		for _, r := range reports {
			p.Box(draw.Agent, r[0], r[1])
		}
	})
	p.Down("")
	p.Box(draw.Plain, "ports/telemetry", portText)
	p.Down("")
	p.Area("One of these", func() {
		for _, r := range sinkRows {
			if r[0] == "otlp" {
				p.Box(draw.Plain, r[0], r[1], takesText)
				continue
			}
			p.Box(draw.Plain, r[0], r[1])
		}
	})
}

// span is one bar of the example trace: its name, what it says, and where it starts and ends, from 0 to 1.
type span struct {
	name, text string
	from, to   float64
	tone       draw.Tone
}

// spans are a question that a model answers.
var spans = []span{
	{"GET /ask", "the request, in the trace of its caller", 0, 1, draw.Plain},
	{"argus.ask", "finding the answer", 0.04, 0.97, draw.Agent},
	{"argus.search", "looking for passages and facts", 0.08, 0.34, draw.Agent},
	{"postgres.query", "each statement, with $1 for a value", 0.12, 0.28, draw.Store},
	{"chat", "the model call: which model, tokens, cost", 0.38, 0.93, draw.Source},
}

// oneTrace shows the spans of a question over time.
func oneTrace() *canvas {
	c := draw.New(960, 330, "One question as a trace: every step under the one that started it")
	for i, s := range spans {
		y := 30 + float64(i)*52
		c.Text(30, y+16, draw.Strong, s.name)
		c.Text(30, y+36, draw.Small, s.text)
		c.Bar(350+580*s.from, y+4, 580*(s.to-s.from), 30, s.tone)
	}
	c.Text(350, 312, draw.Small, "start")
	c.Text(890, 312, draw.Small, "answer")
	return c
}

// oneTracePhone is oneTrace for a phone.
func oneTracePhone(p *phone) {
	p.Say(draw.Small, "From the start to the answer. What a step calls is inside it.")
	p.Box(spans[0].tone, spans[0].name, spans[0].text)
	p.Down("")
	p.Area(spans[1].name, func() {
		p.Say(draw.Small, spans[1].text)
		for _, s := range spans[2:4] {
			p.Box(s.tone, s.name, s.text)
			p.Down("")
		}
		p.Box(spans[4].tone, spans[4].name, spans[4].text)
	})
}

// keepers are the parts that keep what argus sends, inside the one container.
var keepers = [][2]string{
	{"Prometheus", "metrics: how often, how long"},
	{"Tempo", "traces: what called what"},
	{"Loki", "the log, with its traces"},
}

// Texts that both shapes of the dashboards diagram share.
const (
	boardsText = "seven dashboards, one per part of the work"
	checkText  = "stops when a metric is on no dashboard"
)

// dashboards shows what runs on a laptop, and where the dashboards come from.
func dashboards() *canvas {
	c := draw.New(960, 400, "Argus sends to one container, and Grafana shows it with dashboards that the code makes")
	argus := c.Box(30, 118, 150, 84, draw.Agent, "Argus", "OTLP every few seconds")
	c.Area(240, 20, 690, 262, "One container, on this machine only")
	in := c.Box(256, 118, 150, 84, draw.Plain, "Collector", "takes port 4318")
	c.Across("", argus.Right(0), in.X)
	for i, k := range keepers {
		b := c.Box(466, 56+float64(i)*74, 220, 60, draw.Store, k[0], k[1])
		if i == 1 {
			c.Across("", in.Right(0), b.X)
			c.Across("", b.Right(0), 746)
			continue
		}
		c.Arrow("", in.Right(0), pt{X: 436, Y: in.Right(0).Y}, pt{X: 436, Y: b.Left(0).Y}, b.Left(0))
		c.Arrow("", b.Right(0), pt{X: 716, Y: b.Right(0).Y}, pt{X: 716, Y: in.Right(0).Y}, pt{X: 746, Y: in.Right(0).Y})
	}
	g := c.Box(746, 118, 168, 84, draw.People, "Grafana", "localhost:3000")
	made := c.Box(256, 312, 220, 76, draw.Plain, "tools/dashboards", checkText)
	files := c.Box(610, 312, 304, 76, draw.Source, "dashboards/grafana", boardsText)
	c.Across("", made.Right(0), files.X)
	c.Down("", pt{X: g.X + g.W/2, Y: files.Y}, g.Y+g.H)
	return c
}

// dashboardsPhone is dashboards for a phone.
func dashboardsPhone(p *phone) {
	p.Box(draw.Agent, "Argus", "OTLP every few seconds")
	p.Down("")
	p.Area("One container, on this machine only", func() {
		p.Box(draw.Plain, "Collector", "takes port 4318")
		p.Down("")
		for _, k := range keepers {
			p.Box(draw.Store, k[0], k[1])
		}
		p.Down("")
		p.Box(draw.People, "Grafana", "localhost:3000")
	})
	p.Say(draw.Small, "The dashboards come from the code.")
	p.Box(draw.Plain, "tools/dashboards", checkText)
	p.Down("")
	p.Box(draw.Source, "dashboards/grafana", boardsText)
}
