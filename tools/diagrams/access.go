// The drawings of docs/pages/people-and-access.html: who comes in how, what a workspace
// holds and how a right is decided.

package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// accessRoles are the built-in roles, lowest first, with what each adds to the one before.
var accessRoles = [][2]string{
	{"Member", "is in, and sees who else is"},
	{"Viewer", "reads, asks, exports"},
	{"Contributor", "suggests facts"},
	{"Reviewer", "accepts and rejects facts"},
	{"Editor", "sources, ontology, automations"},
	{"Admin", "people, roles, settings, audit log"},
	{"Owner", "deletes the workspace"},
}

// accessModel shows who is in a workspace and what roles they hold where.
func accessModel() *canvas {
	c := draw.New(960, 430, "A workspace holds people, agents, teams and namespaces, and roles join them")
	c.Area(20, 20, 920, 390, "One workspace")
	maria := c.Box(50, 80, 190, 72, draw.People, "Maria", "a person")
	bot := c.Box(50, 300, 190, 72, draw.Agent, "Support bot", "an agent")
	team := c.Box(330, 190, 190, 72, draw.People, "Claims team", "a team")
	c.Arrow("member of", maria.Bottom(0), pt{X: 145, Y: 212}, pt{X: 330, Y: 212})
	c.Arrow("", bot.Top(0), pt{X: 145, Y: 240}, pt{X: 330, Y: 240})
	all := c.Box(690, 80, 220, 72, draw.Store, "All namespaces", "also those added later")
	claims := c.Box(690, 190, 220, 72, draw.Store, "claims", "one namespace")
	sales := c.Box(690, 300, 220, 72, draw.Store, "sales", "one namespace")
	c.Across("Viewer everywhere", maria.Right(0), all.X)
	c.Across("Editor here", team.Right(0), claims.X)
	c.Across("Reviewer here", bot.Right(0), sales.X)
	return c
}

// accessModelPhone is accessModel for a phone.
func accessModelPhone(p *phone) {
	p.Area("One workspace", func() {
		p.Box(draw.People, "Maria", "a person", "member of the Claims team")
		p.Down("Viewer everywhere")
		p.Box(draw.Store, "All namespaces", "also those added later")
		p.Skip()
		p.Box(draw.Agent, "Support bot", "an agent", "member of the Claims team")
		p.Down("Reviewer here")
		p.Box(draw.Store, "sales", "one namespace")
		p.Skip()
		p.Box(draw.People, "Claims team", "a team")
		p.Down("Editor here")
		p.Box(draw.Store, "claims", "one namespace")
	})
}

// accessLadder shows the built-in roles as steps.
func accessLadder() *canvas {
	c := draw.New(960, 380, "Each built-in role can do what the one before can, and more")
	for i, r := range accessRoles {
		h := 84 + float64(i)*42
		c.Box(16+float64(i)*134, 360-h, 126, h, draw.People, r[0], r[1])
	}
	return c
}

// accessLadderPhone is accessLadder for a phone.
func accessLadderPhone(p *phone) {
	p.Say(draw.Body, "Each role can do what the one before can, and more")
	for i, r := range accessRoles {
		if i > 0 {
			p.Down("")
		}
		p.Box(draw.People, r[0], r[1])
	}
}

// comers are the ones who come in, with what each shows and what Argus takes them for.
var comers = []struct {
	style           draw.Tone
	who, shows, why string
	is, may         string
}{
	{draw.People, "You", "Username and password", "admin and admin at first", "The owner", "May do everything"},
	{draw.Agent, "An agent", "A token of its own", "from Connect an agent", "Itself", "What its role allows"},
	{draw.Plain, "A script of yours", "Your username and password", "curl -u admin:admin", "You", "What you may do"},
}

// gettingIn shows how people, agents and scripts say who they are.
func gettingIn() *canvas {
	c := draw.New(960, 310, "How people, agents and scripts sign in to Argus")
	for i, x := range comers {
		y := 30 + float64(i)*89
		who := c.Box(30, y, 230, 72, x.style, x.who)
		shows := c.Box(340, y, 270, 72, draw.Plain, x.shows, x.why)
		is := c.Box(690, y, 240, 72, draw.Store, x.is, x.may)
		c.Across("", who.Right(0), shows.X)
		c.Across("", shows.Right(0), is.X)
	}
	return c
}

// gettingInPhone is gettingIn for a phone.
func gettingInPhone(p *phone) {
	for i, x := range comers {
		if i > 0 {
			p.Skip()
		}
		p.Box(x.style, x.who)
		p.Down("")
		p.Box(draw.Plain, x.shows, x.why)
		p.Down("")
		p.Box(draw.Store, x.is, x.may)
	}
}

// accessCheck follows one question about a right.
func accessCheck() *canvas {
	c := draw.New(960, 330, "How Argus decides whether somebody may do something")
	call := c.Box(20, 40, 200, 96, draw.Plain, "A call", "with a token, for one namespace")
	who := c.Box(290, 40, 180, 96, draw.People, "Who is it?", "a person or an agent")
	roles := c.Box(540, 40, 180, 96, draw.Store, "Their roles", "their own and those of their teams")
	yes := c.Box(790, 40, 150, 96, draw.Store, "Allowed", "one role has the right")
	no := c.Box(540, 230, 180, 76, draw.Quiet, "Refused", "and the answer names the right")
	c.Across("", call.Right(0), who.X)
	c.Across("", who.Right(0), roles.X)
	c.Across("", roles.Right(0), yes.X)
	c.Down("no role has it", roles.Bottom(0), no.Y)
	c.Arrow("not a member", who.Bottom(0), pt{X: 380, Y: 268}, no.Left(0))
	return c
}

// accessCheckPhone is accessCheck for a phone.
func accessCheckPhone(p *phone) {
	p.Box(draw.Plain, "A call", "with a token, for one namespace")
	p.Down("")
	p.Box(draw.People, "Who is it?", "a person or an agent")
	p.Down("")
	p.Box(draw.Store, "Their roles", "their own and those of their teams")
	p.Branch(func() {
		p.Box(draw.Store, "Allowed", "one role has the right")
		p.Box(draw.Quiet, "Refused", "not a member, or no role has it", "and the answer names the right")
	})
}

// signIn follows a request with a provider of one's own.
func signIn() *canvas {
	c := draw.New(960, 330, "Your provider says who somebody is, and Argus does everything else")
	req := c.Box(20, 80, 180, 96, draw.Plain, "A request", "with whatever your sign-in gives people")
	c.Area(250, 20, 210, 290, "Yours")
	who := c.Box(270, 80, 170, 96, draw.Agent, "Provider", "who is this?")
	c.Area(490, 20, 450, 290, "Argus")
	person := c.Box(510, 80, 190, 96, draw.People, "The person", "made at their first sign-in")
	roles := c.Box(740, 80, 180, 96, draw.Store, "Their roles", "what they may do")
	teams := c.Box(510, 220, 190, 76, draw.People, "Teams", "those that follow a group")
	c.Across("", req.Right(0), who.X)
	c.Across("", who.Right(0), person.X)
	c.Across("", person.Right(0), roles.X)
	c.Down("groups", person.Bottom(0), teams.Y)
	c.Arrow("", teams.Right(0), pt{X: 830, Y: 258}, roles.Bottom(0))
	return c
}

// signInPhone is signIn for a phone.
func signInPhone(p *phone) {
	p.Box(draw.Plain, "A request", "with whatever your sign-in gives people")
	p.Down("")
	p.Area("Yours", func() { p.Box(draw.Agent, "Provider", "who is this?") })
	p.Down("")
	p.Area("Argus", func() {
		p.Box(draw.People, "The person", "made at their first sign-in")
		p.Down("groups")
		p.Box(draw.People, "Teams", "those that follow a group")
		p.Down("")
		p.Box(draw.Store, "Their roles", "what they may do")
	})
}
