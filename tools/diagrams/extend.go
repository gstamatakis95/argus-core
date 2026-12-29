// The drawing of "Use it as a library" in the README: what a host can write itself, bring from outside, or only choose.
package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// extensions are the three ways to make Argus your own, each with what it covers.
var extensions = []struct {
	tone  draw.Tone
	way   string
	parts [][2]string
}{
	{draw.Source, "Write it in Go", [][2]string{
		{"Model providers", "generate, stream, embed, decide"},
		{"Search and reranking", "your index, your ranking"},
		{"Files and documents", "your storage"},
		{"Queues to listen to", "where entries come from"},
		{"Sign-in and rights", "who it is, what they may do"},
		{"Telemetry", "your monitoring"},
		{"Routes and agent tools", "your own, beside those of core"},
	}},
	{draw.Source, "Run it beside Argus", [][2]string{
		{"Model plug-in", "in any language"},
		{"Model server", "any that speaks the OpenAI API"},
		{"Sign-in plug-in", "in any language"},
		{"Rerank service", "in the format of Cohere"},
		{"Search engine", "OpenSearch"},
		{"Queue", "Kafka, or what speaks like it"},
		{"Monitoring", "any that takes OpenTelemetry"},
	}},
	{draw.People, "Choose it in the settings", [][2]string{
		{"Models", "for all steps, or for one"},
		{"Cost", "budgets, limits, prices"},
		{"Algorithms", "each step and its numbers"},
		{"Prompts and guidance", "your words, your files"},
		{"Search and answers", "how they rank and read"},
		{"Clusters, taxonomies", "how documents are sorted"},
		{"Review", "what waits for a person"},
	}},
}

// extending shows the three ways side by side, all leading into core.
func extending() *canvas {
	c := draw.New(960, 679, "Three ways to make Argus your own")
	core := c.Box(30, 591, 900, 60, draw.Agent, "Argus", "the same code, whatever you change")
	for i, e := range extensions {
		x := 30 + float64(i)*306
		a := c.Area(x, 24, 288, 531, e.way)
		for j, p := range e.parts {
			c.Box(x+14, 64+float64(j)*69, 260, 58, e.tone, p[0], p[1])
		}
		c.Down("", a.Bottom(0), core.Y)
	}
	return c
}

// extendingPhone is extending for a phone.
func extendingPhone(p *phone) {
	for _, e := range extensions {
		p.Card(e.tone, e.way, e.parts...)
	}
	p.Down("")
	p.Box(draw.Agent, "Argus", "the same code, whatever you change")
}
