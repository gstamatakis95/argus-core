// The drawings of docs/pages/records.html: what becomes of a record, how kinds are found, what goes to the graph, and
// what happens when a record changes.

package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// recordWays are the three things that happen to a record: the title, what it is for, and how it is made.
var recordWays = [3][3]string{
	{"Every field", "can be searched and filtered at once", "whatever it is called"},
	{"The fields you choose", "become things and facts of the graph", "with a history and the line they come from"},
	{"Long text", "is read like any document", "by the model or by rules"},
}

const (
	recordOne  = "One record, one document"
	recordStay = "All other fields stay on the record. A graph with every field in it would help nobody."
	recordOdd  = "Records that are like no others are of no kind. They are searched and filtered all the same."
	recordSame = "Nothing is erased. A question about 5 December still finds the severity of that day."
)

// recordPaths shows what becomes of one record.
func recordPaths() *canvas {
	c := draw.New(960, 400, "What becomes of a record with hundreds of fields")
	r := c.Box(30, 120, 250, 118, draw.Source, recordOne, "alert ALR-1205", "295 fields")
	for i, w := range recordWays {
		tone := []draw.Tone{draw.Agent, draw.Store, draw.Agent}[i]
		b := c.Box(470, 30+float64(i)*102, 460, 90, tone, w[0], w[1], w[2])
		c.Rule(r.Right(float64(i-1)*30), b.Left(0))
	}
	c.Box(30, 344, 900, 40, draw.Plain, recordStay)
	return c
}

// recordPathsPhone is recordPaths for a phone.
func recordPathsPhone(p *phone) {
	p.Box(draw.Source, recordOne, "alert ALR-1205", "295 fields")
	p.Down("")
	for i, w := range recordWays {
		p.Box([]draw.Tone{draw.Agent, draw.Store, draw.Agent}[i], w[0], w[1], w[2])
	}
	p.Box(draw.Plain, recordStay)
}

// recordMix are records of the example with their fields, and the kind each is of.
var recordMix = [5][3]string{
	{"12 alerts", "id, severity, host, user", "0"},
	{"5 alerts", "id, severity, host, geo", "0"},
	{"30 invoices", "invoice_no, customer, total", "1"},
	{"9 invoices", "invoice_no, customer, total, paid", "1"},
	{"a paint", "colour, finish, litres", ""},
}

// recordFound are the kinds of the example.
var recordFound = [2][2]string{{"Alert", "a mapping of its own"}, {"Invoice", "a mapping of its own"}}

// recordKinds shows how records with different fields are sorted.
func recordKinds() *canvas {
	c := draw.New(960, 452, "Records with about the same fields are of one kind")
	c.Text(30, 44, draw.Heading, "Records, any fields")
	c.Text(620, 44, draw.Heading, "Kinds")
	kinds := []draw.Rect{c.Box(620, 78, 310, 70, draw.Store, recordFound[0][0], recordFound[0][1]),
		c.Box(620, 210, 310, 70, draw.Store, recordFound[1][0], recordFound[1][1])}
	none := c.Box(620, 326, 310, 52, draw.Plain, "No kind")
	for i, r := range recordMix {
		b := c.Box(30, 62+float64(i)*66, 400, 56, draw.Source, r[0], r[1])
		switch r[2] {
		case "0":
			c.Rule(b.Right(0), kinds[0].Left(0))
		case "1":
			c.Rule(b.Right(0), kinds[1].Left(0))
		default:
			c.Rule(b.Right(0), none.Left(0))
		}
	}
	c.Box(30, 398, 900, 40, draw.Plain, recordOdd)
	return c
}

// recordKindsPhone is recordKinds for a phone.
func recordKindsPhone(p *phone) {
	p.Say(draw.Small, "Records with any fields are sorted into kinds.")
	for k, kind := range recordFound {
		p.Area("Kind: "+kind[0], func() {
			for _, r := range recordMix[2*k : 2*k+2] {
				p.Box(draw.Source, r[0], r[1])
			}
			p.Say(draw.Small, kind[1])
		})
		p.Skip()
	}
	p.Box(draw.Source, recordMix[4][0], recordMix[4][1])
	p.Box(draw.Plain, recordOdd)
}

// recordRules are fields of the example with what is chosen for each.
var recordRules = [5][3]string{
	{"host.name: web-02", "Names a thing", "Host"},
	{"user.name: chen.li", "Names a thing", "User"},
	{"host.os: Ubuntu 24.04", "Fact about the Host", "os"},
	{"severity: medium", "Fact about the record", "severity"},
	{"sensor.build: 7.5.2", "Stays on the record", ""},
}

// recordMapping shows the rules of a kind and the piece of graph they make.
func recordMapping() *canvas {
	c := draw.New(960, 440, "The rules of a kind, and what they make of one record")
	c.Text(30, 44, draw.Heading, "Fields and rules")
	for i, r := range recordRules {
		tone := draw.Agent
		if r[2] == "" {
			tone = draw.Plain
		}
		f := c.Box(30, 62+float64(i)*72, 210, 54, draw.Source, r[0])
		c.Across("", f.Right(0), c.Box(280, 62+float64(i)*72, 190, 54, tone, r[1]).X)
	}
	c.Area(520, 30, 410, 386, "The graph")
	alert := c.Box(540, 90, 180, 92, draw.Store, "Unusual download", "an Alert", "severity: medium")
	host := c.Box(740, 270, 170, 92, draw.Store, "web-02", "a Host", "os: Ubuntu 24.04")
	user := c.Box(540, 270, 170, 74, draw.Store, "chen.li", "a User")
	c.Down("user", pt{X: 625, Y: alert.Y + alert.H}, user.Y)
	c.Arrow("host", alert.Right(0), pt{X: 825, Y: 136}, pt{X: 825, Y: host.Y})
	return c
}

// recordMappingPhone is recordMapping for a phone.
func recordMappingPhone(p *phone) {
	p.Say(draw.Small, "Fields and rules of the kind Alert.")
	for _, r := range recordRules {
		tone := draw.Agent
		if r[2] == "" {
			tone = draw.Plain
		}
		p.Box(tone, r[0], r[1])
	}
	p.Down("")
	p.Area("The graph", func() {
		p.Box(draw.Store, "Unusual download", "an Alert", "severity: medium")
		p.Down("host")
		p.Box(draw.Store, "web-02", "a Host", "os: Ubuntu 24.04")
		p.Skip()
		p.Say(draw.Small, "The user chen.li is linked in the same way.")
	})
}

// recordProof says when a field is taken for a link.
const recordProof = "The values prove a link, not the names: most of the ids in the field have to be there."

// recordLinks shows how a ticket finds the record of its customer.
func recordLinks() *canvas {
	c := draw.New(960, 330, "A field with the id of another record links the two")
	c.Text(30, 44, draw.Heading, "Two files")
	ticket := c.Box(30, 62, 300, 78, draw.Source, "A ticket", "title: Login fails", "customer_id: C-100")
	customer := c.Box(30, 186, 300, 78, draw.Source, "A customer", "name: Juniper Foods", "code: C-100")
	c.Down("same value", ticket.Bottom(0), customer.Y)
	c.Area(520, 30, 410, 242, "The graph")
	from := c.Box(560, 70, 330, 62, draw.Store, "Login fails", "a Ticket")
	to := c.Box(560, 190, 330, 62, draw.Store, "Juniper Foods", "a Customer")
	c.Down("customer", from.Bottom(0), to.Y)
	c.Rule(ticket.Right(0), from.Left(0))
	c.Rule(customer.Right(0), to.Left(0))
	c.Box(30, 284, 900, 38, draw.Plain, recordProof)
	return c
}

// recordLinksPhone is recordLinks for a phone.
func recordLinksPhone(p *phone) {
	p.Area("Two files", func() {
		p.Box(draw.Source, "A ticket", "title: Login fails", "customer_id: C-100")
		p.Down("same value")
		p.Box(draw.Source, "A customer", "name: Juniper Foods", "code: C-100")
	})
	p.Down("")
	p.Area("The graph", func() {
		p.Box(draw.Store, "Login fails", "a Ticket")
		p.Down("customer")
		p.Box(draw.Store, "Juniper Foods", "a Customer")
	})
	p.Box(draw.Plain, recordProof)
}

// recordChange shows what a newer text of a record does to its facts.
func recordChange() *canvas {
	c := draw.New(960, 330, "A record that changes keeps its history")
	first := c.Box(30, 50, 300, 78, draw.Source, "ALR-1205 on 1 December", "severity: medium, host: web-02")
	next := c.Box(30, 180, 300, 78, draw.Source, "ALR-1205 on 20 December", "severity: critical, host: web-02")
	c.Down("changed", first.Bottom(0), next.Y)
	c.Text(420, 44, draw.Heading, "Its facts")
	c.Box(420, 62, 300, 58, draw.Plain, "severity medium", "1 to 20 December")
	c.Box(630, 126, 300, 58, draw.Store, "severity critical", "from 20 December on")
	c.Box(420, 190, 510, 58, draw.Store, "host web-02", "from 1 December on, unchanged")
	c.Box(30, 278, 900, 40, draw.Plain, recordSame)
	return c
}

// recordChangePhone is recordChange for a phone.
func recordChangePhone(p *phone) {
	p.Box(draw.Source, "ALR-1205 on 1 December", "severity: medium, host: web-02")
	p.Down("changed")
	p.Box(draw.Source, "ALR-1205 on 20 December", "severity: critical, host: web-02")
	p.Down("its facts")
	p.Box(draw.Plain, "severity medium", "1 to 20 December")
	p.Box(draw.Store, "severity critical", "from 20 December on")
	p.Box(draw.Store, "host web-02", "from 1 December on, unchanged")
	p.Box(draw.Plain, recordSame)
}
