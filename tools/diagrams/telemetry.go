// The diagrams of docs/pages/telemetry.html: where telemetry goes, and what one trace holds.

package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// reports are what core tells about itself.
var reports = [][2]string{
	{"Requests", "which route, how long, what came out"},
	{"Work", "runs, answers, searches, tools of agents"},
	{"Model calls", "tokens, cost, time, never the text"},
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
		c.Box(46, 62+float64(i)*96, 228, 82, draw.Agent, r[0], r[1])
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
