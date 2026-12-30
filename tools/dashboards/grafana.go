// What Grafana calls a dashboard. Only what the boards need is here: numbers, lines, tables, the log and traces.

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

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
	blue:   "ok done 2xx stored accepted allow finished answered committed used 50%",
	violet: "95% running pending",
	green:  "3xx ready",
	grey:   "waiting stopped empty idle superseded none",
	amber:  "4xx retry refused deny lost invalid flagged rejected",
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

// targets are the queries of a panel as Grafana wants them.
func targets(qs []query, table bool) []obj {
	out := make([]obj, len(qs))
	for i, q := range qs {
		out[i] = obj{"refId": string(rune('A' + i)), "datasource": source("prometheus"), "expr": q.expr,
			"legendFormat": q.legend, "interval": "15s", "instant": q.now, "range": !q.now}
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
		"options": obj{"cellHeight": "sm"}}}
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
